package model

import (
	"math"
	"strings"
)

// PremiumV1Tier is the provisioned capability of one Premium SSD v1 P-tier — static
// Azure data (learn.microsoft.com/azure/virtual-machines/disks-types#premium-ssd):
// the fixed size (GiB), baseline provisioned IOPS, and throughput (MB/s) a tier
// delivers. Used to find the smallest tier that still covers an observed workload.
type PremiumV1Tier struct {
	Name    string
	SizeGiB int64
	IOPS    int64
	MBps    int64
}

// premiumV1Tiers is the Premium SSD v1 P-tier ladder, ascending by size. Values are
// the documented Azure specs (P30 = 1024 GiB / 5000 IOPS / 200 MB/s).
var premiumV1Tiers = []PremiumV1Tier{
	{"P1", 4, 120, 25}, {"P2", 8, 120, 25}, {"P3", 16, 120, 25}, {"P4", 32, 120, 25},
	{"P6", 64, 240, 50}, {"P10", 128, 500, 100}, {"P15", 256, 1100, 125}, {"P20", 512, 2300, 150},
	{"P30", 1024, 5000, 200}, {"P40", 2048, 7500, 250}, {"P50", 4096, 7500, 250},
	{"P60", 8192, 16000, 500}, {"P70", 16384, 18000, 750}, {"P80", 32767, 20000, 900},
}

// DiskRightsizeCandidate is one attached managed disk with everything right-sizing
// needs: its provisioned specs (from inventory), its latest :DiskMetric
// percentiles (IOPS/Bandwidth Consumed %, all 0..100), the host
// caching from the ATTACHES_DISK edge, and its actual billed amount (Σ :CostLine). LUN
// < 0 marks the OS disk. HasMetric is false when the disk has no :DiskMetric (it is
// then skipped, never flagged idle).
type DiskRightsizeCandidate struct {
	ResourceID      string
	Region          string // disk location, e.g. "westeurope" — keys the price sheet
	SKUName         string // sku.name, e.g. "Premium_LRS"
	DiskTier        string // properties.tier, e.g. "P30"
	SizeGiB         int64
	ProvisionedIOPS int64
	ProvisionedMBps int64
	BurstingEnabled bool
	Caching         string // host caching from ATTACHES_DISK ("", "None", "ReadOnly", "ReadWrite")
	LUN             int
	HasMetric       bool
	IOPSConsumedP99 float64 // 0..100
	BWConsumedP95   float64 // 0..100

	// IOOps / IOBytes are the :DiskMetric hourly I/O series: parallel lists
	// over the observed hours, each the hour's total (read + write) operations and bytes.
	// Empty means no I/O data, never idle (an idle hour is a listed 0).
	IOOps   []float64
	IOBytes []float64
	// IOWindowHours is the length in hours of the metric window the series covers. The
	// service sets it from the sync's metric window; the Standard estimate prices every
	// unobserved hour at the tier cap.
	IOWindowHours int

	// CostAmounts / CostCurrencies are the raw per-:CostLine amounts the store read
	// returns; the service sums them through model.Money (currency-checked, fail-loud)
	// into Cost / CostCurrency before the decision runs.
	CostAmounts    []float64
	CostCurrencies []string
	Cost           float64
	CostCurrency   string // the billed currency of the cost lines (the estate's)
	// ReservationLines counts the disk's actual reservation lines in the period. A
	// covered disk gets no re-tier finding (SkipReservationCovered).
	ReservationLines int

	// tierDerived records that DiskTier was DERIVED from size (ARG reported
	// properties.tier=null) rather than read from an explicit override. Set by
	// newRightsizeBasis after EffectiveDiskTier; surfaced as detail.tier_derived_from_size.
	tierDerived bool
}

// RightsizeThresholds carries the two IOPS-consumed-P99 ceilings the decision uses.
// IOPSPct is the general over-provisioned ceiling applied to ALL disks; CacheIOPSPct
// is the stricter ceiling a ReadOnly-cached disk must additionally clear before a
// Premium SSD v2 target is priced (v2 has no host caching, so a cached disk's
// observed consumed% understates its true uncached load — demand higher confidence
// it is idle). Kept as a struct, not two adjacent float64 params, so the two percents
// cannot be swapped on this money path.
type RightsizeThresholds struct {
	IOPSPct      float64
	CacheIOPSPct float64
}

// readOnlyV2Caveat is appended to the guidance of a v2 finding on a ReadOnly-cached
// disk: v2 has no host caching, so the human owns verifying the uncached read load.
const readOnlyV2Caveat = "; currently uses ReadOnly host caching; Premium SSD v2 has none — verify the uncached read load before migrating"

// rightsizeBasis is what every disk detector derives before pricing a target: the
// candidate with its effective tier, the current v1 monthly USD, and the observed peak.
type rightsizeBasis struct {
	c          DiskRightsizeCandidate
	currentUSD float64
	peakIOPS   int64
	peakMBps   int64
}

