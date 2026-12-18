package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	rootSub = "subscription:s"
	rootRG  = "resource-group:/subscriptions/s/resourcegroups/rg"
)

// displayNode is a resource node as GraphNodes returns it, under parent.
func displayNode(id string, amount float64, parent string) model.GraphNode {
	return model.GraphNode{ID: resourceID(id), Kind: model.GraphKindResource, Name: id, Amount: amount, ParentID: parent}
}

// rootGraph runs Graph on a resource focus over the estate e, with display nodes.
func rootGraph(t *testing.T, e *estate, focus, focusParent string, nodes ...model.GraphNode) (model.Graph, error) {
	t.Helper()
	f := &fakeGraphReader{
		periods: []string{testMonth}, found: true, attach: e.in, nodes: nodes,
		focus: model.GraphFocusRow{Node: model.GraphNode{ID: resourceID(focus), Kind: model.GraphKindResource, ParentID: focusParent}},
	}
	return NewGraphService(f, zerolog.Nop()).Graph(context.Background(), testMonth, model.GraphRef{Kind: model.GraphKindResource, Key: focus}, 50, "EUR")
}

func edgeSet(g model.Graph) map[string]model.GraphEdge {
	out := make(map[string]model.GraphEdge, len(g.Edges))
	for _, e := range g.Edges {
		out[e.Source+" "+e.Type+" "+e.Target+" "+e.Pool] = e
	}
	return out
}

func TestAttachments_ManagedRGNodeReachedByOutsideRootIsShared(t *testing.T) {
	t.Parallel()
	// K4: only a root INSIDE the managed RG takes a MANAGES_RG-only node
	// out of the cluster's reach. A root outside the RG reaching it directly makes it
	// reached from two roots: shared, in neither figure.
	figs := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 50).node("dx", tDisk, 6).
		node("vmo", tVM, 20).
		link("aks", model.GraphEdgeHasNodePool, "pool").
		link("vmo", model.GraphEdgeAttachesDisk, "dx").
		managed("aks", "pool", "dx").
		excl("aks", 50).union(50 + 6).
		figures(t)
	for _, root := range []string{"aks", "vmo"} {
		n, ok := reachOf(figs[root], "dx")
		if !ok || n.SharedBy != 2 {
			t.Errorf("%s: disk = %+v (in reach %v), want shared_by 2", root, n, ok)
		}
	}
	if !near(figs["vmo"].WithAttachmentsAmount, 20) || !near(figs["aks"].WithAttachmentsAmount, 50) {
		t.Errorf("figures vmo %.2f aks %.2f, want 20 and 50 (the shared disk in neither)",
			figs["vmo"].WithAttachmentsAmount, figs["aks"].WithAttachmentsAmount)
	}
}

func TestAttachments_AsOfIsOldestReachEdge(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 5).node("vm", tVM, 1).node("old", tVM, 2).node("kvpe", tPE, 1).node("kv", tKV, 3)
	e.in.Links = []model.AttachmentLink{
		{Source: "aks", Target: "pool", Type: model.GraphEdgeHasNodePool, UpdatedAt: t0.Add(time.Hour)},
		// not on any root's reach path: must not move as_of
		{Source: "kvpe", Target: "kv", Type: model.GraphEdgePrivateLinkTo, UpdatedAt: t0.Add(-48 * time.Hour)},
	}
	e.in.ManagedRGs = []model.ManagedRG{{ClusterID: "aks", RGID: rgNode, Members: []string{"pool"}, UpdatedAt: t0}}
	figs := e.excl("aks", 5).union(5).figures(t)
	if got := figs["aks"].AsOf; got == nil || !got.Equal(t0) {
		t.Errorf("aks as_of = %v, want the MANAGES_RG edge's %v (oldest; contains never counts)", got, t0)
	}
	if figs["old"].AsOf != nil {
		t.Errorf("root with no relation edge: as_of = %v, want nil", figs["old"].AsOf)
	}
}

