package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// reservationOrderMarkerSegment is the path segment after which a reservation
// Purchase row's resource id carries the order id.
const reservationOrderMarkerSegment = "/reservationorders/"

// ingestAmortization runs the reservation amortization pass: it joins the cost-ingest Purchase rows (P_order)
// with the reservation usage fetched from Azure, amortizes each order's purchase
// across its consumers per the locked per-order model, persists the amortized lines
// (and the per-order waste/unmatched synthetics), and reconciles three fail-loud
// invariants, each within one minor unit of ccy (the estate's billing currency) unless
// noted:
//
//  1. Per order: used + waste == P_order.
//  2. Amortized-view total == actual-view total (purchase replaced, not
//     double-counted), within reconcileTolerance(ccy).
//  3. Σ(consumer) + Σ(waste) + Σ(unmatched) == Σ P_order.
//
// It also returns the fetched reservation orders, reused by the forecast pass.
func (s *SyncService) ingestAmortization(ctx context.Context, run model.SyncRun, rows []model.CostRow, from, to time.Time, billingPeriod string, ccy model.Currency, logger zerolog.Logger) ([]model.OrderConservation, []model.ReservationUsage, error) {
	// 1. P_order and the order→home-subscription map from the raw Purchase rows
	//    already fetched in ingestCost (same source rows, single pass).
	pOrder, subByOrder := purchaseByOrder(rows)
	// A net-negative order (refund exceeding the period's purchase, e.g. a refund for
	// an order with no purchase this month) has no decided allocation rule: spreading
	// it would mint negative consumer/waste lines. Fail loud before writing anything.
	for id, p := range pOrder {
		if p < -ccy.MinorUnit() {
			return nil, nil, fmt.Errorf("reservation order %s has net-negative purchase %s for %s (refund exceeds purchase); no allocation rule for negative P_order", id, model.FormatMoney(p, ccy), billingPeriod)
		}
	}

	// 2. Reservation usage from Azure (no purchase amounts).
	usages, err := s.reservation.FetchReservations(ctx, from, to)
	if err != nil {
		return nil, nil, fmt.Errorf("fetching reservations: %w", err)
	}

	// 3. Join usage + P_order into ReservationOrders. Every order that appears in
	//    EITHER P_order or usages must be present so Σ(used + waste) == Σ P_order.
	orders := buildReservationOrders(usages, pOrder, subByOrder, logger)

	// 4. Inventory id set for consumer matching.
	inventory, err := s.store.LiveResourceIDs(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("loading live resource ids: %w", err)
	}

	// 5. Amortize.
	result := model.Amortize(orders, billingPeriod, inventory, ccy, len(s.cfg.Classification.Levels))

	// 6. Persist (combine waste+unmatched owners and consumer+waste+unmatched lines).
	owners := make([]model.ResourceNode, 0, len(result.WasteOwners)+len(result.UnmatchedOwners))
	owners = append(owners, result.WasteOwners...)
	owners = append(owners, result.UnmatchedOwners...)
	lines := make([]model.CostLineNode, 0, len(result.Lines)+len(result.WasteLines)+len(result.UnmatchedLines))
	lines = append(lines, result.Lines...)
	lines = append(lines, result.WasteLines...)
	lines = append(lines, result.UnmatchedLines...)

	if err := s.store.WriteAmortization(ctx, billingPeriod, owners, lines, run); err != nil {
		return nil, nil, fmt.Errorf("writing amortization for %s: %w", billingPeriod, err)
	}
	logger.Info().
		Int("orders", len(orders)).
		Int("consumer_lines", len(result.Lines)).
		Int("waste_lines", len(result.WasteLines)).
		Int("unmatched_lines", len(result.UnmatchedLines)).
		Msg("amortization lines upserted")

	// 7a. Per-order conservation (fail-loud).
	if err := reconcilePerOrder(result.PerOrder, ccy, logger); err != nil {
		return nil, nil, err
	}

	// 7b. Amortized-view total == actual-view total (fail-loud).
	if err := s.reconcileAmortizedView(ctx, billingPeriod, ccy, logger); err != nil {
		return nil, nil, err
	}

	// 7c. Σ(consumer) + Σ(waste) + Σ(unmatched) == Σ P_order (fail-loud).
	if err := reconcileAmortizationSplit(result, pOrder, ccy, logger); err != nil {
		return nil, nil, err
	}

	// 8. Per-order utilisation for a complete month, written only after all three
	//    gates above have passed.
	if err := s.writeReservationUtilisation(ctx, run, billingPeriod, result.PerOrder, usages, ccy, logger); err != nil {
		return nil, nil, err
	}

	// The per-order conservation summaries are returned so the recommendation pass
	// can file one reservation-waste finding per order with positive
	// waste — only AFTER all three gates above have passed.
	return result.PerOrder, usages, nil
}

