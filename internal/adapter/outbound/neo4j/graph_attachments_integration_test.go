//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	aRGApp  = "/subscriptions/s1/resourcegroups/app"
	aRGAKS  = "/subscriptions/s1/resourcegroups/aks"
	aRGNode = "/subscriptions/s1/resourcegroups/node"
)

func appID(typ, name string) string  { return aRGApp + "/providers/" + typ + "/" + name }
func nodeID(typ, name string) string { return aRGNode + "/providers/" + typ + "/" + name }

var (
	aVM1     = appID("microsoft.compute/virtualmachines", "vm1")
	aVM2     = appID("microsoft.compute/virtualmachines", "vm2")
	aNIC1    = appID("microsoft.network/networkinterfaces", "nic1")
	aNIC2    = appID("microsoft.network/networkinterfaces", "nic2")
	aDisk1   = appID("microsoft.compute/disks", "disk1")
	aDisk2   = appID("microsoft.compute/disks", "disk2")
	aPIP1    = appID("microsoft.network/publicipaddresses", "pip1")
	aLBApp   = appID("microsoft.network/loadbalancers", "lb-app")
	aAKS     = aRGAKS + "/providers/microsoft.containerservice/managedclusters/aks"
	aPool    = nodeID("microsoft.compute/virtualmachinescalesets", "pool")
	aLBNode  = nodeID("microsoft.network/loadbalancers", "lb-node")
	aPDisk   = nodeID("microsoft.compute/disks", "pvc")
	aVMIn    = nodeID("microsoft.compute/virtualmachines", "vm-in")
	aDiskIn  = nodeID("microsoft.compute/disks", "disk-in")
	aNICIn   = nodeID("microsoft.network/networkinterfaces", "nic-in")
	aPE      = nodeID("microsoft.network/privateendpoints", "pe")
	aDiskN2  = nodeID("microsoft.compute/disks", "disk-n2")
	aStub    = nodeID("microsoft.compute/disks", "os-stub")
	aEstateT = 330.34
)

