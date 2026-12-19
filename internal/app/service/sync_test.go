package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// fakeCost implements port.CostSource. The inventory-only tests leave Month empty
// so it is never invoked; it returns canned rows when a cost test sets them.
type fakeCost struct {
	rows        []model.CostRow
	rowsByMonth map[string][]model.CostRow // when set, overrides rows per YYYY-MM of from
	fetched     []string                   // YYYY-MM of every FetchCostLines call, in order
	err         error
	daily       []model.DailyCost
	dailyErr    error
	dailyCalled bool
}

func (f *fakeCost) FetchCostLines(_ context.Context, _ []string, from, _ time.Time) ([]model.CostRow, error) {
	month := from.Format("2006-01")
	f.fetched = append(f.fetched, month)
	if f.rowsByMonth != nil {
		return f.rowsByMonth[month], f.err
	}
	return f.rows, f.err
}

func (f *fakeCost) FetchDailyCosts(_ context.Context, _ []string, _, _ time.Time) ([]model.DailyCost, error) {
	f.dailyCalled = true
	return f.daily, f.dailyErr
}

// fakeReservation implements port.ReservationSource. Cost tests that do not
// exercise reservations leave it empty (no usages); the amortization pass then
// treats any Purchase order as full waste, which still conserves the amount.
type fakeReservation struct {
	usages []model.ReservationUsage
	err    error
	calls  int
}

func (f *fakeReservation) FetchReservations(_ context.Context, _, _ time.Time) ([]model.ReservationUsage, error) {
	f.calls++
	return f.usages, f.err
}

// fakeAzure implements port.AzureSource with canned ARG results.
type fakeAzure struct {
	resources  []model.Resource
	containers *model.Containers
	subs       []model.Subscription
	subsErr    error
	fetchErr   error

	vmssInstances    []model.VMSSInstance
	vmssInstancesErr error
}

func (f *fakeAzure) FetchResources(_ context.Context, _ string) ([]model.Resource, error) {
	return f.resources, f.fetchErr
}

func (f *fakeAzure) FetchVMSSInstances(_ context.Context, _ string) ([]model.VMSSInstance, error) {
	return f.vmssInstances, f.vmssInstancesErr
}

func (f *fakeAzure) FetchContainers(_ context.Context, _ string) (*model.Containers, error) {
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	return f.containers, nil
}

func (f *fakeAzure) ListSubscriptions(_ context.Context) ([]model.Subscription, error) {
	return f.subs, f.subsErr
}

// fakeFindingContext implements port.FindingContextReader: every requested id is found
// and gets its entry from contexts, or a zero context (no cost lines) when absent.
type fakeFindingContext struct {
	contexts map[string]model.FindingContext
	err      error
	asked    []string
}

func (f *fakeFindingContext) FindingContext(_ context.Context, _ string, ids []string) (map[string]model.FindingContext, error) {
	f.asked = append(f.asked, ids...)
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string]model.FindingContext, len(ids))
	for _, id := range ids {
		c := f.contexts[id]
		c.Found = true
		out[id] = c
	}
	return out, nil
}

// fakeStore implements port.GraphStore, recording the calls the service makes so
// tests can assert on ordering and the reconcile guard.
type fakeStore struct {
	tenant                      *model.TenantNode
	subs                        []model.SubscriptionNode
	groups                      []model.ResourceGroupNode
	resources                   []model.ResourceNode
	diskAttachments             []model.DiskAttachmentEdge
	vmssDiskAttachments         []model.DiskAttachmentEdge
	relationErr                 error
	calls                       []string // write order: ATTACHES_DISK:<source>, relation types, ReplaceCostLines, ArchiveStale
	rightsizeCandidates         []model.DiskRightsizeCandidate
	rightsizeCandidatesErr      error
	reservationEstimateCands    []model.ReservationEstimateCandidate
	reservationEstimateCandsErr error
	archiveCalled               bool
	archiveScope                []string
	archiveResult               model.ArchiveResult
	census                      model.Census
	upsertResErr                error

	replacedPeriod string
	replacedLines  []model.CostLineNode
	replacedSynth  []model.ResourceNode
	replaceCostErr error // what ReplaceCostLines returns
	sumTotal       float64
	sumByKey       map[string]float64

	liveIDs           map[string]struct{}
	amortizedPeriod   string
	amortizedOwners   []model.ResourceNode
	amortizedLines    []model.CostLineNode
	amortViewTotal    float64
	amortViewCategory map[string]float64
	amortViewComp     map[string]float64

	actualBySub map[string]float64

	orphanCandidates    []model.OrphanDiskCandidate
	orphanCandidatesErr error

	publicIPCandidates        []model.PublicIPCandidate
	publicIPCandidatesErr     error
	loadBalancerCandidates    []model.LoadBalancerCandidate
	loadBalancerCandidatesErr error
	snapshotCandidates        []model.SnapshotCandidate
	snapshotCandidatesErr     error

	recsUpsertCalled  bool
	recsUpsertBatches [][]model.Recommendation
	openFindings      []model.Recommendation
	sweepKinds        []string

	recordedRuns     []model.SyncRun
	recordedCoverage []model.Coverage
	recordRunErr     error
	// storedSig, when non-nil, is the recorded hierarchy signature; RecordHierarchy
	// sets it, like the neo4j store. legacyResources makes HierarchyState report
	// resources already in the graph (one built before signatures were recorded).
	storedSig       *model.HierarchySignature
	legacyResources bool
	recordedHier    int // RecordHierarchy calls
	// changes is what UpsertRecommendations returns; prevRun what
	// PreviousRun returns; recordedSummary the summary RecordRun last received.
	changes         model.ChangeSet
	prevRun         *model.PreviousRun
	recordedSummary *model.RunSummary
	// trackChanges makes UpsertRecommendations merge by key and compute the change set
	// from each finding's prior status, like the neo4j writer, instead of returning
	// changes.
	trackChanges bool
	// openFindingsErr is what OpenFindings returns as its error.
	openFindingsErr error

	vmRegions    []string
	vmRegionsErr error
	vmSKUNames   []model.VMSKURef
	isfFamilies  []model.ISFFamily
	isfLinks     []model.ISFLink

	diskMetricBatches [][]model.DiskMetric

	purchasesByPeriod  map[string]map[string]float64
	amortizedByEnv     map[string]map[string]float64
	forecast           *model.MonthForecast
	forecastDeleted    []string
	forecastReplaceErr error

	utilisationRows    []model.ReservationUtilisation
	utilisationPeriods []string

	// billingCurrency is the tenant's stored currency ("" = none recorded);
	// SetBillingCurrency writes it, like the neo4j store.
	billingCurrency model.Currency
	setCurrencies   []model.Currency
}

func (f *fakeStore) BillingCurrency(_ context.Context) (model.Currency, bool, error) {
	return f.billingCurrency, f.billingCurrency != "", nil
}

func (f *fakeStore) SetBillingCurrency(_ context.Context, _ string, c model.Currency) error {
	f.billingCurrency = c
	f.setCurrencies = append(f.setCurrencies, c)
	return nil
}

// UpsertReservationUtilisation implements port.ReservationUtilisationWriter.
func (f *fakeStore) UpsertReservationUtilisation(_ context.Context, billingPeriod string, rows []model.ReservationUtilisation) error {
	f.utilisationPeriods = append(f.utilisationPeriods, billingPeriod)
	f.utilisationRows = append(f.utilisationRows, rows...)
	return nil
}

func (f *fakeStore) ReplaceReservationPurchases(_ context.Context, billingPeriod string, byOrder map[string]float64) error {
	if f.purchasesByPeriod == nil {
		f.purchasesByPeriod = make(map[string]map[string]float64)
	}
	f.purchasesByPeriod[billingPeriod] = byOrder
	return nil
}

func (f *fakeStore) ReservationPurchases(_ context.Context, billingPeriod string) (byOrder map[string]float64, found bool, err error) {
	byOrder, found = f.purchasesByPeriod[billingPeriod]
	return byOrder, found, nil
}

func (f *fakeStore) ReservationAmortizedByEnvironment(_ context.Context, _ string) (map[string]map[string]float64, error) {
	return f.amortizedByEnv, nil
}

func (f *fakeStore) ReplaceMonthForecast(_ context.Context, fc model.MonthForecast) error {
	f.forecast = &fc
	return f.forecastReplaceErr
}

func (f *fakeStore) DeleteMonthForecast(_ context.Context, billingPeriod string) error {
	f.forecast = nil
	f.forecastDeleted = append(f.forecastDeleted, billingPeriod)
	return nil
}

func (f *fakeStore) UpsertTenant(_ context.Context, t model.TenantNode) error {
	f.tenant = &t
	return nil
}

func (f *fakeStore) UpsertSubscriptions(_ context.Context, _ string, subs []model.SubscriptionNode) error {
	f.subs = subs
	return nil
}

func (f *fakeStore) UpsertResourceGroups(_ context.Context, groups []model.ResourceGroupNode, _ model.SyncRun) error {
	f.groups = groups
	return nil
}

func (f *fakeStore) UpsertResources(_ context.Context, resources []model.ResourceNode, _ model.SyncRun) error {
	f.resources = resources
	return f.upsertResErr
}

func (f *fakeStore) UpsertDiskAttachments(_ context.Context, source string, edges []model.DiskAttachmentEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	f.calls = append(f.calls, "ATTACHES_DISK:"+source)
	if source == model.DiskSourceVM {
		f.diskAttachments = edges
	} else {
		f.vmssDiskAttachments = edges
	}
	return model.EdgeWriteResult{Sent: len(edges), Written: len(edges)}, f.relationErr
}

func (f *fakeStore) recordRelation(name string, n int) (model.EdgeWriteResult, error) {
	f.calls = append(f.calls, name)
	return model.EdgeWriteResult{Sent: n, Written: n}, f.relationErr
}

func (f *fakeStore) UpsertHasNIC(_ context.Context, e []model.RelationEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("HAS_NIC", len(e))
}

