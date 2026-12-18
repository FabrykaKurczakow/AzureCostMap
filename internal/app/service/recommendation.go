package service

import (
	"context"
	"fmt"
	"sort"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// unifiedExpectedKinds is the set of finding kinds the unified view expects an
// estate to have evaluated. A kind in this set but ABSENT from the reader's
// evaluatedKinds is reported in UnifiedResult.Degraded ("we could not confirm this
// dimension ran"). The reserved kinds (disk-capacity-rightsize, vm-rightsize)
// are deliberately excluded — they are not yet emitted, so their absence is expected,
// not degradation.
var unifiedExpectedKinds = []string{
	model.KindOrphan,
	model.KindDiskRetier,
	model.KindUnderReserved,
	model.KindUnderReservedResource,
	model.KindReservationWaste,
	// KindSavingsPlanContext is intentionally NOT listed: it is informational context
	// (excluded from the headline by kind, never folded into the rollup). This slice
	// drives the degraded-kinds trust signal, so a context kind does not belong here.
}

// UnifiedResult is the resolved, currency-segregated, containment-rolled-up view the
// unified endpoint serves (model.Headline). Counted items are the survivors of
// mutual-exclusion resolution in the estate's billing currency; Foreign items are
// survivors in another currency and Context items the excluded kinds, both surfaced but
// NEVER summed (no FX). Degraded names the expected kinds that did not evaluate;
// Unevaluated is true when nothing evaluated at all.
type UnifiedResult struct {
	// Counted is the counted survivors in the estate currency, ranked by Savings descending.
	Counted []model.RecommendationRecord
	// Total is the sum of the counted survivors' Savings (currency-checked).
	Total float64
	// Foreign is the counted-kind survivors in another currency, passed through un-summed.
	Foreign []model.RecommendationRecord
	// Context is the excluded-kind findings (model.KindSavingsPlanContext), any currency,
	// passed through un-summed. Always non-nil.
	Context []model.RecommendationRecord
	// Kept is the kept delete-type findings (azurecostmap=keep, model.KeptDeleteType), any
	// currency, set aside before resolution and never counted. Always non-nil.
	Kept []model.RecommendationRecord
	// Degraded is the sorted set of expected kinds that did not evaluate in scope.
	// Always non-nil.
	Degraded []string
	// Unevaluated is true when no kind evaluated in scope at all.
	Unevaluated bool
	// Rollup is the amount drill-down tree: subscription → resource groups → resources.
	Rollup []SubscriptionRollup
	// Coverage is every check's record from the newest sync whose checks ran,
	// tenant-wide whatever the filter. Always non-nil.
	Coverage []model.Coverage
}

// SubscriptionRollup is one subscription's node in the amount drill-down tree. Amount is
// the summed amount of every survivor under it; ResourceGroups is non-nil. SubscriptionName
// is the :Subscription display name (first non-blank seen), blank when no row carried one.
type SubscriptionRollup struct {
	Subscription     string                `json:"subscription"`
	SubscriptionName string                `json:"subscription_name"`
	Amount           float64               `json:"amount"`
	ResourceGroups   []ResourceGroupRollup `json:"resource_groups"`
}

// ResourceGroupRollup is one resource group's node in the amount drill-down tree. The
// blank Name ("") bucket holds survivors whose target matched no :AzureResource (so
// their amount is not lost). Resources is non-nil.
type ResourceGroupRollup struct {
	Name      string           `json:"name"`
	Amount    float64          `json:"amount"`
	Resources []ResourceRollup `json:"resources"`
}

// ResourceRollup is one resource (target) leaf in the amount drill-down tree.
type ResourceRollup struct {
	ResourceID string  `json:"resource_id"`
	Amount     float64 `json:"amount"`
}

// RecommendationService serves :Recommendation findings over the read API. It is a
// thin pass-through over the outbound reader; staleness and finding age are derived
// in the HTTP layer, not here.
type RecommendationService struct {
	reader port.RecommendationReader
	runs   port.SyncRunReader
	logger zerolog.Logger
}

// NewRecommendationService builds a RecommendationService from its outbound read
// ports (findings and sync-run coverage) and a logger.
func NewRecommendationService(reader port.RecommendationReader, runs port.SyncRunReader, logger zerolog.Logger) *RecommendationService {
	return &RecommendationService{reader: reader, runs: runs, logger: logger}
}

// Coverage returns the coverage records of the newest sync whose checks ran,
// restricted to the checks that emit kind (model.CheckKind); an empty kind
// returns every check. Coverage is tenant-wide: no subscription filter applies. Always
// non-nil.
func (s *RecommendationService) Coverage(ctx context.Context, kind string) ([]model.Coverage, error) {
	all, err := s.runs.LatestCoverage(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading coverage: %w", err)
	}
	out := make([]model.Coverage, 0, len(all))
	for _, c := range all {
		if kind == "" || model.CheckKind(c.Check) == kind {
			out = append(out, c)
		}
	}
	return out, nil
}

// Changes returns the newest sync's change summary with its new, reopened and resolved
// findings; ok is false when no sync has recorded one yet.
func (s *RecommendationService) Changes(ctx context.Context) (model.RunChanges, bool, error) {
	changes, ok, err := s.runs.LatestChanges(ctx)
	if err != nil {
		return model.RunChanges{}, false, fmt.Errorf("reading latest changes: %w", err)
	}
	return changes, ok, nil
}

// List returns the findings matching filter (open only unless
// filter.IncludeStale), ordered by amount savings descending, plus the evaluated flag
// that distinguishes "pipeline never ran for this scope" (evaluated=false) from
// "ran, zero open findings" (evaluated=true, empty records).
func (s *RecommendationService) List(
	ctx context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationRecord, bool, error) {
	records, evaluated, err := s.reader.ListRecommendations(ctx, filter)
	if err != nil {
		return nil, false, fmt.Errorf("listing recommendations: %w", err)
	}

	s.logger.Info().
		Str("kind", filter.Kind).
		Str("subscription", filter.Subscription).
		Bool("include_stale", filter.IncludeStale).
		Int("count", len(records)).
		Bool("evaluated", evaluated).
		Msg("recommendations listed")

	return records, evaluated, nil
}

// recKey is the (kind|target|currency) map key used to recover a finding's full
// containment row after mutual-exclusion resolution, which carries only the bare
// Recommendation through. Exactly one survivor exists per target, and the only kind
// with several nodes per target (savings-plan context, one per currency) differs by
// currency, so the key is unique.
func recKey(r model.Recommendation) string {
	return r.Kind + "|" + r.TargetResourceID + "|" + r.Currency
}

// Unified applies the headline definition in estate, the estate's billing currency
// (model.Headline: kept delete-type findings and context kinds set aside, the rest
// resolved to one survivor per resource, split by currency, the estate's summed, the
// others passed through un-summed), computes the degraded/unevaluated trust signals,
// and builds the drill-down rollup (subscription → resource group → resource) over the
// counted survivors.
func (s *RecommendationService) Unified(
	ctx context.Context,
	filter model.RecommendationFilter,
	estate model.Currency,
) (UnifiedResult, error) {
	rows, evaluatedKinds, err := s.reader.UnifiedSavingsRollup(ctx, filter)
	if err != nil {
		return UnifiedResult{}, fmt.Errorf("reading unified savings rollup: %w", err)
	}

	// Preserve AsOfTS + containment THROUGH resolution: resolution carries only the
	// bare Recommendation, so key every full row by recKey to recover it for each
	// survivor afterwards.
	flat := make([]model.Recommendation, 0, len(rows))
	byKey := make(map[string]model.RecommendationContainmentRow, len(rows))
	for _, row := range rows {
		flat = append(flat, row.Recommendation)
		byKey[recKey(row.Recommendation)] = row
	}

	headline, err := model.Headline(flat, estate)
	if err != nil {
		return UnifiedResult{}, fmt.Errorf("computing unified headline: %w", err)
	}

	countedRows := s.recoverRows(headline.Counted, byKey)

	rollup, err := buildRollup(countedRows, estate)
	if err != nil {
		return UnifiedResult{}, fmt.Errorf("building unified rollup: %w", err)
	}

	coverage, err := s.Coverage(ctx, "")
	if err != nil {
		return UnifiedResult{}, err
	}

	result := UnifiedResult{
		Coverage:    coverage,
		Counted:     recordsOf(countedRows),
		Total:       headline.Total,
		Foreign:     recordsOf(s.recoverRows(headline.Foreign, byKey)),
		Context:     recordsOf(s.recoverRows(headline.Context, byKey)),
		Kept:        recordsOf(s.recoverRows(headline.Kept, byKey)),
		Degraded:    degradedKinds(evaluatedKinds),
		Unevaluated: len(evaluatedKinds) == 0,
		Rollup:      rollup,
	}

	s.logger.Info().
		Str("subscription", filter.Subscription).
		Bool("include_stale", filter.IncludeStale).
		Str("currency", string(estate)).
		Int("items", len(result.Counted)).
		Int("foreign_items", len(result.Foreign)).
		Int("context_items", len(result.Context)).
		Int("kept_items", len(result.Kept)).
		Int("degraded", len(result.Degraded)).
		Float64("total_amount", result.Total).
		Bool("unevaluated", result.Unevaluated).
		Msg("unified recommendations served")

	return result, nil
}

// recoverRows maps each resolved survivor back to its full containment row via the
// (kind,target) key, restoring AsOfTS and the subscription/RG parents that resolution
// dropped. A survivor always has a matching row (it came from byKey's input).
func (s *RecommendationService) recoverRows(
	recs []model.Recommendation,
	byKey map[string]model.RecommendationContainmentRow,
) []model.RecommendationContainmentRow {
	out := make([]model.RecommendationContainmentRow, 0, len(recs))
	for _, r := range recs {
		if row, ok := byKey[recKey(r)]; ok {
			out = append(out, row)
		}
	}
	return out
}

// recordsOf projects containment rows to the embedded RecommendationRecord (the wire
// contract the handler renders), preserving AsOfTS.
func recordsOf(rows []model.RecommendationContainmentRow) []model.RecommendationRecord {
	out := make([]model.RecommendationRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.RecommendationRecord)
	}
	return out
}

