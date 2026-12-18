package service

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ReservationRecommendationService fetches Azure's reservationRecommendations rows
// as a CORROBORATION input. It no longer EMITS :Recommendation
// nodes — the per-resource estimator is the primary under-reserved signal; Azure's
// family-level NetSavings / RecommendedQuantityNormalized is folded into the matching
// per-resource findings' detail_json as a cross-check (never summed into savings_amount).
// It depends only on the ReservationRecommendationSource outbound port.
type ReservationRecommendationService struct {
	source port.ReservationRecommendationSource
	logger zerolog.Logger
}

// NewReservationRecommendationService builds a ReservationRecommendationService from
// its outbound source (constructor injection).
func NewReservationRecommendationService(source port.ReservationRecommendationSource, logger zerolog.Logger) *ReservationRecommendationService {
	return &ReservationRecommendationService{source: source, logger: logger}
}

// Fetch fetches Azure's reservationRecommendations across the given subscriptions and
// returns ONLY the typed rows — the corroboration fold (model.FoldReservationCorroboration)
// matches them to the per-resource findings by (subscription, ISF-family). It builds no
// :Recommendation nodes. A fetch failure FAILS LOUD (wrapped error): the recommendation
// pass requires every source to succeed before the single terminal upsert runs its
// global stale-sweep, so a partial fetch must abort rather than under-corroborate.
// lookback is carried for symmetry with the cost ingest and is not used as an API filter.
func (s *ReservationRecommendationService) Fetch(ctx context.Context, subscriptionIDs []string, lookback string) ([]model.ReservationRecommendationRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}

	rows, err := s.source.FetchReservationRecommendations(ctx, subscriptionIDs, lookback)
	if err != nil {
		// Propagate the FATAL partial-fetch up so Sync aborts; do NOT swallow.
		return nil, fmt.Errorf("fetching reservation recommendations: %w", err)
	}
	return rows, nil
}