func (f *fakeStore) UpsertUsesPublicIP(_ context.Context, e []model.RelationEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("USES_PUBLIC_IP", len(e))
}

func (f *fakeStore) UpsertInLBPool(_ context.Context, e []model.LBPoolEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("IN_LB_POOL", len(e))
}

func (f *fakeStore) UpsertPrivateLinkTo(_ context.Context, e []model.RelationEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("PRIVATE_LINK_TO", len(e))
}

func (f *fakeStore) UpsertHasNodePool(_ context.Context, e []model.RelationEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("HAS_NODE_POOL", len(e))
}

func (f *fakeStore) UpsertManagesRG(_ context.Context, e []model.RelationEdge, _ model.SyncRun) (model.EdgeWriteResult, error) {
	return f.recordRelation("MANAGES_RG", len(e))
}

func (f *fakeStore) UpsertDiskMetrics(_ context.Context, metrics []model.DiskMetric, _ model.SyncRun) error {
	// Match the real adapter's hard empty-batch no-op: an empty batch neither upserts
	// nor sweeps, so it is not recorded as a write.
	if len(metrics) == 0 {
		return nil
	}
	f.diskMetricBatches = append(f.diskMetricBatches, metrics)
	return nil
}

func (f *fakeStore) DiskRightsizeCandidates(_ context.Context, _, _ string) ([]model.DiskRightsizeCandidate, error) {
	return f.rightsizeCandidates, f.rightsizeCandidatesErr
}

func (f *fakeStore) ReservationEstimateCandidates(_ context.Context, _ string) ([]model.ReservationEstimateCandidate, error) {
	return f.reservationEstimateCands, f.reservationEstimateCandsErr
}

func (f *fakeStore) ArchiveStale(_ context.Context, _ model.SyncRun, scope []string) (model.ArchiveResult, error) {
	f.calls = append(f.calls, "ArchiveStale")
	f.archiveCalled = true
	f.archiveScope = scope
	return f.archiveResult, nil
}

func (f *fakeStore) Census(_ context.Context) (model.Census, error) {
	return f.census, nil
}

func (f *fakeStore) ReplaceCostLines(_ context.Context, billingPeriod string, synthetics []model.ResourceNode, lines []model.CostLineNode, _ model.SyncRun) error {
	f.calls = append(f.calls, "ReplaceCostLines")
	f.replacedPeriod = billingPeriod
	f.replacedSynth = synthetics
	f.replacedLines = lines
	return f.replaceCostErr
}

func (f *fakeStore) SumCost(_ context.Context, _ string) (total float64, byKey map[string]float64, err error) {
	return f.sumTotal, f.sumByKey, nil
}

func (f *fakeStore) LiveResourceIDs(_ context.Context) (map[string]struct{}, error) {
	return f.liveIDs, nil
}

func (f *fakeStore) WriteAmortization(_ context.Context, billingPeriod string, owners []model.ResourceNode, lines []model.CostLineNode, _ model.SyncRun) error {
	f.amortizedPeriod = billingPeriod
	f.amortizedOwners = owners
	f.amortizedLines = lines
	return nil
}

func (f *fakeStore) SumAmortizedView(_ context.Context, _ string) (total float64, byCategory, byKey map[string]float64, err error) {
	return f.amortViewTotal, f.amortViewCategory, f.amortViewComp, nil
}

func (f *fakeStore) SumActualCostBySubscription(_ context.Context, _ string) (bySub map[string]float64, total float64, err error) {
	for _, amount := range f.actualBySub {
		total += amount
	}
	return f.actualBySub, total, nil
}

func (f *fakeStore) UpsertRecommendations(_ context.Context, recs []model.Recommendation, run model.SyncRun, sweepKinds []string) (model.ChangeSet, error) {
	f.recsUpsertCalled = true
	f.sweepKinds = sweepKinds
	if len(recs) > 0 {
		f.recsUpsertBatches = append(f.recsUpsertBatches, recs)
	}
	if f.trackChanges {
		return f.upsertTracked(recs, run, sweepKinds), nil
	}
	// Stale-sweep over PRE-EXISTING open findings of the swept kinds, then append this
	// run's findings. Match the real Cypher sweep (recommendation.go: WHERE r.kind IN
	// $kinds AND r.status='open'): an empty/absent status is NOT swept.
	for i := range f.openFindings {
		kind := f.openFindings[i].Kind
		swept := slices.Contains(sweepKinds, kind) || (model.SweepsUnmapped(sweepKinds) && !slices.Contains(model.MappedKinds(), kind))
		if swept && f.openFindings[i].Status == model.StatusOpen && f.openFindings[i].AsOfRun != run.ID {
			f.openFindings[i].Status = model.StatusStale
		}
	}
	f.openFindings = append(f.openFindings, recs...)
	return f.changes, nil
}

// RecordRun implements port.SyncRunRecorder.
func (f *fakeStore) RecordRun(_ context.Context, run model.SyncRun, coverage []model.Coverage, summary *model.RunSummary) error {
	f.calls = append(f.calls, "RecordRun")
	f.recordedRuns = append(f.recordedRuns, run)
	f.recordedCoverage = coverage
	f.recordedSummary = summary
	if summary != nil && f.recordRunErr == nil {
		f.prevRun = &model.PreviousRun{RunID: run.ID, HeadlineAmount: summary.HeadlineTo}
	}
	return f.recordRunErr
}

// upsertTracked is the writer's lifecycle on the fake: merge by key (written rows carry
// this run's id and their status, default open), classify open rows as new (no prior
// node) or reopened (prior stale), then sweep open findings of swept kinds not written
// this run.
func (f *fakeStore) upsertTracked(recs []model.Recommendation, run model.SyncRun, sweepKinds []string) model.ChangeSet {
	cs := model.ChangeSet{New: []model.FindingChange{}, Reopened: []model.FindingChange{}, Resolved: []model.FindingChange{}}
	index := make(map[string]int, len(f.openFindings))
	for i, r := range f.openFindings {
		index[r.Key] = i
	}
	for _, r := range recs {
		if r.Status == "" {
			r.Status = model.StatusOpen
		}
		r.AsOfRun = run.ID
		c := model.FindingChange{Key: r.Key, Savings: r.Savings, Currency: r.Currency, Kept: model.KeptDeleteType(r)}
		i, exists := index[r.Key]
		switch {
		case r.Status != model.StatusOpen:
		case !exists:
			cs.New = append(cs.New, c)
		case f.openFindings[i].Status == model.StatusStale:
			cs.Reopened = append(cs.Reopened, c)
		}
		if exists {
			f.openFindings[i] = r
			continue
		}
		index[r.Key] = len(f.openFindings)
		f.openFindings = append(f.openFindings, r)
	}
	for i, r := range f.openFindings {
		swept := slices.Contains(sweepKinds, r.Kind) || (model.SweepsUnmapped(sweepKinds) && !slices.Contains(model.MappedKinds(), r.Kind))
		if swept && r.Status == model.StatusOpen && r.AsOfRun != run.ID {
			f.openFindings[i].Status = model.StatusStale
			cs.Resolved = append(cs.Resolved, model.FindingChange{Key: r.Key, Savings: r.Savings, Currency: r.Currency, Kept: model.KeptDeleteType(r)})
		}
	}
	return cs
}

// HierarchyState implements port.SyncRunRecorder: storedSig when set; resources exist
// when legacyResources is set or a sync upserted any.
func (f *fakeStore) HierarchyState(_ context.Context) (model.HierarchyState, error) {
	st := model.HierarchyState{HasResources: f.legacyResources || len(f.resources) > 0}
	if f.storedSig != nil {
		st.Recorded, st.Found = *f.storedSig, true
	}
	return st, nil
}

// RecordHierarchy implements port.SyncRunRecorder.
func (f *fakeStore) RecordHierarchy(_ context.Context, _ string, sig model.HierarchySignature) error {
	f.storedSig = &sig
	f.recordedHier++
	return nil
}

// PreviousRun implements port.SyncRunRecorder.
func (f *fakeStore) PreviousRun(_ context.Context) (*model.PreviousRun, error) {
	return f.prevRun, nil
}

