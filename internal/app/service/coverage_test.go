package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// Coverage records for the checks without skip reasons. Each expected record
// is written out by hand from the fixture; not_flagged is never derived as a remainder.

func TestDetectOrphans_Coverage(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	old := run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	young := run.Timestamp.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	st := &fakeStore{
		orphanCandidates: []model.OrphanDiskCandidate{
			{ResourceID: "d-orphan", Name: "d-orphan", DiskState: "Unattached", LastOwnershipUpdateTime: old},
			{ResourceID: "d-attached", Name: "d-attached", DiskState: "Attached", ManagedBy: "vm1", LastOwnershipUpdateTime: old},
			{ResourceID: "d-young", Name: "d-young", DiskState: "Unattached", LastOwnershipUpdateTime: young},
		},
		publicIPCandidates: []model.PublicIPCandidate{
			{ResourceID: "pip-free", Unassociated: true},
			{ResourceID: "pip-used-1"},
			{ResourceID: "pip-used-2"},
		},
		loadBalancerCandidates: []model.LoadBalancerCandidate{
			{ResourceID: "lb-busy", BackendPoolCount: 1},
		},
		snapshotCandidates: []model.SnapshotCandidate{
			{ResourceID: "snap-old", SKUTier: "Standard", TimeCreated: run.Timestamp.Add(-90 * 24 * time.Hour).Format(time.RFC3339)},
			{ResourceID: "snap-premium", SKUTier: "Premium", TimeCreated: young},
		},
	}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, cov, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 4 {
		t.Fatalf("got %d findings, want 4 (d-orphan, pip-free, snap-old, snap-premium): %+v", len(recs), recs)
	}
	want := []model.Coverage{
		{Check: model.CheckOrphanDisk, Examined: 3, Flagged: 1, NotFlagged: 2},
		{Check: model.CheckOrphanPublicIP, Examined: 3, Flagged: 1, NotFlagged: 2},
		{Check: model.CheckOrphanLoadBalancer, Examined: 1, Flagged: 0, NotFlagged: 1},
		{Check: model.CheckOrphanSnapshot, Examined: 2, Flagged: 2, NotFlagged: 0},
	}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage =\n %+v\nwant\n %+v", cov, want)
	}
}

// An order with usage but no purchase amount is not examined; a 100%-used order passes.
func TestReservationWasteService_Coverage(t *testing.T) {
	t.Parallel()

	svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
	perOrder := []model.OrderConservation{
		{OrderID: "ordA", SubscriptionID: "s1", Purchase: 100, Used: 60, Waste: 40, Util: 0.6},
		{OrderID: "ordB", SubscriptionID: "s1", Purchase: 50, Used: 50, Util: 1.0},
		{OrderID: "ordC", SubscriptionID: "s2", Purchase: 80, Waste: 80},
		{OrderID: "ordD", SubscriptionID: "s2"}, // usage, no purchase this period.
	}

	recs, cov, err := svc.Build(context.Background(), testRun(), "2026-05", perOrder)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d findings, want 2", len(recs))
	}
	want := model.Coverage{Check: model.CheckReservationWaste, Examined: 3, Flagged: 2, NotFlagged: 1}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage = %+v, want %+v", cov, want)
	}
}

// A Shared-scope row returned once per subscription is one finding; the copies are
// skipped as duplicates. A Single-scope row per subscription is one finding each.
func TestBenefitRecommend_Coverage(t *testing.T) {
	t.Parallel()

	shared := func(sub string) model.BenefitRecommendationRow {
		return model.BenefitRecommendationRow{QueriedSubscriptionID: sub, ArmSkuName: "Compute_Savings_Plan", Term: "P3Y", Scope: "Shared", CurrencyCode: "USD", SavingsAmount: 100}
	}
	single := func(sub string) model.BenefitRecommendationRow {
		return model.BenefitRecommendationRow{QueriedSubscriptionID: sub, ArmSkuName: "Compute_Savings_Plan", Term: "P1Y", Scope: "Single", CurrencyCode: "USD", SavingsAmount: 10}
	}
	src := &fakeBenefitRecs{rows: []model.BenefitRecommendationRow{
		shared("sub-a"), shared("sub-b"), shared("sub-c"), single("sub-a"), single("sub-b"),
	}}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())

	recs, cov, err := svc.Recommend(context.Background(), model.SyncRun{ID: "run-1"}, []string{"sub-a", "sub-b", "sub-c"}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("got %d findings, want 3 (one Shared, two Single)", len(recs))
	}
	want := model.Coverage{
		Check: model.CheckSavingsPlanContext, Examined: 5, Flagged: 3,
		Skipped: []model.CoverageSkip{{Reason: model.SkipDuplicate, Count: 2}},
	}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage = %+v, want %+v", cov, want)
	}
}

