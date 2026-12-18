package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// CatalogSource is the outbound port for Azure's Capacity Catalogs API: the
// region-keyed reservation catalog from which instance-size-flexibility (ISF)
// families are derived. The azure adapter implements it (a method on the shared
// reservation client, reusing its get/paging/wait seam); tests substitute a fake.
//
// The catalog is a region price/flexibility sheet, NOT per-subscription data, so
// the caller queries ONE subscription per region. A fetch failure is the caller's
// to handle; the ISF pass fails loud on it (a missing region's ratios would
// silently mis-count reservation coverage).
type CatalogSource interface {
	// FetchReservationCatalog returns the ISF-eligible SKUs (group + ratio) for one
	// region under one subscription. An item with no ISF group is skipped; an item
	// with a group but a missing/unparseable ratio returns an error (fail loud).
	FetchReservationCatalog(ctx context.Context, subscriptionID, region, reservedResourceType string) ([]model.CatalogSKURow, error)
}
