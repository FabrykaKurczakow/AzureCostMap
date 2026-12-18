package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// stdSheet holds the westeurope Standard LRS prices of the tiers these tests reach, as
// captured in testdata/retail/standard_{ssd,hdd}_westeurope_usd.json, and the E4 / S4
// Disk Operations rates as Azure bills them.
func stdSheet() StandardDiskPriceSheet {
	return StandardDiskPriceSheet{
		Region: "westeurope",
		MonthlyUSD: map[string]float64{
			"E10 LRS": 9.6, "E15 LRS": 19.2, "E20 LRS": 38.4, "E30 LRS": 76.8, "E60 LRS": 614.4,
			"S10 LRS": 5.888, "S15 LRS": 11.328, "S20 LRS": 21.76, "S30 LRS": 40.96, "S60 LRS": 327.68,
			// Standard SSD ZRS, the same fixture.
			"E10 ZRS": 14.4, "E20 ZRS": 57.6, "E30 ZRS": 115.2,
		},
		SSDOpsUSDPer10K: 0.002,
		HDDOpsUSDPer10K: 0.0005,
	}
}

// flatSeries spreads totalOps / totalBytes evenly over hours observed hours.
func flatSeries(hours int, totalOps, totalBytes float64) (ops, bytes []float64) {
	for range hours {
		ops = append(ops, totalOps/float64(hours))
		bytes = append(bytes, totalBytes/float64(hours))
	}
	return ops, bytes
}

// retierDisk is a Premium_LRS data disk with no caching, metric present, a 72.31 cost
// and the production 14-day (336-hour) metric window.
func retierDisk(tier string, sizeGiB, iops, mbps int64, p99, bw95 float64) DiskRightsizeCandidate {
	return DiskRightsizeCandidate{
		ResourceID: "/subscriptions/s1/.../disks/d", Region: "westeurope",
		SKUName: "Premium_LRS", DiskTier: tier, SizeGiB: sizeGiB,
		ProvisionedIOPS: iops, ProvisionedMBps: mbps,
		Caching: "None", HasMetric: true, LUN: 0,
		IOPSConsumedP99: p99, BWConsumedP95: bw95,
		Cost: 72.31, CostCurrency: "EUR",
		IOWindowHours: 336,
	}
}

func withSeries(c DiskRightsizeCandidate, ops, bytes []float64) DiskRightsizeCandidate {
	c.IOOps, c.IOBytes = ops, bytes
	return c
}

// runRetier runs the detector with the default thresholds and decodes the single finding.
func runRetier(t *testing.T, c DiskRightsizeCandidate, v1 PremiumV1PriceSheet, v2 PremiumV2Rates, std StandardDiskPriceSheet) (Recommendation, retierDetail) {
	t.Helper()
	recs, _, err := RetierRecommendations(c, v1, v2, std, thr(40), "2026-11", "run-1")
	if err != nil {
		t.Fatalf("RetierRecommendations: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d findings, want 1: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Kind != KindDiskRetier || r.Key != RecommendationKey(KindDiskRetier, c.ResourceID) || r.Currency != c.CostCurrency {
		t.Fatalf("rec = %+v, want a disk-retier finding in the cost lines' %s keyed on the disk", r, c.CostCurrency)
	}
	var d retierDetail
	if err := json.Unmarshal([]byte(r.DetailJSON), &d); err != nil {
		t.Fatalf("decoding detail: %v", err)
	}
	if len(d.Candidates) != 4 {
		t.Fatalf("detail has %d candidates, want all 4: %s", len(d.Candidates), r.DetailJSON)
	}
	return r, d
}

func candidate(t *testing.T, d retierDetail, typ string) retierCandidate {
	t.Helper()
	for _, c := range d.Candidates {
		if c.Type == typ {
			return c
		}
	}
	t.Fatalf("no %s candidate in %+v", typ, d.Candidates)
	return retierCandidate{}
}

func round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }

