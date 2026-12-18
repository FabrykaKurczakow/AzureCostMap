package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// disk-retier target types, the detail_json target_type / candidates[].type values.
const (
	retierPremiumV1   = "premium-ssd-v1"
	retierPremiumV2   = "premium-ssd-v2"
	retierStandardSSD = "standard-ssd"
	retierStandardHDD = "standard-hdd"
)

// disk-retier skip reasons, recorded on a candidate that was not priced.
const (
	skipNoIOData        = "no I/O data"
	skipNoHostCache4TiB = "no host cache ≥ 4 TiB"
	skipNoCoveringTier  = "no tier covers the size and observed peak"
	skipNoRetailPrice   = "no retail price for the tier"
	skipV2CacheGate     = "ReadOnly host caching and P99 IOPS at or above the cache threshold"
	// skipNoZRSOffering: a Premium_ZRS source is compared to ZRS targets only
	// (redundancy is matched). MS Learn disks-redundancy: ZRS "isn't supported with Premium
	// SSD v2"; the westeurope Retail API has no Standard HDD ZRS disk SKU.
	skipNoZRSOffering = "no ZRS offering"
)

// hostCacheMaxGiB is the size from which a disk cannot use host caching. MS Learn
// premium-storage-performance: "Disk caching isn't supported for disks 4 TiB and
// larger". A ReadOnly-cached source skips any target this size or larger.
const hostCacheMaxGiB = 4096

// standardHDDCaveat is added to the guidance when Standard HDD wins. MS Learn
// disks-types: Standard HDD "isn't suitable for ... transactional databases", with
// reads up to 20 ms.
const standardHDDCaveat = "; Standard HDD: reads up to 20 ms; not suited to transactional databases — verify the workload"

// retierTxEstimate is a Standard candidate's estimated transactions: per observed hour
// min(tier cap, ops + bytes ÷ unit), plus the tier cap for each unobserved hour of the
// metric window, summed and scaled to a month by 730 ÷ window hours. CappedHours counts
// observed hours only.
type retierTxEstimate struct {
	HoursObserved   int     `json:"hours_observed"`
	UnobservedHours int     `json:"unobserved_hours"`
	CappedHours     int     `json:"capped_hours"`
	PerMonth        float64 `json:"per_month"`
	USDPer10K       float64 `json:"usd_per_10k"`
	MonthlyUSD      float64 `json:"monthly_usd"`
}

// retierCandidate is one priced (or skipped) target in a disk-retier detail.
type retierCandidate struct {
	Type           string            `json:"type"`
	Tier           string            `json:"tier,omitempty"`
	MonthlyUSD     float64           `json:"monthly_usd,omitempty"`
	Skipped        string            `json:"skipped,omitempty"`
	V2IOPS         float64           `json:"iops,omitempty"`             // v2 only: provisioned IOPS priced
	V2MBps         float64           `json:"mbps,omitempty"`             // v2 only: provisioned MB/s priced
	BaseMonthlyUSD float64           `json:"base_monthly_usd,omitempty"` // Standard only: "<Tier> <Redundancy> Disk"
	Transactions   *retierTxEstimate `json:"transactions,omitempty"`     // Standard only

	cost Money // the priced monthly USD; zero when skipped
}

func (rc *retierCandidate) price(m Money) {
	rc.cost = m
	rc.MonthlyUSD = m.Amount()
}

// retierDetail is the detail_json payload of a disk-retier finding.
type retierDetail struct {
	TargetType          string            `json:"target_type"`
	TargetTier          string            `json:"target_tier,omitempty"` // empty for v2, which has no tier
	CurrentTier         string            `json:"current_tier"`
	TierDerivedFromSize bool              `json:"tier_derived_from_size,omitempty"`
	HostCaching         string            `json:"host_caching,omitempty"` // set for a ReadOnly-cached source
	SizeGiB             int64             `json:"size_gib"`
	IOPSConsumedP99     float64           `json:"iops_consumed_p99_pct"`
	ObservedPeakIOPS    int64             `json:"observed_peak_iops"`
	ObservedPeakMBps    int64             `json:"observed_peak_mbps"`
	CurrentMonthlyUSD   float64           `json:"current_monthly_usd"`
	CandidateMonthlyUSD float64           `json:"candidate_monthly_usd"`
	Candidates          []retierCandidate `json:"candidates"`
	Guidance            string            `json:"guidance"`
}