// seedAttachmentEstate writes two VMs (identical except id) sharing an LB with 12.34,
// a cluster whose managed node RG holds its node pool, a pool disk, an LB with 9
// reached by the pool and by a VM root inside the RG (so shared by 2), that VM's disk
// (8, K4: the VM's, not the cluster's), the cluster's PE, a cost-only stub (5), and
// a disk reached by the cluster only through MANAGES_RG and attached to vm1, a root
// outside the RG (K4: shared by 2). Every edge type is written. Total 330.34.
func seedAttachmentEstate(t *testing.T, st *Store) model.SyncRun {
	t.Helper()
	ctx := context.Background()
	run := model.SyncRun{ID: "run-att", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	if err := st.UpsertTenant(ctx, model.TenantNode{TenantID: "tenant", Name: "root"}); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	if err := st.UpsertSubscriptions(ctx, "tenant", []model.SubscriptionNode{{SubscriptionID: "s1", Name: "Sub1"}}); err != nil {
		t.Fatalf("subs: %v", err)
	}
	rg := func(id, name string) model.ResourceGroupNode {
		return model.ResourceGroupNode{ID: id, Name: name, SubscriptionID: "s1", ResourceGroup: name, Location: "we"}
	}
	if err := st.UpsertResourceGroups(ctx, []model.ResourceGroupNode{rg(aRGApp, "app"), rg(aRGAKS, "aks"), rg(aRGNode, "node")}, run); err != nil {
		t.Fatalf("rgs: %v", err)
	}
	type r struct {
		id, typ, rg string
		amount      float64
	}
	resources := []r{
		{aVM1, model.ARMTypeVirtualMachine, "app", 100}, {aVM2, model.ARMTypeVirtualMachine, "app", 100},
		{aNIC1, "microsoft.network/networkinterfaces", "app", 0}, {aNIC2, "microsoft.network/networkinterfaces", "app", 0},
		{aDisk1, "microsoft.compute/disks", "app", 10}, {aDisk2, "microsoft.compute/disks", "app", 10},
		{aPIP1, "microsoft.network/publicipaddresses", "app", 3}, {aLBApp, "microsoft.network/loadbalancers", "app", 12.34},
		{aAKS, model.ARMTypeManagedCluster, "aks", 1},
		{aPool, model.ARMTypeScaleSet, "node", 40}, {aLBNode, "microsoft.network/loadbalancers", "node", 9},
		{aPDisk, "microsoft.compute/disks", "node", 6}, {aVMIn, model.ARMTypeVirtualMachine, "node", 20},
		{aDiskIn, "microsoft.compute/disks", "node", 8}, {aNICIn, "microsoft.network/networkinterfaces", "node", 0},
		{aPE, "microsoft.network/privateendpoints", "node", 2}, {aDiskN2, "microsoft.compute/disks", "node", 4},
	}
	nodes := make([]model.ResourceNode, 0, len(resources))
	lines := []model.CostLineNode{}
	line := func(owner string, amount float64) model.CostLineNode {
		return model.CostLineNode{Key: model.CostLineKey(owner, graphMonth, "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown),
			ResourceID: owner, BillingPeriod: graphMonth, ChargeType: "Usage", Metric: model.MetricActual,
			Category: model.CategoryCompute, Amount: amount, Currency: "EUR"}
	}
	for _, x := range resources {
		nodes = append(nodes, model.ResourceNode{ResourceID: x.id, IDRaw: x.id, Name: x.id[len(x.id)-6:], Type: x.typ,
			SubscriptionID: "s1", ResourceGroup: x.rg, SKUJSON: "{}", TagsJSON: "{}"})
		if x.amount != 0 {
			lines = append(lines, line(x.id, x.amount))
		}
	}
	if err := st.UpsertResources(ctx, nodes, run); err != nil {
		t.Fatalf("resources: %v", err)
	}
	stub := model.ResourceNode{ResourceID: aStub, IDRaw: aStub, Name: "os-stub", Type: "cost-only",
		SubscriptionID: "s1", ResourceGroup: "node"}
	lines = append(lines, line(aStub, 5))
	if err := st.ReplaceCostLines(ctx, graphMonth, []model.ResourceNode{stub}, lines, run); err != nil {
		t.Fatalf("cost lines: %v", err)
	}

	rel := func(pairs ...string) []model.RelationEdge {
		out := make([]model.RelationEdge, 0, len(pairs)/2)
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, model.RelationEdge{SourceID: pairs[i], TargetID: pairs[i+1]})
		}
		return out
	}
	write := func(name string, res model.EdgeWriteResult, err error, want int) {
		t.Helper()
		if err != nil || res.Written != want {
			t.Fatalf("%s: written %d err %v, want %d", name, res.Written, err, want)
		}
	}
	res, err := st.UpsertHasNIC(ctx, rel(aVM1, aNIC1, aVM2, aNIC2, aVMIn, aNICIn), run)
	write("has_nic", res, err, 3)
	res, err = st.UpsertUsesPublicIP(ctx, rel(aNIC1, aPIP1), run)
	write("uses_public_ip", res, err, 1)
	res, err = st.UpsertInLBPool(ctx, []model.LBPoolEdge{
		{SourceID: aNIC1, LBID: aLBApp, Pool: "be"}, {SourceID: aNIC2, LBID: aLBApp, Pool: "be"},
		{SourceID: aPool, LBID: aLBNode, Pool: "kubernetes"}, {SourceID: aPool, LBID: aLBNode, Pool: "outbound"},
		{SourceID: aNICIn, LBID: aLBNode, Pool: "kubernetes"},
	}, run)
	write("in_lb_pool", res, err, 5)
	res, err = st.UpsertPrivateLinkTo(ctx, rel(aPE, aAKS), run)
	write("private_link_to", res, err, 1)
	res, err = st.UpsertHasNodePool(ctx, rel(aAKS, aPool), run)
	write("has_node_pool", res, err, 1)
	res, err = st.UpsertManagesRG(ctx, rel(aAKS, aRGNode), run)
	write("manages_rg", res, err, 1)
	res, err = st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: aVM1, DiskResourceID: aDisk1, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: aVM2, DiskResourceID: aDisk2, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: aVMIn, DiskResourceID: aDiskIn, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: aVM1, DiskResourceID: aDiskN2, LUN: 0, Caching: "None"},
	}, run)
	write("attaches_disk vm", res, err, 4)
	res, err = st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance, []model.DiskAttachmentEdge{
		{VMResourceID: aPool, DiskResourceID: aPDisk, LUN: 0, Caching: "None"},
	}, run)
	write("attaches_disk vmss", res, err, 1)
	return run
}

