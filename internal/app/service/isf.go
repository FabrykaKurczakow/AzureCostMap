package service

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// isfReservedResourceType is the only reserved-resource type this pass queries. The
// confirmed estate need is VMs; the adapter is parameterizable for more types
// later, but none are speculatively added.
const isfReservedResourceType = "VirtualMachines"

// ISFService derives instance-size-flexibility families from the Capacity Catalogs
// API and links eligible compute to them. It depends only on the CatalogSource and
// GraphStore outbound ports.
type ISFService struct {
	catalog port.CatalogSource
	store   port.GraphStore
	logger  zerolog.Logger
}

// NewISFService builds an ISFService from its outbound ports (constructor injection).
func NewISFService(catalog port.CatalogSource, store port.GraphStore, logger zerolog.Logger) *ISFService {
	return &ISFService{catalog: catalog, store: store, logger: logger}
}

// Sync runs one ISF pass: derive the estate's VM regions, fetch the reservation
// catalog per region under the chosen subscription, derive :ISFFamily nodes, upsert
// them, then link each VM whose sku name matches a family.
//
// subscriptionID is the single subscription the catalog is queried under. The
// catalog is a REGION-keyed price/flexibility sheet (not per-subscription data), so
// one subscription per region suffices — the sync wiring passes the first lowercased
// subscription from the containers crawl.
//
// REGION FAILURE POLICY: a region fetch failure FAILS the pass LOUD (the error is
// wrapped and returned). A missing region's ratios would silently mis-count
// reservation coverage, so a partial catalog must not be persisted. This pass is independent
// of the recommendation stale-sweep (:ISFFamily is its own node, not a
// :Recommendation), so aborting here does not strand recommendation state — it just
// stops the ISF pass.
//
// ZERO REGIONS: if the estate has no VMs, the pass is a clean no-op — there is
// nothing to normalize.
func (s *ISFService) Sync(ctx context.Context, subscriptionID string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}

	regions, err := s.store.VMRegions(ctx)
	if err != nil {
		return fmt.Errorf("reading vm regions: %w", err)
	}
	if len(regions) == 0 {
		s.logger.Info().Msg("isf pass: no vm regions in the graph; nothing to normalize")
		return nil
	}

	var rows []model.CatalogSKURow
	for _, region := range regions {
		regionRows, ferr := s.catalog.FetchReservationCatalog(ctx, subscriptionID, region, isfReservedResourceType)
		if ferr != nil {
			// Fail loud: a missing region's ratios would mis-count reservation coverage.
			return fmt.Errorf("fetching reservation catalog for region %s: %w", region, ferr)
		}
		rows = append(rows, regionRows...)
	}

	families, err := model.DeriveISFFamilies(rows)
	if err != nil {
		return fmt.Errorf("deriving isf families: %w", err)
	}
	if err := s.store.UpsertISFFamilies(ctx, families); err != nil {
		return fmt.Errorf("upserting isf families: %w", err)
	}

	vms, err := s.store.VMSKUNames(ctx)
	if err != nil {
		return fmt.Errorf("reading vm sku names: %w", err)
	}

	// AUTHORITATIVE per VM: emit one ISFLink for EVERY VM read this run, not just the
	// matched ones. A matched VM carries its group; a no-match VM carries Group="" so
	// the store deletes all of its IN_ISF_FAMILY edges. Skipping no-match VMs (the old
	// `continue`) would leave a stale edge on a VM resized out of ISF
	// (add-without-reconcile strands state).
	links := make([]model.ISFLink, 0, len(vms))
	matched := 0
	for _, vm := range vms {
		group, ok := model.MatchSKUToFamily(vm.SKUName, families)
		if ok {
			matched++
		}
		links = append(links, model.ISFLink{ResourceID: vm.ResourceID, Group: group})
	}
	if err := s.store.LinkResourcesToISFFamilies(ctx, links); err != nil {
		return fmt.Errorf("linking resources to isf families: %w", err)
	}

	s.logger.Info().
		Int("regions", len(regions)).
		Int("families", len(families)).
		Int("linked_vms", len(links)).
		Int("matched_vms", matched).
		Msg("isf normalization complete")
	return nil
}
