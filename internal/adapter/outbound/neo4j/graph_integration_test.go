//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	graphMonth = "2026-11"
	gRG1       = "/subscriptions/s1/resourcegroups/rg1"
	gRG2       = "/subscriptions/s1/resourcegroups/rg2"
	gVM        = gRG1 + "/providers/microsoft.compute/virtualmachines/vm1"
	gOSDisk    = gRG1 + "/providers/microsoft.compute/disks/vm1-os"
	gXDisk     = gRG2 + "/providers/microsoft.compute/disks/shared-data"
	gWeb       = gRG1 + "/providers/microsoft.web/sites/web"
)

// seedGraphEstate writes tenant → s1 → {rg1, rg2}: vm1, its OS disk and a web app in
// rg1, a data disk of vm1 in rg2 (cross-RG), an RG-less reservations synthetic under
// s1, the tenant-level m365 synthetic, cost lines for 2026-11 (plus an excluded
// reservation Purchase lump) and the two ATTACHES_DISK edges. Amortized-view total:
// 100 + 5 + 7 + 3.5 + 11 + 20 = 146.5.
func seedGraphEstate(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	if err := st.UpsertTenant(ctx, model.TenantNode{TenantID: "tenant", Name: "root"}); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	if err := st.UpsertSubscriptions(ctx, "tenant", []model.SubscriptionNode{{SubscriptionID: "s1", Name: "Sub1"}}); err != nil {
		t.Fatalf("subs: %v", err)
	}
	if err := st.UpsertResourceGroups(ctx, []model.ResourceGroupNode{
		{ID: gRG1, Name: "rg1", SubscriptionID: "s1", ResourceGroup: "rg1", Location: "we"},
		{ID: gRG2, Name: "rg2", SubscriptionID: "s1", ResourceGroup: "rg2", Location: "we"},
	}, run); err != nil {
		t.Fatalf("rgs: %v", err)
	}
	res := func(id, name, typ, rg string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id, IDRaw: id, Name: name, Type: typ, SubscriptionID: "s1",
			ResourceGroup: rg, SKUJSON: "{}", TagsJSON: "{}"}
	}
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		res(gVM, "vm1", "microsoft.compute/virtualmachines", "rg1"),
		res(gOSDisk, "vm1-os", "microsoft.compute/disks", "rg1"),
		res(gWeb, "web", "microsoft.web/sites", "rg1"),
		res(gXDisk, "shared-data", "microsoft.compute/disks", "rg2"),
	}, run); err != nil {
		t.Fatalf("resources: %v", err)
	}

	resv := model.SyntheticReservationsID("s1")
	m365 := model.SyntheticM365ID()
	owners := []model.ResourceNode{
		{ResourceID: resv, IDRaw: resv, Name: "reservations", Type: "synthetic", SubscriptionID: "s1"},
		{ResourceID: m365, IDRaw: m365, Name: "m365", Type: "synthetic"},
	}
	line := func(owner, charge, metric, category string, amount float64) model.CostLineNode {
		return model.CostLineNode{Key: model.CostLineKey(owner, graphMonth, charge, category, metric, model.PricingUnknown),
			ResourceID: owner, BillingPeriod: graphMonth, ChargeType: charge, Metric: metric, Category: category,
			Amount: amount, Currency: "EUR"}
	}
	lines := []model.CostLineNode{
		line(gVM, "Usage", model.MetricActual, model.CategoryCompute, 100),
		line(gOSDisk, "Usage", model.MetricActual, model.CategoryStorage, 5),
		line(gXDisk, "Usage", model.MetricActual, model.CategoryStorage, 7),
		line(gWeb, "Usage", model.MetricActual, model.CategoryCompute, 3.5),
		line(resv, "Usage", model.MetricAmortized, model.CategoryReservation, 11),
		line(resv, "Purchase", model.MetricActual, model.CategoryReservation, 300), // excluded lump
		line(m365, "Usage", model.MetricActual, model.CategoryOther, 20),
	}
	if err := st.ReplaceCostLines(ctx, graphMonth, owners, lines, run); err != nil {
		t.Fatalf("cost lines: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: gVM, DiskResourceID: gOSDisk, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: gVM, DiskResourceID: gXDisk, LUN: 0, Caching: "None"},
	}, run); err != nil {
		t.Fatalf("attachments: %v", err)
	}
	recordHierarchyKeys(t, st, []string{}) // the seeded owners carry no hierarchy levels
}

