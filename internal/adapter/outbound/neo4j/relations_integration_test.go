//go:build integration

package neo4j

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Relation writers. Ids follow seedRun's shape: every node sits in rg1/s1.
const relRG = "/subscriptions/s1/resourcegroups/rg1"

func relID(name string) string { return relRG + "/providers/p/r/" + name }

var relationNodes = []string{"vm", "nic", "nic2", "pip", "lb", "pe", "pet", "aks", "vmss", "d0", "vd0", "vd1"}

// relationEdgeSet is one full write of every relation type.
type relationEdgeSet struct {
	hasNIC, usesPIP, privateLink, nodePool, managesRG []model.RelationEdge
	lbPool                                            []model.LBPoolEdge
	vmDisks, vmssDisks                                []model.DiskAttachmentEdge
}

func fullRelationSet() relationEdgeSet {
	return relationEdgeSet{
		hasNIC:      []model.RelationEdge{{SourceID: relID("vm"), TargetID: relID("nic")}},
		usesPIP:     []model.RelationEdge{{SourceID: relID("nic"), TargetID: relID("pip")}},
		privateLink: []model.RelationEdge{{SourceID: relID("pe"), TargetID: relID("pet")}},
		nodePool:    []model.RelationEdge{{SourceID: relID("aks"), TargetID: relID("vmss")}},
		managesRG:   []model.RelationEdge{{SourceID: relID("aks"), TargetID: relRG}},
		lbPool: []model.LBPoolEdge{
			{SourceID: relID("nic"), LBID: relID("lb"), Pool: "a"},
			{SourceID: relID("vmss"), LBID: relID("lb"), Pool: "b"},
		},
		vmDisks:   []model.DiskAttachmentEdge{{VMResourceID: relID("vm"), DiskResourceID: relID("d0"), LUN: 0, Caching: "None"}},
		vmssDisks: []model.DiskAttachmentEdge{{VMResourceID: relID("vmss"), DiskResourceID: relID("vd0"), LUN: 0, Caching: "ReadOnly"}},
	}
}

// writeRelationSet writes every type and returns each writer's result keyed by type
// (ATTACHES_DISK by source).
func writeRelationSet(t *testing.T, st *Store, set relationEdgeSet, run model.SyncRun) map[string]model.EdgeWriteResult {
	t.Helper()
	ctx := context.Background()
	out := map[string]model.EdgeWriteResult{}
	record := func(name string, res model.EdgeWriteResult, err error) {
		if err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
		out[name] = res
	}
	res, err := st.UpsertHasNIC(ctx, set.hasNIC, run)
	record("HAS_NIC", res, err)
	res, err = st.UpsertUsesPublicIP(ctx, set.usesPIP, run)
	record("USES_PUBLIC_IP", res, err)
	res, err = st.UpsertInLBPool(ctx, set.lbPool, run)
	record("IN_LB_POOL", res, err)
	res, err = st.UpsertPrivateLinkTo(ctx, set.privateLink, run)
	record("PRIVATE_LINK_TO", res, err)
	res, err = st.UpsertHasNodePool(ctx, set.nodePool, run)
	record("HAS_NODE_POOL", res, err)
	res, err = st.UpsertManagesRG(ctx, set.managesRG, run)
	record("MANAGES_RG", res, err)
	res, err = st.UpsertDiskAttachments(ctx, model.DiskSourceVM, set.vmDisks, run)
	record("ATTACHES_DISK:vm", res, err)
	res, err = st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance, set.vmssDisks, run)
	record("ATTACHES_DISK:vmss-instance", res, err)
	return out
}

// relationCounts returns the graph's edge count per type (ATTACHES_DISK per source).
func relationCounts(t *testing.T, st *Store) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, typ := range []string{"HAS_NIC", "USES_PUBLIC_IP", "IN_LB_POOL", "PRIVATE_LINK_TO", "HAS_NODE_POOL", "MANAGES_RG"} {
		out[typ] = countParentEdge(t, st, "MATCH ()-[r]->() WHERE type(r) = $t RETURN count(r) AS n", map[string]any{"t": typ})
	}
	for _, src := range []string{model.DiskSourceVM, model.DiskSourceVMSSInstance} {
		out["ATTACHES_DISK:"+src] = countParentEdge(t, st,
			"MATCH ()-[r:ATTACHES_DISK]->() WHERE coalesce(r.source,'vm') = $s RETURN count(r) AS n", map[string]any{"s": src})
	}
	return out
}

