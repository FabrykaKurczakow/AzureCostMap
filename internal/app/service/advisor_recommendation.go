package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// AdvisorRecommendationService maps Azure Advisor's fallback cost recommendations
// (advisorresources) into :Recommendation findings. It depends only on the
// AdvisorRecommendationSource outbound port.
//
// Advisor is the FALLBACK coverage signal: this producer transcribes
// every active, classified advisor cost rec into a finding; the precedence lattice
// (model.ResolveAdvisorPrecedence, applied in SyncService) then drops the ones a
// primary reservation/benefit finding already covers.
//
// Currency decision: the saving is persisted in its NATIVE currency — no FX, and it is
// never summed with another currency. Unlike the benefit producer, an EMPTY SavingsCurrency
// is REJECTED (fail loud): a coverage finding with money but no currency cannot be
// reconciled, and guessing a currency is exactly the silent-corruption this tool
// catches.
type AdvisorRecommendationService struct {
	source port.AdvisorRecommendationSource
	logger zerolog.Logger
}

// NewAdvisorRecommendationService builds an AdvisorRecommendationService from its
// outbound source (constructor injection).
func NewAdvisorRecommendationService(source port.AdvisorRecommendationSource, logger zerolog.Logger) *AdvisorRecommendationService {
	return &AdvisorRecommendationService{source: source, logger: logger}
}

// advisorRecommendationDetail is the per-recommendation detail_json payload.
// Marshaled (never string-concatenated) so the JSON is always well-formed.
type advisorRecommendationDetail struct {
	Problem              string  `json:"problem"`
	Solution             string  `json:"solution"`
	Impact               string  `json:"impact"`
	RecommendationStatus string  `json:"recommendation_status"`
	SavingsAmount        float64 `json:"savings_amount"`
	SavingsCurrency      string  `json:"savings_currency"`
	CoverageCategory     string  `json:"coverage_category"`
}

// Recommend fetches Azure Advisor's cost recommendations across the management
// group and maps each row to a :Recommendation. The advisor fetch is MG-scoped
// (one Resource Graph query over mgmtGroup), NOT a per-subscription fan-out. It
// does NOT persist anything and does NOT set Status — the writer owns the
// supersede-by-run lifecycle. A fetch failure is FATAL and propagates so Sync
// aborts BEFORE any upsert.
//
// It also returns the advisor coverage record: examined = the rows the
// adapter returned (it already drops non-coverage types, so that filter is not
// surfaced); every row becomes a finding, so all are flagged. The count is before
// model.ResolveAdvisorPrecedence drops the rows a primary covers.
func (s *AdvisorRecommendationService) Recommend(ctx context.Context, run model.SyncRun, mgmtGroup, lookback string) ([]model.Recommendation, model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, model.Coverage{}, fmt.Errorf("context cancelled: %w", err)
	}

	rows, err := s.source.FetchAdvisorRecommendations(ctx, mgmtGroup)
	if err != nil {
		// Propagate the FATAL fetch failure up so Sync aborts; do NOT swallow.
		return nil, model.Coverage{}, fmt.Errorf("fetching advisor recommendations: %w", err)
	}

	recs := make([]model.Recommendation, 0, len(rows))
	tally := model.NewCoverageTally(model.CheckAdvisor)
	for _, row := range rows {
		sub := model.ParseARMID(row.ResourceID).SubscriptionID

		// recTypeSlug is the unique per-rec discriminator (the last path segment of
		// the ARG recommendation id), NOT Impact. Impact is no longer part of
		// identity — it stays in the row, in detail_json, and as a display field,
		// just not in the slug. Without a unique slug, distinct same-(sub, category)
		// recs collapse onto one node and N-1 savings silently vanish.
		recTypeSlug := model.SlugifyFlexGroup(row.RecommendationID[strings.LastIndex(row.RecommendationID, "/")+1:])
		if recTypeSlug == "" {
			recTypeSlug = model.SlugifyFlexGroup(row.RecommendationID)
		}
		if recTypeSlug == "" {
			return nil, model.Coverage{}, fmt.Errorf("advisor recommendation for %s has no usable id slug", row.ResourceID)
		}
		target := model.AdvisorRecommendationTargetID(sub, row.Category, recTypeSlug)
		key := model.RecommendationKey(model.KindUnderReserved, target)

		// Currency fail-loud: a saving with no valid currency cannot be reconciled, and
		// guessing one is exactly the silent corruption this tool exists to catch.
		ccy, err := model.ParseCurrency(row.SavingsCurrency)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("advisor recommendation %s savings currency (fail loud — do not guess): %w", target, err)
		}
		money := model.NewMoney(row.SavingsAmount, ccy)

		detailBytes, err := json.Marshal(advisorRecommendationDetail{
			Problem:              row.Problem,
			Solution:             row.Solution,
			Impact:               row.Impact,
			RecommendationStatus: row.RecommendationStatus,
			SavingsAmount:        row.SavingsAmount,
			SavingsCurrency:      row.SavingsCurrency,
			CoverageCategory:     row.Category,
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling advisor recommendation detail for %s: %w", target, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              key,
			Kind:             model.KindUnderReserved,
			TargetResourceID: target,
			Savings:          money.Amount(), // NOTE: native-currency amount; disambiguated by Currency.
			Currency:         string(money.Currency()),
			Source:           model.SourceAdvisor,
			Lookback:         lookback,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(rows)), nil
}
