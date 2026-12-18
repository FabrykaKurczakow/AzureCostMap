package service

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ReservationEstimateService derives per-resource under-reserved findings
// (under-reserved-resource) for the reservable types (VMs, VM Scale Sets, PostgreSQL flexible
// servers, and Premium SSD managed disks): it joins
// each uncovered resource's on-demand spend (in the estate's billing currency) to the public
// retail reservation/on-demand USD rates and applies the dimensionless USD ratio. Per-type strategy (SKU source + pricing path) is
// delegated to model.ReservableTypeFor; VMs/VMSS route to the VM reservation meter (keyed
// armSkuName|region), DB flexible servers to the per-vCore DB meter (keyed compute-line
// MeterSubCategory|region, against compute-only on-demand cost), managed disks to the Premium
// SSD P-tier disk meter (keyed tier|storageType|region, with a MONTHLY ×12 annualization — NOT
// ×8760). It depends on the GraphStore and the ReservationPricingSource ports. Like
// RightsizeService it does NOT persist or set Status — the writer owns the supersede-by-run
// lifecycle.
type ReservationEstimateService struct {
	store   port.GraphStore
	pricing port.ReservationPricingSource
	estate  model.Currency
	logger  zerolog.Logger
}

// NewReservationEstimateService builds a ReservationEstimateService (constructor injection).
// estate is the estate's billing currency, which every candidate's cost lines must be in.
func NewReservationEstimateService(store port.GraphStore, pricing port.ReservationPricingSource, estate model.Currency, logger zerolog.Logger) *ReservationEstimateService {
	return &ReservationEstimateService{store: store, pricing: pricing, estate: estate, logger: logger}
}

// DetectUnderReservedResources reads the reservation-estimate candidates (every live VM, VM
// Scale Set, PostgreSQL flexible server and managed disk with on-demand cost in the period),
// branches on each candidate's per-type handler PricingPath (model.ReservableTypeFor), sums
// its on-demand cost through model.Money (currency-checked, fail-loud), looks up the retail
// reservation rate (cached), and returns the advisory findings plus the check's coverage
// record. A retail fetch failure FAILS LOUD (returns an error) — the
// recommendation-pass invariant requires every source to succeed before the global
// stale-sweep runs, so a partial fetch must abort rather than under-emit and wrongly stale
// prior findings.
//
// Each candidate lands in one coverage bucket. Skipped, first match wins:
// SkipUnsupportedSKU for an unknown type; SkipReservationCovered for any reservation line;
// SkipSavingsPlanCovered for a VM/VMSS with any savings-plan line; then per pricing path
// SkipNoRegion, SkipUnsupportedSKU (no SKU/series, or a non-reservable disk tier/ZRS),
// SkipNoCost (on-demand lines sum to 0 or less) and SkipNoRetailPrice (no 1-Year
// reservation row). The coverage skips run before any retail fetch. An evaluated candidate
// is flagged when the saving is positive, else not flagged.
//
// The VM path keys its pricing cache on the resolved armSkuName|region and looks up
// VMReservation; the DB path keys a SEPARATE dbPricingByKey cache on the compute-line
// MeterSubCategory|region and looks up DBVCoreReservation. For a DB candidate the
// CostAmounts is ALREADY compute-only — the store gated it to category='compute' (the
// over-credit guard) — and the join key is that compute line's MeterSubCategory.
func (s *ReservationEstimateService) DetectUnderReservedResources(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, map[string]string, model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, model.Coverage{}, fmt.Errorf("context cancelled: %w", err)
	}

	candidates, err := s.store.ReservationEstimateCandidates(ctx, billingPeriod)
	if err != nil {
		return nil, nil, model.Coverage{}, fmt.Errorf("fetching reservation estimate candidates: %w", err)
	}

	pricingByKey := make(map[string]port.VMReservationPricing)
	dbPricingByKey := make(map[string]port.DBReservationPricing)
	diskPricingByKey := make(map[string]port.DiskReservationPricing)
	recs := make([]model.Recommendation, 0)
	tally := model.NewCoverageTally(model.CheckReservationEstimate)
	// familyByResourceID maps each candidate's resource_id to its ISF family group so the
	// corroboration fold can match Azure's family-level reservation rows back to the
	// per-resource findings. Populated for EVERY candidate (before any skip), keyed verbatim
	// on c.ResourceID — the same key the finding's TargetResourceID carries.
	familyByResourceID := make(map[string]string)

	for _, c := range candidates {
		familyByResourceID[c.ResourceID] = c.ISFFamilyGroup
		handler, ok := model.ReservableTypeFor(c.Type)
		if !ok {
			// Not a reservable type the estimator covers — defensive (the store read only
			// returns covered types), not fatal.
			tally.Skip(model.SkipUnsupportedSKU)
			continue
		}
		if c.ReservationLines > 0 {
			// Partly reservation-covered: the reservation already applies to this usage.
			tally.Skip(model.SkipReservationCovered)
			continue
		}

		var (
			rec     model.Recommendation
			flagged bool
			skip    string
		)
		switch handler.PricingPath {
		case model.PricingPathVMReservation:
			if c.SavingsPlanLines > 0 {
				// Partly or fully savings-plan-covered: a reservation would be a second
				// commitment on the same usage.
				skip = model.SkipSavingsPlanCovered
				break
			}
			rec, flagged, skip, err = s.detectVM(ctx, handler, c, billingPeriod, run.ID, pricingByKey)
		case model.PricingPathDBVCore:
			rec, flagged, skip, err = s.detectDB(ctx, c, billingPeriod, run.ID, dbPricingByKey)
		case model.PricingPathDiskReservation:
			rec, flagged, skip, err = s.detectDisk(ctx, c, billingPeriod, run.ID, diskPricingByKey)
		default:
			// Unknown pricing path — defensive (the enum is exhaustively covered above).
			skip = model.SkipUnsupportedSKU
		}
		if err != nil {
			return nil, nil, model.Coverage{}, err
		}
		switch {
		case skip != "":
			tally.Skip(skip)
		case flagged:
			tally.Flag()
			recs = append(recs, rec)
		default:
			tally.Pass()
		}
	}
	return recs, familyByResourceID, tally.Coverage(len(candidates)), nil
}

