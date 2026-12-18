package port

import (
	"context"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// ReservationSource is the outbound port for the reservation subsystem: the
// per-order fan-out over the Capacity and Consumption APIs that returns each
// reservation order's utilization and per-consumer usage weights for a billing
// window (every order whose validity overlaps it, Cancelled ones included) —
// WITHOUT purchase amount (the service joins P_order from the cost-ingest Purchase
// rows). The azure adapter implements it; tests substitute a
// fake. A failed usage fetch for any order fails the whole call: a skipped order
// would be amortized as 0% used.
type ReservationSource interface {
	// FetchReservations returns, for each reservation order whose validity
	// overlaps [from, to] (regardless of provisioningState), its summed
	// reserved/used hours (utilization source) and lowercased-instanceId usedHours
	// weights (consumer-distribution source) over [from, to].
	FetchReservations(ctx context.Context, from, to time.Time) ([]model.ReservationUsage, error)
}

// ReservationRecommendationSource is the outbound port for Azure's primary
// reservation-recommendation signal: per-subscription reservationRecommendations
// rows (the RI under-reservation signal). The azure adapter implements it; tests
// substitute a fake. A partial fetch is FATAL: because UpsertRecommendations
// runs a GLOBAL stale-sweep, returning a truncated set would stale prior real
// findings, so any per-subscription failure aborts the whole fetch.
type ReservationRecommendationSource interface {
	// FetchReservationRecommendations returns Azure's raw reservationRecommendations
	// rows across the given subscriptions. lookback is carried for symmetry only and
	// does not filter the API. A partial fetch returns no rows and an error.
	FetchReservationRecommendations(ctx context.Context, subscriptionIDs []string, lookback string) ([]model.ReservationRecommendationRow, error)
}

// BenefitRecommendationSource is the outbound port for Azure's primary
// savings-plan signal: per-subscription benefitRecommendations rows. The azure
// adapter implements it; tests substitute a fake. A partial fetch is FATAL,
// for the same reason as the reservation signal: UpsertRecommendations runs a
// GLOBAL stale-sweep, so returning a truncated set would stale prior real
// findings — any per-subscription failure aborts the whole fetch.
type BenefitRecommendationSource interface {
	// FetchBenefitRecommendations returns Azure's raw benefitRecommendations rows
	// across the given subscriptions. lookback is carried for symmetry only and does
	// not filter the API. A partial fetch returns no rows and an error.
	FetchBenefitRecommendations(ctx context.Context, subscriptionIDs []string, lookback string) ([]model.BenefitRecommendationRow, error)
}

// AdvisorRecommendationSource is the outbound port for Azure Advisor's fallback
// cost-coverage signal: subscription-scoped microsoft.advisor/recommendations
// rows, queried management-group-wide via Resource Graph. The azure adapter
// implements it; tests substitute a fake. A fetch failure is FATAL: like the
// reservation and benefit sources, any ARG fetch error aborts the run BEFORE the
// single terminal UpsertRecommendations, so the global stale-sweep never runs on
// a truncated advisor set.
type AdvisorRecommendationSource interface {
	// FetchAdvisorRecommendations returns Azure Advisor's active cost recommendations
	// across the management group, already classified into a coverage Category and
	// flat-projected. A failed fetch returns no rows and an error.
	FetchAdvisorRecommendations(ctx context.Context, mgmtGroup string) ([]model.AdvisorRecommendationRow, error)
}