func graphOf(t *testing.T, st *Store, ref model.GraphRef, limit int) model.Graph {
	t.Helper()
	g, err := service.NewGraphService(st, zerolog.Nop()).Graph(context.Background(), graphMonth, ref, limit, "EUR")
	if err != nil {
		t.Fatalf("Graph(%s): %v", ref.ID(), err)
	}
	return g
}

func nodeByID(g model.Graph, id string) (model.GraphNode, bool) {
	for _, n := range g.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return model.GraphNode{}, false
}

func TestGraph_TenantTotalEqualsTreeRoot(t *testing.T) {
	st := testStore(t)
	seedGraphEstate(t, st)

	tenant := graphOf(t, st, model.GraphRef{Kind: model.GraphKindTenant}, 50)
	tree, err := service.NewTreeService(st, zerolog.Nop()).Tree(context.Background(), graphMonth, "EUR")
	if err != nil {
		t.Fatalf("tree: %v", err)
	}
	if math.Abs(tenant.Focus.Amount-tree.Amount) > 0.01 || math.Abs(tenant.Focus.Amount-146.5) > 1e-9 {
		t.Fatalf("tenant amount %v, tree root %v, want both 146.5", tenant.Focus.Amount, tree.Amount)
	}
	if tenant.Focus.ID != "tenant:tenant" || len(tenant.Ancestors) != 0 {
		t.Fatalf("focus %s ancestors %v", tenant.Focus.ID, tenant.Ancestors)
	}
	sub, ok := nodeByID(tenant, "subscription:s1")
	if !ok || math.Abs(sub.Amount-126.5) > 1e-9 || sub.ChildCount != 3 {
		t.Fatalf("subscription node = %+v, want amount 126.5 and 3 children (rg1, rg2, RG-less reservations)", sub)
	}
	if m, ok := nodeByID(tenant, "resource:"+model.SyntheticM365ID()); !ok || m.Amount != 20 || m.ParentID != "tenant:tenant" {
		t.Fatalf("tenant-level m365 node = %+v, ok=%v", m, ok)
	}

	// Every container focus conserves against its own aggregate (the service errors otherwise).
	s1 := graphOf(t, st, model.GraphRef{Kind: model.GraphKindSubscription, Key: "s1"}, 50)
	if s1.Focus.Amount != 126.5 || len(s1.Ancestors) != 1 || s1.Focus.ParentID != "tenant:tenant" {
		t.Fatalf("subscription focus = %+v ancestors %v", s1.Focus, s1.Ancestors)
	}
	if r, ok := nodeByID(s1, "resource:"+model.SyntheticReservationsID("s1")); !ok || r.Amount != 11 {
		t.Fatalf("RG-less reservations node = %+v, ok=%v", r, ok)
	}
	rg1 := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResourceGroup, Key: gRG1}, 1)
	if rg1.Focus.Amount != 108.5 || rg1.Rest == nil || rg1.Rest.Count != 2 || rg1.Focus.ChildCount != 3 {
		t.Fatalf("rg1 focus = %+v rest %+v", rg1.Focus, rg1.Rest)
	}
	if want := []string{"tenant:tenant", "subscription:s1"}; len(rg1.Ancestors) != 2 ||
		rg1.Ancestors[0] != want[0] || rg1.Ancestors[1] != want[1] {
		t.Fatalf("rg1 ancestors = %v, want %v", rg1.Ancestors, want)
	}
}

// TestGraph_TenantNamedLikeTreeRoot: the graph names the tenant as /api/tree names its
// root, not by the :Tenant node's stored name, on the focus, as an ancestor and as a
// child's parent.
func TestGraph_TenantNamedLikeTreeRoot(t *testing.T) {
	st := testStore(t)
	seedGraphEstate(t, st)

	tree, err := service.NewTreeService(st, zerolog.Nop()).Tree(context.Background(), graphMonth, "EUR")
	if err != nil {
		t.Fatalf("tree: %v", err)
	}
	tenant := graphOf(t, st, model.GraphRef{Kind: model.GraphKindTenant}, 50)
	if tenant.Focus.Name != tree.Name || tenant.Focus.ID != "tenant:tenant" {
		t.Fatalf("tenant focus %s named %q, want tree root %q", tenant.Focus.ID, tenant.Focus.Name, tree.Name)
	}
	if sub, ok := nodeByID(tenant, "subscription:s1"); !ok || sub.ParentName != tree.Name {
		t.Fatalf("subscription child = %+v ok=%v, want parent name %q", sub, ok, tree.Name)
	}
	s1 := graphOf(t, st, model.GraphRef{Kind: model.GraphKindSubscription, Key: "s1"}, 50)
	if s1.Focus.ParentName != tree.Name {
		t.Fatalf("subscription focus parent name %q, want %q", s1.Focus.ParentName, tree.Name)
	}
}