// TestRetier_TenDiskOracle rebuilds the ten disks of a reference oracle and checks every
// candidate's tier and USD, the winner and the EUR saving at the oracle's precision.
//
// The reference recorded the hourly series only as min/p50/max and Σ bytes to 4
// significant figures, which cannot rebuild the 4th decimal. It recorded the exact
// estimated monthly transactions (tx/mo) for SSD and HDD instead, for this purpose.
// No hour hit a cap, so tx/mo = (Σops + Σbytes ÷ unit) × 730 ÷ 336 for both units: two equations that give
// Σops and Σbytes back. They are spread flat over 336 hours, which stays under every
// cap here as the real series did.
//
// The oracle's EUR savings column is not asserted: the cost it records (2 decimals)
// reproduces it on 8 of 10 disks only (disk-02 gives 49.15 for 49.14, disk-12 14.17
// for 14.18). The saving is checked against the ratio formula instead.
func TestRetier_TenDiskOracle(t *testing.T) {
	const hours = 336
	tests := []struct {
		disk                string
		tier                string // "" = derived from size
		sizeGiB, iops, mbps int64
		p99, bw95, cost     float64
		ssdTx, hddTx        float64
		v1, v2              float64
		ssdTier             string
		ssd                 float64
		hddTier             string
		hdd                 float64
		winType, winTier    string
	}{
		{"disk-01", "", 512, 2300, 150, 10, 0, 72.31, 48_003_684, 81_220_040, 80.54, 48.5888, "E20", 48.0007, "S20", 25.8210, retierStandardHDD, "S20"},
		{"disk-02", "", 512, 2300, 150, 9, 0, 72.31, 47_363_293, 80_817_046, 80.54, 48.5888, "E20", 47.8727, "S20", 25.8009, retierStandardHDD, "S20"},
		{"disk-03", "", 512, 2300, 150, 10, 0, 72.31, 48_050_184, 81_842_319, 80.54, 48.5888, "E20", 48.0100, "S20", 25.8521, retierStandardHDD, "S20"},
		{"disk-04", "", 512, 2300, 150, 10, 0, 72.31, 47_797_261, 80_938_662, 80.54, 48.5888, "E20", 47.9595, "S20", 25.8069, retierStandardHDD, "S20"},
		{"disk-05", "", 512, 2300, 150, 10, 0, 72.31, 47_839_385, 81_432_439, 80.54, 48.5888, "E20", 47.9679, "S20", 25.8316, retierStandardHDD, "S20"},
		{"disk-06", "", 511, 2300, 150, 33, 3, 72.31, 1_142_731_058, 1_536_552_445, 80.54, 48.4939, "E60", 842.9462, "S60", 404.5076, retierPremiumV2, ""},
		{"disk-11", "P15", 256, 1100, 125, 18, 0, 37.54, 13_444_178, 93_969_863, 41.8114, 24.2944, "E15", 21.8888, "S15", 16.0265, retierStandardHDD, "S15"},
		{"disk-12", "", 128, 500, 100, 0, 0, 19.46, 0, 0, 21.68, 12.1472, "E10", 9.6000, "S10", 5.8880, retierStandardHDD, "S10"},
		{"disk-13", "", 511, 2300, 150, 0, 0, 72.31, 54, 69, 80.54, 48.4939, "E20", 38.4000, "S20", 21.7600, retierStandardHDD, "S20"},
		{"disk-14", "", 128, 500, 100, 8, 0, 19.73, 71_803_274, 155_160_811, 21.68, 12.1472, "E10", 23.9607, "S10", 13.6460, retierPremiumV2, ""},
	}
	for _, tt := range tests {
		t.Run(tt.disk, func(t *testing.T) {
			scale := float64(HoursPerMonth) / hours
			ssdPerHourUnits, hddPerHourUnits := tt.ssdTx/scale, tt.hddTx/scale
			totalBytes := (hddPerHourUnits - ssdPerHourUnits) / (1.0/StandardHDDTxUnitBytes - 1.0/StandardSSDTxUnitBytes)
			totalOps := ssdPerHourUnits - totalBytes/StandardSSDTxUnitBytes
			if totalOps < 0 || totalBytes < 0 {
				t.Fatalf("oracle inputs inconsistent: Σops %v, Σbytes %v", totalOps, totalBytes)
			}
			ops, bytes := flatSeries(hours, totalOps, totalBytes)
			c := withSeries(retierDisk(tt.tier, tt.sizeGiB, tt.iops, tt.mbps, tt.p99, tt.bw95), ops, bytes)
			c.Cost = tt.cost

			r, d := runRetier(t, c, v1Sheet(), realV2Rates(), stdSheet())

			if got := round4(candidate(t, d, retierPremiumV1).MonthlyUSD); got != tt.v1 {
				t.Errorf("v1 = %v, want %v", got, tt.v1)
			}
			if got := round4(candidate(t, d, retierPremiumV2).MonthlyUSD); got != tt.v2 {
				t.Errorf("v2 = %v, want %v", got, tt.v2)
			}
			for _, want := range []struct {
				typ, tier string
				usd, tx   float64
			}{{retierStandardSSD, tt.ssdTier, tt.ssd, tt.ssdTx}, {retierStandardHDD, tt.hddTier, tt.hdd, tt.hddTx}} {
				got := candidate(t, d, want.typ)
				if got.Tier != want.tier || round4(got.MonthlyUSD) != want.usd {
					t.Errorf("%s = %s %v, want %s %v", want.typ, got.Tier, round4(got.MonthlyUSD), want.tier, want.usd)
				}
				if got.Transactions == nil || math.Round(got.Transactions.PerMonth) != want.tx || got.Transactions.CappedHours != 0 {
					t.Errorf("%s transactions = %+v, want %v per month, none capped", want.typ, got.Transactions, want.tx)
				}
			}
			if d.TargetType != tt.winType || d.TargetTier != tt.winTier {
				t.Errorf("winner = %s %q, want %s %q", d.TargetType, d.TargetTier, tt.winType, tt.winTier)
			}
			if round4(d.CurrentMonthlyUSD) != tt.v1 {
				t.Errorf("current = %v, want %v", d.CurrentMonthlyUSD, tt.v1)
			}
			if want := ratioSavings(tt.cost, d.CurrentMonthlyUSD, d.CandidateMonthlyUSD, testEUR).Amount(); r.Savings != want {
				t.Errorf("savings = %v, want the ratio %v", r.Savings, want)
			}
			if r.Currency != c.CostCurrency {
				t.Errorf("currency = %q, want the cost lines' %q", r.Currency, c.CostCurrency)
			}
		})
	}
}

