package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// ReservationUtilisationWriter is the outbound port that persists per-order,
// per-month reservation utilisation (:ReservationUtilisation). The neo4j store
// implements it; tests substitute a fake. Kept apart from GraphStore to keep each
// port small.
type ReservationUtilisationWriter interface {
	// UpsertReservationUtilisation replaces billingPeriod's utilisation with rows: it
	// MERGEs one node per row on its key, overwrites every property, and deletes the
	// period's nodes whose key is not in rows (all of them when rows is empty), so a
	// re-sync of the same month converges to exactly the new set.
	UpsertReservationUtilisation(ctx context.Context, billingPeriod string, rows []model.ReservationUtilisation) error
}

// ReservationUtilisationReader is the outbound port that reads every stored
// :ReservationUtilisation row, all months, in no particular order. Only the fields
// the utilisation API serves are filled: ExpiryDate and ProvisioningState are left
// zero, so a caller needing them reads them another way. The neo4j store implements
// it; tests substitute a fake.
type ReservationUtilisationReader interface {
	AllReservationUtilisation(ctx context.Context) ([]model.ReservationUtilisation, error)
}
