package service

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// defaultRightsizeIOPSThresholdPct is the IOPS-consumed-P99 ceiling below which a disk
// is over-provisioned, applied when the configured value is unset (<= 0). 40% sits at
// the conservative end of a 40–50% band.
const defaultRightsizeIOPSThresholdPct = 40.0

// defaultRightsizeCacheIOPSThresholdPct is the stricter IOPS-consumed-P99 ceiling a
// ReadOnly-cached disk must clear before a Premium SSD v2 target is priced, applied when
// the configured value is unset (<= 0). 5% demands high confidence the disk is idle
// before migrating off host caching that v2 cannot provide.
const defaultRightsizeCacheIOPSThresholdPct = 5.0

// RightsizeConfig tunes disk re-tiering. IOPSThresholdPct is the general IOPS-consumed-P99
// ceiling below which a disk is flagged over-provisioned; <= 0 applies the default (40).
// CacheIOPSThresholdPct is the stricter ceiling a ReadOnly-cached disk must additionally
// clear before a v2 target is priced; <= 0 applies the default (5).
// IOWindowHours is the length in hours of the disk-metrics window the hourly I/O series
// was ingested over (sync's metricWindow); it is not defaulted, and a disk with a series
// longer than it fails loud. Estate is the estate's billing currency, which every
// disk's cost lines must be in.
type RightsizeConfig struct {
	IOPSThresholdPct      float64
	CacheIOPSThresholdPct float64
	IOWindowHours         int
	Estate                model.Currency
}

// RightsizeService derives the disk-retier recommendations from the graph join (disk
// specs + :DiskMetric + ATTACHES_DISK caching + :CostLine) and the retail price sheets. It depends on the GraphStore and the
// DiskPricingSource ports. Like OrphanService it does NOT persist or set Status — the
// writer owns the supersede-by-run lifecycle.
type RightsizeService struct {
	store   port.GraphStore
	pricing port.DiskPricingSource
	cfg     RightsizeConfig
	logger  zerolog.Logger
}

// NewRightsizeService builds a RightsizeService (constructor injection).
func NewRightsizeService(store port.GraphStore, pricing port.DiskPricingSource, cfg RightsizeConfig, logger zerolog.Logger) *RightsizeService {
	return &RightsizeService{store: store, pricing: pricing, cfg: cfg, logger: logger}
}