// OpenFindings implements port.SyncRunRecorder: the fake's open (or status-less)
// findings, evaluated-empty markers excluded.
func (f *fakeStore) OpenFindings(_ context.Context) ([]model.Recommendation, error) {
	if f.openFindingsErr != nil {
		return nil, f.openFindingsErr
	}
	out := []model.Recommendation{}
	for _, r := range f.openFindings {
		if r.Status == "" || r.Status == model.StatusOpen {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeStore) OrphanDiskCandidates(_ context.Context, _ string) ([]model.OrphanDiskCandidate, error) {
	return f.orphanCandidates, f.orphanCandidatesErr
}

func (f *fakeStore) OrphanPublicIPCandidates(_ context.Context, _ string) ([]model.PublicIPCandidate, error) {
	return f.publicIPCandidates, f.publicIPCandidatesErr
}

func (f *fakeStore) OrphanLoadBalancerCandidates(_ context.Context, _ string) ([]model.LoadBalancerCandidate, error) {
	return f.loadBalancerCandidates, f.loadBalancerCandidatesErr
}

func (f *fakeStore) OrphanSnapshotCandidates(_ context.Context, _ string) ([]model.SnapshotCandidate, error) {
	return f.snapshotCandidates, f.snapshotCandidatesErr
}

func (f *fakeStore) VMRegions(_ context.Context) ([]string, error) {
	return f.vmRegions, f.vmRegionsErr
}

func (f *fakeStore) VMSKUNames(_ context.Context) ([]model.VMSKURef, error) {
	return f.vmSKUNames, nil
}

func (f *fakeStore) UpsertISFFamilies(_ context.Context, families []model.ISFFamily) error {
	f.isfFamilies = families
	return nil
}

func (f *fakeStore) LinkResourcesToISFFamilies(_ context.Context, links []model.ISFLink) error {
	f.isfLinks = links
	return nil
}

// fakeCatalog implements port.CatalogSource: it records each region queried and
// returns canned rows per region (or a canned error to exercise the fail-loud path).
type fakeCatalog struct {
	rowsByRegion map[string][]model.CatalogSKURow
	err          error
	queried      []string
}

func (f *fakeCatalog) FetchReservationCatalog(_ context.Context, _, region, _ string) ([]model.CatalogSKURow, error) {
	f.queried = append(f.queried, region)
	if f.err != nil {
		return nil, f.err
	}
	return f.rowsByRegion[region], nil
}

func testConfig() SyncConfig {
	return SyncConfig{TenantID: "TENANT", MgmtGroup: "mg"}
}

func sampleContainers() *model.Containers {
	return &model.Containers{
		Subscriptions: []model.SubscriptionContainer{
			{IDRaw: "/subscriptions/s1", Name: "Sub1", SubscriptionID: "s1"},
		},
		ResourceGroups: []model.ResourceGroup{
			{IDRaw: "/subscriptions/s1/resourcegroups/rg1", Name: "rg1", SubscriptionID: "s1", Location: "we"},
		},
	}
}

func sampleResources() []model.Resource {
	return []model.Resource{
		{IDRaw: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", Name: "a", Type: "p/r", SubscriptionID: "s1", ResourceGroup: "rg1"},
		{IDRaw: "/subscriptions/s1/providers/p/r/b", Name: "b", Type: "p/r", SubscriptionID: "s1"}, // RG-less
	}
}

func subs(ids ...string) []model.Subscription {
	out := make([]model.Subscription, 0, len(ids))
	for _, id := range ids {
		out = append(out, model.Subscription{SubscriptionID: id, State: "Enabled"})
	}
	return out
}

func TestSync_HappyPath(t *testing.T) {
	t.Parallel()

	st := &fakeStore{
		census: model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
	}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, testConfig(), zerolog.Nop())

	result, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if st.tenant == nil || st.tenant.TenantID != "tenant" {
		t.Fatalf("tenant not upserted lowercased: %+v", st.tenant)
	}
	if len(st.subs) != 1 {
		t.Fatalf("got %d subs, want 1", len(st.subs))
	}
	if st.subs[0].State != "Enabled" {
		t.Errorf("subscription state not enriched: %q", st.subs[0].State)
	}
	if len(st.resources) != 2 {
		t.Fatalf("got %d resources, want 2", len(st.resources))
	}
	if !st.archiveCalled {
		t.Fatal("archive-stale should run on a populated, complete crawl")
	}
	if len(st.archiveScope) != 1 || st.archiveScope[0] != "s1" {
		t.Errorf("archive scope = %v, want [s1]", st.archiveScope)
	}
	if result.Resources != 2 || result.Census.LiveResources != 2 {
		t.Errorf("result = %+v, want 2 resources / 2 live", result)
	}
}

func TestSync_ScopeEmptyFailsLoud(t *testing.T) {
	t.Parallel()

	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: nil} // SP sees nothing
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, &fakeStore{}, &fakeFindingContext{}, nil, &fakeStore{}, testConfig(), zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("expected scope-coverage failure on empty visible set")
	}
}

func TestSync_ReconcileSkippedOnZeroResources(t *testing.T) {
	t.Parallel()

	// A crawl that returns zero resources (implausible) must NOT archive.
	st := &fakeStore{}
	az := &fakeAzure{resources: nil, containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, testConfig(), zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if st.archiveCalled {
		t.Fatal("archive-stale must be skipped on a zero-resource crawl (mass-archive guard)")
	}
}

// TestSync_HierarchyGuard: a recorded signature that differs in any way from the
// config (keys or env_tag_key), or a graph holding resources with no recorded
// signature, fails the sync before any write. A matching signature passes; a fresh
// graph passes and records the config's signature before writing.
func TestSync_HierarchyGuard(t *testing.T) {
	t.Parallel()

	cfg := costConfig()
	cfg.Month = ""
	sig := func(env string, keys ...string) *model.HierarchySignature {
		return &model.HierarchySignature{EnvTagKey: env, Keys: append([]string{}, keys...)}
	}
	tests := []struct {
		name     string
		stored   *model.HierarchySignature
		legacy   bool
		cfgKeys  []model.HierarchyLevel
		wantErr  []string // substrings; nil = the sync passes
		wantRecs int      // RecordHierarchy calls on a pass
	}{
		{"fresh graph records", nil, false, cfg.Classification.Levels, nil, 1},
		{"same signature", sig("environment", "solution", "component"), true, cfg.Classification.Levels, nil, 0},
		{"zero levels both", sig("environment"), false, nil, nil, 0},
		{"reordered", sig("environment", "component", "solution"), false, cfg.Classification.Levels,
			[]string{"hierarchy changed: graph has [component solution], config has [solution component]", "wipe"}, 0},
		{"renamed", sig("environment", "solution", "team"), false, cfg.Classification.Levels, []string{"hierarchy changed", "wipe"}, 0},
		{"level added", sig("environment", "solution"), false, cfg.Classification.Levels, []string{"hierarchy changed", "wipe"}, 0},
		{"zero levels vs two", sig("environment"), false, cfg.Classification.Levels, []string{"hierarchy changed", "wipe"}, 0},
		{"env_tag_key changed", sig("env", "solution", "component"), false, cfg.Classification.Levels,
			[]string{`hierarchy changed: graph has env_tag_key "env", config has "environment"`, "wipe"}, 0},
		{"resources without a signature", nil, true, cfg.Classification.Levels,
			[]string{"graph was built without a recorded hierarchy; wipe and re-sync"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := cfg
			c.Classification.Levels = tt.cfgKeys
			st := &fakeStore{storedSig: tt.stored, legacyResources: tt.legacy}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, c, zerolog.Nop())

			_, err := svc.Sync(context.Background())
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("Sync: %v", err)
				}
				if st.recordedHier != tt.wantRecs || st.storedSig == nil || !st.storedSig.Equal(c.Classification.Signature()) {
					t.Fatalf("recorded %d times, signature %+v; want %d and %+v", st.recordedHier, st.storedSig, tt.wantRecs, c.Classification.Signature())
				}
				return
			}
			for _, want := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to contain %q", err, want)
				}
			}
			if st.tenant != nil || len(st.resources) != 0 || len(st.calls) != 0 || len(st.recordedRuns) != 0 || st.recordedHier != 0 {
				t.Fatalf("nothing may be written after the guard fails: tenant=%v resources=%d calls=%v runs=%d hierarchy=%d",
					st.tenant, len(st.resources), st.calls, len(st.recordedRuns), st.recordedHier)
			}
		})
	}
}

// TestSync_HierarchyGuardAfterFailedFirstSync: a first sync that fails after writing
// resources has already recorded its signature, so a rerun with the same config passes
// and one with another config is refused.
func TestSync_HierarchyGuardAfterFailedFirstSync(t *testing.T) {
	t.Parallel()

	cfg := costConfig()
	cfg.Month = ""
	st := &fakeStore{upsertResErr: errors.New("boom")}
	newSvc := func(c SyncConfig) *SyncService {
		az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
		return NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, c, zerolog.Nop())
	}

	if _, err := newSvc(cfg).Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("first sync err = %v, want the upsert failure", err)
	}
	if len(st.resources) == 0 || st.storedSig == nil {
		t.Fatalf("first sync left resources=%d signature=%v, want both written", len(st.resources), st.storedSig)
	}

	other := cfg
	other.Classification.Levels = []model.HierarchyLevel{{Tag: "team"}}
	if _, err := newSvc(other).Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "hierarchy changed") {
		t.Fatalf("rerun with another config err = %v, want hierarchy changed", err)
	}

	st.upsertResErr = nil
	if _, err := newSvc(cfg).Sync(context.Background()); err != nil {
		t.Fatalf("rerun with the same config: %v", err)
	}
	if st.recordedHier != 1 {
		t.Fatalf("RecordHierarchy called %d times, want once (on the first sync)", st.recordedHier)
	}
}

// TestLogUnknownLevels: one WARN per level with unknown resources, none for a level
// with no unknowns. The level's tag is in the dimension field, so zerolog's own level
// key stays "warn".
func TestLogUnknownLevels(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	rows := []model.ResourceNode{
		{Hierarchy: []string{"shop", model.GroupUnknown}},
		{Hierarchy: []string{"shop", model.GroupUnknown}},
		{Hierarchy: []string{"shop", "web"}},
		{Hierarchy: []string{"shop", "db"}},
	}
	logUnknownLevels(zerolog.New(&buf), []string{"solution", "component"}, rows)
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "level=component unknown=2 of 4 resources (50.0%)") {
		t.Fatalf("log = %q, want exactly one WARN for component at 2 of 4", out)
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(out), &line); err != nil {
		t.Fatalf("decoding log line: %v", err)
	}
	if line["level"] != "warn" || line["dimension"] != "component" {
		t.Fatalf("level=%v dimension=%v, want warn and component", line["level"], line["dimension"])
	}
}

// TestReconcileCost_LogsDimension: the breakdown lines carry the deepest level's tag in
// the dimension field, so zerolog's own level key stays "info".
func TestReconcileCost_LogsDimension(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	st := &fakeStore{sumTotal: 10, sumByKey: map[string]float64{"web": 10}}
	svc := &SyncService{store: st, cfg: costConfig()}
	if err := svc.reconcileCost(context.Background(), "2026-05", 10, "EUR", zerolog.New(&buf)); err != nil {
		t.Fatalf("reconcileCost: %v", err)
	}
	first, _, _ := strings.Cut(buf.String(), "\n")
	var line map[string]any
	if err := json.Unmarshal([]byte(first), &line); err != nil {
		t.Fatalf("decoding log line %q: %v", first, err)
	}
	if line["level"] != "info" || line["dimension"] != "component" || line["key"] != "web" {
		t.Fatalf("breakdown line = %v, want level info, dimension component, key web", line)
	}
}