// TestRetier_EachCandidateWins shows each target class winning on its own workload.
func TestRetier_EachCandidateWins(t *testing.T) {
	heavyOps, heavyBytes := flatSeries(336, 336*500_000, 336*5e10) // caps E15 and S15 every hour
	bytesOps, bytesBytes := flatSeries(336, 0, 336*1e10)           // cheap per SSD unit, dear per HDD unit
	idleOps, idleBytes := flatSeries(336, 0, 0)

	overTierRO := retierDisk("P30", 200, 5000, 200, 10, 5)
	overTierRO.Caching = "ReadOnly" // 10% ≥ the 5% cache gate: v2 is skipped
	p10RO := retierDisk("", 128, 500, 100, 5, 0)
	p10RO.Caching = "ReadOnly" // 5% is not below the 5% gate

	tests := []struct {
		name     string
		c        DiskRightsizeCandidate
		winType  string
		winTier  string
		guidance string
	}{
		{"v1 when Standard transactions are dear and v2 is cache-gated", withSeries(overTierRO, heavyOps, heavyBytes), retierPremiumV1, "P15", "smaller Premium SSD v1 tier"},
		{"v2 for an idle P30 with no I/O series", retierDisk("P30", 1024, 5000, 200, 0, 0), retierPremiumV2, "", "Premium SSD v2"},
		{"Standard SSD for large I/Os", withSeries(p10RO, bytesOps, bytesBytes), retierStandardSSD, "E10", "Standard SSD E10"},
		{"Standard HDD for an idle disk", withSeries(retierDisk("", 128, 500, 100, 0, 0), idleOps, idleBytes), retierStandardHDD, "S10", "Standard HDD S10"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, d := runRetier(t, tt.c, v1Sheet(), realV2Rates(), stdSheet())
			if d.TargetType != tt.winType || d.TargetTier != tt.winTier {
				t.Fatalf("winner = %s %q, want %s %q: %s", d.TargetType, d.TargetTier, tt.winType, tt.winTier, r.DetailJSON)
			}
			if !strings.Contains(d.Guidance, tt.guidance) {
				t.Errorf("guidance %q does not mention %q", d.Guidance, tt.guidance)
			}
			hddCaveat := strings.Contains(d.Guidance, "Standard HDD: reads up to 20 ms; not suited to transactional databases — verify the workload")
			if hddCaveat != (tt.winType == retierStandardHDD) {
				t.Errorf("HDD latency caveat present = %v, want %v: %q", hddCaveat, tt.winType == retierStandardHDD, d.Guidance)
			}
			if d.CandidateMonthlyUSD >= d.CurrentMonthlyUSD || r.Savings <= 0 {
				t.Errorf("winner %v not below current %v, or savings %v not positive", d.CandidateMonthlyUSD, d.CurrentMonthlyUSD, r.Savings)
			}
			want := ratioSavings(tt.c.Cost, d.CurrentMonthlyUSD, d.CandidateMonthlyUSD, testEUR).Amount()
			if r.Savings != want {
				t.Errorf("savings = %v, want the ratio %v", r.Savings, want)
			}
		})
	}
}