func TestGraph_RootFocusReachCappedAt200WithConservedRest(t *testing.T) {
	t.Parallel()
	e := newEstate().node("vm", tVM, 1)
	nodes := []model.GraphNode{}
	whole := 0.0
	for i := range 230 {
		id := fmt.Sprintf("d%03d", i)
		amount := float64(i%17) + 0.25
		e.node(id, tDisk, amount).link("vm", model.GraphEdgeAttachesDisk, id)
		nodes = append(nodes, displayNode(id, amount, rootRG))
		whole += amount
	}
	e.excl("vm", whole).union(whole)
	f := &fakeGraphReader{
		periods: []string{testMonth}, found: true, attach: e.in, nodes: nodes,
		focus: model.GraphFocusRow{Node: model.GraphNode{ID: resourceID("vm"), Kind: model.GraphKindResource, ParentID: rootRG}},
	}
	g, err := NewGraphService(f, zerolog.Nop()).Graph(context.Background(), testMonth,
		model.GraphRef{Kind: model.GraphKindResource, Key: "vm"}, 50, "EUR")
	if err != nil {
		t.Fatalf("Graph: %v", err)
	}
	if len(f.gotIDs) != maxReachListed {
		t.Errorf("GraphNodes read %d resource ids, want only the %d listed (cap before the read)", len(f.gotIDs), maxReachListed)
	}
	if len(g.Nodes) != maxReachListed || g.AttachmentsRest == nil || g.AttachmentsRest.Count != 30 {
		t.Fatalf("listed %d, rest %+v; want 200 listed and 30 in rest", len(g.Nodes), g.AttachmentsRest)
	}
	listed := 0.0
	for i, n := range g.Nodes {
		listed += n.Amount
		if i > 0 && (n.Amount > g.Nodes[i-1].Amount || n.Amount == g.Nodes[i-1].Amount && n.ID < g.Nodes[i-1].ID) {
			t.Fatalf("listed reach not sorted by EUR desc then id at %d", i)
		}
	}
	if !near(listed+g.AttachmentsRest.Amount, whole) {
		t.Errorf("Σ listed %.2f + rest %.2f != Σ reach %.2f", listed, g.AttachmentsRest.Amount, whole)
	}
	if g.Attachments == nil || !near(g.Attachments.WithAttachmentsAmount, 1+whole) {
		t.Errorf("figure = %+v, want with = own 1 + whole reach %.2f", g.Attachments, whole)
	}
	if len(g.Edges) != maxReachListed {
		t.Errorf("edges = %d, want one per listed disk (none to a node cut into rest)", len(g.Edges))
	}
	if g.Rest != nil {
		t.Errorf("resource focus has rest %+v", g.Rest)
	}
}

func TestGraph_RootFocusReachConservationMismatchIsError(t *testing.T) {
	t.Parallel()
	e := newEstate().node("vm", tVM, 1).node("d", tDisk, 5).link("vm", model.GraphEdgeAttachesDisk, "d").
		excl("vm", 5).union(5)
	_, err := rootGraph(t, e, "vm", rootRG, displayNode("d", 5.5, rootRG))
	if err == nil || !strings.Contains(err.Error(), "reach conservation") {
		t.Fatalf("err = %v, want a reach conservation error", err)
	}
}

