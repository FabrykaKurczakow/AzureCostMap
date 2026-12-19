package model

import (
	"fmt"
	"strings"
)

// CostRouting is the result of routing a billing period's raw cost rows onto
// owning resources: the :CostLine nodes (one per row, each pointing at a real or
// synthetic owner) and the synthetic :AzureResource nodes the lines hang off
// (per-subscription reservations and unattributed buckets, and the tenant-level
// m365 bucket).
type CostRouting struct {
	Lines      []CostLineNode
	Synthetics []ResourceNode
}

// RouteCostRows turns raw cost rows into routed :CostLine nodes plus the synthetic
// :AzureResource owners they require. Every row maps to exactly one owner —
// nothing is dropped:
//
//   - Reservation Purchase (reservationOrders id) → per-subscription reservations
//     synthetic (synthetic://reservations/<sub>, bucket 'reservations').
//   - Blank/empty resourceId WITH a real subscription → per-subscription
//     unattributed synthetic (synthetic://unattributed/<sub>, bucket
//     'unattributed'). It carries the real subscription_id so it links and rolls
//     up under its subscription. The :CostLine keeps its coarse meter category
//     (blank meter → 'other'); it is NOT pinned to 'reservation'.
//   - Blank/empty resourceId WITH a blank subscription → tenant-level m365
//     synthetic (synthetic://m365, bucket 'm365'). Currently unreachable under
//     per-sub extraction (a per-sub query never returns a blank-SubscriptionId
//     row); kept for future tenant-level ingest.
//   - Any other row → its real resourceId (lowercased). The owner :AzureResource
//     is expected to exist from inventory; the store MERGEs a minimal node for a
//     resourceId absent from inventory (deleted mid-month) so the amount still ties.
//
// Rows that share an owner, charge type, category, AND pricing_category are
// AGGREGATED into one :CostLine, with amounts summed. This is load-bearing for
// reservations: every reservationOrder Purchase row in a subscription collapses
// onto the same per-sub synthetic owner with charge type "Purchase", so without
// summing they would all share one :CostLine key and the MERGE would keep only the
// last, silently dropping the rest. Summing makes the per-sub reservations lump the
// total of its source rows and keeps the stored period total equal to the fetched
// rows' total.
//
// pricing_category (MapPricingCategory(row.PricingModel)) is now part of the
// :CostLine key. This is a FINER partition, not a behavior change to the sum: a
// resource that returns both an OnDemand and a Reservation Usage row in the same
// charge_type/category/month now produces two distinct lines instead of merging
// them onto one (which would silently drop amount). It is conservation-safe — Σ over
// the finer partition equals Σ over the coarser one.
//
// MeterSubCategory is threaded verbatim onto the routed line (set from the first row
// of a key, NOT touched on the aggregation branch). It is the DB reservation join key:
// a DB compute line's MeterSubCategory equals the retail reservation productName.
// It is a stored property only, NOT part of the :CostLine key.
//
// ASSUMPTION (not guaranteed): a DB flexible server emits ONE compute vCore meter per
// period (a Postgres line splits to a single "…Compute" sub-cat). Under that shape the first row's MeterSubCategory is THE
// series for the key. If a resource were resized across vCore series mid-month, both
// compute rows would aggregate onto this one key (summed correctly — no money
// lost, reconciliation still ties) and the series would resolve to whichever arrived
// first — a mis-estimate of the under-reserved-resource finding's savings, which
// the headline counts (rank 2, so an orphan or right-sizing finding on the same
// target still wins), accepted given the verified single-meter shape. Do NOT treat MeterSubCategory as a guaranteed invariant within the key.
//
// depth is the number of configured hierarchy levels; it sizes the synthetic owners'
// SyntheticHierarchy.
func RouteCostRows(rows []CostRow, billingPeriod string, depth int) CostRouting {
	synthByID := make(map[string]ResourceNode)
	byKey := make(map[string]*CostLineNode, len(rows))
	order := make([]string, 0, len(rows))

	for _, row := range rows {
		ownerID := strings.ToLower(row.ResourceID)
		subID := strings.ToLower(row.SubscriptionID)

		// Category drives the :CostLine key. Direct (Usage / real-resource) lines
		// are keyed by their coarse meter category. The reservation Purchase lump
		// is given the STABLE CategoryReservation so every reservationOrder Purchase
		// row in a subscription shares ONE key on the per-sub synthetic and SUMS —
		// not collapses last-write-wins. CoarseCategory("","","") is 'other', so
		// without this override Purchase rows (blank MeterCategory) would still share
		// a key, but pinning it to 'reservation' keeps the category honest.
		//
		// CoarseCategory is meter-aware: a fused DB MeterCategory
		// whose MeterSubCategory says "…Compute" is lifted to CategoryCompute, and a
		// storage-base meter whose Meter (MeterName) ends in "Operations" is lifted to
		// CategoryOperations. So one storage account now yields up to three leaves —
		// storage (capacity), network (bandwidth), operations (transactions) — and one
		// DB resource yields a compute line AND a storage line. These are finer,
		// conservation-safe partitions (same shape as the PricingModel addition above):
		// category is in the :CostLine key, so the sub-amounts land on distinct nodes
		// summing to the pre-split total. The many distinct operation meters
		// (Read/Write/Delete/List) aggregate into ONE operations line per resource via
		// the category-keyed aggregation below — there is no single Meter per line, so
		// the line keeps a per-meter breakdown instead (Meters).
		category := CoarseCategory(row.MeterCategory, row.MeterSubCategory, row.Meter)

		// pricing_category is part of the :CostLine key. It always comes from
		// the row's PricingModel and is never forced here: the Purchase lump arrives
		// with PricingModel Reservation (or SavingsPlan for a savings-plan purchase),
		// so it maps to PricingReservation / PricingSavingsPlan, not PricingUnknown.
		pricingCategory := MapPricingCategory(row.PricingModel)

		switch {
		case IsReservationPurchaseID(row.ResourceID):
			ownerID = SyntheticReservationsID(subID)
			category = CategoryReservation
			if _, ok := synthByID[ownerID]; !ok {
				synthByID[ownerID] = reservationsSynthetic(ownerID, subID, depth)
			}
		case ownerID == "" && subID != "":
			// Blank resourceId WITH a real subscription: per-subscription
			// unattributed bucket. Category is NOT overridden — a blank-resourceId
			// Usage row keeps CoarseCategory(MeterCategory, MeterSubCategory, Meter)
			// (blank meter → 'other').
			ownerID = SyntheticUnattributedID(subID)
			if _, ok := synthByID[ownerID]; !ok {
				synthByID[ownerID] = unattributedSynthetic(ownerID, subID, depth)
			}
		case ownerID == "":
			// Blank resourceId AND blank subscription: tenant-level m365. Currently
			// unreachable under per-sub extraction (a per-sub query never returns a
			// blank-SubscriptionId row), kept for future tenant-level ingest.
			ownerID = SyntheticM365ID()
			if _, ok := synthByID[ownerID]; !ok {
				synthByID[ownerID] = m365Synthetic(ownerID, depth)
			}
		}

		key := CostLineKey(ownerID, billingPeriod, row.ChargeType, category, MetricActual, pricingCategory)
		if existing, ok := byKey[key]; ok {
			existing.Amount += row.Amount
			existing.Meters = addMeter(existing.Meters, row)
			continue
		}
		byKey[key] = &CostLineNode{
			Key:              key,
			ResourceID:       ownerID,
			BillingPeriod:    billingPeriod,
			ChargeType:       row.ChargeType,
			Metric:           MetricActual,
			Category:         category,
			PricingCategory:  pricingCategory,
			MeterSubCategory: row.MeterSubCategory,
			Meters:           addMeter(nil, row),
			ReservationID:    "",
			SKU:              "",
			Amount:           row.Amount,
			Currency:         string(row.Currency),
		}
		order = append(order, key)
	}

	lines := make([]CostLineNode, 0, len(order))
	for _, key := range order {
		lines = append(lines, *byKey[key])
	}

	synthetics := make([]ResourceNode, 0, len(synthByID))
	for _, s := range synthByID {
		synthetics = append(synthetics, s)
	}
	return CostRouting{Lines: lines, Synthetics: synthetics}
}