// TestRetier_Ties: equal prices go to the higher class, v1 > v2 > SSD > HDD.
func TestRetier_Ties(t *testing.T) {
	idleOps, idleBytes := flatSeries(336, 0, 0)
	v2For := func(sizeGiB float64) float64 {
		m, err := realV2Rates().MonthlyCostUSD(sizeGiB, PremiumV2BaselineIOPS, PremiumV2BaselineMBps)
		if err != nil {
			t.Fatalf("pricing v2: %v", err)
		}
		return m.Amount()
	}

	// v1 = v2: a 100 GiB disk on a P30 drops to P10, priced at exactly the v2 figure.
	v1Tie := v1Sheet()
	v1Tie.MonthlyUSD["P10 LRS"] = v2For(100)
	// v2 = SSD: E10 priced at exactly the 128 GiB v2 figure, HDD out of the running.
	v2Tie := stdSheet()
	v2Tie.MonthlyUSD["E10 LRS"] = v2For(128)
	v2Tie.MonthlyUSD["S10 LRS"] = 50
	// SSD = HDD: E10 and S10 at one price, below v2.
	ssdTie := stdSheet()
	ssdTie.MonthlyUSD["E10 LRS"] = 5.888

	tests := []struct {
		name    string
		c       DiskRightsizeCandidate
		v1      PremiumV1PriceSheet
		std     StandardDiskPriceSheet
		winType string
	}{
		{"v1 = v2 goes to v1", retierDisk("P30", 100, 5000, 200, 0, 0), v1Tie, stdSheet(), retierPremiumV1},
		{"v2 = SSD goes to v2", withSeries(retierDisk("", 128, 500, 100, 0, 0), idleOps, idleBytes), v1Sheet(), v2Tie, retierPremiumV2},
		{"SSD = HDD goes to SSD", withSeries(retierDisk("", 128, 500, 100, 0, 0), idleOps, idleBytes), v1Sheet(), ssdTie, retierStandardSSD},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, d := runRetier(t, tt.c, tt.v1, realV2Rates(), tt.std)
			if d.TargetType != tt.winType {
				t.Fatalf("winner = %s, want %s: %+v", d.TargetType, tt.winType, d.Candidates)
			}
		})
	}
}

func TestRetier_ReadWriteSkipsEveryTarget(t *testing.T) {
	idleOps, idleBytes := flatSeries(336, 0, 0)
	c := withSeries(retierDisk("", 128, 500, 100, 0, 0), idleOps, idleBytes) // HDD would win
	c.Caching = "ReadWrite"
	recs, skip, err := RetierRecommendations(c, v1Sheet(), realV2Rates(), stdSheet(), thr(40), "2026-11", "run-1")
	if err != nil {
		t.Fatalf("RetierRecommendations: %v", err)
	}
	if len(recs) != 0 || skip != SkipHostCache {
		t.Fatalf("a ReadWrite-cached disk must get no finding and skip %q; got %+v, skip %q", SkipHostCache, recs, skip)
	}
}

// TestRetier_ReadOnlyV2Floor: a ReadOnly disk below the cache gate prices v2 at its
// provisioned spec, not at the observed peak, and carries the cache caveat.
func TestRetier_ReadOnlyV2Floor(t *testing.T) {
	c := retierDisk("P30", 1024, 5000, 200, 0, 0)
	c.Caching = "ReadOnly"
	_, d := runRetier(t, c, v1Sheet(), realV2Rates(), stdSheet())

	floored, err := realV2Rates().MonthlyCostUSD(1024, 5000, 200)
	if err != nil {
		t.Fatalf("pricing floored v2: %v", err)
	}
	v2 := candidate(t, d, retierPremiumV2)
	if d.TargetType != retierPremiumV2 || v2.MonthlyUSD != floored.Amount() || v2.V2IOPS != 5000 || v2.V2MBps != 200 {
		t.Fatalf("v2 = %+v (winner %s), want the 5000 IOPS / 200 MB/s floor at %v", v2, d.TargetType, floored.Amount())
	}
	if d.HostCaching != "ReadOnly" || !strings.Contains(d.Guidance, "verify the uncached read load") {
		t.Errorf("ReadOnly caveat missing: host_caching %q, guidance %q", d.HostCaching, d.Guidance)
	}
}