func TestSync_FetchErrorAborts(t *testing.T) {
	t.Parallel()

	st := &fakeStore{}
	az := &fakeAzure{fetchErr: errors.New("boom"), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, testConfig(), zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("expected fetch error to abort the sync")
	}
	if st.archiveCalled {
		t.Fatal("archive-stale must not run when the crawl errored")
	}
}

// A failed computeresources (VMSS instance) fetch is fatal and happens before any write:
// no partial relation input under a green run.
func TestSync_VMSSInstanceFetchErrorAborts(t *testing.T) {
	t.Parallel()

	st := &fakeStore{}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1"), vmssInstancesErr: errors.New("boom")}
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, testConfig(), zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("expected a vmss instance fetch error to abort the sync")
	}
	if st.tenant != nil || len(st.subs) != 0 || len(st.groups) != 0 || len(st.resources) != 0 {
		t.Fatalf("nothing may be upserted after a vmss instance fetch error: tenant=%v subs=%d groups=%d resources=%d",
			st.tenant, len(st.subs), len(st.groups), len(st.resources))
	}
	if st.archiveCalled {
		t.Fatal("archive-stale must not run when the vmss instance fetch errored")
	}
}

// juneClock pins the sync clock to June 2026, so costConfig's 2026-05 is the newest
// complete month and the recommendation checks run.
func juneClock() time.Time { return time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC) }

// costConfig enables the cost pass for the May-2026 period.
func costConfig() SyncConfig {
	cfg := testConfig()
	cfg.Month = "2026-05"
	cfg.Classification = model.Classification{
		EnvTagKey: "environment",
		Levels: []model.HierarchyLevel{
			{Tag: "solution", InheritFromManagedRG: true},
			{Tag: "component", ByType: map[string]string{"microsoft.compute/disks": "storage"}},
		},
	}
	return cfg
}

func TestSync_CostIngestReconcilesWithinTolerance(t *testing.T) {
	t.Parallel()

	st := &fakeStore{
		census:   model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
		sumTotal: 8607.75,
		sumByKey: map[string]float64{"contoso-db": 6420.35, "reservations": 2187.40},
		// Amortized view: the reservation Purchase (2187.40) becomes full waste in
		// the empty-usage case, so the amortized-view total still equals the
		// actual total (usage 6420.35 + waste 2187.40).
		amortViewTotal:    8607.75,
		amortViewCategory: map[string]float64{"reservation": 2187.40, "storage": 6420.35},
		amortViewComp:     map[string]float64{"reservation-waste": 2187.40, "contoso-db": 6420.35},
		orphanCandidates: []model.OrphanDiskCandidate{{
			ResourceID:              "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan",
			Name:                    "orphan-data",
			ManagedBy:               "",
			DiskState:               "Unattached",
			LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			CostAmounts:             []float64{10, 20, 30},
			CostCurrencies:          []string{"EUR", "EUR", "EUR"},
		}},
	}
	costRows := []model.CostRow{
		{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 6420.35, Currency: "EUR"},
		{ResourceID: "/providers/microsoft.capacity/reservationOrders/abc", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 2187.40, Currency: "EUR"},
	}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	// Advisor fallback: a reservation-category rec for sub "s1" — an UNCOVERED
	// (sub, category): the canned reservation/benefit primaries are for recTestSub,
	// NOT "s1", so this advisor rec survives precedence and must appear EMITTED in
	// the combined batch.
	advisorRows := []model.AdvisorRecommendationRow{
		{
			ResourceID:           "/subscriptions/s1",
			RecommendationID:     "/subscriptions/s1/providers/microsoft.advisor/recommendations/s1-ri-1",
			SavingsAmount:        42.0,
			SavingsCurrency:      "EUR",
			Problem:              "On-demand usage detected",
			Solution:             "Consider purchasing a reserved instance",
			Impact:               "Medium",
			RecommendationStatus: "New",
			Category:             model.CoverageCategoryReservation,
		},
	}
	// The orphan's bill is its three lines, 10 + 20 + 30 = 60 EUR, and it has no coverage.
	const orphanID = "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan"
	fc := &fakeFindingContext{contexts: map[string]model.FindingContext{orphanID: {Bill: model.NewMoney(60, "EUR")}}}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{rows: cannedReservationRows()}, &fakeBenefitRecs{rows: cannedBenefitRows()}, &fakeAdvisorRecs{rows: advisorRows}, &fakeCatalog{}, nil, nil, nil, st, fc, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// Enrichment asks only about the per-resource finding targets: the orphan.
	if len(fc.asked) != 1 || fc.asked[0] != orphanID {
		t.Fatalf("finding context asked for %v, want only the orphan", fc.asked)
	}
	if st.replacedPeriod != "2026-05" {
		t.Fatalf("ReplaceCostLines period = %q, want 2026-05", st.replacedPeriod)
	}
	if len(st.replacedLines) != 2 {
		t.Fatalf("got %d cost lines, want 2", len(st.replacedLines))
	}
	// The Purchase row must route to a reservations synthetic owner.
	wantReservations := model.SyntheticReservationsID("s1")
	var sawReservations bool
	for _, l := range st.replacedLines {
		if l.ResourceID == wantReservations {
			sawReservations = true
		}
	}
	if !sawReservations {
		t.Fatalf("reservation Purchase did not route to %s", wantReservations)
	}
	// Next month's pending-reservation check reads this per-order Purchase record.
	if got := st.purchasesByPeriod["2026-05"]; len(got) != 1 || got["abc"] != 2187.40 {
		t.Fatalf("reservation purchase record = %v, want {abc: 2187.40}", got)
	}
	// 2026-05 has ended at sync time: no daily query, any forecast deleted.
	if len(st.forecastDeleted) != 1 || st.forecastDeleted[0] != "2026-05" {
		t.Fatalf("forecast deletes = %v, want [2026-05]", st.forecastDeleted)
	}
	// 2026-05 is complete: one utilisation row, the no-usage order fully wasted.
	if u := st.utilisationRows; len(u) != 1 || u[0].Key != "abc|2026-05" || u[0].Purchase != 2187.40 ||
		u[0].Waste != 2187.40 || u[0].Used != 0 || u[0].UtilPct != 0 {
		t.Fatalf("utilisation rows = %+v, want one abc|2026-05 at 2187.40 EUR, all waste", u)
	}

	// Orphan + benefit (savings-plan context) + advisor fallback converge on a SINGLE
	// terminal upsert. The reservation signal is restructured: the reservation-api
	// producer no longer EMITS (it is fetch-only corroboration), and the legacy
	// consolidated graph under-reserved producer is gone. The per-resource estimator is the
	// new reservation primary, but it is guarded on reservationPricing != nil — wired nil
	// here — so it does not run, leaving the advisor RI fallback uncovered and emitted.
	if len(st.recsUpsertBatches) != 1 {
		t.Fatalf("got %d recommendation upserts, want exactly 1", len(st.recsUpsertBatches))
	}
	var sawOrphan, sawAdvisorRec bool
	var reservationAPICount, underReservedGraphCount, savingsPlanContextCount int
	for _, r := range st.recsUpsertBatches[0] {
		switch {
		case r.Kind == model.KindOrphan:
			sawOrphan = true
			if !strings.Contains(r.DetailJSON, `"bill_amount":60,`) || !strings.Contains(r.DetailJSON, `"reservation_lines":0,`) {
				t.Errorf("orphan detail = %s, want bill_amount 60 and reservation_lines 0 from the enrichment pass", r.DetailJSON)
			}
		case r.Source == model.SourceReservationAPI:
			reservationAPICount++
		case r.Source == model.SourceGraph && r.Kind == model.KindUnderReserved:
			underReservedGraphCount++
		case r.Kind == model.KindSavingsPlanContext:
			savingsPlanContextCount++
			if r.Currency != string(model.USD) {
				t.Errorf("savings-plan context rec Currency = %q, want USD (no FX)", r.Currency)
			}
		case r.Kind == model.KindUnderReserved && r.Source == model.SourceAdvisor:
			sawAdvisorRec = true
		}
	}
	if !sawOrphan {
		t.Errorf("combined batch missing an orphan recommendation")
	}
	if reservationAPICount != 0 {
		t.Errorf("combined batch has %d SourceReservationAPI recs, want 0 (reservation-api is fetch-only corroboration)", reservationAPICount)
	}
	if underReservedGraphCount != 0 {
		t.Errorf("combined batch has %d KindUnderReserved/SourceGraph recs, want 0 (legacy consolidated producer removed)", underReservedGraphCount)
	}
	if savingsPlanContextCount != 1 {
		t.Errorf("combined batch has %d KindSavingsPlanContext recs, want exactly 1 (Shared-scope SP deduped to one)", savingsPlanContextCount)
	}
	if !sawAdvisorRec {
		t.Errorf("combined batch missing the uncovered advisor fallback recommendation (should survive precedence)")
	}
}

