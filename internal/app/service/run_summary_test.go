package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestSync_RecordsRunSummary: a sync whose checks ran records a summary
// built from the previous run's headline, the upsert's change set and the open findings
// read back after the sweep. The open finding of the estimator's kind survives (no
// reservation pricing is wired, so that kind is not swept) and is the whole headline.
func TestSync_RecordsRunSummary(t *testing.T) {
	t.Parallel()
	const target = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
	st := &fakeStore{
		census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
		sumTotal:          100,
		sumByComponent:    map[string]float64{"contoso-db": 100},
		amortViewTotal:    100,
		amortViewCategory: map[string]float64{"storage": 100},
		amortViewComp:     map[string]float64{"contoso-db": 100},
		openFindings: []model.Recommendation{{Key: "k-res", Kind: model.KindUnderReservedResource, TargetResourceID: target,
			Savings: 45, Currency: "EUR", Status: model.StatusOpen, AsOfRun: "run-0"}},
		prevRun: &model.PreviousRun{RunID: "run-0", HeadlineAmount: 50},
		changes: model.ChangeSet{
			New:      []model.FindingChange{{Key: "k1", Savings: 20, Currency: "EUR"}, {Key: "k2", Savings: 9, Currency: "USD"}},
			Resolved: []model.FindingChange{{Key: "k0", Savings: 30, Currency: "EUR"}},
		},
	}
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock

	res, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	s := st.recordedSummary
	if s == nil || res.Summary != s {
		t.Fatalf("recorded summary = %+v, result summary = %+v; want the same non-nil summary", s, res.Summary)
	}
	// Headline 45 (the one open finding); new 20 (the USD 9 is listed, not summed);
	// other = (45 − 50) − (20 + 0 − 30) = 5.
	if s.FirstRun || s.PreviousRunID != "run-0" || s.HeadlineFrom != 50 || s.HeadlineTo != 45 || s.OpenCount != 1 {
		t.Errorf("summary = %+v, want run-0, 50 -> 45, 1 open", *s)
	}
	if s.NewAmount != 20 || s.ResolvedAmount != 30 || s.OtherAmount() != 5 || !slices.Equal(s.NewKeys, []string{"k1", "k2"}) {
		t.Errorf("summary = %+v other %v, want new 20 (k1,k2), resolved 30, other 5", *s, s.OtherAmount())
	}
}

// summaryFixture is a sync whose checks run and emit one orphan disk finding: its bill is
// its three lines, 10 + 20 + 30 = 60 EUR.
func summaryFixture(st *fakeStore) *SyncService {
	const orphanID = "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan"
	st.census = model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1}
	st.sumTotal, st.sumByComponent = 100, map[string]float64{"contoso-db": 100}
	st.amortViewTotal, st.amortViewCategory, st.amortViewComp = 100, map[string]float64{"storage": 100}, map[string]float64{"contoso-db": 100}
	st.orphanCandidates = []model.OrphanDiskCandidate{{
		ResourceID: orphanID, Name: "orphan-data", DiskState: "Unattached",
		LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
		CostAmounts:             []float64{10, 20, 30}, CostCurrencies: []string{"EUR", "EUR", "EUR"},
	}}
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	fc := &fakeFindingContext{contexts: map[string]model.FindingContext{orphanID: {Bill: model.NewMoney(60, "EUR")}}}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, fc, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock
	return svc
}

// TestSync_IdempotentSummary (through SyncService.Sync): the first sync is a first
// run with the 60 EUR orphan new; a second sync on unchanged data reports 0 new, 0
// reopened, 0 resolved, 60 EUR → 60 EUR and 0 EUR other.
func TestSync_IdempotentSummary(t *testing.T) {
	t.Parallel()
	st := &fakeStore{trackChanges: true}
	svc := summaryFixture(st)
	orphanKey := model.RecommendationKey(model.KindOrphan, "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan")

	first, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("first Sync: %v", err)
	}
	if s := first.Summary; s == nil || !s.FirstRun || s.HeadlineTo != 60 || s.OpenCount != 1 || !slices.Equal(s.NewKeys, []string{orphanKey}) || s.NewAmount != 60 {
		t.Fatalf("first summary = %+v, want first run, 60 EUR, 1 open, the orphan new at 60 EUR", first.Summary)
	}
	second, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	s := second.Summary
	if s == nil || s.FirstRun || s.PreviousRunID != first.Run.ID || s.HeadlineFrom != 60 || s.HeadlineTo != 60 {
		t.Fatalf("second summary = %+v, want previous %s, 60 EUR -> 60 EUR", s, first.Run.ID)
	}
	if len(s.NewKeys)+len(s.ReopenedKeys)+len(s.ResolvedKeys) != 0 || s.NewAmount != 0 || s.ReopenedAmount != 0 || s.ResolvedAmount != 0 || s.OtherAmount() != 0 {
		t.Errorf("second summary = %+v other %v, want no changes and 0 EUR other", *s, s.OtherAmount())
	}
}

// TestSync_SummaryReadFailureStillRecordsRun (review decision 2): the findings are
// committed when the open-findings read fails, so the error is logged, the run is still
// recorded with its coverage and no summary, and the sync does not fail.
func TestSync_SummaryReadFailureStillRecordsRun(t *testing.T) {
	t.Parallel()
	st := &fakeStore{openFindingsErr: errors.New("neo4j down")}
	svc := summaryFixture(st)

	res, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("Sync: %v, want success (only the summary is lost)", err)
	}
	if res.Summary != nil || st.recordedSummary != nil {
		t.Errorf("summary = %+v / recorded %+v, want none", res.Summary, st.recordedSummary)
	}
	if len(st.recordedRuns) != 1 || !st.recordedRuns[0].ChecksRan || len(st.recordedCoverage) == 0 {
		t.Errorf("recorded runs %+v coverage %+v, want the checks-ran run with its coverage", st.recordedRuns, st.recordedCoverage)
	}
}