// TestSync_CollectsCoveragePerCheck: sync logs one coverage line per check that ran. With
// both pricing sources wired all nine checks report; without them, disk-retier and
// reservation-estimate did not run and have no record.
func TestSync_CollectsCoveragePerCheck(t *testing.T) {
	t.Parallel()

	all := []string{
		model.CheckOrphanDisk, model.CheckOrphanPublicIP, model.CheckOrphanLoadBalancer, model.CheckOrphanSnapshot,
		model.CheckSavingsPlanContext, model.CheckReservationEstimate, model.CheckAdvisor, model.CheckReservationWaste,
		model.CheckDiskRetier,
	}
	for _, tc := range []struct {
		name       string
		disk       port.DiskPricingSource
		estimator  port.ReservationPricingSource
		wantChecks []string
	}{
		{"all sources wired", retierPricing(), &fakeReservationPricing{}, all},
		{"no pricing sources", nil, nil, []string{
			model.CheckOrphanDisk, model.CheckOrphanPublicIP, model.CheckOrphanLoadBalancer, model.CheckOrphanSnapshot,
			model.CheckSavingsPlanContext, model.CheckAdvisor, model.CheckReservationWaste,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{
				census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
				sumTotal:          100,
				sumByComponent:    map[string]float64{"contoso-db": 100},
				amortViewTotal:    100,
				amortViewCategory: map[string]float64{"storage": 100},
				amortViewComp:     map[string]float64{"contoso-db": 100},
			}
			costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			var logs bytes.Buffer
			svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, tc.disk, tc.estimator, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.New(&logs))
			svc.now = juneClock

			if _, err := svc.Sync(context.Background()); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			var got []string
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				var e struct {
					Message string `json:"message"`
					Check   string `json:"check"`
				}
				if json.Unmarshal([]byte(line), &e) == nil && e.Message == "check coverage" {
					got = append(got, e.Check)
				}
			}
			if !reflect.DeepEqual(got, tc.wantChecks) {
				t.Errorf("coverage lines for %v, want %v", got, tc.wantChecks)
			}
			// The same records are recorded on the run, with the period.
			if len(st.recordedRuns) != 1 {
				t.Fatalf("recorded runs = %d, want 1", len(st.recordedRuns))
			}
			if r := st.recordedRuns[0]; !r.ChecksRan || r.BillingPeriod != "2026-05" || r.ID == "" {
				t.Errorf("recorded run = %+v, want checks_ran, billing period 2026-05 and an id", r)
			}
			var recorded []string
			for _, c := range st.recordedCoverage {
				recorded = append(recorded, c.Check)
			}
			if !reflect.DeepEqual(recorded, tc.wantChecks) {
				t.Errorf("recorded coverage for %v, want %v", recorded, tc.wantChecks)
			}
		})
	}
}

// TestSync_RecordRunFailureFailsTheSync: :SyncRun is written after the findings upsert;
// a failure there fails the sync loudly (the findings are already written).
func TestSync_RecordRunFailureFailsTheSync(t *testing.T) {
	t.Parallel()
	st := &fakeStore{
		census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
		sumTotal:          100,
		sumByComponent:    map[string]float64{"contoso-db": 100},
		amortViewTotal:    100,
		amortViewCategory: map[string]float64{"storage": 100},
		amortViewComp:     map[string]float64{"contoso-db": 100},
		recordRunErr:      errors.New("neo4j down"),
	}
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock

	_, err := svc.Sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "recording sync run: neo4j down") {
		t.Fatalf("Sync err = %v, want it to wrap the RecordRun failure", err)
	}
	if !st.recsUpsertCalled {
		t.Error("findings upsert did not run before RecordRun")
	}
}

// TestBalancedCoverage_DropsMismatchWithoutFailing: an unbalanced record is dropped and
// logged at error level; the balanced records pass through unchanged (no abort).
func TestBalancedCoverage_DropsMismatchWithoutFailing(t *testing.T) {
	t.Parallel()

	good := model.Coverage{Check: model.CheckAdvisor, Examined: 2, Flagged: 2}
	bad := model.Coverage{Check: model.CheckDiskRetier, Examined: 5, Flagged: 1, NotFlagged: 1,
		Skipped: []model.CoverageSkip{{Reason: model.SkipNoMetric, Count: 2}}} // 4 recorded of 5
	var logs bytes.Buffer

	got := balancedCoverage(zerolog.New(&logs), []model.Coverage{good, bad})

	if !reflect.DeepEqual(got, []model.Coverage{good}) {
		t.Errorf("kept = %+v, want only the balanced advisor record", got)
	}
	var e struct {
		Level, Check, Message string
	}
	if err := json.Unmarshal(logs.Bytes(), &e); err != nil || e.Level != "error" || e.Check != model.CheckDiskRetier || e.Message != "coverage record dropped" {
		t.Errorf("log = %q (%v), want one error line for disk-retier", logs.String(), err)
	}
}

// Every advisor row is flagged; the count is before precedence drops covered rows.
func TestAdvisorRecommend_Coverage(t *testing.T) {
	t.Parallel()

	src := &fakeAdvisorRecs{rows: cannedAdvisorRows()}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())

	recs, cov, err := svc.Recommend(context.Background(), model.SyncRun{ID: "run-1"}, "mg", "2026-05")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d findings, want 2", len(recs))
	}
	want := model.Coverage{Check: model.CheckAdvisor, Examined: 2, Flagged: 2}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage = %+v, want %+v", cov, want)
	}
}