// TestSync_InProgressMonthIngestsLookbackAndWasteUsesIt: syncing the in-progress
// month also ingests (and reconciles) the last complete month, first, and the
// reservation-waste findings come from that month's amortization, not the partial one.
// Both months total 100 EUR so the period-blind reconcile fakes tie; the orders differ.
func TestSync_InProgressMonthIngestsLookbackAndWasteUsesIt(t *testing.T) {
	t.Parallel()

	before := time.Now().UTC()
	current := before.Format("2006-01")
	lookback := time.Date(before.Year(), before.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0).Format("2006-01")

	purchase := func(order string) []model.CostRow {
		return []model.CostRow{{ResourceID: "/providers/microsoft.capacity/reservationOrders/" + order, SubscriptionID: "s1", ChargeType: "Purchase", Amount: 100, Currency: "EUR"}}
	}
	cost := &fakeCost{rowsByMonth: map[string][]model.CostRow{
		lookback: purchase("complete-order"),
		current:  purchase("partial-order"),
	}}
	st := &fakeStore{
		census:         model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
		sumTotal:       100,
		amortViewTotal: 100,
	}
	cfg := costConfig()
	cfg.Month = current
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, cost, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, cfg, zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if time.Now().UTC().Format("2006-01") != current {
		t.Skip("month rolled over during the test")
	}

	if len(cost.fetched) != 2 || cost.fetched[0] != lookback || cost.fetched[1] != current {
		t.Fatalf("cost fetches = %v, want [%s %s]", cost.fetched, lookback, current)
	}
	// Both months passed reconcile (the purchase record is written after it).
	for _, m := range []string{lookback, current} {
		if _, ok := st.purchasesByPeriod[m]; !ok {
			t.Errorf("no reservation purchase record for %s; month not fully ingested", m)
		}
	}

	if len(st.recsUpsertBatches) != 1 {
		t.Fatalf("got %d recommendation upserts, want 1", len(st.recsUpsertBatches))
	}
	wantTarget, err := model.ReservationWasteTargetID("s1", "complete-order")
	if err != nil {
		t.Fatalf("ReservationWasteTargetID: %v", err)
	}
	var waste []model.Recommendation
	for _, r := range st.recsUpsertBatches[0] {
		if r.Kind == model.KindReservationWaste {
			waste = append(waste, r)
		}
	}
	if len(waste) != 1 || waste[0].TargetResourceID != wantTarget || waste[0].Savings != 100 {
		t.Fatalf("waste recs = %+v, want one 100 EUR finding on %s (lookback month's order)", waste, wantTarget)
	}
	if waste[0].Lookback != lookback {
		t.Errorf("waste lookback = %q, want %q (recMonth, not the in-progress --month %s)", waste[0].Lookback, lookback, current)
	}
}

// TestSync_RecommendationFetchFailure_DoesNotStalePriorFindings pins the ordering
// invariant across the recommendation producers (orphan, reservation-api corroboration
// FETCH, benefit/SP, advisor): every producer fetches+builds first, and a single
// terminal upsert writes the combined batch. If ANY producer's fetch fails, the abort
// happens BEFORE the upsert — so the global stale-sweep never runs and a prior-run open
// finding is left untouched.
//
// On the OLD ordering (a producer upserting its own non-empty batch first, then a
// later fetch failing) the sweep had already staled the prior finding before the
// abort, leaving it stale with no replacement. Parameterized over which producer
// fails. The reservation case fails via the reservation-api corroboration
// FETCH (s.reservationRecs returning an error, which recSvc.Fetch wraps) — the
// reservation signal no longer emits, but its fetch failure must still abort BEFORE the
// terminal upsert exactly as a fatal benefit/advisor fetch does.
func TestSync_RecommendationFetchFailure_DoesNotStalePriorFindings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		resRecs     *fakeReservationRecs
		benefitRecs *fakeBenefitRecs
		advisorRecs *fakeAdvisorRecs
	}{
		{
			name:        "reservation_fetch_fatal",
			resRecs:     &fakeReservationRecs{err: errors.New("reservation fetch boom")},
			benefitRecs: &fakeBenefitRecs{rows: cannedBenefitRows()},
			advisorRecs: &fakeAdvisorRecs{},
		},
		{
			name:        "benefit_fetch_fatal",
			resRecs:     &fakeReservationRecs{rows: cannedReservationRows()},
			benefitRecs: &fakeBenefitRecs{err: errors.New("benefit fetch boom")},
			advisorRecs: &fakeAdvisorRecs{},
		},
		{
			name:        "advisor_fetch_fatal",
			resRecs:     &fakeReservationRecs{rows: cannedReservationRows()},
			benefitRecs: &fakeBenefitRecs{rows: cannedBenefitRows()},
			advisorRecs: &fakeAdvisorRecs{err: errors.New("advisor fetch boom")},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := &fakeStore{
				census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
				sumTotal:          8607.75,
				sumByKey:          map[string]float64{"contoso-db": 6420.35, "reservations": 2187.40},
				amortViewTotal:    8607.75,
				amortViewCategory: map[string]float64{"reservation": 2187.40, "storage": 6420.35},
				amortViewComp:     map[string]float64{"reservation-waste": 2187.40, "contoso-db": 6420.35},
				orphanCandidates: []model.OrphanDiskCandidate{{
					ResourceID:              "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan",
					Name:                    "orphan-data",
					ManagedBy:               "",
					DiskState:               "Unattached",
					LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
					CostAmounts:             []float64{10, 20, 30},
					CostCurrencies:          []string{"EUR", "EUR", "EUR"},
				}},
				openFindings: []model.Recommendation{{
					Key:              "prior",
					Kind:             model.KindUnderReserved,
					TargetResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/vm/x",
					Status:           model.StatusOpen,
					AsOfRun:          "prior-run",
					Source:           model.SourceReservationAPI,
				}},
			}
			costRows := []model.CostRow{
				{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 6420.35, Currency: "EUR"},
				{ResourceID: "/providers/microsoft.capacity/reservationOrders/abc", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 2187.40, Currency: "EUR"},
			}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, tt.resRecs, tt.benefitRecs, tt.advisorRecs, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())
			svc.now = juneClock

			if _, err := svc.Sync(context.Background()); err == nil {
				t.Fatal("expected the recommendation fetch failure to abort the sync")
			}

			if len(st.recsUpsertBatches) != 0 {
				t.Fatalf("got %d recommendation upserts, want 0 (combined batch never written on abort)", len(st.recsUpsertBatches))
			}

			var found bool
			for _, r := range st.openFindings {
				if r.Key == "prior" {
					found = true
					if r.Status != model.StatusOpen {
						t.Errorf("prior finding Status = %q, want %q (must not be swept to stale)", r.Status, model.StatusOpen)
					}
				}
			}
			if !found {
				t.Fatalf("prior finding not present in openFindings")
			}
		})
	}
}

func TestSync_CostReconcileFailsLoudWhenOff(t *testing.T) {
	t.Parallel()

	st := &fakeStore{
		census:   model.Census{Tenants: 1, Subscriptions: 1, Resources: 2, LiveResources: 2},
		sumTotal: 9000.00, // stored total drifts from fetched (a dropped/double row)
		sumByKey: map[string]float64{"contoso-db": 9000.00},
	}
	costRows := []model.CostRow{
		{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 12000.00, Currency: "EUR"},
	}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())

	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("expected reconciliation to fail loud when the total is off")
	}
}

// fakeMetrics implements port.PlatformMetrics for the disk-metrics ingest tests. It
// records the targets/window it was driven with, optionally DROPS the targets whose
// DiskResourceID is in dropDiskIDs (the no-data case), or returns a transport error.
// The returned metrics deliberately leave Key/AsOfRun zero — the service must stamp them.
type fakeMetrics struct {
	err         error
	dropDiskIDs map[string]bool
	gotTargets  []port.DiskMetricTarget
	gotWindow   port.MetricWindow
	calls       int
}

func (f *fakeMetrics) DiskMetrics(_ context.Context, targets []port.DiskMetricTarget, window port.MetricWindow) ([]model.DiskMetric, error) {
	f.calls++
	f.gotTargets = targets
	f.gotWindow = window
	if f.err != nil {
		return nil, f.err
	}
	out := make([]model.DiskMetric, 0, len(targets))
	for i, tg := range targets {
		if f.dropDiskIDs[tg.DiskResourceID] {
			continue // no-data target: dropped, not fabricated.
		}
		p95 := float64(10 + i)
		out = append(out, model.DiskMetric{
			ResourceID: tg.DiskResourceID,
			LUN:        tg.LUN,
			Window:     window.Label,
			IOPSP95:    p95,
			IOPSP99:    p95 + 1,
			BWP95:      5,
			TargetIOPS: 5000,
		})
	}
	return out, nil
}

var _ port.PlatformMetrics = (*fakeMetrics)(nil)

func TestMetricWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	w := metricWindow(now, 14, 3)

	wantTo := now.Add(-3 * 24 * time.Hour)
	wantFrom := wantTo.Add(-14 * 24 * time.Hour)
	if !w.To.Equal(wantTo) {
		t.Errorf("To = %v, want %v (now - settleDays)", w.To, wantTo)
	}
	if !w.From.Equal(wantFrom) {
		t.Errorf("From = %v, want %v (To - lookbackDays)", w.From, wantFrom)
	}
	if w.Label != "P14D" {
		t.Errorf("Label = %q, want P14D", w.Label)
	}

	// An unaligned run time is truncated to the hour, so PT1H buckets line
	// up with the window: 2026-12-10T21:47:13Z → To 2026-12-07T21:00Z, From 2026-11-23T21:00Z.
	w = metricWindow(time.Date(2026, 12, 10, 21, 47, 13, 5, time.UTC), 14, 3)
	if want := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC); !w.To.Equal(want) {
		t.Errorf("unaligned To = %v, want %v", w.To, want)
	}
	if want := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC); !w.From.Equal(want) {
		t.Errorf("unaligned From = %v, want %v", w.From, want)
	}
}

func TestRecLookbackMonth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		month string
		now   time.Time
		want  string
	}{
		{"in-progress month uses previous", "2026-12", time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC), "2026-11"},
		{"past month unchanged", "2026-10", time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC), "2026-10"},
		{"january rolls back to december", "2027-01", time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC), "2026-12"},
		{"day 31 does not overflow", "2026-03", time.Date(2026, 3, 31, 23, 0, 0, 0, time.UTC), "2026-02"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := recLookbackMonth(tc.month, tc.now)
			if err != nil {
				t.Fatalf("recLookbackMonth(%q): %v", tc.month, err)
			}
			if got != tc.want {
				t.Errorf("recLookbackMonth(%q, %v) = %q, want %q", tc.month, tc.now, got, tc.want)
			}
		})
	}
	if _, err := recLookbackMonth("2026-13", time.Now()); err == nil {
		t.Error("recLookbackMonth(\"2026-13\") = nil error, want parse error")
	}
}