// RetierRecommendations decides the single disk-retier finding for one candidate. It
// prices four targets in USD and returns one finding for the
// cheapest that is below the current v1 price, or nil when none is:
//   - v1: the smallest P-tier covering size and observed peak;
//   - v2: sized to the observed peak (ReadOnly: below thr.CacheIOPSPct, floored at the
//     provisioned spec);
//   - Standard SSD / HDD: the smallest E / S tier whose size, base IOPS and base MB/s
//     cover the disk, plus estimated transactions at the E4 / S4 Operations rate.
//
// A tie goes to the higher class: v1 > v2 > SSD > HDD. A disk with no hourly I/O series
// skips both Standard targets. For a ReadOnly-cached source a v1, E or S target of 4 TiB
// or more is skipped. Redundancy is matched: an LRS source gets LRS targets;
// a Premium_ZRS source gets v1 ZRS and Standard SSD ZRS, with v2 and Standard HDD skipped
// as having no ZRS offering, and Standard SSD skipped when the region does not sell the
// ZRS tier. Savings use the unchanged ratio cost_amount · (1 − candidate ÷ current).
//
// The returned skip is the coverage outcome: a reason code from
// RetierSkipReason, RetierCostSkip or the current-tier price (SkipNoRetailPrice) when
// the disk is not evaluated; "" when it is, with one finding (flagged) or none (a disk
// that is not over-provisioned, or has no cheaper target, passes).
func RetierRecommendations(c DiskRightsizeCandidate, v1 PremiumV1PriceSheet, v2 PremiumV2Rates, std StandardDiskPriceSheet, thr RightsizeThresholds, lookback, runID string) (recs []Recommendation, skip string, err error) {
	if skip = RetierSkipReason(c); skip != "" {
		return nil, skip, nil
	}
	if skip = RetierCostSkip(c); skip != "" {
		return nil, skip, nil
	}
	if !RetierOverProvisioned(c, thr) {
		return nil, "", nil
	}
	b, skip, err := newRightsizeBasis(c, v1)
	if err != nil || skip != "" {
		return nil, skip, err
	}
	if len(b.c.IOOps) != len(b.c.IOBytes) {
		return nil, "", fmt.Errorf("disk %s: hourly I/O series lengths differ (%d ops, %d bytes)", b.c.ResourceID, len(b.c.IOOps), len(b.c.IOBytes))
	}

	// Redundancy is matched: a ZRS source is priced against v1 ZRS and Standard SSD ZRS
	// only (tierSKUKey carries the redundancy into both sheet keys).
	zrs := skuRedundancy(b.c.SKUName) == "ZRS"
	v2Cand := retierCandidate{Type: retierPremiumV2, Skipped: skipNoZRSOffering}
	if !zrs {
		if v2Cand, err = b.retierV2(v2, thr); err != nil {
			return nil, "", err
		}
	}
	ssd, err := b.retierStandard(retierStandardSSD, StandardSSDTiers, StandardSSDTxUnitBytes, std.SSDOpsUSDPer10K, std)
	if err != nil {
		return nil, "", err
	}
	hdd := retierCandidate{Type: retierStandardHDD, Skipped: skipNoZRSOffering}
	if !zrs {
		if hdd, err = b.retierStandard(retierStandardHDD, StandardHDDTiers, StandardHDDTxUnitBytes, std.HDDOpsUSDPer10K, std); err != nil {
			return nil, "", err
		}
	}
	// Order is the tie-break: only a strictly cheaper later candidate replaces the best.
	cands := []retierCandidate{b.retierV1(v1), v2Cand, ssd, hdd}

	current := NewMoney(b.currentUSD, USD).Micros()
	best := -1
	for i, cand := range cands {
		m := cand.cost.Micros()
		if cand.Skipped != "" || m <= 0 || m >= current {
			continue
		}
		if best < 0 || m < cands[best].cost.Micros() {
			best = i
		}
	}
	if best < 0 {
		return nil, "", nil
	}
	rec, err := b.retierRec(cands, best, lookback, runID)
	if err != nil {
		return nil, "", err
	}
	return []Recommendation{rec}, "", nil
}