// detectVM prices a VM / VM Scale Set candidate through the VM reservation meter. It resolves
// the armSkuName, skips a data-gap (no region/sku) or zero-cost resource BEFORE any fetch,
// caches the retail rate per armSkuName|region, and returns the finding (flagged=false on a
// non-positive saving) or a skip reason. A retail fetch failure FAILS LOUD.
func (s *ReservationEstimateService) detectVM(ctx context.Context, handler model.ReservableType, c model.ReservationEstimateCandidate, billingPeriod, runID string, pricingByKey map[string]port.VMReservationPricing) (rec model.Recommendation, flagged bool, skip string, err error) {
	armSkuName := handler.ResolveARMSKUName(c)

	switch {
	case c.Region == "":
		return model.Recommendation{}, false, model.SkipNoRegion, nil
	case armSkuName == "":
		// No resolved SKU (e.g. a VMSS with an empty sku.name) → cannot look up the retail
		// rate; a data gap, not a reservation target. The retail source is NOT consulted.
		return model.Recommendation{}, false, model.SkipUnsupportedSKU, nil
	}

	cost, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.estate)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("summing on-demand cost for %s: %w", c.ResourceID, err)
	}
	if cost <= 0 {
		return model.Recommendation{}, false, model.SkipNoCost, nil // a zero-savings finding is noise.
	}
	c.Cost = cost
	c.CostCurrency = currency
	c.ARMSKUName = armSkuName // the resolved sku flows into the recommendation detail.

	key := armSkuName + "|" + c.Region
	pricing, ok := pricingByKey[key]
	if !ok {
		pricing, err = s.pricing.VMReservation(ctx, armSkuName, c.Region)
		if err != nil {
			return model.Recommendation{}, false, "", fmt.Errorf("fetching reservation pricing for %s in %s: %w", armSkuName, c.Region, err)
		}
		pricingByKey[key] = pricing
	}
	if !pricing.Reservable {
		return model.Recommendation{}, false, model.SkipNoRetailPrice, nil // no 1-Year reservation row for the SKU+region.
	}

	rec, flagged, err = model.ReservationEstimateRecommendation(c, pricing.OndemandHourlyUSDLinux, pricing.ReservedAnnualUSD, billingPeriod, runID)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("estimating reservation savings for %s: %w", c.ResourceID, err)
	}
	return rec, flagged, "", nil
}