// TestRetier_ReadOnlyNoTargetFrom4TiB: 120 MB/s needs E60 / S60 (8 TiB), which cannot
// keep a ReadOnly source's host cache; the same disk uncached prices them.
func TestRetier_ReadOnlyNoTargetFrom4TiB(t *testing.T) {
	ops, bytes := flatSeries(336, 0, 0)
	for _, tt := range []struct {
		caching string
		skipped string
	}{{"ReadOnly", "no host cache ≥ 4 TiB"}, {"None", ""}} {
		t.Run(tt.caching, func(t *testing.T) {
			c := withSeries(retierDisk("P30", 1024, 5000, 200, 1, 60), ops, bytes)
			c.Caching = tt.caching
			_, d := runRetier(t, c, v1Sheet(), realV2Rates(), stdSheet())
			for typ, tier := range map[string]string{retierStandardSSD: "E60", retierStandardHDD: "S60"} {
				got := candidate(t, d, typ)
				if got.Tier != tier || got.Skipped != tt.skipped || (tt.skipped == "") != (got.MonthlyUSD > 0) {
					t.Errorf("%s = %+v, want tier %s skipped %q", typ, got, tier, tt.skipped)
				}
			}
		})
	}
}

// TestRetier_StandardRuledOutByIOPSOrMBps: base IOPS and base MB/s each push the
// Standard tier above the size-only choice, and the SSD and HDD limits differ.
func TestRetier_StandardRuledOutByIOPSOrMBps(t *testing.T) {
	ops, bytes := flatSeries(336, 0, 0)
	tests := []struct {
		name             string
		c                DiskRightsizeCandidate
		ssdTier, hddTier string
	}{
		{"759 IOPS exceeds 500 below E60 / S60", retierDisk("", 511, 2300, 150, 33, 0), "E60", "S60"},
		{"120 MB/s exceeds 100 / 60", retierDisk("P30", 1024, 5000, 200, 1, 60), "E60", "S60"},
		{"70 MB/s fits E30 but exceeds 60 below S60", retierDisk("P30", 1024, 5000, 200, 1, 35), "E30", "S60"},
		{"size alone", retierDisk("P30", 1024, 5000, 200, 1, 1), "E30", "S30"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, d := runRetier(t, withSeries(tt.c, ops, bytes), v1Sheet(), realV2Rates(), stdSheet())
			if got := candidate(t, d, retierStandardSSD).Tier; got != tt.ssdTier {
				t.Errorf("SSD tier = %s, want %s", got, tt.ssdTier)
			}
			if got := candidate(t, d, retierStandardHDD).Tier; got != tt.hddTier {
				t.Errorf("HDD tier = %s, want %s", got, tt.hddTier)
			}
		})
	}
}

// TestRetier_CapBitesPerHour: five hours at 1,000,000 ops exceed the E10 cap (294,400)
// but not the S10 cap (1,600,000). The cap applies per hour, so SSD bills
// 5 × 294,400 + 5 × 100,000 over 10 observed hours; a cap on the 10-hour total would
// give 2,944,000. The window is the 10 observed hours, so none is unobserved, and
// 730 ÷ 10 scales both to a month. One uncapped hour also moves 1,000 × 256 KiB, which
// is 1,000 SSD transactions and 16,000 HDD ones: this pins both transaction units.
func TestRetier_CapBitesPerHour(t *testing.T) {
	ops := []float64{1e6, 1e5, 1e6, 1e5, 1e6, 1e5, 1e6, 1e5, 1e6, 1e5}
	bytes := make([]float64, len(ops))
	bytes[1] = 1_000 * 256 * 1024
	c := withSeries(retierDisk("", 128, 500, 100, 0, 0), ops, bytes)
	c.IOWindowHours = len(ops)
	_, d := runRetier(t, c, v1Sheet(), realV2Rates(), stdSheet())

	const ssdPerMonth = (5*294_400 + 5*100_000 + 1_000) * 73
	const hddPerMonth = (5_500_000 + 16_000) * 73
	ssd := candidate(t, d, retierStandardSSD).Transactions
	if ssd == nil || ssd.HoursObserved != 10 || ssd.CappedHours != 5 || ssd.PerMonth != ssdPerMonth {
		t.Errorf("SSD transactions = %+v, want 10 hours, 5 capped, %v per month", ssd, ssdPerMonth)
	}
	hdd := candidate(t, d, retierStandardHDD).Transactions
	if hdd == nil || hdd.CappedHours != 0 || hdd.PerMonth != hddPerMonth {
		t.Errorf("HDD transactions = %+v, want none capped, %v per month", hdd, hddPerMonth)
	}
	if got, want := candidate(t, d, retierStandardSSD).MonthlyUSD, NewMoney(9.6+ssdPerMonth/1e4*0.002, USD).Amount(); got != want {
		t.Errorf("SSD USD = %v, want %v", got, want)
	}
	if got, want := candidate(t, d, retierStandardHDD).MonthlyUSD, NewMoney(5.888+hddPerMonth/1e4*0.0005, USD).Amount(); got != want {
		t.Errorf("HDD USD = %v, want %v", got, want)
	}
}