func (b rightsizeBasis) readOnly() bool {
	return strings.EqualFold(b.c.Caching, "ReadOnly")
}

// retierV1 prices the smallest covering v1 tier. A tier absent from the sheet is
// skipped, not fatal.
func (b rightsizeBasis) retierV1(v1 PremiumV1PriceSheet) retierCandidate {
	cand := retierCandidate{Type: retierPremiumV1}
	t, ok := smallestCoveringTier(b.c.SizeGiB, b.peakIOPS, b.peakMBps)
	if !ok {
		cand.Skipped = skipNoCoveringTier
		return cand
	}
	cand.Tier = t.Name
	if b.readOnly() && t.SizeGiB >= hostCacheMaxGiB {
		cand.Skipped = skipNoHostCache4TiB
		return cand
	}
	m, err := v1.TierMonthlyCostUSD(tierSKUKey(t.Name, b.c.SKUName))
	if err != nil {
		cand.Skipped = skipNoRetailPrice
		return cand
	}
	cand.price(m)
	return cand
}

// retierV2 prices v2 behind the v2 cache gate (v2Eligible), sized by v2Size.
func (b rightsizeBasis) retierV2(v2 PremiumV2Rates, thr RightsizeThresholds) (retierCandidate, error) {
	cand := retierCandidate{Type: retierPremiumV2}
	if !v2Eligible(b.c, thr) {
		cand.Skipped = skipV2CacheGate
		return cand, nil
	}
	m, err := b.v2MonthlyCostUSD(v2)
	if err != nil {
		return retierCandidate{}, err
	}
	cand.V2IOPS, cand.V2MBps = b.v2Size()
	cand.price(m)
	return cand, nil
}

// retierStandard prices the smallest covering Standard tier of one class plus its
// estimated transactions. ops + bytes ÷ unit is an upper bound on per-I/O rounding, and
// every unobserved hour of the metric window is priced at the tier's hourly cap, so the
// estimate errs high and savings are understated, never overstated. A missing LRS tier
// price or a non-positive transaction rate fails loud: a silent zero would make Standard
// look free. A ZRS tier the region does not sell is skipped (no retail price).
func (b rightsizeBasis) retierStandard(typ string, tiers []StandardDiskTier, unitBytes, ratePer10K float64, std StandardDiskPriceSheet) (retierCandidate, error) {
	cand := retierCandidate{Type: typ}
	if len(b.c.IOOps) == 0 {
		cand.Skipped = skipNoIOData
		return cand, nil
	}
	t, ok := smallestCoveringStandardTier(tiers, b.c.SizeGiB, b.peakIOPS, b.peakMBps)
	if !ok {
		cand.Skipped = skipNoCoveringTier
		return cand, nil
	}
	cand.Tier = t.Name
	if b.readOnly() && t.SizeGiB >= hostCacheMaxGiB {
		cand.Skipped = skipNoHostCache4TiB
		return cand, nil
	}
	if ratePer10K <= 0 {
		return retierCandidate{}, fmt.Errorf("%s transaction rate in region %q: non-positive %v", typ, std.Region, ratePer10K)
	}
	key := tierSKUKey(t.Name, b.c.SKUName)
	hourlyCap := t.HourlyTxCap
	if skuRedundancy(b.c.SKUName) == "ZRS" {
		hourlyCap = t.ZRSHourlyTxCap
	}
	if hourlyCap <= 0 {
		return retierCandidate{}, fmt.Errorf("%s %s: no hourly transaction cap", typ, key)
	}
	base, err := std.TierMonthlyCostUSD(key)
	if errors.Is(err, ErrStandardTierNotFound) && skuRedundancy(b.c.SKUName) == "ZRS" {
		cand.Skipped = skipNoRetailPrice // the region does not sell this ZRS tier.
		return cand, nil
	}
	if err != nil {
		return retierCandidate{}, err
	}

	window := b.c.IOWindowHours
	if window < len(b.c.IOOps) {
		return retierCandidate{}, fmt.Errorf("disk %s: %d observed hours exceed the %d-hour metric window", b.c.ResourceID, len(b.c.IOOps), window)
	}
	est := retierTxEstimate{HoursObserved: len(b.c.IOOps), UnobservedHours: window - len(b.c.IOOps), USDPer10K: ratePer10K}
	var sum float64
	for i, ops := range b.c.IOOps {
		tx := ops + b.c.IOBytes[i]/unitBytes
		if tx > hourlyCap {
			tx = hourlyCap
			est.CappedHours++
		}
		sum += tx
	}
	// An unobserved hour is priced at the cap, the worst case, so a sparse series cannot
	// make Standard look cheaper than the full window would.
	est.PerMonth = (sum + float64(est.UnobservedHours)*hourlyCap) * HoursPerMonth / float64(window)
	txCost := NewMoney(est.PerMonth/10_000*ratePer10K, USD)
	est.MonthlyUSD = txCost.Amount()

	total, err := Sum(base, txCost)
	if err != nil {
		return retierCandidate{}, fmt.Errorf("summing %s cost: %w", typ, err)
	}
	cand.BaseMonthlyUSD = base.Amount()
	cand.Transactions = &est
	cand.price(total)
	return cand, nil
}

