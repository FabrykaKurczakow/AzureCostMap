package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TreeReader is the outbound port the TreeService depends on to read the raw
// per-resource cost aggregation for a billing period. The neo4j Store implements
// it; tests substitute a fake. Kept narrow so the service's dependency surface is
// exactly what it needs.
type TreeReader interface {
	// CostRollupRows returns one aggregated row per resource and cost category that
	// incurred cost in the billing period (YYYY-MM): its total plus the subscription
	// name, environment, stored hierarchy values and ARM type the service rolls the
	// tree up from.
	CostRollupRows(ctx context.Context, billingPeriod string) ([]model.CostRollupRow, error)
	// HierarchyKeys returns the hierarchy_keys recorded on the :Tenant node (the level
	// names of the stored hierarchy); found is false when none is recorded.
	HierarchyKeys(ctx context.Context) (keys []string, found bool, err error)
	// BillingCurrency returns the estate's billing currency; found is false when no
	// cost month has been synced yet.
	BillingCurrency(ctx context.Context) (c model.Currency, found bool, err error)
	// BillingPeriods returns every billing period (YYYY-MM) that has resource-linked
	// cost lines in the graph, ascending.
	BillingPeriods(ctx context.Context) ([]string, error)
	// MonthForecast returns the period's sync-time estimate inputs, or nil when the
	// period has none (a complete month, or no usable usage rate).
	MonthForecast(ctx context.Context, billingPeriod string) (*model.MonthForecast, error)
}