// DetectRetier produces the disk-retier findings: one per disk, for the
// cheapest of a smaller v1 tier, v2, Standard SSD and Standard HDD, and the check's
// coverage record. Examined = every live managed disk attached to a VM
// (the store read returns exactly that population); each lands in one bucket: skipped
// (model.RetierSkipReason, then SkipNoCost, then SkipNoRetailPrice), not flagged
// (evaluated: not over-provisioned or no cheaper target) or flagged.
//
// The cheap skips run before the disk's cost is summed (model.Money, currency-checked,
// fail-loud), so a disk the check never evaluates cannot abort the sync. Each region's
// v1, v2 and Standard sheets are priced once, and only for a disk that is evaluated and
// over-provisioned, so a region with only excluded disks never triggers a fetch.
//
// Any pricing fetch failure FAILS LOUD: the recommendation pass must succeed in full
// before the global stale-sweep runs, so a partial price fetch aborts rather than
// under-emitting and wrongly staling prior findings.
func (s *RightsizeService) DetectRetier(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, model.Coverage{}, fmt.Errorf("context cancelled: %w", err)
	}
	thresholds := s.thresholds()

	candidates, err := s.store.DiskRightsizeCandidates(ctx, run.ID, billingPeriod)
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("fetching disk rightsize candidates: %w", err)
	}

	type regionSheets struct {
		v1  model.PremiumV1PriceSheet
		v2  model.PremiumV2Rates
		std model.StandardDiskPriceSheet
	}
	byRegion := make(map[string]regionSheets)
	recs := make([]model.Recommendation, 0)
	tally := model.NewCoverageTally(model.CheckDiskRetier)

	for _, c := range candidates {
		if skip := model.RetierSkipReason(c); skip != "" {
			tally.Skip(skip)
			continue
		}
		cost, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.cfg.Estate)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("summing disk cost for %s: %w", c.ResourceID, err)
		}
		c.Cost = cost
		c.CostCurrency = currency
		c.IOWindowHours = s.cfg.IOWindowHours
		if skip := model.RetierCostSkip(c); skip != "" {
			tally.Skip(skip)
			continue
		}
		if !model.RetierOverProvisioned(c, thresholds) {
			tally.Pass() // evaluated: not over-provisioned. Never fetch a sheet on its behalf.
			continue
		}

		sheets, ok := byRegion[c.Region]
		if !ok {
			if sheets.v1, err = s.pricing.FetchPremiumV1PriceSheet(ctx, c.Region); err != nil {
				return nil, model.Coverage{}, fmt.Errorf("fetching v1 price sheet for %s: %w", c.Region, err)
			}
			if sheets.v2, err = s.pricing.FetchPremiumV2Rates(ctx, c.Region); err != nil {
				return nil, model.Coverage{}, fmt.Errorf("fetching v2 rates for %s: %w", c.Region, err)
			}
			if sheets.std, err = s.pricing.FetchStandardDiskPriceSheet(ctx, c.Region); err != nil {
				return nil, model.Coverage{}, fmt.Errorf("fetching standard disk price sheet for %s: %w", c.Region, err)
			}
			byRegion[c.Region] = sheets
		}

		got, skip, err := model.RetierRecommendations(c, sheets.v1, sheets.v2, sheets.std, thresholds, billingPeriod, run.ID)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("re-tiering %s: %w", c.ResourceID, err)
		}
		switch {
		case skip != "":
			tally.Skip(skip)
		case len(got) > 0:
			tally.Flag()
		default:
			tally.Pass()
		}
		recs = append(recs, got...)
	}
	return recs, tally.Coverage(len(candidates)), nil
}

// thresholds applies the defaults to unset (<= 0) configured thresholds.
func (s *RightsizeService) thresholds() model.RightsizeThresholds {
	t := model.RightsizeThresholds{IOPSPct: s.cfg.IOPSThresholdPct, CacheIOPSPct: s.cfg.CacheIOPSThresholdPct}
	if t.IOPSPct <= 0 {
		t.IOPSPct = defaultRightsizeIOPSThresholdPct
	}
	if t.CacheIOPSPct <= 0 {
		t.CacheIOPSPct = defaultRightsizeCacheIOPSThresholdPct
	}
	return t
}

// sumCostLines sums a candidate's parallel per-line cost amounts through model.Money,
// starting from a zero in estate (the estate's billing currency). A line with no
// valid currency fails with model.ErrNoCurrency and a line in another currency with
// model.ErrCurrencyMismatch — nothing is defaulted. A candidate with no lines sums to
// zero in estate. It is the single summing path of every cost-scaled producer
// (orphan, re-tier, reservation estimate); callers wrap the error with the resource id.
func sumCostLines(amounts []float64, currencies []string, estate model.Currency) (total float64, currency string, err error) {
	if len(currencies) != len(amounts) {
		return 0, "", fmt.Errorf("summing cost lines: %d amounts but %d currencies", len(amounts), len(currencies))
	}
	moneys := make([]model.Money, 0, len(amounts)+1)
	moneys = append(moneys, model.NewMoney(0, estate))
	for i, amount := range amounts {
		ccy, err := model.ParseCurrency(currencies[i])
		if err != nil {
			return 0, "", fmt.Errorf("summing cost lines: %w", err)
		}
		moneys = append(moneys, model.NewMoney(amount, ccy))
	}
	sum, err := model.Sum(moneys...)
	if err != nil {
		return 0, "", fmt.Errorf("summing cost lines: %w", err)
	}
	return sum.Amount(), string(sum.Currency()), nil
}