// RetierSkipReason returns the skip reason code for a disk the re-tier check does not
// evaluate, or "" when it evaluates it. It reads neither price sheets nor cost, so the
// service calls it before summing the disk's cost lines and fetches a region's sheets
// only for a disk the detector can price. The first matching reason wins, in this order:
//   - SkipOSDisk: LUN < 0 (OS disks have no metric either, so this comes first);
//   - SkipNoMetric: no :DiskMetric from this run;
//   - SkipNotPremiumV1: not Premium SSD v1;
//   - SkipNoRegion: no location to price in;
//   - SkipBursting: bursting enabled (v2 has none, and a v1→v1 downsize can cross the
//     512 GiB bursting boundary);
//   - SkipHostCache: ReadWrite host caching (write-back: the load after the cache is
//     unknown);
//   - SkipNoTier: no tier derivable from its size;
//   - SkipUnknownIOPS: unknown provisioned IOPS (ARG omitted diskIOPSReadWrite), so the
//     observed need (consumed% · provisioned) cannot be derived; never laundered into
//     "idle";
//   - SkipReservationCovered: a reservation line in the period (re-tiering would strand
//     the reservation).
//
// The caller then sums the cost and skips a disk whose cost is 0 or less as SkipNoCost
// (RetierCostSkip): a 0-savings finding is noise. That check comes after
// SkipReservationCovered because covered usage bills 0.
func RetierSkipReason(c DiskRightsizeCandidate) string {
	switch {
	case c.LUN < 0:
		return SkipOSDisk
	case !c.HasMetric:
		return SkipNoMetric
	case !IsPremiumV1(c.SKUName):
		return SkipNotPremiumV1
	case c.Region == "":
		return SkipNoRegion
	case c.BurstingEnabled:
		return SkipBursting
	case strings.EqualFold(c.Caching, "ReadWrite"):
		return SkipHostCache
	}
	if _, _, ok := EffectiveDiskTier(c.SizeGiB, c.DiskTier); !ok {
		return SkipNoTier // unknown size (<=0) or larger than P80 with no explicit tier.
	}
	switch {
	case c.ProvisionedIOPS <= 0:
		return SkipUnknownIOPS
	case c.ReservationLines > 0:
		return SkipReservationCovered
	}
	return ""
}

// RetierCostSkip returns SkipNoCost when the disk's summed cost (Cost) is 0 or less,
// else "". It runs after RetierSkipReason.
func RetierCostSkip(c DiskRightsizeCandidate) string {
	if c.Cost <= 0 {
		return SkipNoCost
	}
	return ""
}

// RetierOverProvisioned reports whether an evaluated disk is over-provisioned: its P99
// IOPS consumed is below thr.IOPSPct. A disk that is not has nothing to re-tier (it
// passes the check).
func RetierOverProvisioned(c DiskRightsizeCandidate, thr RightsizeThresholds) bool {
	return c.IOPSConsumedP99 < thr.IOPSPct
}

// newRightsizeBasis prices the current tier of a disk that passed RetierSkipReason and
// RetierCostSkip. A non-empty skip (SkipNoRetailPrice: the current tier is priced at 0)
// means the disk is not evaluated.
func newRightsizeBasis(c DiskRightsizeCandidate, v1 PremiumV1PriceSheet) (rightsizeBasis, string, error) {
	// ARG reports properties.tier=null for a Premium-v1 disk running at its size-default
	// tier; derive the effective tier from size so the disk is still evaluated. c is a value
	// copy, so overwriting c.DiskTier flows into every downstream read (tierSKUKey,
	// CurrentTier). RetierSkipReason has already checked that a tier is derivable.
	c.DiskTier, c.tierDerived, _ = EffectiveDiskTier(c.SizeGiB, c.DiskTier)

	current, err := v1.TierMonthlyCostUSD(tierSKUKey(c.DiskTier, c.SKUName))
	if err != nil {
		return rightsizeBasis{}, "", err // missing current price — fail loud (a silent skip hides a real disk).
	}
	if current.Amount() <= 0 {
		return rightsizeBasis{}, SkipNoRetailPrice, nil
	}

	// Observed peak need: consumed% · provisioned, rounded up (cover the peak).
	return rightsizeBasis{
		c:          c,
		currentUSD: current.Amount(),
		peakIOPS:   int64(math.Ceil(c.IOPSConsumedP99 / 100 * float64(c.ProvisionedIOPS))),
		peakMBps:   int64(math.Ceil(c.BWConsumedP95 / 100 * float64(c.ProvisionedMBps))),
	}, "", nil
}

// v2Eligible is the v2 cache gate. v2 has no host caching, so a cached disk's observed
// consumed% can understate its true uncached load. ReadOnly masks reads only — writes
// always hit the disk — so a ReadOnly disk below the stricter cache threshold is a real
// candidate; ReadWrite (write-back can mask sustained writes too) is skipped until
// cache-hit metrics exist. None/"" is unchanged.
func v2Eligible(c DiskRightsizeCandidate, thr RightsizeThresholds) bool {
	switch {
	case strings.EqualFold(c.Caching, "ReadWrite"):
		return false
	case strings.EqualFold(c.Caching, "ReadOnly"):
		return c.IOPSConsumedP99 < thr.CacheIOPSPct
	default:
		return true
	}
}