// TestRetier_NoIOSeriesSkipsStandard: no hourly series skips both Standard targets and
// still prices v1 and v2.
func TestRetier_NoIOSeriesSkipsStandard(t *testing.T) {
	_, d := runRetier(t, retierDisk("", 512, 2300, 150, 0, 0), v1Sheet(), realV2Rates(), stdSheet())
	for _, typ := range []string{retierStandardSSD, retierStandardHDD} {
		if got := candidate(t, d, typ); got.Skipped != "no I/O data" || got.MonthlyUSD != 0 || got.Transactions != nil {
			t.Errorf("%s = %+v, want skipped: no I/O data", typ, got)
		}
	}
	if v1 := candidate(t, d, retierPremiumV1); v1.Tier != "P20" || v1.MonthlyUSD != 80.54 {
		t.Errorf("v1 = %+v, want P20 80.54", v1)
	}
	if v2 := candidate(t, d, retierPremiumV2); round4(v2.MonthlyUSD) != 48.5888 {
		t.Errorf("v2 = %+v, want 48.5888", v2)
	}
	if d.TargetType != retierPremiumV2 {
		t.Errorf("winner = %s, want v2", d.TargetType)
	}
	if d.CurrentTier != "P20" || !d.TierDerivedFromSize {
		t.Errorf("current tier = %q derived %v, want P20 derived from the 512 GiB size", d.CurrentTier, d.TierDerivedFromSize)
	}
}