// TestGraph_MonthSyncedNeedsINCURS: a month counts as synced only through a
// resource-linked cost line, the same semantics as BillingPeriods; an orphaned
// :CostLine (no INCURS) does not make its month synced.
func TestGraph_MonthSyncedNeedsINCURS(t *testing.T) {
	st := testStore(t)
	seedGraphEstate(t, st)
	ctx := context.Background()

	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(ctx) }()
	// MERGE + cleanup: wipe() does not delete :CostLine, so a CREATE fails on the
	// unique key when a previous run left this node behind.
	if _, err := session.Run(ctx, `MERGE (c:CostLine {key: 'orphan'}) SET c.billing_period = '2026-09', c.amount = 1.0`, nil); err != nil {
		t.Fatalf("creating orphan cost line: %v", err)
	}
	defer func() { // runs before the session-close defer above (LIFO)
		if _, err := session.Run(ctx, `MATCH (c:CostLine {key: 'orphan'}) DETACH DELETE c`, nil); err != nil {
			t.Errorf("deleting orphan cost line: %v", err)
		}
	}()

	for month, want := range map[string]bool{graphMonth: true, "2026-09": false, "2026-01": false} {
		got, err := st.MonthSynced(ctx, month)
		if err != nil {
			t.Fatalf("MonthSynced(%s): %v", month, err)
		}
		if got != want {
			t.Fatalf("MonthSynced(%s) = %v, want %v", month, got, want)
		}
	}
}

func TestGraph_AttachesDiskNeighboursBothDirections(t *testing.T) {
	st := testStore(t)
	seedGraphEstate(t, st)

	vm := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResource, Key: gVM}, 50)
	if vm.Focus.Amount != 100 || vm.Focus.ChildCount != 2 || vm.Rest != nil || len(vm.Nodes) != 2 || len(vm.Edges) != 2 {
		t.Fatalf("vm focus = %+v nodes %d edges %d rest %+v", vm.Focus, len(vm.Nodes), len(vm.Edges), vm.Rest)
	}
	for _, e := range vm.Edges {
		if e.Source != "resource:"+gVM || e.Type != model.GraphEdgeAttachesDisk {
			t.Fatalf("edge %+v, want vm → disk attaches_disk", e)
		}
		if e.Target == "resource:"+gOSDisk && (e.LUN != -1 || e.Caching != "ReadWrite") {
			t.Fatalf("os disk edge %+v, want lun -1 ReadWrite", e)
		}
	}

	disk := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResource, Key: gXDisk}, 50)
	if len(disk.Nodes) != 1 || disk.Nodes[0].ID != "resource:"+gVM || disk.Nodes[0].Amount != 100 {
		t.Fatalf("disk neighbours = %+v, want vm1", disk.Nodes)
	}
	if len(disk.Edges) != 1 || disk.Edges[0].Source != "resource:"+gVM || disk.Edges[0].Target != "resource:"+gXDisk ||
		disk.Edges[0].LUN != 0 {
		t.Fatalf("disk edges = %+v, want vm1 → disk lun 0 (direction kept)", disk.Edges)
	}
}

func TestGraph_CrossRGDiskReturnedAsStubWithParent(t *testing.T) {
	st := testStore(t)
	seedGraphEstate(t, st)

	vm := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResource, Key: gVM}, 50)
	x, ok := nodeByID(vm, "resource:"+gXDisk)
	if !ok || !x.Stub || x.ParentID != "resource-group:"+gRG2 || x.ParentName != "rg2" || x.Amount != 7 {
		t.Fatalf("cross-RG disk = %+v ok=%v, want stub under resource-group rg2 with amount 7", x, ok)
	}
	if os, ok := nodeByID(vm, "resource:"+gOSDisk); !ok || os.Stub {
		t.Fatalf("same-RG OS disk = %+v ok=%v, want non-stub", os, ok)
	}

	// Container focus: the cross-RG disk is drawn as a stub and never summed.
	rg1 := graphOf(t, st, model.GraphRef{Kind: model.GraphKindResourceGroup, Key: gRG1}, 50)
	x, ok = nodeByID(rg1, "resource:"+gXDisk)
	if !ok || !x.Stub || x.ParentID != "resource-group:"+gRG2 {
		t.Fatalf("rg1 view of cross-RG disk = %+v ok=%v, want stub", x, ok)
	}
	if rg1.Focus.Amount != 108.5 {
		t.Fatalf("rg1 amount = %v, want 108.5 (stub not summed)", rg1.Focus.Amount)
	}
}