func TestNewestCompleteMonthAt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		now  time.Time
		want string
	}{
		{"mid-month", time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC), "2026-11"},
		{"1st at 00:30 UTC: the month just ended", time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC), "2026-12"},
		{"last second of a month", time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), "2026-11"},
		// 01:30 on 1 Jan at UTC+2 is still 31 Dec in UTC.
		{"non-UTC clock is read in UTC", time.Date(2027, 1, 1, 1, 30, 0, 0, time.FixedZone("UTC+2", 2*3600)), "2026-11"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := newestCompleteMonth(tc.now); got != tc.want {
				t.Errorf("newestCompleteMonth(%v) = %q, want %q", tc.now, got, tc.want)
			}
		})
	}
}

// TestSync_RecommendationChecksOnlyForNewestCompleteMonth: the recommendation
// pass runs only when the lookback month is the newest complete month at the pinned run
// clock. A skipped run writes, updates and stales no finding, and still loads the month's
// cost data.
func TestSync_RecommendationChecksOnlyForNewestCompleteMonth(t *testing.T) {
	t.Parallel()
	dec17 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	jan1 := time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC)
	tests := []struct {
		name       string
		now        time.Time
		month      string
		wantChecks bool
	}{
		{"past month runs no checks", dec17, "2026-10", false},
		{"current month (in progress, maps to previous) runs checks", dec17, "2026-12", true},
		{"previous complete month runs checks", dec17, "2026-11", true},
		{"future month runs no checks", dec17, "2027-01", false},
		{"1st at 00:30 UTC: the month just ended runs checks", jan1, "2026-12", true},
		{"1st at 00:30 UTC: the new month maps to the one just ended", jan1, "2027-01", true},
		{"1st at 00:30 UTC: the month before last runs no checks", jan1, "2026-11", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{
				census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
				sumTotal:          100,
				sumByKey:          map[string]float64{"contoso-db": 100},
				amortViewTotal:    100,
				amortViewCategory: map[string]float64{"storage": 100},
				amortViewComp:     map[string]float64{"contoso-db": 100},
				openFindings: []model.Recommendation{{
					Key: "prior", Kind: model.KindOrphan, Status: model.StatusOpen, AsOfRun: "prior-run",
					TargetResourceID: "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/old",
				}},
			}
			cost := &fakeCost{rows: []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}}
			cfg := costConfig()
			cfg.Month = tt.month
			var logs bytes.Buffer
			// A VM with one data disk, so the disk-metrics ingest has a target when it runs.
			resources := append(sampleResources(), model.Resource{
				IDRaw: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/virtualmachines/vm1", Name: "vm1",
				Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", ResourceGroup: "rg1",
				DataDisks: []model.DiskAttachment{{LUN: 0, Caching: "None", DiskID: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/diskA"}},
			})
			az := &fakeAzure{resources: resources, containers: sampleContainers(), subs: subs("s1")}
			res, resRecs, benefit, advisor, fm := &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeMetrics{}
			svc := NewSyncService(az, cost, res, resRecs, benefit, advisor, &fakeCatalog{}, &fakePricing{}, nil, fm, st, &fakeFindingContext{}, st, st, cfg, zerolog.New(&logs))
			now := tt.now
			svc.now = func() time.Time { return now }

			if _, err := svc.Sync(context.Background()); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			// Month M's cost, amortization and reservation data load either way.
			if st.replacedPeriod != tt.month {
				t.Errorf("cost lines replaced for %q, want %q (cost still loads)", st.replacedPeriod, tt.month)
			}
			if res.calls == 0 || st.amortizedPeriod != tt.month {
				t.Errorf("reservation fetches = %d, amortized period = %q; want ≥1 and %q", res.calls, st.amortizedPeriod, tt.month)
			}
			if _, ok := st.purchasesByPeriod[tt.month]; !ok {
				t.Errorf("no reservation purchase record for %s", tt.month)
			}
			wantCalls := 0
			if tt.wantChecks {
				wantCalls = 1
			}
			for name, got := range map[string]int{
				"reservation recommendations": resRecs.calls,
				"benefit recommendations":     benefit.calls,
				"advisor recommendations":     advisor.calls,
				"disk metrics":                fm.calls,
			} {
				if got != wantCalls {
					t.Errorf("%s fetched %d times, want %d", name, got, wantCalls)
				}
			}
			if st.recsUpsertCalled != tt.wantChecks {
				t.Fatalf("recommendation upsert called = %v, want %v", st.recsUpsertCalled, tt.wantChecks)
			}
			// Every run records one :SyncRun; a skipped run carries no coverage.
			if len(st.recordedRuns) != 1 || st.recordedRuns[0].ChecksRan != tt.wantChecks {
				t.Fatalf("recorded runs = %+v, want one with checks_ran %v", st.recordedRuns, tt.wantChecks)
			}
			if !tt.wantChecks && len(st.recordedCoverage) != 0 {
				t.Errorf("skipped run recorded coverage %+v, want none", st.recordedCoverage)
			}
			// Only a run whose checks ran gets a change summary.
			if (st.recordedSummary != nil) != tt.wantChecks {
				t.Errorf("recorded summary = %+v, want one only when checks ran (%v)", st.recordedSummary, tt.wantChecks)
			}
			if tt.wantChecks {
				// No reservation-pricing source is wired, so the estimator did not run and
				// its kind is not swept; the orphan checks evaluated 0 candidates, so the
				// prior orphan finding is resolved.
				wantKinds := []string{"disk-retier", "orphan", "reservation-waste", "savings-plan-context", "under-reserved"}
				if !slices.Equal(st.sweepKinds, wantKinds) {
					t.Errorf("sweep kinds = %v, want %v", st.sweepKinds, wantKinds)
				}
				if st.openFindings[0].Status != model.StatusStale {
					t.Errorf("prior orphan finding = %q, want stale (orphan checks evaluated, none flagged)", st.openFindings[0].Status)
				}
			}
			skipped := strings.Contains(logs.String(), "recommendation checks skipped: ")
			if skipped == tt.wantChecks {
				t.Errorf("skip log present = %v, want %v; logs: %s", skipped, !tt.wantChecks, logs.String())
			}
			if tt.wantChecks {
				return
			}
			if want := "recommendation checks skipped: " + tt.month + " is not the newest complete month"; !strings.Contains(logs.String(), want) {
				t.Errorf("logs missing %q: %s", want, logs.String())
			}
			if len(st.openFindings) != 1 || st.openFindings[0].Status != model.StatusOpen {
				t.Errorf("findings = %+v, want the prior finding untouched and open", st.openFindings)
			}
		})
	}
}

func metricsTestService(fm port.PlatformMetrics, st port.GraphStore) *SyncService {
	return &SyncService{
		metrics: fm,
		store:   st,
		cfg:     SyncConfig{Month: "2026-05", MetricsLookbackDays: 14, SettleHorizonDays: 3},
		logger:  zerolog.Nop(),
	}
}

// TestIngestDiskMetrics_StampsDistinctKeysFiltersOSDiskOneUpsert covers the core
// invariants: OS disks (LUN<0) are filtered before the source call, the window is
// derived from run.Timestamp + config, exactly ONE UpsertDiskMetrics carries the full
// batch, and N distinct targets yield N distinct STAMPED keys with AsOfRun=run.ID
// (without the stamp every metric would MERGE on key="" and collapse).
func TestIngestDiskMetrics_StampsDistinctKeysFiltersOSDiskOneUpsert(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	fm := &fakeMetrics{}
	svc := metricsTestService(fm, st)
	run := model.SyncRun{ID: "run-1", Timestamp: time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)}
	attachments := []model.DiskAttachmentEdge{
		{VMResourceID: "vm1", DiskResourceID: "diska", LUN: 0},
		{VMResourceID: "vm1", DiskResourceID: "diskb", LUN: 1},
		{VMResourceID: "vm1", DiskResourceID: "osdisk", LUN: -1}, // OS disk — must be filtered.
	}

	if err := svc.ingestDiskMetrics(context.Background(), run, attachments, zerolog.Nop()); err != nil {
		t.Fatalf("ingestDiskMetrics: %v", err)
	}

	if len(fm.gotTargets) != 2 {
		t.Fatalf("source saw %d targets, want 2 (OS disk LUN<0 filtered)", len(fm.gotTargets))
	}
	for _, tg := range fm.gotTargets {
		if tg.LUN < 0 {
			t.Errorf("OS disk reached the source: %+v", tg)
		}
	}
	wantTo := run.Timestamp.Add(-3 * 24 * time.Hour)
	if !fm.gotWindow.To.Equal(wantTo) || fm.gotWindow.Label != "P14D" {
		t.Errorf("window = %+v, want To %v label P14D", fm.gotWindow, wantTo)
	}

	if len(st.diskMetricBatches) != 1 {
		t.Fatalf("UpsertDiskMetrics called %d times, want exactly 1 (single terminal upsert)", len(st.diskMetricBatches))
	}
	batch := st.diskMetricBatches[0]
	if len(batch) != 2 {
		t.Fatalf("batch has %d metrics, want 2 (full batch)", len(batch))
	}
	keys := map[string]bool{}
	for _, m := range batch {
		if m.Key == "" {
			t.Errorf("metric %q has empty key (unstamped → MERGE collapse)", m.ResourceID)
		}
		if m.Key != model.DiskMetricKey(m.ResourceID, m.LUN, m.Window) {
			t.Errorf("metric %q key not derived from DiskMetricKey", m.ResourceID)
		}
		if m.AsOfRun != run.ID {
			t.Errorf("metric %q AsOfRun = %q, want %q", m.ResourceID, m.AsOfRun, run.ID)
		}
		keys[m.Key] = true
	}
	if len(keys) != 2 {
		t.Fatalf("got %d distinct keys, want 2 (conservation: N targets → N distinct keys)", len(keys))
	}
}

