package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// FindingContextReader is the outbound port the sync enrichment pass reads each
// finding target's bill and commitment coverage through. The neo4j Store implements
// it; tests substitute a fake.
type FindingContextReader interface {
	// FindingContext returns, for every requested resource id, the sum and the
	// reservation / savings-plan line counts of its metric='actual' cost lines in the
	// billing period (YYYY-MM). An id with no cost lines (or no node) gets a zero entry.
	FindingContext(ctx context.Context, billingPeriod string, resourceIDs []string) (map[string]model.FindingContext, error)
}