func TestGraph_RootFocusTypedEdgesManagedRGAndStubs(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const otherRG = "resource-group:/subscriptions/s/resourcegroups/other"
	const nodeRG = "/subscriptions/s/resourcegroups/mc_node"
	e := newEstate().
		node("aks", tAKS, 0).node("pool", tVMSS, 40).node("lb", tLB, 9).node("pe", tPE, 2).
		node("stub", tCost, 5).node("kv", tKV, 1)
	e.in.Links = []model.AttachmentLink{
		{Source: "aks", Target: "pool", Type: model.GraphEdgeHasNodePool, UpdatedAt: ts},
		{Source: "pool", Target: "lb", Type: model.GraphEdgeInLBPool, Pool: "a", UpdatedAt: ts},
		{Source: "pool", Target: "lb", Type: model.GraphEdgeInLBPool, Pool: "b", UpdatedAt: ts},
		{Source: "pe", Target: "aks", Type: model.GraphEdgePrivateLinkTo, UpdatedAt: ts},
		{Source: "pe", Target: "kv", Type: model.GraphEdgePrivateLinkTo, UpdatedAt: ts}, // not on the cluster's path
	}
	e.in.ManagedRGs = []model.ManagedRG{{ClusterID: "aks", RGID: nodeRG, Members: []string{"pool", "lb", "stub"}, UpdatedAt: ts}}
	e.excl("aks", 40+9+2+5).union(40 + 9 + 2 + 5)
	rgWire := model.GraphRef{Kind: model.GraphKindResourceGroup, Key: nodeRG}.ID()
	g, err := rootGraph(t, e, "aks", rootRG,
		displayNode("pool", 40, rgWire), displayNode("lb", 9, rgWire), displayNode("pe", 2, rootRG),
		displayNode("stub", 5, rgWire), displayNode("kv", 1, otherRG),
		model.GraphNode{ID: rgWire, Kind: model.GraphKindResourceGroup, Name: "mc_node", Amount: 123, ParentID: rootSub},
	)
	if err != nil {
		t.Fatalf("Graph: %v", err)
	}
	r := resourceID
	want := []string{
		r("aks") + " has_node_pool " + r("pool") + " ",
		r("pool") + " in_lb_pool " + r("lb") + " a",
		r("pool") + " in_lb_pool " + r("lb") + " b",
		r("pe") + " private_link_to " + r("aks") + " ",
		r("aks") + " manages_rg " + rgWire + " ",
		rgWire + " contains " + r("pool") + " ",
		rgWire + " contains " + r("lb") + " ",
		rgWire + " contains " + r("stub") + " ",
	}
	got := edgeSet(g)
	if len(got) != len(want) {
		t.Errorf("edges = %v, want %d", got, len(want))
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("missing edge %q", k)
		}
	}
	rg, ok := nodeOf(g, rgWire)
	if !ok || rg.Amount != 0 || !rg.Stub {
		t.Errorf("managed RG node = %+v (ok %v), want amount 0 (edge target, no cost of its own) and a stub", rg, ok)
	}
	if n, _ := nodeOf(g, r("pe")); n.Stub {
		t.Errorf("PE under the focus's parent is a stub")
	}
	if n, _ := nodeOf(g, r("lb")); !n.Stub || n.SharedBy != 1 {
		t.Errorf("LB = %+v, want a stub (other parent) with shared_by 1", n)
	}
	if _, ok := nodeOf(g, r("kv")); ok {
		t.Errorf("the key vault behind a non-root PE is listed")
	}
	a := g.Attachments
	if a == nil || !near(a.WithAttachmentsAmount, 56) || !near(a.ByType[model.GraphEdgeManagesRG], 5) ||
		!near(a.ByType[model.GraphEdgeInLBPool], 9) || a.AsOf == nil || !a.AsOf.Equal(ts) {
		t.Errorf("attachments = %+v", a)
	}
	if g.Focus.Meta.WithAttachmentsAmount == nil || *g.Focus.Meta.WithAttachmentsAmount != a.WithAttachmentsAmount {
		t.Errorf("focus meta with = %v, want %.2f", g.Focus.Meta.WithAttachmentsAmount, a.WithAttachmentsAmount)
	}
}

func nodeOf(g model.Graph, id string) (model.GraphNode, bool) {
	for _, n := range g.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return model.GraphNode{}, false
}

func TestGraph_ContainerRootCarriesAttachmentsMetaNeverSummed(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)
	f := newFake(rgFocus(), liveRes("vm1", "vm1", 100), liveRes("vm2", "vm2", 100), liveRes("lb", "lb", 12.34),
		liveRes("old", "old", 9))
	e := sharedLBEstate().node("old", tVM, 9)
	for i := range e.in.Links {
		e.in.Links[i].UpdatedAt = ts
	}
	f.attach = e.in
	g := runGraph(t, f, 50)
	assertConserves(t, g)
	if !near(g.Focus.Amount, 221.34) {
		t.Fatalf("focus amount %.2f, want 221.34 (figures never summed)", g.Focus.Amount)
	}
	vm1, _ := nodeOf(g, resourceID("vm1"))
	if w := vm1.Meta.WithAttachmentsAmount; w == nil || !near(*w, 113) || vm1.Amount != 100 {
		t.Errorf("vm1 = amount %.2f with %v, want amount 100 and with 113", vm1.Amount, w)
	}
	if a := vm1.Meta.AttachmentsAsOf; a == nil || !a.Equal(ts) {
		t.Errorf("vm1 as_of = %v, want %v", a, ts)
	}
	old, _ := nodeOf(g, resourceID("old"))
	if old.Meta.WithAttachmentsAmount == nil || *old.Meta.WithAttachmentsAmount != 9 || old.Meta.AttachmentsAsOf != nil {
		t.Errorf("root with no relation edge: with %v as_of %v, want 9 and nil", old.Meta.WithAttachmentsAmount, old.Meta.AttachmentsAsOf)
	}
	lb, _ := nodeOf(g, resourceID("lb"))
	if lb.Meta.WithAttachmentsAmount != nil || lb.SharedBy != 2 {
		t.Errorf("LB = %+v, want no figure and shared_by 2", lb)
	}
}

// failingFigures returns an estate input whose estate-wide figures fail: a K1 or K2
// mismatch (sharedLBEstate with a wrong reference), or a read error.
func failingFigures(kind string) (model.AttachmentInput, error) {
	switch kind {
	case "k1":
		return sharedLBEstate().excl("vm1", 99).in, nil
	case "k2":
		return sharedLBEstate().union(1).in, nil
	default:
		return model.AttachmentInput{}, errors.New("neo4j unavailable")
	}
}

