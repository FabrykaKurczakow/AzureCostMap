package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

type fakePricing struct {
	v1       model.PremiumV1PriceSheet
	v2       model.PremiumV2Rates
	std      *model.StandardDiskPriceSheet // nil: the Standard fetch errors
	stdCalls int
	regions  []string // every region any sheet was fetched for
	err      error
}

func (f *fakePricing) FetchPremiumV1PriceSheet(_ context.Context, region string) (model.PremiumV1PriceSheet, error) {
	f.regions = append(f.regions, region)
	return f.v1, f.err
}

func (f *fakePricing) FetchPremiumV2Rates(_ context.Context, region string) (model.PremiumV2Rates, error) {
	f.regions = append(f.regions, region)
	return f.v2, f.err
}

func (f *fakePricing) FetchStandardDiskPriceSheet(_ context.Context, region string) (model.StandardDiskPriceSheet, error) {
	f.regions = append(f.regions, region)
	f.stdCalls++
	if f.std == nil {
		return model.StandardDiskPriceSheet{}, errors.New("fakePricing: standard sheet not set")
	}
	return *f.std, f.err
}

// retierPricing is the west-europe v1/v2 sheet plus the Standard tiers the disk-retier
// tests reach.
func retierPricing() *fakePricing {
	p := westEuropePricing()
	p.std = &model.StandardDiskPriceSheet{
		Region:          "westeurope",
		MonthlyUSD:      map[string]float64{"E20 LRS": 38.4, "S20 LRS": 21.76, "E30 LRS": 76.8, "S30 LRS": 40.96},
		SSDOpsUSDPer10K: 0.002,
		HDDOpsUSDPer10K: 0.0005,
	}
	return p
}

func westEuropePricing() *fakePricing {
	return &fakePricing{
		v1: model.PremiumV1PriceSheet{Region: "westeurope", MonthlyUSD: map[string]float64{"P30 LRS": 148.68, "P20 LRS": 80.54}},
		v2: model.PremiumV2Rates{
			Region: "westeurope", CapacityUSDPerGiBHour: 0.00013, IOPSUSDPerHour: 0.000008,
			ThroughputUSDPerMBpsHour: 0.000065, FreeIOPS: model.PremiumV2BaselineIOPS, FreeMBps: model.PremiumV2BaselineMBps,
		},
	}
}

func p30Candidate() model.DiskRightsizeCandidate {
	return model.DiskRightsizeCandidate{
		ResourceID: "/subscriptions/s1/.../disks/idle-p30", Region: "westeurope",
		SKUName: "Premium_LRS", DiskTier: "P30", SizeGiB: 1024, ProvisionedIOPS: 5000, ProvisionedMBps: 200,
		Caching: "None", HasMetric: true, LUN: 0, IOPSConsumedP99: 0, BWConsumedP95: 0,
		CostAmounts: []float64{137.00}, CostCurrencies: []string{"EUR"},
	}
}

// TestRightsizeService_DetectRetier: an idle P20 with an hourly series goes to Standard
// HDD, an idle P30 with none to v2, and the Standard sheet is fetched once per region.
func TestRightsizeService_DetectRetier(t *testing.T) {
	idleP20 := p30Candidate()
	idleP20.ResourceID = "/subscriptions/s1/.../disks/idle-p20"
	idleP20.DiskTier, idleP20.SizeGiB, idleP20.ProvisionedIOPS, idleP20.ProvisionedMBps = "P20", 512, 2300, 150
	idleP20.IOOps, idleP20.IOBytes = make([]float64, 336), make([]float64, 336)
	st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{idleP20, p30Candidate()}}
	pricing := retierPricing()
	svc := NewRightsizeService(st, pricing, RightsizeConfig{IOWindowHours: 336}, zerolog.Nop())

	recs, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-11")
	if err != nil {
		t.Fatalf("DetectRetier: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d findings, want 2: %+v", len(recs), recs)
	}
	wantTarget := map[string]string{idleP20.ResourceID: `"target_type":"standard-hdd"`, p30Candidate().ResourceID: `"target_type":"premium-ssd-v2"`}
	for _, r := range recs {
		if r.Kind != model.KindDiskRetier || r.AsOfRun != "run-1" || r.Lookback != "2026-11" || r.Savings <= 0 || r.Currency != "EUR" {
			t.Errorf("rec = %+v, want a disk-retier EUR finding with savings", r)
		}
		if !strings.Contains(r.DetailJSON, wantTarget[r.TargetResourceID]) {
			t.Errorf("%s detail = %s, want %s", r.TargetResourceID, r.DetailJSON, wantTarget[r.TargetResourceID])
		}
	}
	if pricing.stdCalls != 1 {
		t.Errorf("standard sheet fetched %d times, want once per region", pricing.stdCalls)
	}
}