// smallestCoveringStandardTier returns the smallest tier whose size, base IOPS and base
// MB/s all cover the requirement. ok=false if none does.
func smallestCoveringStandardTier(tiers []StandardDiskTier, sizeGiB, iops, mbps int64) (StandardDiskTier, bool) {
	for _, t := range tiers {
		if int64(t.SizeGiB) >= sizeGiB && t.BaseIOPS >= float64(iops) && t.BaseMBps >= float64(mbps) {
			return t, true
		}
	}
	return StandardDiskTier{}, false
}

// retierRec builds the finding for cands[best], with every candidate in the detail.
func (b rightsizeBasis) retierRec(cands []retierCandidate, best int, lookback, runID string) (Recommendation, error) {
	win := cands[best]
	var guidance string
	switch win.Type {
	case retierPremiumV1:
		guidance = "advisory only: drop to a smaller Premium SSD v1 tier that still covers the observed peak"
	case retierPremiumV2:
		guidance = "advisory only: migrate to Premium SSD v2 sized to the observed peak (no host caching / bursting)"
		if b.readOnly() {
			guidance += readOnlyV2Caveat
		}
	case retierStandardSSD:
		tier := win.Tier
		if skuRedundancy(b.c.SKUName) == "ZRS" {
			tier += " ZRS"
		}
		guidance = "advisory only: move to Standard SSD " + tier + ", which covers the size and observed peak; transactions are estimated from the hourly I/O"
	case retierStandardHDD:
		guidance = "advisory only: move to Standard HDD " + win.Tier + ", which covers the size and observed peak; transactions are estimated from the hourly I/O" + standardHDDCaveat
	}
	hostCaching := ""
	if b.readOnly() {
		hostCaching = b.c.Caching
	}

	detail, err := json.Marshal(retierDetail{
		TargetType:          win.Type,
		TargetTier:          win.Tier,
		CurrentTier:         b.c.DiskTier,
		TierDerivedFromSize: b.c.tierDerived,
		HostCaching:         hostCaching,
		SizeGiB:             b.c.SizeGiB,
		IOPSConsumedP99:     b.c.IOPSConsumedP99,
		ObservedPeakIOPS:    b.peakIOPS,
		ObservedPeakMBps:    b.peakMBps,
		CurrentMonthlyUSD:   b.currentUSD,
		CandidateMonthlyUSD: win.MonthlyUSD,
		Candidates:          cands,
		Guidance:            guidance,
	})
	if err != nil {
		return Recommendation{}, fmt.Errorf("encoding disk-retier detail for %s: %w", b.c.ResourceID, err)
	}
	return Recommendation{
		Key:              RecommendationKey(KindDiskRetier, b.c.ResourceID),
		Kind:             KindDiskRetier,
		TargetResourceID: b.c.ResourceID,
		Savings:          ratioSavings(b.c.Cost, b.currentUSD, win.MonthlyUSD, Currency(b.c.CostCurrency)).Amount(),
		Currency:         b.c.CostCurrency,
		Source:           SourceAzureMonitor,
		Lookback:         lookback,
		AsOfRun:          runID,
		DetailJSON:       string(detail),
	}, nil
}