// TestRetier_ZRSSourceMatchesRedundancy pins that a source is compared only against
// targets of the same redundancy (ZRS to ZRS, LRS to LRS). A Premium_ZRS source is priced against v1 ZRS and
// Standard SSD ZRS at the ZRS hourly cap; v2 and Standard HDD are skipped as having no
// ZRS offering, ahead of any other reason. Prices are the westeurope fixtures'
// "<Tier> ZRS Disk" rows.
func TestRetier_ZRSSourceMatchesRedundancy(t *testing.T) {
	zrsV1 := v1Sheet()
	for k, v := range map[string]float64{"P30 ZRS": 222.99, "P20 ZRS": 120.79, "P15 ZRS": 62.716, "P10 ZRS": 32.519} {
		zrsV1.MonthlyUSD[k] = v
	}
	zrs := func(c DiskRightsizeCandidate) DiskRightsizeCandidate {
		c.SKUName = "Premium_ZRS"
		return c
	}
	noZRS := func(t *testing.T, d retierDetail) {
		t.Helper()
		for _, typ := range []string{retierPremiumV2, retierStandardHDD} {
			if got := candidate(t, d, typ); got.Skipped != "no ZRS offering" || got.MonthlyUSD != 0 {
				t.Errorf("%s = %+v, want skipped: no ZRS offering", typ, got)
			}
		}
	}
	idleOps, idleBytes := flatSeries(336, 0, 0)

	t.Run("idle P20: Standard SSD ZRS wins where LRS goes to HDD", func(t *testing.T) {
		disk := withSeries(retierDisk("", 512, 2300, 150, 0, 0), idleOps, idleBytes)
		_, lrs := runRetier(t, disk, zrsV1, realV2Rates(), stdSheet())
		if lrs.TargetType != retierStandardHDD {
			t.Fatalf("LRS control winner = %s, want standard-hdd", lrs.TargetType)
		}

		_, d := runRetier(t, zrs(disk), zrsV1, realV2Rates(), stdSheet())
		noZRS(t, d)
		if v1 := candidate(t, d, retierPremiumV1); v1.Tier != "P20" || v1.MonthlyUSD != 120.79 {
			t.Errorf("v1 = %+v, want P20 at the ZRS price 120.79", v1)
		}
		ssd := candidate(t, d, retierStandardSSD)
		if ssd.Tier != "E20" || ssd.BaseMonthlyUSD != 57.6 || ssd.MonthlyUSD != 57.6 {
			t.Errorf("SSD = %+v, want E20 at the ZRS price 57.6", ssd)
		}
		if d.CurrentMonthlyUSD != 120.79 || d.TargetType != retierStandardSSD || d.TargetTier != "E20" {
			t.Errorf("current %v, winner %s %s; want 120.79 and standard-ssd E20", d.CurrentMonthlyUSD, d.TargetType, d.TargetTier)
		}
		if !strings.Contains(d.Guidance, "Standard SSD E20 ZRS") {
			t.Errorf("guidance %q does not name the ZRS target", d.Guidance)
		}
	})

	t.Run("no series: v2 and HDD say no ZRS offering, SSD no I/O data, v1 wins", func(t *testing.T) {
		c := zrs(retierDisk("P30", 200, 5000, 200, 10, 5))
		c.Caching = "ReadOnly" // 10% would trip the v2 cache gate; the ZRS reason comes first
		_, d := runRetier(t, c, zrsV1, realV2Rates(), stdSheet())
		noZRS(t, d)
		if got := candidate(t, d, retierStandardSSD); got.Skipped != "no I/O data" {
			t.Errorf("SSD = %+v, want skipped: no I/O data", got)
		}
		if d.TargetType != retierPremiumV1 || d.TargetTier != "P15" || d.CandidateMonthlyUSD != 62.716 {
			t.Errorf("winner = %s %s %v, want v1 P15 at the ZRS price 62.716", d.TargetType, d.TargetTier, d.CandidateMonthlyUSD)
		}
	})

	t.Run("the ZRS hourly cap applies, not the LRS one", func(t *testing.T) {
		ops := make([]float64, 336)
		ops[0] = 1e6 // above both E10 caps: LRS 294,400, ZRS 428,000
		_, d := runRetier(t, zrs(withSeries(retierDisk("", 128, 500, 100, 0, 0), ops, make([]float64, 336))), zrsV1, realV2Rates(), stdSheet())
		tx := candidate(t, d, retierStandardSSD).Transactions
		if want := 428_000.0 * HoursPerMonth / 336; tx == nil || tx.CappedHours != 1 || tx.PerMonth != want {
			t.Errorf("SSD transactions = %+v, want 1 capped hour and %v per month at the ZRS cap", tx, want)
		}
		if d.TargetType != retierStandardSSD {
			t.Errorf("winner = %s, want standard-ssd", d.TargetType)
		}
	})

	t.Run("a ZRS tier the region does not sell skips Standard SSD, not the sync", func(t *testing.T) {
		// 200 GiB needs E15; stdSheet has no "E15 ZRS". An LRS miss stays fatal (FailsLoud).
		_, d := runRetier(t, zrs(withSeries(retierDisk("P30", 200, 5000, 200, 0, 0), idleOps, idleBytes)), zrsV1, realV2Rates(), stdSheet())
		noZRS(t, d)
		if got := candidate(t, d, retierStandardSSD); got.Tier != "E15" || got.Skipped != "no retail price for the tier" || got.MonthlyUSD != 0 || got.Transactions != nil {
			t.Errorf("SSD = %+v, want E15 skipped: no retail price for the tier", got)
		}
		if d.TargetType != retierPremiumV1 || d.TargetTier != "P15" {
			t.Errorf("winner = %s %s, want v1 P15", d.TargetType, d.TargetTier)
		}
	})
}

// TestRetier_SparseSeriesPricesUnobservedHoursAtCap: three idle observed hours in the
// 336-hour window. The other 333 are priced at the tier cap, so neither Standard target
// wins on near-zero data and v2 does; under the old 730 ÷ hours-observed scaling the
// idle hours alone would have made Standard HDD the winner.
func TestRetier_SparseSeriesPricesUnobservedHoursAtCap(t *testing.T) {
	ops, bytes := flatSeries(3, 0, 0)
	r, d := runRetier(t, withSeries(retierDisk("", 512, 2300, 150, 0, 0), ops, bytes), v1Sheet(), realV2Rates(), stdSheet())

	for _, tc := range []struct {
		typ string
		cap float64
	}{{retierStandardSSD, 1_004_000}, {retierStandardHDD, 5_700_000}} { // E20 / S20 LRS caps
		tx := candidate(t, d, tc.typ).Transactions
		if want := (0 + 333*tc.cap) * HoursPerMonth / 336; tx == nil || tx.HoursObserved != 3 || tx.UnobservedHours != 333 || tx.CappedHours != 0 || tx.PerMonth != want {
			t.Errorf("%s transactions = %+v, want 3 observed, 333 unobserved at the cap, %v per month", tc.typ, tx, want)
		}
	}
	if d.TargetType != retierPremiumV2 {
		t.Errorf("winner = %s, want premium-ssd-v2", d.TargetType)
	}
	if !strings.Contains(r.DetailJSON, `"unobserved_hours":333`) {
		t.Errorf("detail_json does not record unobserved_hours: %s", r.DetailJSON)
	}
}

