package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// CostExportReader is the outbound port the export reads its rows and its
// independent reference totals through. The neo4j Store implements it; tests
// substitute a fake.
type CostExportReader interface {
	// CostExportRows returns every :CostLine of the billing period (YYYY-MM) exactly
	// once, with its owner, the owner's subscription and the amortized-view flag. It
	// fails, naming the line's key, when a line does not have exactly one owner.
	CostExportRows(ctx context.Context, billingPeriod string) ([]model.CostExportRow, error)
	// SumCost returns the period's actual (billed) total and its per-component
	// breakdown, summed by its own query.
	SumCost(ctx context.Context, billingPeriod string) (total float64, byComponent map[string]float64, err error)
	// SumAmortizedView returns the period's amortized-view total and its
	// per-category and per-component breakdowns, summed by its own query.
	SumAmortizedView(ctx context.Context, billingPeriod string) (total float64, byCategory, byComponent map[string]float64, err error)
}

// FOCUSWriter is the outbound port the export hands its checked rows to. It is
// called only after every self-check has passed; the rows are in emit order and
// the header is model.FOCUSColumns().
type FOCUSWriter interface {
	WriteFOCUS(ctx context.Context, rows []model.FOCUSRow) error
}