func TestGraph_AttachmentsFailureDegradesContainerAndNonRootFocus(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"k1", "k2", "read"} {
		for _, focus := range []string{"container", "disk"} {
			t.Run(fail+"/"+focus, func(t *testing.T) {
				t.Parallel()
				var f *fakeGraphReader
				ref := model.GraphRef{Kind: "x"}
				if focus == "container" {
					f = newFake(rgFocus(), liveRes("vm1", "vm1", 100), liveRes("lb", "lb", 12.34))
				} else {
					f = &fakeGraphReader{periods: []string{testMonth}, found: true, focus: model.GraphFocusRow{
						Node: model.GraphNode{ID: resourceID("disk1"), Kind: model.GraphKindResource, ParentID: rootRG,
							Meta: model.GraphMeta{Type: tDisk}},
					}}
					ref = model.GraphRef{Kind: model.GraphKindResource, Key: "disk1"}
				}
				f.attach, f.attachErr = failingFigures(fail)
				var logs bytes.Buffer
				g, err := NewGraphService(f, zerolog.New(&logs)).Graph(context.Background(), testMonth, ref, 50, "EUR")
				if err != nil {
					t.Fatalf("Graph: %v; want the neighbourhood served without the figures", err)
				}
				if !strings.Contains(logs.String(), `"level":"warn"`) {
					t.Errorf("no warn logged: %q", logs.String())
				}
				for _, n := range append([]model.GraphNode{g.Focus}, g.Nodes...) {
					if n.SharedBy != 0 || n.Meta.WithAttachmentsAmount != nil || n.Meta.AttachmentsAsOf != nil {
						t.Errorf("%s: shared_by %d with %v as_of %v, want 0 and nulls", n.ID, n.SharedBy,
							n.Meta.WithAttachmentsAmount, n.Meta.AttachmentsAsOf)
					}
				}
				if g.Attachments != nil {
					t.Errorf("attachments = %+v, want nil", g.Attachments)
				}
				if focus == "container" {
					assertConserves(t, g)
				}
			})
		}
	}
}

func TestGraph_AttachmentsFailureFailsRootFocus(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"k1", "k2", "read"} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()
			f := &fakeGraphReader{periods: []string{testMonth}, found: true, focus: model.GraphFocusRow{
				Node: model.GraphNode{ID: resourceID("vm2"), Kind: model.GraphKindResource, ParentID: rootRG,
					Meta: model.GraphMeta{Type: tVM}},
			}}
			f.attach, f.attachErr = failingFigures(fail)
			_, err := NewGraphService(f, zerolog.Nop()).Graph(context.Background(), testMonth,
				model.GraphRef{Kind: model.GraphKindResource, Key: "vm2"}, 50, "EUR")
			want := "attachments conservation failed"
			if fail == "read" {
				want = "reading attachments"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}

// A node-pool VMSS is not a root. On a K1 mismatch the returned figures say so and it
// is served; on a read error only its root type is known, so it fails.
func TestGraph_AttachmentsFailureNodePoolVMSSFocus(t *testing.T) {
	t.Parallel()
	for fail, wantErr := range map[string]bool{"k1": false, "read": true} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()
			f := &fakeGraphReader{periods: []string{testMonth}, found: true, focus: model.GraphFocusRow{
				Node: model.GraphNode{ID: resourceID("pool"), Kind: model.GraphKindResource, ParentID: rootRG,
					Meta: model.GraphMeta{Type: tVMSS}},
			}}
			f.attach = newEstate().node("aks", tAKS, 0).node("pool", tVMSS, 50).
				link("aks", model.GraphEdgeHasNodePool, "pool").excl("aks", 99).union(50).in
			if fail == "read" {
				f.attach, f.attachErr = model.AttachmentInput{}, errors.New("neo4j unavailable")
			}
			var logs bytes.Buffer
			_, err := NewGraphService(f, zerolog.New(&logs)).Graph(context.Background(), testMonth,
				model.GraphRef{Kind: model.GraphKindResource, Key: "pool"}, 50, "EUR")
			if (err != nil) != wantErr {
				t.Fatalf("err = %v, want error %v", err, wantErr)
			}
			if !wantErr && !strings.Contains(logs.String(), `"level":"warn"`) {
				t.Errorf("no warn logged: %q", logs.String())
			}
		})
	}
}

