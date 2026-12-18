package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// errEmptyBenefitSlug is the fail-loud sentinel for a benefit row whose ArmSkuName
// slugifies to empty (empty or all-symbol value): the group composite keys on the
// slug, so two such rows collapse into one group and the second SavingsAmount is
// silently dropped (and the emitted target is malformed). A savings-plan row MUST
// name a SKU; an empty slug is a data defect. Refuse to mint a colliding key.
var errEmptyBenefitSlug = errors.New("benefit recommendation slugifies to empty sku")

// BenefitRecommendationService dedupes Azure's benefitRecommendations (savings-plan)
// rows into KindSavingsPlanContext findings, grouped by identity.
// The grouping branches on scope: a Shared-scope row is tenant-wide (every subscription
// returns the SAME dollar), so it collapses to ONE subscription-free node per
// (scope, sku, term); a Single / ResourceGroup-scope row is per-subscription (each
// subscription returns its OWN dollar), so it yields ONE node per (sub, scope, sku, term)
// and distinct subscriptions are never collapsed together. It depends only on the
// BenefitRecommendationSource outbound port.
//
// Currency: each saving is stamped with the row's own currencyCode (any ISO code, no
// FX), and the currency is part of the group key so two currencies never collapse onto
// one node. A blank or invalid currencyCode fails loud: it is never defaulted. These
// findings are context (model.KindSavingsPlanContext) and are excluded from every
// headline by kind, whatever their currency.
type BenefitRecommendationService struct {
	source port.BenefitRecommendationSource
	logger zerolog.Logger
}

// NewBenefitRecommendationService builds a BenefitRecommendationService from its
// outbound source (constructor injection).
func NewBenefitRecommendationService(source port.BenefitRecommendationSource, logger zerolog.Logger) *BenefitRecommendationService {
	return &BenefitRecommendationService{source: source, logger: logger}
}

// benefitRecommendationDetail is the per-recommendation detail_json payload.
// Marshaled (never string-concatenated) so the JSON is always well-formed. It
// carries the full properties block, including all of recommendationDetails.
type benefitRecommendationDetail struct {
	ArmSkuName                   string  `json:"arm_sku_name"`
	Term                         string  `json:"term"`
	LookBackPeriod               string  `json:"look_back_period"`
	Scope                        string  `json:"scope"`
	CurrencyCode                 string  `json:"currency_code"`
	CommitmentGranularity        string  `json:"commitment_granularity"`
	CostWithoutBenefit           float64 `json:"cost_without_benefit"`
	FirstConsumptionDate         string  `json:"first_consumption_date"`
	LastConsumptionDate          string  `json:"last_consumption_date"`
	TotalHours                   int64   `json:"total_hours"`
	SavingsAmount                float64 `json:"savings_amount"`
	BenefitCost                  float64 `json:"benefit_cost"`
	CommitmentAmount             float64 `json:"commitment_amount"`
	CoveragePercentage           float64 `json:"coverage_percentage"`
	AverageUtilizationPercentage float64 `json:"average_utilization_percentage"`
	OverageCost                  float64 `json:"overage_cost"`
	SavingsPercentage            float64 `json:"savings_percentage"`
	TotalCost                    float64 `json:"total_cost"`
	WastageCost                  float64 `json:"wastage_cost"`
}