// TestRightsizeService_DetectRetierSkipsStandardOnlyRegion: a region whose
// only metric-bearing disk is Standard HDD is never priced, so a pricing source that
// fails for it cannot abort the sync; the Premium v1 region is priced as usual.
func TestRightsizeService_DetectRetierSkipsStandardOnlyRegion(t *testing.T) {
	standardOnly := p30Candidate()
	standardOnly.ResourceID = "/subscriptions/s1/.../disks/standard-hdd"
	standardOnly.Region, standardOnly.SKUName, standardOnly.DiskTier = "polandcentral", "Standard_LRS", "S10"
	st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{standardOnly, p30Candidate()}}
	pricing := retierPricing()
	svc := NewRightsizeService(st, pricing, RightsizeConfig{}, zerolog.Nop())

	recs, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-11")
	if err != nil {
		t.Fatalf("DetectRetier: %v", err)
	}
	for _, region := range pricing.regions {
		if region != "westeurope" {
			t.Errorf("fetched a price sheet for %q, which holds no Premium v1 candidate", region)
		}
	}
	if len(recs) != 1 || recs[0].TargetResourceID != p30Candidate().ResourceID {
		t.Errorf("recs = %+v, want only the Premium v1 disk's finding", recs)
	}
}

// TestRightsizeService_DetectRetierSkipsExcludedPremiumRegion: a region whose only
// Premium v1 disk is one the detector excludes triggers no fetch, so a pricing source
// that fails for every region cannot abort the sync.
func TestRightsizeService_DetectRetierSkipsExcludedPremiumRegion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(c *model.DiskRightsizeCandidate)
	}{
		{"ReadWrite-cached", func(c *model.DiskRightsizeCandidate) { c.Caching = "ReadWrite" }},
		{"zero cost", func(c *model.DiskRightsizeCandidate) { c.CostAmounts = []float64{0} }},
		{"P99 at the threshold", func(c *model.DiskRightsizeCandidate) { c.IOPSConsumedP99 = 40 }},
		{"OS disk", func(c *model.DiskRightsizeCandidate) { c.LUN = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := p30Candidate()
			tc.mutate(&c)
			st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{c}}
			pricing := retierPricing()
			pricing.err = errors.New("retail down")
			svc := NewRightsizeService(st, pricing, RightsizeConfig{IOWindowHours: 336}, zerolog.Nop())

			recs, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-11")
			if err != nil {
				t.Fatalf("DetectRetier: %v", err)
			}
			if len(recs) != 0 || len(pricing.regions) != 0 {
				t.Fatalf("an excluded disk must trigger no fetch; got recs %+v, fetches %v", recs, pricing.regions)
			}
		})
	}
}

// TestRightsizeService_CacheThresholdDefaultApplied proves the <= 0 sentinel fills the
// 5.0 default cache threshold (RightsizeConfig{} leaves both thresholds zero): a ReadOnly
// disk at 3% IOPS (below the 5 default) gets a v2 target, while the same disk at 10%
// (above 5, below the 40 general default) is cache-gated off v2, so the default is the
// load-bearing gate, not a config value.
func TestRightsizeService_CacheThresholdDefaultApplied(t *testing.T) {
	v2Target := func(consumed float64) bool {
		t.Helper()
		c := p30Candidate()
		c.Caching = "ReadOnly"
		c.IOPSConsumedP99 = consumed
		st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{c}}
		svc := NewRightsizeService(st, retierPricing(), RightsizeConfig{}, zerolog.Nop())
		recs, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
		if err != nil {
			t.Fatalf("DetectRetier: %v", err)
		}
		return len(recs) == 1 && strings.Contains(recs[0].DetailJSON, `"target_type":"premium-ssd-v2"`)
	}
	if !v2Target(3) {
		t.Error("ReadOnly at 3%% IOPS should get a v2 target under the default 5%% cache threshold")
	}
	if v2Target(10) {
		t.Error("ReadOnly at 10%% IOPS must not get a v2 target (above the default 5%% cache threshold)")
	}
}

func TestRightsizeService_DetectRetierFailsLoud(t *testing.T) {
	mismatched := p30Candidate()
	mismatched.CostAmounts = []float64{137.0, 10.0}
	mismatched.CostCurrencies = []string{"EUR", "USD"} // mixed → Sum fails loud
	retailDown := retierPricing()
	retailDown.err = errors.New("retail down")

	for _, tc := range []struct {
		name    string
		c       model.DiskRightsizeCandidate
		pricing *fakePricing
	}{
		{"pricing fetch fails", p30Candidate(), retailDown},
		{"standard sheet fetch fails", p30Candidate(), westEuropePricing()},
		{"cross-currency cost sum", mismatched, retierPricing()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{tc.c}}
			svc := NewRightsizeService(st, tc.pricing, RightsizeConfig{}, zerolog.Nop())
			if _, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-11"); err == nil {
				t.Fatal("want a fail-loud error, got nil")
			}
		})
	}
}