func TestGraph_RelationEdgeWithoutUpdatedAtGivesNilAsOf(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	e := newEstate().node("vm", tVM, 1).node("nic", tNIC, 0).node("d", tDisk, 4)
	e.in.Links = []model.AttachmentLink{
		{Source: "vm", Target: "nic", Type: model.GraphEdgeHasNIC, UpdatedAt: ts},
		{Source: "vm", Target: "d", Type: model.GraphEdgeAttachesDisk}, // stored without updated_at
	}
	e.excl("vm", 4).union(4)
	g, err := rootGraph(t, e, "vm", rootRG, displayNode("nic", 0, rootRG), displayNode("d", 4, rootRG))
	if err != nil {
		t.Fatalf("Graph: %v; a missing updated_at is display-only, not an error", err)
	}
	if g.Attachments == nil || g.Attachments.AsOf != nil || g.Focus.Meta.AttachmentsAsOf != nil {
		t.Errorf("as_of = %v, meta as_of = %v; want both nil (oldest edge time unknown)",
			g.Attachments, g.Focus.Meta.AttachmentsAsOf)
	}
	if w := g.Focus.Meta.WithAttachmentsAmount; w == nil || !near(*w, 5) {
		t.Errorf("with = %v, want 5 (the figure is unaffected)", w)
	}
}

func TestGraph_VMSSRootInstanceDisksToOneDiskCountedOnce(t *testing.T) {
	t.Parallel()
	// A VMSS root with three instance-disk ATTACHES_DISK edges to the same disk node
	// (one per instance) and one to a second disk: the reach holds each disk once and
	// its EUR counts once.
	e := newEstate().node("ss", tVMSS, 30).node("d1", tDisk, 7).node("d2", tDisk, 2)
	for lun := range 3 {
		e.in.Links = append(e.in.Links, model.AttachmentLink{Source: "ss", Target: "d1", Type: model.GraphEdgeAttachesDisk, LUN: lun})
	}
	e.link("ss", model.GraphEdgeAttachesDisk, "d2").excl("ss", 7+2).union(7 + 2)
	g, err := rootGraph(t, e, "ss", rootRG, displayNode("d1", 7, rootRG), displayNode("d2", 2, rootRG))
	if err != nil {
		t.Fatalf("Graph: %v", err)
	}
	a := g.Attachments
	if a == nil || len(a.Reach) != 2 || !near(a.WithAttachmentsAmount, 30+7+2) || !near(a.ByType[model.GraphEdgeAttachesDisk], 9) {
		t.Fatalf("attachments = %+v, want 2 reach nodes, with 39, attaches_disk 9", a)
	}
	if len(g.Nodes) != 2 || g.AttachmentsRest != nil {
		t.Errorf("listed %d nodes, rest %+v; want the 2 disks once each, no rest", len(g.Nodes), g.AttachmentsRest)
	}
	if n, _ := nodeOf(g, resourceID("d1")); n.SharedBy != 1 {
		t.Errorf("d1 shared_by = %d, want 1 (one root, however many edges)", n.SharedBy)
	}
}

func TestGraph_SharedByIsEstateWideFromAnyFocus(t *testing.T) {
	t.Parallel()
	e := sharedLBEstate()
	nodes := []model.GraphNode{
		displayNode("nic1", 0, rootRG), displayNode("nic2", 0, rootRG), displayNode("disk1", 10, rootRG),
		displayNode("disk2", 10, rootRG), displayNode("pip1", 3, rootRG), displayNode("lb", 12.34, rootRG),
	}
	seen := map[string]int{}
	for _, focus := range []string{"vm1", "vm2"} {
		g, err := rootGraph(t, e, focus, rootRG, nodes...)
		if err != nil {
			t.Fatalf("Graph(%s): %v", focus, err)
		}
		lb, ok := nodeOf(g, resourceID("lb"))
		if !ok {
			t.Fatalf("%s: LB not listed", focus)
		}
		seen[focus] = lb.SharedBy
		if s := g.Attachments.Shared; len(s) != 1 || s[0].SharedBy != 2 {
			t.Errorf("%s: shared = %+v", focus, s)
		}
	}
	f := newFake(rgFocus(), liveRes("lb", "lb", 12.34))
	f.attach = e.in
	lb, _ := nodeOf(runGraph(t, f, 50), resourceID("lb"))
	seen["rg"] = lb.SharedBy
	if seen["vm1"] != 2 || seen["vm2"] != 2 || seen["rg"] != 2 {
		t.Errorf("K6: LB shared_by by focus = %v, want 2 everywhere", seen)
	}
}
