package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// BudgetReader is the outbound port the BudgetService reads reservations through:
// the month's per-order utilisation and the environments each order's amortized cost
// landed in. The neo4j store implements it; tests substitute a fake. Kept apart from
// GraphStore to keep each port small.
type BudgetReader interface {
	// ReservationUtilisation returns billingPeriod's :ReservationUtilisation rows,
	// ordered by order id; empty when none were recorded. A row's ExpiryDate is zero
	// when the order's expiry is unknown.
	ReservationUtilisation(ctx context.Context, billingPeriod string) ([]model.ReservationUtilisation, error)
	// ReservationAmortizedByEnvironment returns, per reservation order id, the period's
	// amortized reservation amount per owning-resource environment (lines without a
	// reservation_id are not counted).
	ReservationAmortizedByEnvironment(ctx context.Context, billingPeriod string) (map[string]map[string]float64, error)
}