// detectDB prices a PostgreSQL flexible-server candidate through the per-vCore DB reservation
// meter. The candidate's CostAmounts is ALREADY compute-only (the store gated it). It skips
// a candidate missing region or series (MeterSubCategory) BEFORE any fetch, skips a zero-cost
// resource, caches the retail rate per MeterSubCategory|region, and returns the finding
// (flagged=false on a non-positive saving) or a skip reason. A retail fetch failure FAILS LOUD.
func (s *ReservationEstimateService) detectDB(ctx context.Context, c model.ReservationEstimateCandidate, billingPeriod, runID string, dbPricingByKey map[string]port.DBReservationPricing) (rec model.Recommendation, flagged bool, skip string, err error) {
	switch {
	case c.Region == "":
		return model.Recommendation{}, false, model.SkipNoRegion, nil
	case c.MeterSubCategory == "":
		// No compute series → cannot look up the retail rate. The retail source is NOT consulted.
		return model.Recommendation{}, false, model.SkipUnsupportedSKU, nil
	}

	cost, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.estate)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("summing on-demand cost for %s: %w", c.ResourceID, err)
	}
	if cost <= 0 {
		return model.Recommendation{}, false, model.SkipNoCost, nil // a zero-savings finding is noise.
	}
	c.Cost = cost
	c.CostCurrency = currency

	key := c.MeterSubCategory + "|" + c.Region
	pricing, ok := dbPricingByKey[key]
	if !ok {
		pricing, err = s.pricing.DBVCoreReservation(ctx, c.MeterSubCategory, c.Region)
		if err != nil {
			return model.Recommendation{}, false, "", fmt.Errorf("fetching db reservation pricing for %s in %s: %w", c.MeterSubCategory, c.Region, err)
		}
		dbPricingByKey[key] = pricing
	}
	if !pricing.Reservable {
		return model.Recommendation{}, false, model.SkipNoRetailPrice, nil // no 1-Year reservation row for the series+region.
	}

	rec, flagged, err = model.ReservationEstimateRecommendationDB(c, pricing.OndemandHourlyUSD, pricing.ReservedAnnualUSD, billingPeriod, runID)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("estimating db reservation savings for %s: %w", c.ResourceID, err)
	}
	return rec, flagged, "", nil
}

// detectDisk prices a Premium SSD managed-disk candidate through the P-tier disk reservation
// meter. It resolves the storage type from the sku bag and the effective tier via
// model.EffectiveDiskTier (the raw disk_tier, else the size-default P-tier when ARG reported
// properties.tier=null), and skips BEFORE any fetch a candidate missing region OR not reservable (a
// non-reservable P-tier or ZRS → the retail source is NOT consulted). It skips a zero-cost
// resource, caches the retail rate per tier|storageType|region, and returns the finding
// (flagged=false on a non-positive saving) or a skip reason. A retail fetch failure FAILS LOUD.
// The disk's on-demand rate is MONTHLY (annualized ×12 in the model builder — NOT ×8760).
func (s *ReservationEstimateService) detectDisk(ctx context.Context, c model.ReservationEstimateCandidate, billingPeriod, runID string, diskPricingByKey map[string]port.DiskReservationPricing) (rec model.Recommendation, flagged bool, skip string, err error) {
	storageType := model.ResolveDiskStorageType(c.SKUJSON)
	// Resolve the effective tier: the raw disk_tier when Azure populated it, else the
	// size-default P-tier (ARG reports properties.tier=null for a disk at its size-default
	// tier). A null-tier 1023 GiB disk derives to P30 (reservable) and must not be skipped.
	// An unresolvable tier (null tier + unknown size) yields "" → DiskReservable is false →
	// unsupported-sku, never a wrong lookup.
	tier, _, _ := model.EffectiveDiskTier(c.SizeGiB, c.DiskTier)

	switch {
	case c.Region == "":
		return model.Recommendation{}, false, model.SkipNoRegion, nil
	case !model.DiskReservable(tier, storageType):
		// A non-reservable tier/storage type (ZRS, P15-and-below, or an unresolvable sku
		// bag). The retail source is NOT consulted.
		return model.Recommendation{}, false, model.SkipUnsupportedSKU, nil
	}

	cost, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.estate)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("summing on-demand cost for %s: %w", c.ResourceID, err)
	}
	if cost <= 0 {
		return model.Recommendation{}, false, model.SkipNoCost, nil // a zero-savings finding is noise.
	}
	c.Cost = cost
	c.CostCurrency = currency
	c.DiskTier = tier               // the resolved tier flows into the recommendation detail.
	c.DiskStorageType = storageType // the resolved storage type flows into the recommendation detail.

	key := tier + "|" + storageType + "|" + c.Region
	pricing, ok := diskPricingByKey[key]
	if !ok {
		pricing, err = s.pricing.DiskReservation(ctx, tier, storageType, c.Region)
		if err != nil {
			return model.Recommendation{}, false, "", fmt.Errorf("fetching disk reservation pricing for %s/%s in %s: %w", tier, storageType, c.Region, err)
		}
		diskPricingByKey[key] = pricing
	}
	if !pricing.Reservable {
		return model.Recommendation{}, false, model.SkipNoRetailPrice, nil // no 1-Year reservation row for the tier+storageType+region.
	}

	rec, flagged, err = model.ReservationEstimateRecommendationDisk(c, pricing.OndemandMonthlyUSD, pricing.ReservedAnnualUSD, billingPeriod, runID)
	if err != nil {
		return model.Recommendation{}, false, "", fmt.Errorf("estimating disk reservation savings for %s: %w", c.ResourceID, err)
	}
	return rec, flagged, "", nil
}