// TenantScopeOwnerSubscriptions maps each real owner id whose ARM id carries no
// subscription segment (a tenant-scope id such as a savings-plan order) to the
// subscription of the cost rows it owns, keyed by the lowercased id RouteCostRows uses
// as the owner. Its cost-only stub takes that subscription so it rolls up under the
// subscription that was billed, not under the tenant. Reservation-order and blank ids
// are skipped: they route to synthetic owners. A tenant-scope owner billed in two
// subscriptions is an error: one owner node sits under one subscription, so picking
// either would move the other subscription's amount.
func TenantScopeOwnerSubscriptions(rows []CostRow) (map[string]string, error) {
	subs := make(map[string]string)
	for _, row := range rows {
		id := strings.ToLower(row.ResourceID)
		sub := strings.ToLower(row.SubscriptionID)
		if id == "" || sub == "" || IsReservationPurchaseID(id) || ParseARMID(id).SubscriptionID != "" {
			continue
		}
		if prev, ok := subs[id]; ok && prev != sub {
			return nil, fmt.Errorf("tenant-scope owner %s has cost rows in subscriptions %s and %s", id, prev, sub)
		}
		subs[id] = sub
	}
	return subs, nil
}

// addMeter adds row's amount to its (MeterSubCategory, Meter) entry in meters,
// appending a new entry on first sight. Amounts stay unrounded. A linear scan is
// enough: a line has at most ~15 meters (measured on a real Cost Management export).
func addMeter(meters []MeterAmount, row CostRow) []MeterAmount {
	for i := range meters {
		if meters[i].SubCategory == row.MeterSubCategory && meters[i].Name == row.Meter {
			meters[i].Amount += row.Amount
			return meters
		}
	}
	return append(meters, MeterAmount{SubCategory: row.MeterSubCategory, Name: row.Meter, Amount: row.Amount})
}