func TestRetier_NoFindingWhenNothingCheaper(t *testing.T) {
	expensiveV2 := realV2Rates()
	expensiveV2.CapacityUSDPerGiBHour = 1
	recs, skip, err := RetierRecommendations(retierDisk("", 512, 2300, 150, 0, 0), v1Sheet(), expensiveV2, stdSheet(), thr(40), "2026-11", "run-1")
	if err != nil {
		t.Fatalf("RetierRecommendations: %v", err)
	}
	// Evaluated with no cheaper target: no finding and no skip (it passes the check).
	if len(recs) != 0 || skip != "" {
		t.Fatalf("v1 at the current tier, v2 dearer and no Standard data: want no finding and no skip, got %+v, skip %q", recs, skip)
	}
}

func TestRetier_Exclusions(t *testing.T) {
	ops, bytes := flatSeries(336, 0, 0)
	base := withSeries(retierDisk("", 128, 500, 100, 0, 0), ops, bytes)
	for _, tc := range []struct {
		name     string
		mutate   func(c *DiskRightsizeCandidate)
		wantSkip string // "" = evaluated and passed, not skipped
	}{
		{"OS disk", func(c *DiskRightsizeCandidate) { c.LUN = -1 }, SkipOSDisk},
		{"no metric", func(c *DiskRightsizeCandidate) { c.HasMetric = false }, SkipNoMetric},
		{"bursting", func(c *DiskRightsizeCandidate) { c.BurstingEnabled = true }, SkipBursting},
		{"not premium v1", func(c *DiskRightsizeCandidate) { c.SKUName = "StandardSSD_LRS" }, SkipNotPremiumV1},
		{"no region", func(c *DiskRightsizeCandidate) { c.Region = "" }, SkipNoRegion},
		{"unknown provisioned IOPS", func(c *DiskRightsizeCandidate) { c.ProvisionedIOPS = 0 }, SkipUnknownIOPS},
		{"reservation-covered", func(c *DiskRightsizeCandidate) { c.ReservationLines = 1 }, SkipReservationCovered},
		{"zero cost", func(c *DiskRightsizeCandidate) { c.Cost = 0 }, SkipNoCost},
		{"P99 at the threshold", func(c *DiskRightsizeCandidate) { c.IOPSConsumedP99 = 40 }, ""},
		{"unknown size, no tier", func(c *DiskRightsizeCandidate) { c.SizeGiB = 0 }, SkipNoTier},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.mutate(&c)
			recs, skip, err := RetierRecommendations(c, v1Sheet(), realV2Rates(), stdSheet(), thr(40), "2026-11", "run-1")
			if err != nil || len(recs) != 0 || skip != tc.wantSkip {
				t.Fatalf("want excluded with skip %q, got %+v, skip %q, err %v", tc.wantSkip, recs, skip, err)
			}
		})
	}
}

// TestRetier_FailsLoud: a missing LRS Standard price, a zero transaction rate, uneven
// series or a metric window shorter than the series is an error, never a free Standard
// disk.
func TestRetier_FailsLoud(t *testing.T) {
	ops, bytes := flatSeries(336, 0, 0)
	disk := withSeries(retierDisk("", 128, 500, 100, 0, 0), ops, bytes)
	noS10 := stdSheet()
	delete(noS10.MonthlyUSD, "S10 LRS")
	noRate := stdSheet()
	noRate.SSDOpsUSDPer10K = 0
	uneven := disk
	uneven.IOBytes = bytes[1:]
	noWindow := disk
	noWindow.IOWindowHours = 0
	shortWindow := disk
	shortWindow.IOWindowHours = 335

	for _, tc := range []struct {
		name string
		c    DiskRightsizeCandidate
		std  StandardDiskPriceSheet
	}{
		{"missing LRS tier price", disk, noS10},
		{"zero transaction rate", disk, noRate},
		{"series lengths differ", uneven, stdSheet()},
		{"unset metric window", noWindow, stdSheet()},
		{"series longer than the window", shortWindow, stdSheet()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := RetierRecommendations(tc.c, v1Sheet(), realV2Rates(), tc.std, thr(40), "2026-11", "run-1"); err == nil {
				t.Fatal("want an error, got nil")
			}
		})
	}
}
