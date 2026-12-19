package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// reconcileTolerance is the allowed drift between two totals that must be equal by
// construction (e.g. the graph-stored actual total vs the fetched-row total): one
// hundred minor units of ccy (1.00 EUR, 100 JPY, 0.100 KWD). Beyond this the ingest is
// treated as wrong and aborts.
func reconcileTolerance(ccy model.Currency) float64 {
	return 100 * ccy.MinorUnit()
}

// ingestCost fetches billingPeriod's cost per subscription, routes rows onto owning
// resources, replaces the period's :CostLine set, and reconciles the graph-stored
// total against the fetched-row total (fail-loud). It is idempotent per month — a re-run replaces,
// not appends. It returns the per-order amortization and the estate's billing
// currency, which is validated (estateCurrency) before anything is written.
func (s *SyncService) ingestCost(ctx context.Context, run model.SyncRun, billingPeriod string, subs []model.SubscriptionContainer, logger zerolog.Logger) ([]model.OrderConservation, model.Currency, error) {
	from, to, err := monthWindow(billingPeriod)
	if err != nil {
		return nil, "", fmt.Errorf("computing cost window for %q: %w", billingPeriod, err)
	}

	subscriptionIDs := make([]string, 0, len(subs))
	for _, sub := range subs {
		subscriptionIDs = append(subscriptionIDs, strings.ToLower(sub.SubscriptionID))
	}

	logger.Info().
		Str("billing_period", billingPeriod).
		Time("from", from).
		Time("to", to).
		Int("subscriptions", len(subscriptionIDs)).
		Msg("cost ingest starting")

	rows, err := s.cost.FetchCostLines(ctx, subscriptionIDs, from, to)
	if err != nil {
		return nil, "", fmt.Errorf("fetching cost lines: %w", err)
	}

	estate, record, err := s.estateCurrency(ctx, billingPeriod, rows)
	if err != nil {
		return nil, "", err
	}
	// The forecast's daily rows are fetched and currency-checked here, before the
	// first write, so a bad daily currency cannot leave the month half-written.
	daily, forecastable, err := s.fetchDailyCosts(ctx, run, billingPeriod, subscriptionIDs, estate, logger)
	if err != nil {
		return nil, "", err
	}

	// Ingestion-conservation input: the fetched-row total is the reference. The
	// graph-stored actual total must equal it (no row dropped or double-counted).
	var fetchedTotal float64
	for _, row := range rows {
		fetchedTotal += row.Amount
	}

	// Zero-row check (WARN, not fail): a configured subscription that returned zero rows is
	// suspicious — zero rows is not the same as no spend (it can mean a scope or
	// permission gap). Surface it loudly per subscription; do not hard-fail.
	rowsBySub := make(map[string]int, len(subscriptionIDs))
	for _, row := range rows {
		rowsBySub[strings.ToLower(row.SubscriptionID)]++
	}
	for _, id := range subscriptionIDs {
		if rowsBySub[id] == 0 {
			logger.Warn().
				Str("billing_period", billingPeriod).
				Str("subscription_id", id).
				Msg("subscription returned zero cost rows (zero-rows is not no-spend; verify)")
		}
	}

	routing := model.RouteCostRows(rows, billingPeriod, len(s.cfg.Classification.Levels))
	// Meter gate: checked before ReplaceCostLines deletes the month, so a
	// failure leaves the stored month as it was.
	if err := model.CheckMeterConservation(routing.Lines); err != nil {
		return nil, "", fmt.Errorf("routing cost rows for %s: %w", billingPeriod, err)
	}
	tenantScopeSubs, err := model.TenantScopeOwnerSubscriptions(rows)
	if err != nil {
		return nil, "", fmt.Errorf("routing cost rows for %s: %w", billingPeriod, err)
	}
	owners := s.costOwners(routing, tenantScopeSubs)

	if err := s.store.ReplaceCostLines(ctx, billingPeriod, owners, routing.Lines, run); err != nil {
		return nil, "", fmt.Errorf("replacing cost lines for %s: %w", billingPeriod, err)
	}
	// Recorded only once cost lines in this currency are stored, so a failed replace
	// never leaves the tenant holding a currency no cost backs.
	if record {
		if err := s.store.SetBillingCurrency(ctx, run.TenantID, estate); err != nil {
			return nil, "", fmt.Errorf("recording billing currency %s: %w", estate, err)
		}
	}
	logger.Info().
		Int("cost_rows", len(rows)).
		Int("cost_lines", len(routing.Lines)).
		Int("owner_stubs", len(owners)).
		Msg("cost lines upserted")

	if err := s.reconcileCost(ctx, billingPeriod, fetchedTotal, estate, logger); err != nil {
		return nil, "", err
	}

	// Per-order Purchase-only record: the actual Purchase :CostLine is a per-sub lump
	// without order ids, so this is what next month's forecast reads to find
	// reservations that have not billed yet.
	if err := s.store.ReplaceReservationPurchases(ctx, billingPeriod, purchaseOnlyByOrder(rows)); err != nil {
		return nil, "", fmt.Errorf("recording reservation purchases for %s: %w", billingPeriod, err)
	}

	// Reservation amortization + per-resource cost-category breakdown.
	// Runs only after the actual-cost reconciliation passes, reusing the raw rows
	// (for P_order) and the [from, to] window already computed here. Returns the
	// per-order conservation so the recommendation pass can file waste findings.
	perOrder, orders, err := s.ingestAmortization(ctx, run, rows, from, to, billingPeriod, estate, logger)
	if err != nil {
		return nil, "", err
	}

	// Current-month estimate inputs, kept off :CostLine and every reconciled total.
	if err := s.ingestForecast(ctx, run, billingPeriod, daily, forecastable, rows, orders, estate, logger); err != nil {
		return nil, "", err
	}
	return perOrder, estate, nil
}