// TestIngestDiskMetrics_TransportErrorAbortsBeforeUpsert pins abort-before-write: a
// source error (e.g. 403 Monitor Reader missing) returns an error and the terminal
// upsert is never called, so prior :DiskMetric survives.
func TestIngestDiskMetrics_TransportErrorAbortsBeforeUpsert(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	fm := &fakeMetrics{err: errors.New("status 403: forbidden")}
	svc := metricsTestService(fm, st)
	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC()}
	attachments := []model.DiskAttachmentEdge{{VMResourceID: "vm1", DiskResourceID: "diska", LUN: 0}}

	if err := svc.ingestDiskMetrics(context.Background(), run, attachments, zerolog.Nop()); err == nil {
		t.Fatal("expected transport error to abort ingest")
	}
	if len(st.diskMetricBatches) != 0 {
		t.Fatalf("UpsertDiskMetrics must not run on a transport error, got %d calls", len(st.diskMetricBatches))
	}
}

// TestIngestDiskMetrics_NoDataTargetDropped confirms a per-target no-data drop (from the
// source) upserts only the surviving targets — the service persists exactly what the
// source returned, never fabricating a metric for the dropped disk.
func TestIngestDiskMetrics_NoDataTargetDropped(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	fm := &fakeMetrics{dropDiskIDs: map[string]bool{"diskb": true}}
	svc := metricsTestService(fm, st)
	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC()}
	attachments := []model.DiskAttachmentEdge{
		{VMResourceID: "vm1", DiskResourceID: "diska", LUN: 0},
		{VMResourceID: "vm1", DiskResourceID: "diskb", LUN: 1},
	}

	if err := svc.ingestDiskMetrics(context.Background(), run, attachments, zerolog.Nop()); err != nil {
		t.Fatalf("ingestDiskMetrics: %v", err)
	}
	if len(st.diskMetricBatches) != 1 {
		t.Fatalf("want exactly 1 upsert, got %d", len(st.diskMetricBatches))
	}
	if batch := st.diskMetricBatches[0]; len(batch) != 1 || batch[0].ResourceID != "diska" {
		t.Fatalf("batch = %+v, want only diska (diskb dropped for no data)", st.diskMetricBatches[0])
	}
}

// TestIngestDiskMetrics_NoTargetsSkips confirms a scope with only OS disks makes no
// source call and no upsert (no spurious Monitor request, no empty-batch wipe).
func TestIngestDiskMetrics_NoTargetsSkips(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	fm := &fakeMetrics{}
	svc := metricsTestService(fm, st)
	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC()}
	attachments := []model.DiskAttachmentEdge{{VMResourceID: "vm1", DiskResourceID: "osdisk", LUN: -1}}

	if err := svc.ingestDiskMetrics(context.Background(), run, attachments, zerolog.Nop()); err != nil {
		t.Fatalf("ingestDiskMetrics: %v", err)
	}
	if fm.calls != 0 {
		t.Fatalf("source called %d times, want 0 (no data-disk targets)", fm.calls)
	}
	if len(st.diskMetricBatches) != 0 {
		t.Fatalf("UpsertDiskMetrics called %d times, want 0", len(st.diskMetricBatches))
	}
}

// TestSync_WiresDiskMetricsIntoPipeline is the regression guard against the exact bug
// this change fixes: the metrics ingest was BUILT but never wired into Sync(). It drives
// a full cost sync with a wired metrics source + pricing source and a VM carrying a data
// disk, and asserts UpsertDiskMetrics actually fired (with stamped keys) during the run.
func TestSync_WiresDiskMetricsIntoPipeline(t *testing.T) {
	t.Parallel()

	st := &fakeStore{
		census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
		sumTotal:          8607.75,
		sumByKey:          map[string]float64{"contoso-db": 6420.35, "reservations": 2187.40},
		amortViewTotal:    8607.75,
		amortViewCategory: map[string]float64{"reservation": 2187.40, "storage": 6420.35},
		amortViewComp:     map[string]float64{"reservation-waste": 2187.40, "contoso-db": 6420.35},
	}
	costRows := []model.CostRow{
		{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 6420.35, Currency: "EUR"},
		{ResourceID: "/providers/microsoft.capacity/reservationOrders/abc", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 2187.40, Currency: "EUR"},
	}
	// A VM with one attached data disk (LUN 0) → CollectDiskAttachments yields one
	// data-disk target, so the ingest has something to pull.
	resources := append(sampleResources(), model.Resource{
		IDRaw:          "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/virtualmachines/vm1",
		Name:           "vm1",
		Type:           "microsoft.compute/virtualmachines",
		SubscriptionID: "s1",
		ResourceGroup:  "rg1",
		DataDisks: []model.DiskAttachment{
			{LUN: 0, Caching: "None", DiskID: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/diskA"},
		},
	})
	az := &fakeAzure{resources: resources, containers: sampleContainers(), subs: subs("s1")}
	fm := &fakeMetrics{}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, &fakePricing{}, nil, fm, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if fm.calls != 1 {
		t.Fatalf("metrics source called %d times, want exactly 1 (wired into the sync)", fm.calls)
	}
	if len(st.diskMetricBatches) != 1 {
		t.Fatalf("UpsertDiskMetrics fired %d times during Sync, want 1 (metrics ingest not wired!)", len(st.diskMetricBatches))
	}
	batch := st.diskMetricBatches[0]
	if len(batch) != 1 || batch[0].Key == "" || batch[0].AsOfRun == "" {
		t.Fatalf("upserted batch = %+v, want 1 metric with stamped key+as_of_run", batch)
	}
}

// TestSync_PassesMetricWindowToRetier guards the only path the metric window takes to
// the detector: Sync derives IOWindowHours from diskMetricWindow (14-day default → 336 h).
// A disk with a full 336-hour series must get a finding with no unobserved hour; an unset
// window would fail the sync instead.
func TestSync_PassesMetricWindowToRetier(t *testing.T) {
	t.Parallel()

	idleP20 := p30Candidate()
	idleP20.DiskTier, idleP20.SizeGiB, idleP20.ProvisionedIOPS, idleP20.ProvisionedMBps = "P20", 512, 2300, 150
	idleP20.IOOps, idleP20.IOBytes = make([]float64, 336), make([]float64, 336)
	st := &fakeStore{
		census:              model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
		sumTotal:            100,
		sumByKey:            map[string]float64{"contoso-db": 100},
		amortViewTotal:      100,
		amortViewCategory:   map[string]float64{"storage": 100},
		amortViewComp:       map[string]float64{"contoso-db": 100},
		rightsizeCandidates: []model.DiskRightsizeCandidate{idleP20},
	}
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	cfg := costConfig()
	cfg.MetricsLookbackDays = 0 // the default applies

	// The disk's bill is p30Candidate's one 137 EUR line.
	fc := &fakeFindingContext{contexts: map[string]model.FindingContext{idleP20.ResourceID: {Bill: model.NewMoney(137, "EUR")}}}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, retierPricing(), nil, nil, st, fc, st, st, cfg, zerolog.Nop())
	svc.now = juneClock

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	var found bool
	for _, batch := range st.recsUpsertBatches {
		for _, r := range batch {
			if r.Kind == model.KindDiskRetier && strings.Contains(r.DetailJSON, `"hours_observed":336,"unobserved_hours":0`) {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no disk-retier finding over the full 336-hour window; batches %+v", st.recsUpsertBatches)
	}
}

// TestSync_EnrichmentFailuresAbortBeforeUpsert: a re-tier saving above its
// target's bill, or a failed finding-context read, fails the sync before any
// recommendation write, so the stale sweep never runs on a bad batch.
func TestSync_EnrichmentFailuresAbortBeforeUpsert(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		fc        *fakeFindingContext
		wantGuard bool
	}{
		// The idle P20 saves about 99.99 EUR of its 137 EUR line; a 50 EUR bill is below that.
		{"saving above the bill", &fakeFindingContext{contexts: map[string]model.FindingContext{p30Candidate().ResourceID: {Bill: model.NewMoney(50, "EUR")}}}, true},
		{"context read fails", &fakeFindingContext{err: errors.New("neo4j down")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idleP20 := p30Candidate()
			idleP20.DiskTier, idleP20.SizeGiB, idleP20.ProvisionedIOPS, idleP20.ProvisionedMBps = "P20", 512, 2300, 150
			idleP20.IOOps, idleP20.IOBytes = make([]float64, 336), make([]float64, 336)
			st := &fakeStore{
				census:              model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
				sumTotal:            100,
				sumByKey:            map[string]float64{"contoso-db": 100},
				amortViewTotal:      100,
				amortViewCategory:   map[string]float64{"storage": 100},
				amortViewComp:       map[string]float64{"contoso-db": 100},
				rightsizeCandidates: []model.DiskRightsizeCandidate{idleP20},
			}
			costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, retierPricing(), nil, nil, st, tc.fc, st, st, costConfig(), zerolog.Nop())
			svc.now = juneClock

			_, err := svc.Sync(context.Background())
			if err == nil {
				t.Fatal("Sync succeeded, want an error")
			}
			if errors.Is(err, model.ErrBillGuard) != tc.wantGuard {
				t.Errorf("errors.Is(err, ErrBillGuard) = %v, want %v (err %v)", !tc.wantGuard, tc.wantGuard, err)
			}
			if st.recsUpsertCalled || len(st.recsUpsertBatches) != 0 {
				t.Errorf("recommendations were upserted despite the failure")
			}
		})
	}
}