// TestRightsizeService_DetectRetierCoverage: one disk per coverage bucket.
// A disk billed partly on demand and partly under a reservation gets no finding and is
// counted as reservation-covered; its uncovered twin is flagged. The
// expected record is written out by hand from the fixture, not derived from the code.
func TestRightsizeService_DetectRetierCoverage(t *testing.T) {
	disk := func(name string, mutate func(c *model.DiskRightsizeCandidate)) model.DiskRightsizeCandidate {
		c := p30Candidate()
		c.ResourceID = "/subscriptions/s1/.../disks/" + name
		mutate(&c)
		return c
	}
	cands := []model.DiskRightsizeCandidate{
		disk("os", func(c *model.DiskRightsizeCandidate) { c.LUN, c.HasMetric = -1, false }),
		disk("no-metric", func(c *model.DiskRightsizeCandidate) { c.HasMetric = false }),
		disk("standard", func(c *model.DiskRightsizeCandidate) { c.SKUName, c.DiskTier = "StandardSSD_LRS", "E30" }),
		disk("no-region", func(c *model.DiskRightsizeCandidate) { c.Region = "" }),
		disk("bursting", func(c *model.DiskRightsizeCandidate) { c.BurstingEnabled = true }),
		disk("readwrite", func(c *model.DiskRightsizeCandidate) { c.Caching = "ReadWrite" }),
		disk("no-tier", func(c *model.DiskRightsizeCandidate) { c.DiskTier, c.SizeGiB = "", 0 }),
		disk("no-iops", func(c *model.DiskRightsizeCandidate) { c.ProvisionedIOPS = 0 }),
		disk("partly-reserved", func(c *model.DiskRightsizeCandidate) {
			c.CostAmounts, c.CostCurrencies, c.ReservationLines = []float64{137.00, 0}, []string{"EUR", "EUR"}, 1
		}),
		disk("fully-reserved", func(c *model.DiskRightsizeCandidate) {
			c.CostAmounts, c.CostCurrencies, c.ReservationLines = []float64{0}, []string{"EUR"}, 1
		}),
		disk("zero-cost", func(c *model.DiskRightsizeCandidate) { c.CostAmounts = []float64{0} }),
		disk("busy", func(c *model.DiskRightsizeCandidate) { c.IOPSConsumedP99 = 55 }),
		p30Candidate(), // idle, uncovered: flagged.
	}
	st := &fakeStore{rightsizeCandidates: cands}
	svc := NewRightsizeService(st, retierPricing(), RightsizeConfig{IOWindowHours: 336}, zerolog.Nop())

	recs, cov, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-11")
	if err != nil {
		t.Fatalf("DetectRetier: %v", err)
	}
	if len(recs) != 1 || recs[0].TargetResourceID != p30Candidate().ResourceID {
		t.Fatalf("recs = %+v, want only the idle uncovered disk's finding", recs)
	}
	want := model.Coverage{
		Check: model.CheckDiskRetier, Examined: 13, Flagged: 1, NotFlagged: 1,
		Skipped: []model.CoverageSkip{
			{Reason: model.SkipBursting, Count: 1},
			{Reason: model.SkipHostCache, Count: 1},
			{Reason: model.SkipNoCost, Count: 1},
			{Reason: model.SkipNoMetric, Count: 1},
			{Reason: model.SkipNoRegion, Count: 1},
			{Reason: model.SkipNoTier, Count: 1},
			{Reason: model.SkipNotPremiumV1, Count: 1},
			{Reason: model.SkipOSDisk, Count: 1},
			{Reason: model.SkipReservationCovered, Count: 2},
			{Reason: model.SkipUnknownIOPS, Count: 1},
		},
	}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage =\n %+v\nwant\n %+v", cov, want)
	}
}

func TestRightsizeService_NoRegionSkipped(t *testing.T) {
	c := p30Candidate()
	c.Region = "" // no region → skipped, not fatal
	st := &fakeStore{rightsizeCandidates: []model.DiskRightsizeCandidate{c}}
	pricing := retierPricing()
	svc := NewRightsizeService(st, pricing, RightsizeConfig{}, zerolog.Nop())

	recs, _, err := svc.DetectRetier(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectRetier: %v", err)
	}
	if len(recs) != 0 || len(pricing.regions) != 0 {
		t.Fatalf("a region-less disk must be skipped without a fetch; got recs %+v, fetches %v", recs, pricing.regions)
	}
}
