package service

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var _ port.GraphReader = (*fakeGraphReader)(nil)

// fakeGraphReader returns canned rows. total is the independent focus total: it is
// returned as-is, never re-summed from rows, so a test can make it diverge.
type fakeGraphReader struct {
	periods   []string
	focus     model.GraphFocusRow
	found     bool
	rows      []model.GraphResourceRow
	total     float64
	links     []model.GraphDiskLink
	gotLinks  []string
	attach    model.AttachmentInput
	attachErr error
	nodes     []model.GraphNode
	gotIDs    []string // the resource ids of the last GraphNodes call
}

func (f *fakeGraphReader) GraphNodes(_ context.Context, _ string, ids, rgs []string) ([]model.GraphNode, error) {
	f.gotIDs = ids
	want := make(map[string]bool, len(ids)+len(rgs))
	for _, id := range ids {
		want[resourceID(id)] = true
	}
	for _, id := range rgs {
		want[model.GraphRef{Kind: model.GraphKindResourceGroup, Key: id}.ID()] = true
	}
	var out []model.GraphNode
	for _, n := range f.nodes {
		if want[n.ID] {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeGraphReader) GraphAttachments(context.Context, string) (model.AttachmentInput, error) {
	return f.attach, f.attachErr
}

func (f *fakeGraphReader) MonthSynced(_ context.Context, month string) (bool, error) {
	return slices.Contains(f.periods, month), nil
}

func (f *fakeGraphReader) GraphFocus(context.Context, string, model.GraphRef) (model.GraphFocusRow, bool, error) {
	return f.focus, f.found, nil
}

func (f *fakeGraphReader) GraphContainer(context.Context, string, model.GraphRef) ([]model.GraphResourceRow, float64, error) {
	return f.rows, f.total, nil
}

func (f *fakeGraphReader) GraphDiskLinks(_ context.Context, _ string, ids []string) ([]model.GraphDiskLink, error) {
	f.gotLinks = ids
	return f.links, nil
}

const testMonth = "2026-11"

func rgFocus() model.GraphFocusRow {
	return model.GraphFocusRow{
		Node: model.GraphNode{ID: "resource-group:/subscriptions/s1/resourcegroups/rg1", Kind: model.GraphKindResourceGroup,
			Name: "rg1", ParentID: "subscription:s1", ParentName: "Sub1"},
		Ancestors: []model.GraphNode{{ID: "tenant:t1"}, {ID: "subscription:s1"}},
	}
}

func liveRes(id, name string, amount float64) model.GraphResourceRow {
	return model.GraphResourceRow{ResourceID: id, Name: name, Amount: amount,
		Meta: model.GraphMeta{Type: "p/r", Status: "live"}}
}

func runGraph(t *testing.T, f *fakeGraphReader, limit int) model.Graph {
	t.Helper()
	g, err := NewGraphService(f, zerolog.Nop()).Graph(context.Background(), testMonth, model.GraphRef{Kind: "x"}, limit, "EUR")
	if err != nil {
		t.Fatalf("Graph: %v", err)
	}
	return g
}

// newFake starts total at Σ rows (the consistent case); tests override f.total to
// make the independent total diverge.
func newFake(focus model.GraphFocusRow, rows ...model.GraphResourceRow) *fakeGraphReader {
	total := 0.0
	for _, r := range rows {
		total += r.Amount
	}
	return &fakeGraphReader{periods: []string{testMonth}, focus: focus, found: true, rows: rows, total: total}
}

// assertConserves checks Σ non-stub nodes + rest == focus EUR within 0.01 EUR.
func assertConserves(t *testing.T, g model.Graph) {
	t.Helper()
	sum := 0.0
	for _, n := range g.Nodes {
		if !n.Stub {
			sum += n.Amount
		}
	}
	if g.Rest != nil {
		sum += g.Rest.Amount
	}
	if math.Abs(sum-g.Focus.Amount) > 0.01 {
		t.Fatalf("Σ children + rest = %.4f, focus = %.4f", sum, g.Focus.Amount)
	}
}

func TestGraph_TopNPlusRestConservesAmount(t *testing.T) {
	t.Parallel()
	f := newFake(rgFocus(),
		liveRes("a", "a", 50), liveRes("b", "b", 30.5), liveRes("c", "c", 10.25), liveRes("d", "d", 9.25), liveRes("e", "e", 0.01))
	g := runGraph(t, f, 2)
	if len(g.Nodes) != 2 || g.Rest == nil || g.Rest.Count != 3 {
		t.Fatalf("nodes=%d rest=%+v, want 2 nodes and rest of 3", len(g.Nodes), g.Rest)
	}
	if math.Abs(g.Rest.Amount-19.51) > 1e-9 {
		t.Fatalf("rest amount = %v, want 19.51", g.Rest.Amount)
	}
	if g.Focus.ChildCount != 5 {
		t.Fatalf("focus child_count = %d, want 5", g.Focus.ChildCount)
	}
	assertConserves(t, g)
}

func TestGraph_RestNullWhenUnderLimit(t *testing.T) {
	t.Parallel()
	g := runGraph(t, newFake(rgFocus(), liveRes("a", "a", 1), liveRes("b", "b", 2)), 2)
	if g.Rest != nil {
		t.Fatalf("rest = %+v, want nil", g.Rest)
	}
	assertConserves(t, g)
}

func TestGraph_InconsistentFocusTotalIsError(t *testing.T) {
	t.Parallel()
	f := newFake(rgFocus(), liveRes("a", "a", 10), liveRes("b", "b", 5))
	f.total = 15.02
	_, err := NewGraphService(f, zerolog.Nop()).Graph(context.Background(), testMonth, model.GraphRef{}, 1, "EUR")
	if err == nil {
		t.Fatal("want conservation error when rows ≠ independent total")
	}
}

// TestGraph_FloatDriftWithinToleranceConserves: the independent total sits 0.005 EUR off
// Σ rows (float drift between two aggregations); that is inside 0.01 EUR, so it passes and
// the focus carries the independent total, not the row sum.
func TestGraph_FloatDriftWithinToleranceConserves(t *testing.T) {
	t.Parallel()
	f := newFake(rgFocus(), liveRes("a", "a", 10), liveRes("b", "b", 5))
	f.total = 15.005
	g := runGraph(t, f, 1)
	if g.Focus.Amount != 15.005 {
		t.Fatalf("focus amount = %v, want the independent total 15.005", g.Focus.Amount)
	}
	if g.Rest == nil || g.Rest.Count != 1 || g.Rest.Amount != 5 {
		t.Fatalf("rest = %+v, want 1 child of 5 EUR", g.Rest)
	}
}

// TestGraph_TenantThreeSubsNestedRGsLimitOneConserves: a tenant focus over three
// subscriptions with nested RGs (and one RG-less resource) at limit=1 keeps the
// largest subscription and rolls the other two into rest; Σ kept + rest equals the
// hand-written independent total.
func TestGraph_TenantThreeSubsNestedRGsLimitOneConserves(t *testing.T) {
	t.Parallel()
	focus := model.GraphFocusRow{Node: model.GraphNode{ID: "tenant:t1", Kind: model.GraphKindTenant, Name: "root"}}
	row := func(id, sub, rg string, amount float64) model.GraphResourceRow {
		r := liveRes(id, id, amount)
		r.SubscriptionID, r.SubscriptionName = sub, sub
		if rg != "" {
			r.ResourceGroupID, r.ResourceGroupName, r.ResourceGroupStatus = rg, rg, "live"
		}
		return r
	}
	f := newFake(focus,
		row("r1", "s1", "s1/rg1", 40), row("r2", "s1", "s1/rg1", 10), row("r3", "s1", "s1/rg2", 25.5),
		row("r4", "s2", "s2/rg1", 30), row("r5", "s2", "", 2.25),
		row("r6", "s3", "s3/rg1", 12), row("r7", "s3", "s3/rg2", -1.75),
	)
	f.total = 118 // written by hand: 75.5 + 32.25 + 10.25
	g := runGraph(t, f, 1)

	if len(g.Nodes) != 1 || g.Nodes[0].ID != "subscription:s1" || g.Nodes[0].Amount != 75.5 || g.Nodes[0].ChildCount != 2 {
		t.Fatalf("kept = %+v, want only subscription:s1 75.5 EUR with 2 RGs", g.Nodes)
	}
	if g.Rest == nil || g.Rest.Count != 2 || math.Abs(g.Rest.Amount-42.5) > 1e-9 {
		t.Fatalf("rest = %+v, want 2 subscriptions 42.5 EUR", g.Rest)
	}
	if g.Focus.Amount != 118 || g.Focus.ChildCount != 3 {
		t.Fatalf("focus = %+v, want 118 EUR and 3 subscriptions", g.Focus)
	}
	if sum := g.Nodes[0].Amount + g.Rest.Amount; math.Abs(sum-118) > 0.01 {
		t.Fatalf("Σ kept + rest = %v, want 118", sum)
	}
}

func TestGraph_NegativeChildSortsLastAndStillConserves(t *testing.T) {
	t.Parallel()
	f := newFake(rgFocus(), liveRes("neg", "neg", -7.5), liveRes("a", "a", 3), liveRes("zero", "zero", 0))
	g := runGraph(t, f, 50)
	if last := g.Nodes[len(g.Nodes)-1]; last.ID != "resource:neg" {
		t.Fatalf("last node = %s, want resource:neg", last.ID)
	}
	assertConserves(t, g)
	g = runGraph(t, f, 1)
	if g.Rest == nil || math.Abs(g.Rest.Amount-(-7.5)) > 1e-9 {
		t.Fatalf("rest = %+v, want amount -7.5 (zero + neg)", g.Rest)
	}
	assertConserves(t, g)
}

func TestGraph_SortAmountThenNameThenID(t *testing.T) {
	t.Parallel()
	f := newFake(rgFocus(), liveRes("id2", "same", 5), liveRes("id1", "same", 5), liveRes("x", "alpha", 5), liveRes("y", "big", 9))
	g := runGraph(t, f, 50)
	want := []string{"resource:y", "resource:x", "resource:id1", "resource:id2"}
	for i, w := range want {
		if g.Nodes[i].ID != w {
			t.Fatalf("order[%d] = %s, want %s", i, g.Nodes[i].ID, w)
		}
	}
}

func TestGraph_SubscriptionWithoutStatusIsKept(t *testing.T) {
	t.Parallel()
	focus := model.GraphFocusRow{Node: model.GraphNode{ID: "tenant:t1", Kind: model.GraphKindTenant, Name: "root"}}
	// Live inventory with 0 EUR under a subscription that has no status: the
	// subscription has a passing child, so it is kept with child_count 1.
	row := liveRes("r1", "r1", 0)
	row.SubscriptionID, row.SubscriptionName = "s1", "Sub1"
	row.ResourceGroupID, row.ResourceGroupName, row.ResourceGroupStatus = "rg1", "rg1", "live"
	g := runGraph(t, newFake(focus, row), 50)
	if len(g.Nodes) != 1 || g.Nodes[0].ID != "subscription:s1" || g.Nodes[0].ChildCount != 1 {
		t.Fatalf("nodes = %+v, want subscription:s1 with child_count 1", g.Nodes)
	}
	if g.Nodes[0].Meta.Status != "" {
		t.Fatalf("subscription status = %q, want empty", g.Nodes[0].Meta.Status)
	}
}

func TestGraph_ZeroCostStubExcluded_NegativeStubIncluded_LiveZeroCostInventoryIncluded(t *testing.T) {
	t.Parallel()
	stub := func(id string, amount float64) model.GraphResourceRow {
		return model.GraphResourceRow{ResourceID: id, Name: id, Amount: amount, Meta: model.GraphMeta{Type: "cost-only", Status: "live"}}
	}
	synth := model.GraphResourceRow{ResourceID: "synthetic://x", Name: "s", Meta: model.GraphMeta{Type: "synthetic", Status: "live"}}
	archived := model.GraphResourceRow{ResourceID: "arch", Name: "arch", Meta: model.GraphMeta{Type: "p/r", Status: "archived"}}
	f := newFake(rgFocus(), stub("zero-stub", 0), stub("neg-stub", -1.25), liveRes("inv", "inv", 0), synth, archived)
	g := runGraph(t, f, 50)
	got := map[string]bool{}
	for _, n := range g.Nodes {
		got[n.ID] = true
	}
	if got["resource:zero-stub"] || got["resource:synthetic://x"] || got["resource:arch"] {
		t.Fatalf("zero-cost stub / synthetic / archived must be excluded: %v", got)
	}
	if !got["resource:neg-stub"] || !got["resource:inv"] || len(got) != 2 {
		t.Fatalf("negative stub and live zero-cost inventory must be kept: %v", got)
	}
	if g.Focus.ChildCount != 2 {
		t.Fatalf("child_count = %d, want 2", g.Focus.ChildCount)
	}
	assertConserves(t, g)
}

func TestGraph_ResourceFocusNoRestNoConservation(t *testing.T) {
	t.Parallel()
	focus := model.GraphFocusRow{Node: model.GraphNode{ID: "resource:vm1", Kind: model.GraphKindResource, Name: "vm1",
		Amount: 120, ParentID: "resource-group:rg1", ChildCount: 1}}
	f := &fakeGraphReader{periods: []string{testMonth}, focus: focus, found: true,
		links: []model.GraphDiskLink{{SourceID: "vm1", TargetID: "d1", LUN: -1, Caching: "ReadWrite",
			Neighbour: model.GraphNode{ID: "resource:d1", Kind: model.GraphKindResource, Name: "d1", Amount: 999, ParentID: "resource-group:rg1"}}}}
	g := runGraph(t, f, 1)
	if g.Rest != nil || g.Focus.Amount != 120 {
		t.Fatalf("rest=%+v focus.amount=%v, want nil and own 120", g.Rest, g.Focus.Amount)
	}
	if len(g.Nodes) != 1 || g.Nodes[0].Stub {
		t.Fatalf("nodes = %+v, want d1 non-stub (same parent)", g.Nodes)
	}
	if len(g.Edges) != 1 || g.Edges[0].Type != model.GraphEdgeAttachesDisk || g.Edges[0].LUN != -1 ||
		g.Edges[0].Source != "resource:vm1" || g.Edges[0].Target != "resource:d1" {
		t.Fatalf("edges = %+v", g.Edges)
	}
	if len(f.gotLinks) != 1 || f.gotLinks[0] != "vm1" {
		t.Fatalf("disk links queried for %v, want [vm1]", f.gotLinks)
	}
}

func TestGraph_StubNotSummed(t *testing.T) {
	t.Parallel()
	vm := liveRes("vm1", "vm1", 100)
	vm.DiskCount = 2
	f := newFake(rgFocus(), vm, liveRes("small", "small", 1))
	f.links = []model.GraphDiskLink{
		// a disk in another RG
		{SourceID: "vm1", TargetID: "d-other", Neighbour: model.GraphNode{ID: "resource:d-other", Kind: "resource",
			Name: "d-other", Amount: 500, ParentID: "resource-group:rg2", ParentName: "rg2"}},
		// a disk in this RG but cut into rest (limit 1 keeps only vm1)
		{SourceID: "vm1", TargetID: "small", LUN: 0, Neighbour: model.GraphNode{ID: "resource:small", Kind: "resource",
			Name: "small", Amount: 1, ParentID: rgFocus().Node.ID}},
	}
	g := runGraph(t, f, 1)
	stubs := 0
	for _, n := range g.Nodes {
		if n.Stub {
			stubs++
		}
	}
	if stubs != 2 || len(g.Nodes) != 3 {
		t.Fatalf("nodes = %+v, want vm1 + 2 stubs", g.Nodes)
	}
	if g.Focus.Amount != 101 {
		t.Fatalf("focus amount = %v, want 101 (stubs never summed)", g.Focus.Amount)
	}
	assertConserves(t, g)
	// Mirrored resource focus: neighbour with another parent is a stub.
	focus := model.GraphFocusRow{Node: model.GraphNode{ID: "resource:vm1", Kind: "resource", ParentID: rgFocus().Node.ID}}
	rf := &fakeGraphReader{periods: []string{testMonth}, focus: focus, found: true, links: f.links}
	g = runGraph(t, rf, 50)
	for _, n := range g.Nodes {
		if want := n.ID == "resource:d-other"; n.Stub != want {
			t.Fatalf("%s stub = %v, want %v", n.ID, n.Stub, want)
		}
	}
}

func TestGraph_AncestorsRootToParent(t *testing.T) {
	t.Parallel()
	g := runGraph(t, newFake(rgFocus(), liveRes("a", "a", 1)), 50)
	if len(g.Ancestors) != 2 || g.Ancestors[0] != "tenant:t1" || g.Ancestors[1] != "subscription:s1" {
		t.Fatalf("ancestors = %v, want [tenant:t1 subscription:s1]", g.Ancestors)
	}
	tenant := newFake(model.GraphFocusRow{Node: model.GraphNode{ID: "tenant:t1", Kind: model.GraphKindTenant}})
	if g := runGraph(t, tenant, 50); g.Ancestors == nil || len(g.Ancestors) != 0 {
		t.Fatalf("tenant ancestors = %#v, want empty non-nil", g.Ancestors)
	}
}

func TestGraph_GroupsByDirectChild(t *testing.T) {
	t.Parallel()
	focus := model.GraphFocusRow{Node: model.GraphNode{ID: "subscription:s1", Kind: model.GraphKindSubscription, Name: "Sub1"}}
	r1 := liveRes("r1", "r1", 2)
	r1.ResourceGroupID, r1.ResourceGroupName = "rg1", "rg1"
	r2 := liveRes("r2", "r2", 3)
	r2.ResourceGroupID, r2.ResourceGroupName = "rg1", "rg1"
	rgless := liveRes("r3", "r3", 4)
	g := runGraph(t, newFake(focus, r1, r2, rgless), 50)
	if len(g.Nodes) != 2 || g.Nodes[0].ID != "resource-group:rg1" || g.Nodes[0].Amount != 5 || g.Nodes[0].ChildCount != 2 ||
		g.Nodes[1].ID != "resource:r3" || g.Nodes[1].ParentID != "subscription:s1" {
		t.Fatalf("nodes = %+v", g.Nodes)
	}
	assertConserves(t, g)
}

func TestGraph_MonthNotSyncedAndUnknownNode(t *testing.T) {
	t.Parallel()
	svc := NewGraphService(&fakeGraphReader{periods: []string{"2026-10"}}, zerolog.Nop())
	if _, err := svc.Graph(context.Background(), testMonth, model.GraphRef{}, 50, "EUR"); !errors.Is(err, ErrGraphMonthNotSynced) {
		t.Fatalf("err = %v, want ErrGraphMonthNotSynced", err)
	}
	svc = NewGraphService(&fakeGraphReader{periods: []string{testMonth}}, zerolog.Nop())
	if _, err := svc.Graph(context.Background(), testMonth, model.GraphRef{}, 50, "EUR"); !errors.Is(err, ErrGraphNodeNotFound) {
		t.Fatalf("err = %v, want ErrGraphNodeNotFound", err)
	}
}