// degradedKinds returns the sorted set of unifiedExpectedKinds absent from
// evaluatedKinds. Always non-nil.
func degradedKinds(evaluatedKinds []string) []string {
	present := make(map[string]struct{}, len(evaluatedKinds))
	for _, k := range evaluatedKinds {
		present[k] = struct{}{}
	}
	degraded := make([]string, 0, len(unifiedExpectedKinds))
	for _, k := range unifiedExpectedKinds {
		if _, ok := present[k]; !ok {
			degraded = append(degraded, k)
		}
	}
	sort.Strings(degraded)
	return degraded
}

// buildRollup sums the counted survivors up the containment chain resource→RG→
// subscription using model.Money stamped with each row's own currency, so the
// single-currency invariant is enforced inside the rollup: every counted row is in
// estate, and a row in any other currency fails (a classification bug, never folded).
// Amounts are converted to float64 only at the wire boundary. Subscriptions, resource
// groups, and resources are each ordered by amount desc then id/name asc for
// determinism.
func buildRollup(countedRows []model.RecommendationContainmentRow, estate model.Currency) ([]SubscriptionRollup, error) {
	// sub id -> rg name -> target -> accumulated Money.
	type rgAcc struct {
		resources map[string]model.Money
	}
	type subAcc struct {
		name string
		rgs  map[string]*rgAcc
	}
	subs := make(map[string]*subAcc)

	for _, row := range countedRows {
		if model.Currency(row.Currency) != estate {
			return nil, fmt.Errorf("rollup row %s is in %q, not %s: %w", row.Key, row.Currency, estate, model.ErrCurrencyMismatch)
		}
		sa, ok := subs[row.SubscriptionID]
		if !ok {
			sa = &subAcc{rgs: make(map[string]*rgAcc)}
			subs[row.SubscriptionID] = sa
		}
		if sa.name == "" {
			sa.name = row.SubscriptionName
		}
		ra, ok := sa.rgs[row.ResourceGroup]
		if !ok {
			ra = &rgAcc{resources: make(map[string]model.Money)}
			sa.rgs[row.ResourceGroup] = ra
		}
		next, err := ra.resources[row.TargetResourceID].Add(model.NewMoney(row.Savings, estate))
		if err != nil {
			return nil, fmt.Errorf("accumulating resource amount: %w", err)
		}
		ra.resources[row.TargetResourceID] = next
	}

	out := make([]SubscriptionRollup, 0, len(subs))
	for subID, sa := range subs {
		rgOut := make([]ResourceGroupRollup, 0, len(sa.rgs))
		subMoneys := make([]model.Money, 0, len(sa.rgs))
		for rgName, ra := range sa.rgs {
			resOut := make([]ResourceRollup, 0, len(ra.resources))
			rgMoneys := make([]model.Money, 0, len(ra.resources))
			for target, money := range ra.resources {
				resOut = append(resOut, ResourceRollup{ResourceID: target, Amount: money.Amount()})
				rgMoneys = append(rgMoneys, money)
			}
			sortResources(resOut)
			rgTotal, err := model.Sum(rgMoneys...)
			if err != nil {
				return nil, fmt.Errorf("summing resource-group amount: %w", err)
			}
			rgOut = append(rgOut, ResourceGroupRollup{Name: rgName, Amount: rgTotal.Amount(), Resources: resOut})
			subMoneys = append(subMoneys, rgTotal)
		}
		sortResourceGroups(rgOut)
		subTotal, err := model.Sum(subMoneys...)
		if err != nil {
			return nil, fmt.Errorf("summing subscription amount: %w", err)
		}
		out = append(out, SubscriptionRollup{
			Subscription:     subID,
			SubscriptionName: sa.name,
			Amount:           subTotal.Amount(),
			ResourceGroups:   rgOut,
		})
	}
	sortSubscriptions(out)
	return out, nil
}

// sortResources orders resource leaves by amount desc then ResourceID asc.
func sortResources(rs []ResourceRollup) {
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].Amount != rs[j].Amount {
			return rs[i].Amount > rs[j].Amount
		}
		return rs[i].ResourceID < rs[j].ResourceID
	})
}

// sortResourceGroups orders resource-group nodes by amount desc then Name asc.
func sortResourceGroups(rgs []ResourceGroupRollup) {
	sort.Slice(rgs, func(i, j int) bool {
		if rgs[i].Amount != rgs[j].Amount {
			return rgs[i].Amount > rgs[j].Amount
		}
		return rgs[i].Name < rgs[j].Name
	})
}

// sortSubscriptions orders subscription nodes by amount desc then Subscription asc.
func sortSubscriptions(subs []SubscriptionRollup) {
	sort.Slice(subs, func(i, j int) bool {
		if subs[i].Amount != subs[j].Amount {
			return subs[i].Amount > subs[j].Amount
		}
		return subs[i].Subscription < subs[j].Subscription
	})
}