func attachmentFigures(t *testing.T, st *Store) map[string]model.Attachments {
	t.Helper()
	figs, err := service.NewGraphService(st, zerolog.Nop()).Attachments(context.Background(), graphMonth, "EUR")
	if err != nil {
		t.Fatalf("Attachments (K1/K2 against the real Cypher): %v", err)
	}
	return figs
}

// TestIntegration_GraphK1ExclusiveTotalPerRoot: K1 holds through the real Cypher on an
// estate with two roots sharing a non-zero LB, a VM root inside the cluster's managed
// RG (K4 removal of its disk, 8) and a shared LB (9) reached by the node pool and by
// that VM's NIC. The figures are written out from the fixture.
func TestIntegration_GraphK1ExclusiveTotalPerRoot(t *testing.T) {
	st := testStore(t)
	seedAttachmentEstate(t, st)
	in, err := st.GraphAttachments(context.Background(), graphMonth)
	if err != nil {
		t.Fatalf("GraphAttachments: %v", err)
	}
	wantExcl := map[string]float64{aVM1: 13, aVM2: 10, aVMIn: 8, aAKS: 40 + 6 + 2 + 5}
	for id, want := range wantExcl {
		if math.Abs(in.Exclusive[id]-want) > 1e-9 {
			t.Errorf("Cypher exclusive %s = %v, want %v", id, in.Exclusive[id], want)
		}
	}
	if len(in.Exclusive) != len(wantExcl) {
		t.Errorf("Cypher exclusive rows = %v, want %d roots", in.Exclusive, len(wantExcl))
	}

	figs := attachmentFigures(t, st)
	wantWith := map[string]float64{aVM1: 113, aVM2: 110, aVMIn: 28, aAKS: 54}
	if len(figs) != len(wantWith) {
		t.Fatalf("roots = %d, want 4 (the node-pool VMSS is not a root)", len(figs))
	}
	for id, want := range wantWith {
		if math.Abs(figs[id].WithAttachmentsAmount-want) > 1e-9 {
			t.Errorf("%s with = %v, want %v", id, figs[id].WithAttachmentsAmount, want)
		}
	}
	shared := func(root, node string, want int) {
		t.Helper()
		for _, n := range figs[root].Reach {
			if n.ID == node {
				if n.SharedBy != want {
					t.Errorf("%s in %s: shared_by %d, want %d", node, root, n.SharedBy, want)
				}
				return
			}
		}
		if want > 0 {
			t.Errorf("%s not in the reach of %s", node, root)
		}
	}
	shared(aVM1, aLBApp, 2)
	shared(aAKS, aLBNode, 2)
	shared(aVMIn, aLBNode, 2)
	shared(aVMIn, aDiskIn, 1)
	shared(aAKS, aDiskIn, 0) // K4: removed from the cluster's reach
	shared(aAKS, aVMIn, 0)   // K4: a root is in no reach
	shared(aAKS, aDiskN2, 2) // K4: an outside root does not remove it
	shared(aVM1, aDiskN2, 2)
}

// TestIntegration_GraphK2EstateConservation: the union total from its own Cypher
// equals Σ exclusive + Σ shared (each shared node once), with non-zero shared nodes.
func TestIntegration_GraphK2EstateConservation(t *testing.T) {
	st := testStore(t)
	seedAttachmentEstate(t, st)
	in, err := st.GraphAttachments(context.Background(), graphMonth)
	if err != nil {
		t.Fatalf("GraphAttachments: %v", err)
	}
	const want = 13 + 10 + 8 + 53 + 12.34 + 9 + 4
	if math.Abs(in.UnionAmount-want) > 1e-9 {
		t.Fatalf("Cypher union total = %v, want %v", in.UnionAmount, want)
	}
	attachmentFigures(t, st) // asserts K2 at runtime
}