func seedRelationGraph(t *testing.T, st *Store, ts time.Time) model.SyncRun {
	t.Helper()
	seedRun(t, st, "run-1", ts, relationNodes)
	return model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}
}

// K5: the relation edges are additive. Cost rollup, amortized total and CONTAINS are
// unchanged, and every type has exactly the edges written.
func TestIntegration_RelationsAdditiveToCostAndContainment(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	run := seedRelationGraph(t, st, time.Now().UTC())

	line := model.CostLineNode{
		Key:           model.CostLineKey(relID("vm"), "2026-05", "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown),
		ResourceID:    relID("vm"),
		BillingPeriod: "2026-05", ChargeType: "Usage", Metric: model.MetricActual, Category: model.CategoryCompute,
		Amount: 123.45, Currency: "EUR",
	}
	if err := st.ReplaceCostLines(ctx, "2026-05", nil, []model.CostLineNode{line}, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}
	rollupBefore := sumRollup(t, st, ctx)
	reconBefore, _, _, err := st.SumAmortizedView(ctx, "2026-05")
	if err != nil {
		t.Fatalf("sum amortized before: %v", err)
	}
	containsBefore := countParentEdge(t, st, "MATCH ()-[c:CONTAINS]->() RETURN count(c) AS n", nil)

	writeRelationSet(t, st, fullRelationSet(), run)

	if after := sumRollup(t, st, ctx); math.Abs(after-rollupBefore) > 1e-9 {
		t.Fatalf("rollup changed: %v -> %v", rollupBefore, after)
	}
	reconAfter, _, _, err := st.SumAmortizedView(ctx, "2026-05")
	if err != nil {
		t.Fatalf("sum amortized after: %v", err)
	}
	if math.Abs(reconAfter-reconBefore) > 1e-9 {
		t.Fatalf("amortized total changed: %v -> %v", reconBefore, reconAfter)
	}
	if c := countParentEdge(t, st, "MATCH ()-[c:CONTAINS]->() RETURN count(c) AS n", nil); c != containsBefore {
		t.Fatalf("CONTAINS changed: %d -> %d", containsBefore, c)
	}
	want := map[string]int64{"HAS_NIC": 1, "USES_PUBLIC_IP": 1, "IN_LB_POOL": 2, "PRIVATE_LINK_TO": 1, "HAS_NODE_POOL": 1,
		"MANAGES_RG": 1, "ATTACHES_DISK:vm": 1, "ATTACHES_DISK:vmss-instance": 1}
	if got := relationCounts(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("edge counts = %v, want %v", got, want)
	}
}

// A sweep deletes only its own type's (and, for ATTACHES_DISK, its own source's) edges
// from older runs.
func TestIntegration_RelationSupersedeIsPerType(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	run1 := seedRelationGraph(t, st, time.Now().UTC())
	writeRelationSet(t, st, fullRelationSet(), run1)

	run2 := model.SyncRun{ID: "run-2", Timestamp: run1.Timestamp.Add(time.Hour), TenantID: "tenant"}
	if _, err := st.UpsertHasNIC(ctx, []model.RelationEdge{{SourceID: relID("vm"), TargetID: relID("nic2")}}, run2); err != nil {
		t.Fatalf("HAS_NIC run2: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance,
		[]model.DiskAttachmentEdge{{VMResourceID: relID("vmss"), DiskResourceID: relID("vd1"), LUN: 1}}, run2); err != nil {
		t.Fatalf("vmss disks run2: %v", err)
	}

	want := map[string]int64{"HAS_NIC": 1, "USES_PUBLIC_IP": 1, "IN_LB_POOL": 2, "PRIVATE_LINK_TO": 1, "HAS_NODE_POOL": 1,
		"MANAGES_RG": 1, "ATTACHES_DISK:vm": 1, "ATTACHES_DISK:vmss-instance": 1}
	if got := relationCounts(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("edge counts = %v, want %v", got, want)
	}
	if n := countParentEdge(t, st, "MATCH (:AzureResource {resource_id: $v})-[:HAS_NIC]->(n) WHERE n.resource_id = $n2 RETURN count(*) AS n",
		map[string]any{"v": relID("vm"), "n2": relID("nic2")}); n != 1 {
		t.Fatalf("HAS_NIC was not superseded by the run-2 edge")
	}
	if n := countParentEdge(t, st, "MATCH ()-[r:ATTACHES_DISK]->(d {resource_id: $d}) RETURN count(r) AS n",
		map[string]any{"d": relID("vd1")}); n != 1 {
		t.Fatalf("vmss-instance edge to vd1 missing after run 2")
	}

	// A later VM write leaves the run-2 VMSS edge alone.
	run3 := model.SyncRun{ID: "run-3", Timestamp: run2.Timestamp.Add(time.Hour), TenantID: "tenant"}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, fullRelationSet().vmDisks, run3); err != nil {
		t.Fatalf("vm disks run3: %v", err)
	}
	if got := relationCounts(t, st)["ATTACHES_DISK:vmss-instance"]; got != 1 {
		t.Fatalf("VM write deleted VMSS edges: vmss-instance count = %d, want 1", got)
	}
}

// An empty slice, or one whose endpoints all dangle, writes nothing and sweeps nothing.
func TestIntegration_RelationEmptyCrawlNoWipe(t *testing.T) {
	st := testStore(t)
	run1 := seedRelationGraph(t, st, time.Now().UTC())
	writeRelationSet(t, st, fullRelationSet(), run1)
	before := relationCounts(t, st)

	run2 := model.SyncRun{ID: "run-2", Timestamp: run1.Timestamp.Add(time.Hour), TenantID: "tenant"}
	for name, res := range writeRelationSet(t, st, relationEdgeSet{}, run2) {
		if res != (model.EdgeWriteResult{}) {
			t.Errorf("%s empty write = %+v, want zero", name, res)
		}
	}
	if got := relationCounts(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("empty crawl changed edges: %v -> %v", before, got)
	}

	ghost := relID("ghost")
	dangling := relationEdgeSet{
		hasNIC:      []model.RelationEdge{{SourceID: relID("vm"), TargetID: ghost}},
		usesPIP:     []model.RelationEdge{{SourceID: ghost, TargetID: relID("pip")}},
		privateLink: []model.RelationEdge{{SourceID: relID("pe"), TargetID: ghost}},
		nodePool:    []model.RelationEdge{{SourceID: relID("aks"), TargetID: ghost}},
		managesRG:   []model.RelationEdge{{SourceID: relID("aks"), TargetID: relRG + "-ghost"}},
		lbPool:      []model.LBPoolEdge{{SourceID: relID("nic"), LBID: ghost, Pool: "a"}},
		vmDisks:     []model.DiskAttachmentEdge{{VMResourceID: relID("vm"), DiskResourceID: ghost}},
		vmssDisks:   []model.DiskAttachmentEdge{{VMResourceID: relID("vmss"), DiskResourceID: ghost, LUN: -1}},
	}
	for name, res := range writeRelationSet(t, st, dangling, run2) {
		if res.Sent != 1 || res.Written != 0 || res.Dangling() != 1 {
			t.Errorf("%s all-dangling write = %+v, want sent 1 written 0", name, res)
		}
	}
	if got := relationCounts(t, st); !reflect.DeepEqual(got, before) {
		t.Fatalf("all-dangling crawl changed edges: %v -> %v", before, got)
	}
}

// A dangling endpoint is counted, never created.
func TestIntegration_DanglingEndpointCountedNotCreated(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	run := seedRelationGraph(t, st, time.Now().UTC())
	nodesBefore := countParentEdge(t, st, "MATCH (n) WHERE n:AzureResource OR n:ResourceGroup RETURN count(n) AS n", nil)

	res, err := st.UpsertPrivateLinkTo(ctx, []model.RelationEdge{
		{SourceID: relID("pe"), TargetID: relID("pet")},
		{SourceID: relID("pe"), TargetID: relID("ghost")},
	}, run)
	if err != nil {
		t.Fatalf("private link: %v", err)
	}
	if res.Sent != 2 || res.Written != 1 || res.Dangling() != 1 {
		t.Fatalf("result = %+v, want sent 2 written 1 dangling 1", res)
	}
	mres, err := st.UpsertManagesRG(ctx, []model.RelationEdge{{SourceID: relID("aks"), TargetID: relRG + "-ghost"}}, run)
	if err != nil {
		t.Fatalf("manages rg: %v", err)
	}
	if mres.Written != 0 || mres.Dangling() != 1 {
		t.Fatalf("manages rg result = %+v, want 1 dangling", mres)
	}
	if after := countParentEdge(t, st, "MATCH (n) WHERE n:AzureResource OR n:ResourceGroup RETURN count(n) AS n", nil); after != nodesBefore {
		t.Fatalf("node count %d -> %d: a dangling endpoint was created", nodesBefore, after)
	}
}

// Right-sizing reads VM-sourced attachments only: a VMSS edge to the same disk (here at
// a lower LUN, which the attachment subquery would otherwise pick) changes nothing.
func TestIntegration_RightsizeCandidatesUnchangedByVMSSDisks(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		vmID   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
		vmssID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachinescalesets/pool"
		dID    = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/data"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Name: "vm1", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "westeurope", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: vmssID, IDRaw: vmssID, Name: "pool", Type: "microsoft.compute/virtualmachinescalesets", SubscriptionID: "s1", Location: "westeurope", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dID, IDRaw: dID, Name: "data", Type: "microsoft.compute/disks", SubscriptionID: "s1", Location: "westeurope",
			SKUJSON: `{"name":"Premium_LRS","tier":"Premium"}`, TagsJSON: "{}", DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		{Key: model.DiskMetricKey(dID, 2, "P14D"), ResourceID: dID, LUN: 2, Window: "P14D", TargetIOPS: 5000},
	}, run); err != nil {
		t.Fatalf("upsert disk metrics: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM,
		[]model.DiskAttachmentEdge{{VMResourceID: vmID, DiskResourceID: dID, LUN: 2, Caching: "None"}}, run); err != nil {
		t.Fatalf("vm disks: %v", err)
	}
	seedCostLine(t, st, dID, "2026-05", 50, "EUR")

	before, err := st.DiskRightsizeCandidates(ctx, run.ID, "2026-05")
	if err != nil {
		t.Fatalf("candidates before: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance,
		[]model.DiskAttachmentEdge{{VMResourceID: vmssID, DiskResourceID: dID, LUN: -1, Caching: "ReadWrite"}}, run); err != nil {
		t.Fatalf("vmss disks: %v", err)
	}
	after, err := st.DiskRightsizeCandidates(ctx, run.ID, "2026-05")
	if err != nil {
		t.Fatalf("candidates after: %v", err)
	}
	if len(before) != 1 || !reflect.DeepEqual(before, after) {
		t.Fatalf("candidates changed by a VMSS edge:\nbefore %+v\nafter  %+v", before, after)
	}
}

// IN_LB_POOL keeps one edge per pool (pool is part of the MERGE pattern); an identical
// edge sent twice is written once.
func TestIntegration_LBMultiPoolEdgesDistinct(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	run := seedRelationGraph(t, st, time.Now().UTC())

	res, err := st.UpsertInLBPool(ctx, []model.LBPoolEdge{
		{SourceID: relID("nic"), LBID: relID("lb"), Pool: "a"},
		{SourceID: relID("nic"), LBID: relID("lb"), Pool: "b"},
		{SourceID: relID("nic"), LBID: relID("lb"), Pool: "a"},
	}, run)
	if err != nil {
		t.Fatalf("lb pool: %v", err)
	}
	if res.Sent != 2 || res.Written != 2 {
		t.Fatalf("result = %+v, want sent 2 written 2", res)
	}
	if n := countParentEdge(t, st, "MATCH ()-[r:IN_LB_POOL]->() RETURN count(r) AS n", nil); n != 2 {
		t.Fatalf("IN_LB_POOL count = %d, want 2", n)
	}
	if n := countParentEdge(t, st, "MATCH ()-[r:IN_LB_POOL]->() RETURN count(DISTINCT r.pool) AS n", nil); n != 2 {
		t.Fatalf("distinct pools = %d, want 2", n)
	}
}

// Every new edge type carries updated_at and as_of_run after a write (the as_of read
// uses updated_at).
func TestIntegration_RelationEdgesCarryUpdatedAt(t *testing.T) {
	st := testStore(t)
	run := seedRelationGraph(t, st, time.Now().UTC())
	writeRelationSet(t, st, fullRelationSet(), run)

	for _, typ := range []string{"HAS_NIC", "USES_PUBLIC_IP", "IN_LB_POOL", "PRIVATE_LINK_TO", "HAS_NODE_POOL", "MANAGES_RG", "ATTACHES_DISK"} {
		total := countParentEdge(t, st, "MATCH ()-[r]->() WHERE type(r) = $t RETURN count(r) AS n", map[string]any{"t": typ})
		stamped := countParentEdge(t, st,
			"MATCH ()-[r]->() WHERE type(r) = $t AND r.updated_at IS NOT NULL AND r.as_of_run = $run RETURN count(r) AS n",
			map[string]any{"t": typ, "run": run.ID})
		if total == 0 || stamped != total {
			t.Errorf("%s: %d of %d edges stamped, want all (and > 0)", typ, stamped, total)
		}
	}
	if n := countParentEdge(t, st, "MATCH ()-[r:ATTACHES_DISK]->() WHERE r.source IS NULL RETURN count(r) AS n", nil); n != 0 {
		t.Fatalf("%d ATTACHES_DISK edges without source", n)
	}
}

// Accepted behaviour: the VMSS OS-disk target exists only as a cost-only stub,
// which the cost pass creates. With --month the VMSS writer runs after it, so the edge is
// written; without --month it runs before, a new OS disk dangles, and the sweep removes
// the previous --month run's OS-disk edge. The count depends on the sync mode until the
// next --month run.
func TestIntegration_VMSSOSDiskEdgesDependOnSyncMode(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	run1 := seedRelationGraph(t, st, time.Now().UTC())
	osOld := relRG + "/providers/microsoft.compute/disks/os-old"
	osNew := relRG + "/providers/microsoft.compute/disks/os-new"
	vmss := relID("vmss")

	stub := func(id string, run model.SyncRun) {
		t.Helper()
		owner := model.ResourceNode{ResourceID: id, IDRaw: id, Name: "os", Type: "cost-only", SubscriptionID: "s1", ResourceGroup: "rg1", TagsJSON: "{}"}
		line := model.CostLineNode{
			Key:        model.CostLineKey(id, "2026-05", "Usage", model.CategoryStorage, model.MetricActual, model.PricingUnknown),
			ResourceID: id, BillingPeriod: "2026-05", ChargeType: "Usage", Metric: model.MetricActual, Category: model.CategoryStorage,
			Amount: 1, Currency: "EUR",
		}
		if err := st.ReplaceCostLines(ctx, "2026-05", []model.ResourceNode{owner}, []model.CostLineNode{line}, run); err != nil {
			t.Fatalf("cost pass: %v", err)
		}
	}
	vmssWrite := func(osDisk string, run model.SyncRun) model.EdgeWriteResult {
		t.Helper()
		res, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance, []model.DiskAttachmentEdge{
			{VMResourceID: vmss, DiskResourceID: osDisk, LUN: -1, Caching: "ReadWrite"},
			{VMResourceID: vmss, DiskResourceID: relID("vd0"), LUN: 0, Caching: "ReadOnly"},
		}, run)
		if err != nil {
			t.Fatalf("vmss disks: %v", err)
		}
		return res
	}
	osEdges := func() int64 {
		return countParentEdge(t, st, "MATCH ()-[r:ATTACHES_DISK {source: 'vmss-instance', lun: -1}]->() RETURN count(r) AS n", nil)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, fullRelationSet().vmDisks, run1); err != nil {
		t.Fatalf("vm disks: %v", err)
	}

	// Run 1, --month: cost pass first (stub exists), then the VMSS writer.
	stub(osOld, run1)
	if res := vmssWrite(osOld, run1); res.Written != 2 || osEdges() != 1 {
		t.Fatalf("--month run: result %+v, OS edges %d; want written 2, 1 OS edge", res, osEdges())
	}

	// Run 2, no --month: the instance was reimaged onto a new OS disk with no stub yet.
	run2 := model.SyncRun{ID: "run-2", Timestamp: run1.Timestamp.Add(time.Hour), TenantID: "tenant"}
	if res := vmssWrite(osNew, run2); res.Written != 1 || res.Dangling() != 1 || osEdges() != 0 {
		t.Fatalf("no-month run: result %+v, OS edges %d; want written 1, dangling 1, 0 OS edges", res, osEdges())
	}
	if n := relationCounts(t, st)["ATTACHES_DISK:vm"]; n != 1 {
		t.Fatalf("VM edges = %d, want 1 (untouched by the VMSS sweep)", n)
	}

	// Run 3, --month again: the cost pass creates the new stub, the edge comes back.
	run3 := model.SyncRun{ID: "run-3", Timestamp: run2.Timestamp.Add(time.Hour), TenantID: "tenant"}
	stub(osNew, run3)
	if res := vmssWrite(osNew, run3); res.Written != 2 || osEdges() != 1 {
		t.Fatalf("second --month run: result %+v, OS edges %d; want written 2, 1 OS edge", res, osEdges())
	}
}