// Recommend fetches Azure's benefitRecommendations across the given subscriptions
// and emits deduped :Recommendation nodes (KindSavingsPlanContext).
// The grouping identity depends on scope:
//
//   - Shared scope is tenant-wide — every subscription returns the SAME row — so the
//     per-subscription fan-out copied one number N times. Grouping on the
//     subscription-FREE (scope, sku-slug, term) collapses N identical rows to exactly
//     one node, keyed on the subscription-free BenefitContextTargetID.
//   - Single / ResourceGroup scope is per-subscription — sub A and sub B each return
//     their OWN row with their OWN dollar for the same (sku, term). Grouping includes the
//     subscription, so each subscription yields its own node and neither dollar is
//     collapsed away.
//
// It does NOT persist anything and does NOT set Status — the writer owns the
// supersede-by-run lifecycle. lookback is carried for symmetry with the cost ingest and
// is not used as an API filter.
//
// It also returns the savings-plan-context coverage record: examined = the
// rows the API returned; the first row of each group is flagged (one finding per group);
// every further row of a group repeats it and is skipped as model.SkipDuplicate.
func (s *BenefitRecommendationService) Recommend(ctx context.Context, run model.SyncRun, subscriptionIDs []string, lookback string) ([]model.Recommendation, model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, model.Coverage{}, fmt.Errorf("context cancelled: %w", err)
	}

	rows, err := s.source.FetchBenefitRecommendations(ctx, subscriptionIDs, lookback)
	if err != nil {
		// Propagate the FATAL partial-fetch up so Sync aborts; do NOT swallow.
		return nil, model.Coverage{}, fmt.Errorf("fetching benefit recommendations: %w", err)
	}

	// Group rows by identity. For Shared scope the identity is subscription-FREE
	// (scope, sku-slug, term): a Shared row is the same dollar copied across every
	// subscription, so omitting the sub collapses the fan-out to one node. For
	// Single / ResourceGroup scope the sub is part of the identity, because each
	// subscription returns its OWN dollar for the same (sku, term) — dropping the sub
	// there would collapse distinct per-sub figures last-write-wins and vanish money.
	// The composite separates its components with a NUL byte so no value can forge a
	// boundary (the same hardening idiom the removed consolidation used). The currency
	// check runs PER ROW, BEFORE grouping, so a bad-currency row in ANY group aborts
	// rather than being silently dropped by the first-row pick; the currency is part of
	// the composite.
	const sep = "\x00"
	groups := make(map[string][]model.BenefitRecommendationRow)
	for _, row := range rows {
		ccy, err := model.ParseCurrency(row.CurrencyCode)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("benefit recommendation for sku %q (scope %q, subscription %q): %w", row.ArmSkuName, row.Scope, row.QueriedSubscriptionID, err)
		}
		// Reuse the reservation slugifier: it lowercases and collapses non-alphanumerics,
		// turning "Compute_Savings_Plan" into "compute-savings-plan".
		slug := model.SlugifyFlexGroup(row.ArmSkuName)
		if slug == "" {
			return nil, model.Coverage{}, fmt.Errorf("benefit recommendation sku %q (scope %q, subscription %q) slugifies to empty; refusing to mint a colliding group key: %w", row.ArmSkuName, row.Scope, row.QueriedSubscriptionID, errEmptyBenefitSlug)
		}
		subSeg := ""
		if !strings.EqualFold(row.Scope, "Shared") {
			subSeg = row.QueriedSubscriptionID
		}
		composite := subSeg + sep + row.Scope + sep + slug + sep + row.Term + sep + string(ccy)
		groups[composite] = append(groups[composite], row)
	}

	// Iterate group keys in sorted order so the emitted batch is deterministic
	// regardless of map iteration order.
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	recs := make([]model.Recommendation, 0, len(keys))
	tally := model.NewCoverageTally(model.CheckSavingsPlanContext)
	for _, composite := range keys {
		groupRows := groups[composite]
		first := groupRows[0] // deterministic: rows are appended in fetch order, keys sorted.

		// A Shared-scope row is identical across subscriptions, so the group's rows
		// should report the same SavingsAmount. If two disagree (anomaly), keep the
		// FIRST deterministically and log — never sum (it is the SAME dollar copied,
		// not distinct savings).
		for _, row := range groupRows[1:] {
			tally.Skip(model.SkipDuplicate)
			if row.SavingsAmount != first.SavingsAmount {
				s.logger.Debug().
					Str("scope", first.Scope).
					Str("sku", first.ArmSkuName).
					Str("term", first.Term).
					Float64("kept", first.SavingsAmount).
					Float64("dropped", row.SavingsAmount).
					Msg("savings-plan group rows disagree on savingsAmount; keeping the first (same dollar, not summed)")
			}
		}

		slug := model.SlugifyFlexGroup(first.ArmSkuName)
		// Mirror the grouping: Shared => subscription-free tenant node; Single /
		// ResourceGroup => per-subscription node keyed on the queried subscription.
		subSeg := ""
		if !strings.EqualFold(first.Scope, "Shared") {
			subSeg = first.QueriedSubscriptionID
		}
		target := model.BenefitContextTargetID(subSeg, first.Scope, slug, first.Term)
		// Validated per row above, so this cannot fail.
		ccy, err := model.ParseCurrency(first.CurrencyCode)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("benefit recommendation for %s: %w", target, err)
		}
		// The currency joins the key so the same (sku, term) in two currencies stays two
		// nodes; the saving is stamped with the row's own currency (no FX).
		key := model.RecommendationKey(model.KindSavingsPlanContext, target+"|"+string(ccy))
		money := model.NewMoney(first.SavingsAmount, ccy)

		detailBytes, err := json.Marshal(benefitRecommendationDetail{
			ArmSkuName:                   first.ArmSkuName,
			Term:                         first.Term,
			LookBackPeriod:               first.LookBackPeriod,
			Scope:                        first.Scope,
			CurrencyCode:                 first.CurrencyCode,
			CommitmentGranularity:        first.CommitmentGranularity,
			CostWithoutBenefit:           first.CostWithoutBenefit,
			FirstConsumptionDate:         first.FirstConsumptionDate,
			LastConsumptionDate:          first.LastConsumptionDate,
			TotalHours:                   first.TotalHours,
			SavingsAmount:                first.SavingsAmount,
			BenefitCost:                  first.BenefitCost,
			CommitmentAmount:             first.CommitmentAmount,
			CoveragePercentage:           first.CoveragePercentage,
			AverageUtilizationPercentage: first.AverageUtilizationPercentage,
			OverageCost:                  first.OverageCost,
			SavingsPercentage:            first.SavingsPercentage,
			TotalCost:                    first.TotalCost,
			WastageCost:                  first.WastageCost,
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling savings-plan context detail for %s: %w", target, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              key,
			Kind:             model.KindSavingsPlanContext,
			TargetResourceID: target,
			Savings:          money.Amount(),
			Currency:         string(money.Currency()),
			Source:           model.SourceBenefitAPI,
			Lookback:         first.LookBackPeriod,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(rows)), nil
}