// TestIntegration_GraphSharedByIndependentOfFocus: K6 against the real graph, from
// root focuses, container focuses and a non-root resource focus.
func TestIntegration_GraphSharedByIndependentOfFocus(t *testing.T) {
	st := testStore(t)
	seedAttachmentEstate(t, st)
	res := func(id string) model.GraphRef { return model.GraphRef{Kind: model.GraphKindResource, Key: id} }
	rg := func(id string) model.GraphRef { return model.GraphRef{Kind: model.GraphKindResourceGroup, Key: id} }
	cases := []struct {
		node  string
		want  int
		focus []model.GraphRef
	}{
		{aLBApp, 2, []model.GraphRef{res(aVM1), res(aVM2), rg(aRGApp)}},
		{aLBNode, 2, []model.GraphRef{res(aAKS), res(aVMIn), rg(aRGNode)}},
		{aDiskN2, 2, []model.GraphRef{res(aAKS), res(aVM1), rg(aRGNode)}},
		{aDiskIn, 1, []model.GraphRef{res(aVMIn), rg(aRGNode)}},
	}
	for _, c := range cases {
		for _, f := range c.focus {
			g := graphOf(t, st, f, 200)
			n, ok := nodeByID(g, "resource:"+c.node)
			if !ok {
				t.Errorf("%s not listed from %s", c.node, f.ID())
				continue
			}
			if n.SharedBy != c.want {
				t.Errorf("%s from %s: shared_by %d, want %d", c.node, f.ID(), n.SharedBy, c.want)
			}
		}
	}
}

// TestIntegration_GraphRootFocusWire: the cluster focus lists its reach with typed
// edges, the managed RG with its contains edges, and a real as_of.
func TestIntegration_GraphRootFocusWire(t *testing.T) {
	st := testStore(t)
	seedAttachmentEstate(t, st)
	g := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResource, Key: aAKS}, 50)
	a := g.Attachments
	if a == nil || a.AsOf == nil || time.Since(*a.AsOf) > time.Hour || math.Abs(a.WithAttachmentsAmount-54) > 1e-9 {
		t.Fatalf("attachments = %+v", a)
	}
	if g.Focus.Meta.AttachmentsAsOf == nil || !g.Focus.Meta.AttachmentsAsOf.Equal(*a.AsOf) {
		t.Errorf("focus meta as_of %v != attachments as_of %v", g.Focus.Meta.AttachmentsAsOf, a.AsOf)
	}
	rgWire := "resource-group:" + aRGNode
	if n, ok := nodeByID(g, rgWire); !ok || n.Amount != 0 || n.ParentID != "subscription:s1" {
		t.Errorf("managed RG node = %+v ok=%v", n, ok)
	}
	counts := map[string]int{}
	for _, e := range g.Edges {
		counts[e.Type]++
		if e.Type == model.GraphEdgeInLBPool && e.Pool == "" {
			t.Errorf("in_lb_pool edge without pool: %+v", e)
		}
	}
	// has_node_pool 1; in_lb_pool 2 (two pools); attaches_disk 1 (pool disk);
	// private_link_to 1; manages_rg 1; contains: pool, lb-node, pvc, pe, disk-n2, os-stub.
	want := map[string]int{"has_node_pool": 1, "in_lb_pool": 2, "attaches_disk": 1, "private_link_to": 1,
		"manages_rg": 1, "contains": 6}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("edge %s count %d, want %d (all %v)", k, counts[k], v, counts)
		}
	}
	if len(counts) != len(want) {
		t.Errorf("edge types %v, want %v", counts, want)
	}
	for _, id := range []string{aVMIn, aDiskIn, aNICIn} {
		if _, ok := nodeByID(g, "resource:"+id); ok {
			t.Errorf("%s is listed in the cluster's reach (K4)", id)
		}
	}
}

// TestIntegration_GraphK5TenantEqualsTreeWithRelationEdges: K5 with every relation
// type present, and every container focus still conserves (the service errors
// otherwise).
func TestIntegration_GraphK5TenantEqualsTreeWithRelationEdges(t *testing.T) {
	st := testStore(t)
	seedAttachmentEstate(t, st)
	recordHierarchyKeys(t, st, []string{}) // the seeded owners carry no hierarchy levels
	tenant := graphOf(t, st, model.GraphRef{Kind: model.GraphKindTenant}, 50)
	tree, err := service.NewTreeService(st, zerolog.Nop()).Tree(context.Background(), graphMonth, "EUR")
	if err != nil {
		t.Fatalf("tree: %v", err)
	}
	if math.Abs(tenant.Focus.Amount-tree.Amount) > 0.01 || math.Abs(tenant.Focus.Amount-aEstateT) > 1e-9 {
		t.Fatalf("tenant %v, tree root %v, want both %v", tenant.Focus.Amount, tree.Amount, aEstateT)
	}
	graphOf(t, st, model.GraphRef{Kind: model.GraphKindSubscription, Key: "s1"}, 2)
	for _, rgID := range []string{aRGApp, aRGAKS, aRGNode} {
		graphOf(t, st, model.GraphRef{Kind: model.GraphKindResourceGroup, Key: rgID}, 3)
	}
}