// v2MonthlyCostUSD sizes the v2 target at the observed need, clamped to the v2 free
// baseline. For a ReadOnly disk it first FLOORS to the current provisioned spec: the
// consumed% that gated the disk in is the very number v2 can't be trusted to serve
// uncached, so v2 is priced at matched (uncached-equivalent) performance — savings come
// only from v2's cheaper capacity/IOPS pricing at the SAME performance, never a shrink
// we can't justify.
func (b rightsizeBasis) v2MonthlyCostUSD(v2 PremiumV2Rates) (Money, error) {
	iops, mbps := b.v2Size()
	return v2.MonthlyCostUSD(float64(b.c.SizeGiB), iops, mbps)
}

// v2Size is the provisioned IOPS and MB/s v2MonthlyCostUSD prices.
func (b rightsizeBasis) v2Size() (iops, mbps float64) {
	iops = float64(b.peakIOPS)
	mbps = float64(b.peakMBps)
	if strings.EqualFold(b.c.Caching, "ReadOnly") {
		iops = math.Max(iops, float64(b.c.ProvisionedIOPS))
		mbps = math.Max(mbps, float64(b.c.ProvisionedMBps))
	}
	return math.Max(iops, PremiumV2BaselineIOPS), math.Max(mbps, PremiumV2BaselineMBps)
}

// ratioSavings is the saving of moving to a cheaper target, via the currency-cancelling
// ratio cost · (1 − candidateUSD / currentUSD), constructed through Money in ccy, the
// billed currency of cost (fail-loud on a non-finite product). The USD/USD ratio is
// dimensionless, so the saving is correct in any billing currency. A negative fraction is
// clamped to 0.
func ratioSavings(cost, currentUSD, candidateUSD float64, ccy Currency) Money {
	fraction := 1 - candidateUSD/currentUSD
	if fraction < 0 {
		fraction = 0
	}
	return NewMoney(cost*fraction, ccy)
}

// EffectiveDiskTier returns the P-tier a Premium SSD v1 disk actually runs at: the raw
// properties.tier when Azure populated it (rawTier != "" → derived=false, pass-through),
// else the size-default tier — the smallest P-tier whose capacity >= size. Azure reports
// properties.tier=null for a disk running at its size-default performance tier (only an
// explicit override populates the field), so a null tier is derived from size, not skipped.
// ok=false when sizeGiB <= 0 (unknown size) or exceeds P80 (32767 GiB), i.e. no tier covers it.
func EffectiveDiskTier(sizeGiB int64, rawTier string) (name string, derived, ok bool) {
	if rawTier != "" {
		return rawTier, false, true
	}
	if sizeGiB <= 0 {
		// Guard REQUIRED: smallestCoveringTier(0,0,0) returns P1 (4 >= 0), wrong for a
		// missing size — an unknown size must not be laundered into a P1 tier.
		return "", false, false
	}
	t, found := smallestCoveringTier(sizeGiB, 0, 0)
	if !found {
		return "", false, false
	}
	return t.Name, true, true
}

// smallestCoveringTier returns the smallest P-tier whose size/IOPS/MBps all cover the
// requirement, scanning the ascending ladder. ok=false if none covers it.
func smallestCoveringTier(sizeGiB, iops, mbps int64) (PremiumV1Tier, bool) {
	for _, t := range premiumV1Tiers {
		if t.SizeGiB >= sizeGiB && t.IOPS >= iops && t.MBps >= mbps {
			return t, true
		}
	}
	return PremiumV1Tier{}, false
}

// IsPremiumV1 reports whether a sku.name is a Premium SSD v1 SKU (Premium_LRS / Premium_ZRS).
func IsPremiumV1(skuName string) bool {
	return strings.HasPrefix(strings.ToLower(skuName), "premium_")
}

// skuRedundancy returns the upper-cased redundancy suffix of a sku.name
// ("Premium_ZRS" → "ZRS"), defaulting to "LRS".
func skuRedundancy(skuName string) string {
	if i := strings.LastIndex(skuName, "_"); i >= 0 && i+1 < len(skuName) {
		return strings.ToUpper(skuName[i+1:])
	}
	return "LRS"
}

// tierSKUKey maps a tier + sku.name redundancy to the price-sheet key, e.g.
// ("P30", "Premium_LRS") → "P30 LRS", ("E10", "Premium_ZRS") → "E10 ZRS". The v1 sheet
// is keyed by the retail skuName ("P30 LRS"), the Standard sheet the same way.
func tierSKUKey(tier, skuName string) string {
	return tier + " " + skuRedundancy(skuName)
}