// estateCurrency derives billingPeriod's billing currency from the fetched rows and
// checks it against the one stored on the tenant, before any write. Rows in more than
// one currency fail, listing every subscription=currency pair (zero-row subscriptions
// have none and are ignored). A currency different from the stored one fails: the
// graph must be wiped and re-synced. With no stored currency, the rows' currency is
// returned with record=true: the caller stores it once the month's cost lines are
// written. A month with no rows at all uses the stored currency, and fails when there
// is none: a currency is never assumed. It writes nothing.
func (s *SyncService) estateCurrency(ctx context.Context, billingPeriod string, rows []model.CostRow) (ccy model.Currency, record bool, err error) {
	pairs := make(map[string]struct{})
	currencies := make(map[model.Currency]struct{})
	for _, row := range rows {
		pairs[strings.ToLower(row.SubscriptionID)+"="+string(row.Currency)] = struct{}{}
		currencies[row.Currency] = struct{}{}
	}
	if len(currencies) > 1 {
		listed := slices.Sorted(maps.Keys(pairs))
		return "", false, fmt.Errorf("cost rows for %s are in more than one currency (%s): one estate must bill in one currency: %w",
			billingPeriod, strings.Join(listed, ", "), model.ErrCurrencyMismatch)
	}

	stored, found, err := s.store.BillingCurrency(ctx)
	if err != nil {
		return "", false, fmt.Errorf("reading stored billing currency: %w", err)
	}
	if len(currencies) == 0 {
		if !found {
			return "", false, fmt.Errorf("no cost rows for %s: billing currency cannot be determined: %w", billingPeriod, model.ErrNoCurrency)
		}
		return stored, false, nil
	}
	var incoming model.Currency
	for c := range currencies {
		incoming = c
	}
	if _, err := model.ParseCurrency(string(incoming)); err != nil {
		return "", false, fmt.Errorf("cost rows for %s: %w", billingPeriod, err)
	}
	if !found {
		return incoming, true, nil
	}
	if incoming != stored {
		return "", false, fmt.Errorf("cost rows for %s are in %s but the graph records billing currency %s: wipe the graph and re-sync: %w",
			billingPeriod, incoming, stored, model.ErrCurrencyMismatch)
	}
	return stored, false, nil
}

// costOwners builds the owner :AzureResource stubs the store may need to MERGE:
// the synthetic owners from routing plus a minimal classified stub for every
// distinct real owner id (so an owner absent from inventory — deleted mid-month —
// still anchors its CostLines and the amount is not lost). The store's ON CREATE
// guard makes the stub a no-op for owners already present from inventory. A stub
// whose ARM id has no subscription takes its rows' subscription from tenantScopeSubs
// (model.TenantScopeOwnerSubscriptions), so it links under that subscription.
func (s *SyncService) costOwners(routing model.CostRouting, tenantScopeSubs map[string]string) []model.ResourceNode {
	owners := make([]model.ResourceNode, 0, len(routing.Synthetics))
	owners = append(owners, routing.Synthetics...)

	syntheticIDs := make(map[string]struct{}, len(routing.Synthetics))
	for _, syn := range routing.Synthetics {
		syntheticIDs[syn.ResourceID] = struct{}{}
	}

	seen := make(map[string]struct{}, len(routing.Lines))
	for _, line := range routing.Lines {
		if _, ok := syntheticIDs[line.ResourceID]; ok {
			continue
		}
		if _, ok := seen[line.ResourceID]; ok {
			continue
		}
		seen[line.ResourceID] = struct{}{}
		stub := s.realOwnerStub(line.ResourceID)
		if stub.SubscriptionID == "" {
			stub.SubscriptionID = tenantScopeSubs[line.ResourceID]
		}
		owners = append(owners, stub)
	}
	return owners
}