// Relation-edge ordering: the VM disk writer always runs at step 4b; the relation writers
// run at step 4b (before archive) without --month and after the cost pass with --month.
// The VMSS disk slice goes to its own writer, never to the VM writer or the metrics pull.
func TestSync_RelationWriteOrder(t *testing.T) {
	t.Parallel()

	const vmssID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachinescalesets/pool"
	tests := []struct {
		name       string
		month      bool
		wantBefore string // the relation writers come right after this call
	}{
		{"without month: step 4b, before archive", false, "ATTACHES_DISK:vm"},
		{"with month: after the cost pass", true, "ReplaceCostLines"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := &fakeStore{
				census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
				sumTotal:          100,
				sumByKey:          map[string]float64{"contoso-db": 100},
				amortViewTotal:    100,
				amortViewCategory: map[string]float64{"storage": 100},
				amortViewComp:     map[string]float64{"contoso-db": 100},
			}
			resources := append(sampleResources(), model.Resource{
				IDRaw: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/virtualmachines/vm1", Name: "vm1",
				Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", ResourceGroup: "rg1",
				DataDisks: []model.DiskAttachment{{LUN: 0, Caching: "None", DiskID: "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/diskA"}},
			})
			az := &fakeAzure{resources: resources, containers: sampleContainers(), subs: subs("s1"),
				vmssInstances: []model.VMSSInstance{{IDRaw: vmssID + "/virtualMachines/0", Disks: []model.DiskAttachment{
					{LUN: -1, DiskID: "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/os0"}, // OS disk
					{LUN: 0, DiskID: "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/pvc0"},
				}}}}
			cfg := testConfig()
			var cost *fakeCost
			if tt.month {
				cfg = costConfig()
				cost = &fakeCost{rows: []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}}
			} else {
				cost = &fakeCost{}
			}
			fm := &fakeMetrics{}
			svc := NewSyncService(az, cost, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, &fakePricing{}, nil, fm, st, &fakeFindingContext{}, st, st, cfg, zerolog.Nop())
			svc.now = juneClock

			if _, err := svc.Sync(context.Background()); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if len(st.calls) == 0 || st.calls[0] != "ATTACHES_DISK:vm" {
				t.Fatalf("calls = %v, want the VM disk writer first (step 4b)", st.calls)
			}
			idx := slices.Index(st.calls, "HAS_NIC")
			if idx < 1 || st.calls[idx-1] != tt.wantBefore {
				t.Fatalf("calls = %v, want HAS_NIC right after %s", st.calls, tt.wantBefore)
			}
			want := []string{"HAS_NIC", "USES_PUBLIC_IP", "IN_LB_POOL", "PRIVATE_LINK_TO", "HAS_NODE_POOL", "MANAGES_RG", "ATTACHES_DISK:" + model.DiskSourceVMSSInstance}
			if got := st.calls[idx : idx+len(want)]; !slices.Equal(got, want) {
				t.Fatalf("relation writers = %v, want %v", got, want)
			}
			archive := slices.Index(st.calls, "ArchiveStale")
			if !tt.month && archive < idx {
				t.Fatalf("calls = %v, want relation writers before archive without --month", st.calls)
			}
			if len(st.diskAttachments) != 1 || len(st.vmssDiskAttachments) != 2 {
				t.Fatalf("vm slice = %d, vmss slice = %d; want 1 and 2", len(st.diskAttachments), len(st.vmssDiskAttachments))
			}
			if tt.month && (len(fm.gotTargets) != 1 || fm.gotTargets[0].VMResourceID == vmssID) {
				t.Fatalf("metrics targets = %+v, want the VM data disk only", fm.gotTargets)
			}
		})
	}
}

// TestSync_AKSOrphanEnrichedFromCrawl: sync hands the enrichment pass the
// crawl's MANAGES_RG edges and tags, so an orphan disk in a cluster's node resource
// group is written with the cluster's name and its PVC, and a non-AKS orphan is not.
func TestSync_AKSOrphanEnrichedFromCrawl(t *testing.T) {
	t.Parallel()

	const (
		aksDisk   = "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/pvc-1"
		plainDisk = "/subscriptions/s1/resourceGroups/rg2/providers/microsoft.compute/disks/data-0"
	)
	orphan := func(id string) model.OrphanDiskCandidate {
		return model.OrphanDiskCandidate{
			ResourceID: id, Name: id[strings.LastIndex(id, "/")+1:], DiskState: "Unattached",
			LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			CostAmounts:             []float64{10}, CostCurrencies: []string{"EUR"},
		}
	}
	st := &fakeStore{
		census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 5, LiveResources: 5, LiveResourceGroups: 1},
		sumTotal:          100,
		sumByKey:          map[string]float64{"contoso-db": 100},
		amortViewTotal:    100,
		amortViewCategory: map[string]float64{"storage": 100},
		amortViewComp:     map[string]float64{"contoso-db": 100},
		orphanCandidates:  []model.OrphanDiskCandidate{orphan(aksDisk), orphan(plainDisk)},
	}
	resources := append(sampleResources(),
		model.Resource{IDRaw: "/subscriptions/s1/resourceGroups/rg-aks/providers/Microsoft.ContainerService/managedClusters/aks-one",
			Name: "aks-one", Type: "Microsoft.ContainerService/managedClusters", SubscriptionID: "s1", ResourceGroup: "rg-aks", NodeResourceGroup: "RG1"},
		model.Resource{IDRaw: aksDisk, Name: "pvc-1", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg1",
			Tags: map[string]any{"kubernetes.io-created-for-pvc-namespace": "ns-a", "kubernetes.io-created-for-pvc-name": "claim-a"}},
		model.Resource{IDRaw: plainDisk, Name: "data-0", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg2"},
	)
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: resources, containers: sampleContainers(), subs: subs("s1")}
	fc := &fakeFindingContext{contexts: map[string]model.FindingContext{aksDisk: {Bill: model.NewMoney(10, "EUR")}, plainDisk: {Bill: model.NewMoney(10, "EUR")}}}
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, fc, st, st, costConfig(), zerolog.Nop())
	svc.now = juneClock

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got := map[string]model.Recommendation{}
	for _, batch := range st.recsUpsertBatches {
		for _, r := range batch {
			if r.Kind == model.KindOrphan {
				got[r.TargetResourceID] = r
			}
		}
	}
	if r := got[aksDisk]; r.AKSCluster != "aks-one" || !strings.Contains(r.DetailJSON, `"pvc_name":"claim-a"`) ||
		!strings.Contains(r.DetailJSON, `"pvc_namespace":"ns-a"`) {
		t.Errorf("AKS orphan = cluster %q detail %s, want aks-one with its PVC", r.AKSCluster, r.DetailJSON)
	}
	if r, ok := got[plainDisk]; !ok || r.AKSCluster != "" || strings.Contains(r.DetailJSON, "pvc_") {
		t.Errorf("plain orphan = %+v (present %v), want no cluster and no PVC", r, ok)
	}
}

// TestSync_KeptByTagFromCrawl: sync reads the crawl's azurecostmap tag, so
// an orphan on a resource tagged "Keep, mute" is written with KeptByTag and a plain one
// is not, and the unknown flag is warned about exactly once.
func TestSync_KeptByTagFromCrawl(t *testing.T) {
	t.Parallel()

	const (
		keptDisk  = "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/keeper"
		plainDisk = "/subscriptions/s1/resourceGroups/rg2/providers/microsoft.compute/disks/data-0"
	)
	orphan := func(id string) model.OrphanDiskCandidate {
		return model.OrphanDiskCandidate{
			ResourceID: id, Name: id[strings.LastIndex(id, "/")+1:], DiskState: "Unattached",
			LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			CostAmounts:             []float64{10}, CostCurrencies: []string{"EUR"},
		}
	}
	st := &fakeStore{
		census:            model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 5, LiveResources: 5, LiveResourceGroups: 1},
		sumTotal:          100,
		sumByKey:          map[string]float64{"contoso-db": 100},
		amortViewTotal:    100,
		amortViewCategory: map[string]float64{"storage": 100},
		amortViewComp:     map[string]float64{"contoso-db": 100},
		orphanCandidates:  []model.OrphanDiskCandidate{orphan(keptDisk), orphan(plainDisk)},
	}
	resources := append(sampleResources(),
		model.Resource{IDRaw: keptDisk, Name: "keeper", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg1",
			Tags: map[string]any{"AzureCostMap": "Keep, mute"}},
		model.Resource{IDRaw: plainDisk, Name: "data-0", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg2"},
	)
	costRows := []model.CostRow{{ResourceID: "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a", SubscriptionID: "s1", ChargeType: "Usage", Amount: 100, Currency: "EUR"}}
	az := &fakeAzure{resources: resources, containers: sampleContainers(), subs: subs("s1")}
	fc := &fakeFindingContext{contexts: map[string]model.FindingContext{keptDisk: {Bill: model.NewMoney(10, "EUR")}, plainDisk: {Bill: model.NewMoney(10, "EUR")}}}
	var logs bytes.Buffer
	svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, fc, st, st, costConfig(), zerolog.New(&logs))
	svc.now = juneClock

	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got := map[string]model.Recommendation{}
	for _, batch := range st.recsUpsertBatches {
		for _, r := range batch {
			if r.Kind == model.KindOrphan {
				got[r.TargetResourceID] = r
			}
		}
	}
	if r, ok := got[keptDisk]; !ok || !r.KeptByTag {
		t.Errorf("kept orphan = %+v (present %v), want KeptByTag", r, ok)
	}
	if r, ok := got[plainDisk]; !ok || r.KeptByTag {
		t.Errorf("plain orphan = %+v (present %v), want not kept", r, ok)
	}
	if n := strings.Count(logs.String(), "unknown azurecostmap tag flag ignored"); n != 1 ||
		!strings.Contains(logs.String(), `"flag":"mute"`) {
		t.Errorf("warnings = %d, logs %s; want one warning for flag mute", n, logs.String())
	}
}

// A relation write error aborts the sync.
func TestSync_RelationWriteErrorAborts(t *testing.T) {
	t.Parallel()

	st := &fakeStore{relationErr: errors.New("boom")}
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, &fakeCost{}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, testConfig(), zerolog.Nop())
	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("expected a relation write error to abort the sync")
	}
	if st.archiveCalled {
		t.Fatal("archive must not run after a failed relation write")
	}
}