// purchaseByOrder sums the reservation Purchase AND Refund amounts per order id (the
// segment after /reservationorders/, lowercased) from the raw cost rows, so P_order
// is the NET purchase: a refund (negative) is spread over the order's consumers and
// waste exactly like the purchase it offsets. The amortized-view exclusion
// (reservationLumpExclusion) drops both charge types' actual lines to match. It also returns
// subByOrder: order id → the lowercased subscription whose Cost Management query
// returned that Purchase row. That subscription is the order's authoritative home
// subscription (reservation orders are billing-account scoped, so the reservation
// usage rows carry an empty sub); buildReservationOrders feeds it onto each order so
// per-order waste/unmatched owners are placed under the order's real subscription.
func purchaseByOrder(rows []model.CostRow) (amounts map[string]float64, subByOrder map[string]string) {
	amounts = make(map[string]float64)
	subByOrder = make(map[string]string)
	for _, row := range rows {
		if (row.ChargeType != "Purchase" && row.ChargeType != "Refund") || !model.IsReservationPurchaseID(row.ResourceID) {
			continue
		}
		orderID := orderIDFromPurchaseID(row.ResourceID)
		if orderID == "" {
			continue
		}
		amounts[orderID] += row.Amount
		// Only overwrite with a non-empty sub so an empty later Purchase row never
		// clobbers a good home subscription. An order's Purchase rows all carry the same sub.
		if sub := strings.ToLower(row.SubscriptionID); sub != "" {
			subByOrder[orderID] = sub
		}
	}
	return amounts, subByOrder
}

// orderIDFromPurchaseID extracts the lowercased order id from a reservation
// Purchase resource id (the segment after /reservationorders/).
func orderIDFromPurchaseID(resourceID string) string {
	lower := strings.ToLower(resourceID)
	idx := strings.Index(lower, reservationOrderMarkerSegment)
	if idx < 0 {
		return ""
	}
	rest := lower[idx+len(reservationOrderMarkerSegment):]
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	return rest
}