// reservationsSynthetic builds the per-subscription reservations :AzureResource.
// Cost-conservation synthetics carry SyntheticHierarchy and no environment
// (unknown): they are accounting buckets, not tagged resources.
func reservationsSynthetic(id, subscriptionID string, depth int) ResourceNode {
	return ResourceNode{
		ResourceID:     id,
		IDRaw:          id,
		Name:           "reservations (" + subscriptionID + ")",
		Type:           "synthetic",
		SubscriptionID: subscriptionID,
		Environment:    EnvironmentUnknown,
		Hierarchy:      SyntheticHierarchy(depth, BucketReservations),
	}
}

// unattributedSynthetic builds the per-subscription unattributed :AzureResource —
// the owner for blank-resourceId actual spend that still carries a real
// subscription. It carries SubscriptionID so the store links it under its
// subscription (like the reservations synthetic), not under the tenant.
func unattributedSynthetic(id, subscriptionID string, depth int) ResourceNode {
	return ResourceNode{
		ResourceID:     id,
		IDRaw:          id,
		Name:           "unattributed (" + subscriptionID + ")",
		Type:           "synthetic",
		SubscriptionID: subscriptionID,
		Environment:    EnvironmentUnknown,
		Hierarchy:      SyntheticHierarchy(depth, BucketUnattributed),
	}
}

// m365Synthetic builds the tenant-level m365 :AzureResource. SubscriptionID is
// left empty: m365 charges are tenant-level (blank subscription), so the store
// links the node under the tenant rather than a subscription.
func m365Synthetic(id string, depth int) ResourceNode {
	return ResourceNode{
		ResourceID:  id,
		IDRaw:       id,
		Name:        "Microsoft 365 (tenant-level)",
		Type:        "synthetic",
		Environment: EnvironmentUnknown,
		Hierarchy:   SyntheticHierarchy(depth, BucketM365),
	}
}