// realOwnerStub builds a minimal owner :AzureResource for a real resource id absent
// from inventory (deleted mid-month, so there is no tag to read). It is classified by
// the same resolver as live inventory with no tags: per level, managed-RG inheritance
// (a stub whose parsed RG is an AKS/Databricks-managed RG; ephemeral managed-RG
// resources routinely appear as cost-only stubs), then by_type keyed on the ARM type
// parsed from the id, then 'unknown'; environment inherits the same way. The node's
// stored Type is 'cost-only' (its lifecycle class); arm.Type is used ONLY as the
// by_type lookup key.
func (s *SyncService) realOwnerStub(resourceID string) model.ResourceNode {
	arm := model.ParseARMID(resourceID)
	node := model.ResourceNode{
		ResourceID:     resourceID,
		IDRaw:          resourceID,
		Name:           model.CostOnlyStubName(resourceID),
		Type:           "cost-only",
		SubscriptionID: arm.SubscriptionID,
		ResourceGroup:  arm.ResourceGroup,
	}
	s.cfg.Classification.ClassifyNode(&node, nil, arm.Type, s.managedRGInheritance)
	return node
}

// deepestLevelName names the dimension of the reconciliation breakdowns: the deepest
// hierarchy level's tag, or "none" with 0 levels (every owner then logs as 'unknown').
func (s *SyncService) deepestLevelName() string {
	levels := s.cfg.Classification.Levels
	if len(levels) == 0 {
		return "none"
	}
	return levels[len(levels)-1].Tag
}

// reconcileCost sums the period's cost by the deepest hierarchy level and asserts the
// GRAPH-STORED actual total ties to fetchedTotal (Σ over the fetched cost rows) within
// reconcileTolerance(ccy) — the ingestion-conservation gate: every fetched amount must
// land in the graph exactly once (no row dropped by a key collision, none
// double-counted). The breakdown is logged sorted desc by amount so it is easy to
// eyeball; a stored/fetched drift aborts.
func (s *SyncService) reconcileCost(ctx context.Context, billingPeriod string, fetchedTotal float64, ccy model.Currency, logger zerolog.Logger) error {
	total, byKey, err := s.store.SumCost(ctx, billingPeriod)
	if err != nil {
		return fmt.Errorf("summing cost for %s: %w", billingPeriod, err)
	}

	recon := model.CostReconciliation{
		BillingPeriod: billingPeriod,
		Total:         total,
		ByKey:         byKey,
	}
	dimension := s.deepestLevelName()
	for _, b := range recon.SortedBreakdown() {
		logger.Info().
			Str("billing_period", billingPeriod).
			Str("dimension", dimension).
			Str("key", b.Key).
			Float64("amount", round2(b.Amount)).
			Float64("pct", round2(b.Percent)).
			Msg("cost reconciliation: breakdown by deepest hierarchy level")
	}

	drift := total - fetchedTotal
	if drift < 0 {
		drift = -drift
	}
	logger.Info().
		Str("billing_period", billingPeriod).
		Float64("stored_amount", round2(total)).
		Float64("fetched_amount", round2(fetchedTotal)).
		Float64("drift_amount", round2(drift)).
		Msg("cost reconciliation: total")

	if tol := reconcileTolerance(ccy); drift > tol {
		return fmt.Errorf("cost ingestion conservation failed for %s: graph-stored total %s differs from fetched-row total %s by %s (> %s tolerance) — a cost row was dropped or double-counted",
			billingPeriod, model.FormatMoney(total, ccy), model.FormatMoney(fetchedTotal, ccy), model.FormatMoney(drift, ccy), model.FormatMoney(tol, ccy))
	}
	return nil
}

// monthWindow returns the UTC [from, to] window for a YYYY-MM billing period:
// from is the first instant of the month, to is the last second of its last day.
// The last day is found via day-0 of the next month (time.Date normalizes it).
func monthWindow(month string) (from, to time.Time, err error) {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("month must be YYYY-MM: %w", err)
	}
	from = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	// Day 0 of the next month is the last day of this month.
	lastDay := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	to = time.Date(t.Year(), t.Month(), lastDay, 23, 59, 59, 0, time.UTC)
	return from, to, nil
}

// round2 rounds an amount to two decimals for log readability.
func round2(v float64) float64 {
	return float64(int64(v*100+sign(v)*0.5)) / 100
}

// sign returns -1 for negatives, +1 otherwise, so round2 rounds away from zero
// symmetrically.
func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}