// buildReservationOrders joins reservation usage with P_order. It starts from the
// usages (carrying utilization, sku, subscription, weights) and sets Purchase
// from P_order (0 when absent — a usage with no purchase is a data gap, logged
// and handled as zero-cost by Amortize). Any order present ONLY in P_order (a
// purchase with no usage row) is added with zero hours so its full purchase becomes
// waste and conservation still holds; its sku is unknown and logged.
//
// The home SubscriptionID comes from subByOrder (the order's Purchase-row sub) and
// is AUTHORITATIVE: reservation orders are billing-account scoped, so the usage row's
// sub can be empty. The Purchase-row sub therefore WINS, with the usage row's sub as
// a fallback only when the map has no entry. Getting this right is what places each
// order's waste/unmatched owner under its real home subscription instead of linking
// an empty-sub owner directly under the :Tenant, beside the tenant-level m365
// synthetic.
func buildReservationOrders(usages []model.ReservationUsage, pOrder map[string]float64, subByOrder map[string]string, logger zerolog.Logger) []model.ReservationOrder {
	orders := make([]model.ReservationOrder, 0, len(usages))
	seen := make(map[string]struct{}, len(usages))

	for _, u := range usages {
		purchase, ok := pOrder[u.OrderID]
		if !ok {
			logger.Warn().
				Str("order_id", u.OrderID).
				Str("sku", u.SKU).
				Msg("reservation order has usage but no purchase this period (data gap); treating as zero-cost")
		}
		sub := subByOrder[u.OrderID]
		if sub == "" {
			sub = u.SubscriptionID
		}
		warnIfUnplaceable(u.OrderID, purchase, sub, logger)
		orders = append(orders, model.ReservationOrder{
			OrderID:                  u.OrderID,
			SubscriptionID:           sub,
			SKU:                      u.SKU,
			Purchase:                 purchase,
			AvgUtilizationPercentage: u.AvgUtilizationPercentage,
			Weights:                  u.Weights,
		})
		seen[u.OrderID] = struct{}{}
	}

	for id, purchase := range pOrder {
		if _, ok := seen[id]; ok {
			continue
		}
		logger.Warn().
			Str("order_id", id).
			Float64("purchase_amount", round2(purchase)).
			Msg("reservation order has a purchase but no usage row this period; treating as 0% utilized (full waste)")
		sub := subByOrder[id]
		warnIfUnplaceable(id, purchase, sub, logger)
		orders = append(orders, model.ReservationOrder{
			OrderID:        id,
			SubscriptionID: sub,
			Purchase:       purchase,
		})
	}
	return orders
}

// warnIfUnplaceable emits a Warn when an order carries a purchase (so it WILL
// create a waste/unmatched owner) but no home subscription could be resolved. By
// construction every order in P_order also has a subByOrder entry from the same rows,
// so an empty sub here is an anomaly, not normal — and a blank sub would link the
// owner directly under the :Tenant instead of a subscription. An order with no purchase needs no owner and so
// no subscription, and must not warn.
func warnIfUnplaceable(id string, purchase float64, sub string, logger zerolog.Logger) {
	if purchase > 0 && sub == "" {
		logger.Warn().
			Str("order_id", id).
			Float64("purchase_amount", round2(purchase)).
			Msg("reservation order has a purchase but no resolvable home subscription; waste owner would link directly under the tenant with no resource group or subscription")
	}
}

// reconcilePerOrder logs one line per order and asserts used + waste == P_order
// for every order with a purchase. A drift beyond one minor unit of ccy aborts the
// sync.
func reconcilePerOrder(perOrder []model.OrderConservation, ccy model.Currency, logger zerolog.Logger) error {
	for _, oc := range perOrder {
		logger.Info().
			Str("order_id", model.ShortOrderID(oc.OrderID)).
			Str("sku", oc.SKU).
			Float64("purchase_amount", round2(oc.Purchase)).
			Float64("util_pct", round2(oc.Util*100)).
			Float64("used_amount", round2(oc.Used)).
			Float64("waste_amount", round2(oc.Waste)).
			Int("consumers", oc.ConsumerCount).
			Bool("unmatched", oc.Unmatched).
			Msg("amortization: per-order conservation")

		if oc.Purchase == 0 {
			continue
		}
		drift := oc.Used + oc.Waste - oc.Purchase
		if drift < 0 {
			drift = -drift
		}
		if drift > ccy.MinorUnit() {
			return fmt.Errorf("amortization per-order conservation failed for %s: used %s + waste %s != purchase %s (drift %.4f > %s)",
				oc.OrderID, model.FormatMoney(oc.Used, ccy), model.FormatMoney(oc.Waste, ccy), model.FormatMoney(oc.Purchase, ccy), drift, model.FormatMoney(ccy.MinorUnit(), ccy))
		}
	}
	return nil
}

// reconcileAmortizedView sums the amortized FinOps view from the graph, logs the
// per-category and per-deepest-level breakdowns sorted desc, and asserts the
// amortized-view total ties to the ACTUAL billed total within reconcileTolerance(ccy).
// The reference is derived from the data itself (Σ actual = the SumCost total), not a
// hardcoded invoice figure: amortization re-expresses the reservation purchase across
// consumers/waste, so by construction the amortized view and the actual view must
// total the same. A drift aborts.
func (s *SyncService) reconcileAmortizedView(ctx context.Context, billingPeriod string, ccy model.Currency, logger zerolog.Logger) error {
	total, byCategory, byKey, err := s.store.SumAmortizedView(ctx, billingPeriod)
	if err != nil {
		return fmt.Errorf("summing amortized view for %s: %w", billingPeriod, err)
	}

	actualTotal, _, err := s.store.SumCost(ctx, billingPeriod)
	if err != nil {
		return fmt.Errorf("summing actual cost for %s: %w", billingPeriod, err)
	}

	logBreakdown(logger, billingPeriod, "category", model.CostReconciliation{Total: total, ByKey: byCategory})
	logBreakdown(logger, billingPeriod, s.deepestLevelName(), model.CostReconciliation{Total: total, ByKey: byKey})

	drift := total - actualTotal
	if drift < 0 {
		drift = -drift
	}
	logger.Info().
		Str("billing_period", billingPeriod).
		Float64("amortized_amount", round2(total)).
		Float64("actual_amount", round2(actualTotal)).
		Float64("drift_amount", round2(drift)).
		Msg("amortization reconciliation: amortized-view total")

	if tol := reconcileTolerance(ccy); drift > tol {
		return fmt.Errorf("amortized-view reconciliation failed for %s: amortized total %s differs from actual total %s by %s (> %s tolerance)",
			billingPeriod, model.FormatMoney(total, ccy), model.FormatMoney(actualTotal, ccy), model.FormatMoney(drift, ccy), model.FormatMoney(tol, ccy))
	}
	return nil
}

// logBreakdown emits one sorted-desc log line per dimension value, reusing
// CostReconciliation.SortedBreakdown. The dimension ("category" or a hierarchy tag) is a
// field value, not a field name: a configured tag could otherwise collide with the
// line's other fields.
func logBreakdown(logger zerolog.Logger, billingPeriod, dimension string, recon model.CostReconciliation) {
	for _, b := range recon.SortedBreakdown() {
		logger.Info().
			Str("billing_period", billingPeriod).
			Str("dimension", dimension).
			Str("key", b.Key).
			Float64("amount", round2(b.Amount)).
			Float64("pct", round2(b.Percent)).
			Msgf("amortization reconciliation: %s breakdown", dimension)
	}
}

// reconcileAmortizationSplit asserts that the amortizer conserved the purchase:
// Σ(consumer) + Σ(waste) + Σ(unmatched) == Σ P_order within one minor unit of ccy. A
// drift aborts.
func reconcileAmortizationSplit(result model.AmortizationResult, pOrder map[string]float64, ccy model.Currency, logger zerolog.Logger) error {
	consumer := sumLines(result.Lines)
	waste := sumLines(result.WasteLines)
	unmatched := sumLines(result.UnmatchedLines)
	var purchase float64
	for _, p := range pOrder {
		purchase += p
	}

	logger.Info().
		Float64("amortized_to_consumers_amount", round2(consumer)).
		Float64("reservation_waste_amount", round2(waste)).
		Float64("unmatched_amount", round2(unmatched)).
		Float64("purchase_total_amount", round2(purchase)).
		Msg("amortization reconciliation: purchase split")

	drift := consumer + waste + unmatched - purchase
	if drift < 0 {
		drift = -drift
	}
	if drift > ccy.MinorUnit() {
		return fmt.Errorf("amortization split reconciliation failed: consumer %s + waste %s + unmatched %s != purchase %s (drift %.4f > %s)",
			model.FormatMoney(consumer, ccy), model.FormatMoney(waste, ccy), model.FormatMoney(unmatched, ccy), model.FormatMoney(purchase, ccy), drift, model.FormatMoney(ccy.MinorUnit(), ccy))
	}
	return nil
}

// sumLines totals the amounts across a slice of cost lines.
func sumLines(lines []model.CostLineNode) float64 {
	var total float64
	for _, l := range lines {
		total += l.Amount
	}
	return total
}
