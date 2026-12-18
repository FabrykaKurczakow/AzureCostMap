//go:build integration

package neo4j

import (
	"context"
	"slices"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_DiskRightsizeCandidates proves the right-sizing join read returns a
// metric-bearing disk with its specs, attachment caching/LUN, metric percentiles, and
// per-line cost — the full input the right-sizing service needs.
func TestIntegration_DiskRightsizeCandidates(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		vmID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
		dID  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/disk-51"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Name: "vm1", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "westeurope", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dID, IDRaw: dID, Name: "disk-51", Type: "microsoft.compute/disks", SubscriptionID: "s1", Location: "westeurope",
			SKUJSON: `{"name":"Premium_LRS","tier":"Premium"}`, TagsJSON: "{}",
			DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30", BurstingEnabled: false},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	ioStart := time.Date(2026, 11, 24, 8, 0, 0, 0, time.UTC)
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		// The read returns this (first-ordered) metric's hourly series with its percentiles.
		{Key: model.DiskMetricKey(dID, 0, "P14D"), ResourceID: dID, LUN: 0, Window: "P14D", IOPSP95: 0, IOPSP99: 0, BWP95: 0, TargetIOPS: 5000,
			IOStart: ioStart, IOHours: []int{0, 1, 335}, IOOps: []float64{3600, 0, 7200}, IOBytes: []float64{1.5e9, 0, 3e9}},
		// A SECOND metric (different window) for the same disk — the read must still
		// return ONE candidate (the metric join is CALL-isolated + LIMIT 1, no fan-out).
		{Key: model.DiskMetricKey(dID, 0, "P28D"), ResourceID: dID, LUN: 0, Window: "P28D", IOPSP95: 0, IOPSP99: 0, BWP95: 0, TargetIOPS: 5000},
	}, run); err != nil {
		t.Fatalf("upsert disk metrics: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: dID, LUN: 0, Caching: "None"},
	}, run); err != nil {
		t.Fatalf("upsert disk attachments: %v", err)
	}
	seedCostLine(t, st, dID, "2026-05", 137.00, "EUR")

	cands, err := st.DiskRightsizeCandidates(ctx, run.ID, "2026-05")
	if err != nil {
		t.Fatalf("DiskRightsizeCandidates: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1: %+v", len(cands), cands)
	}
	c := cands[0]
	if c.ResourceID != dID || c.Region != "westeurope" || c.SKUName != "Premium_LRS" || c.DiskTier != "P30" {
		t.Errorf("identity = %+v, want disk-51 / westeurope / Premium_LRS / P30", c)
	}
	if c.SizeGiB != 1024 || c.ProvisionedIOPS != 5000 || c.ProvisionedMBps != 200 || c.BurstingEnabled {
		t.Errorf("specs = %+v, want 1024/5000/200/false", c)
	}
	if c.Caching != "None" || c.LUN != 0 || !c.HasMetric || c.IOPSConsumedP99 != 0 {
		t.Errorf("attachment/metric = caching %q lun %d hasMetric %v p99 %v, want None/0/true/0", c.Caching, c.LUN, c.HasMetric, c.IOPSConsumedP99)
	}
	if len(c.CostAmounts) != 1 || c.CostAmounts[0] != 137.00 {
		t.Errorf("cost amounts = %v, want [137]", c.CostAmounts)
	}
	if !slices.Equal(c.IOOps, []float64{3600, 0, 7200}) || !slices.Equal(c.IOBytes, []float64{1.5e9, 0, 3e9}) {
		t.Errorf("hourly series = ops %v bytes %v, want [3600 0 7200] / [1.5e9 0 3e9]", c.IOOps, c.IOBytes)
	}

	// Re-measured with no I/O data: the series is removed, and the read returns empty
	// lists (no I/O data), never zeros.
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		{Key: model.DiskMetricKey(dID, 0, "P14D"), ResourceID: dID, LUN: 0, Window: "P14D", TargetIOPS: 5000},
	}, run); err != nil {
		t.Fatalf("re-upsert disk metric without series: %v", err)
	}
	cands, err = st.DiskRightsizeCandidates(ctx, run.ID, "2026-05")
	if err != nil {
		t.Fatalf("DiskRightsizeCandidates after re-measure: %v", err)
	}
	if len(cands) != 1 || len(cands[0].IOOps) != 0 || len(cands[0].IOBytes) != 0 {
		t.Errorf("after a no-series re-measure: %+v, want one candidate with no hourly series", cands)
	}
	if cands[0].ReservationLines != 0 {
		t.Errorf("reservation lines = %d before any was seeded, want 0", cands[0].ReservationLines)
	}

	// Partial reservation coverage: one 0 reservation line beside the
	// on-demand line is counted, and the disk is still returned.
	seedPricedCostLine(t, st, dID, "2026-05", 0, "EUR", "reservation")
	cands, err = st.DiskRightsizeCandidates(ctx, run.ID, "2026-05")
	if err != nil {
		t.Fatalf("DiskRightsizeCandidates after a reservation line: %v", err)
	}
	if len(cands) != 1 || cands[0].ReservationLines != 1 || len(cands[0].CostAmounts) != 2 {
		t.Errorf("after a reservation line: %+v, want one candidate with 1 reservation line and 2 cost lines", cands)
	}
}

// TestIntegration_DiskRightsizeCandidates_IgnoresEarlierRunMetric proves the detector
// reads only the current run's metrics: run A writes a metric, run B's ingest writes
// none (an empty batch runs no supersede sweep, so A's metric survives), and run B's
// read returns the disk without a metric (the check counts it as skipped no-metric).
// Run A's read is the positive control.
func TestIntegration_DiskRightsizeCandidates_IgnoresEarlierRunMetric(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)

	runA := model.SyncRun{ID: "run-stale-a", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	runB := model.SyncRun{ID: "run-stale-b", Timestamp: runA.Timestamp.Add(time.Hour), TenantID: "tenant"}
	const (
		vmID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-stale"
		dID  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/disk-stale"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Name: "vm-stale", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "westeurope", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dID, IDRaw: dID, Name: "disk-stale", Type: "microsoft.compute/disks", SubscriptionID: "s1", Location: "westeurope",
			SKUJSON: `{"name":"Premium_LRS","tier":"Premium"}`, TagsJSON: "{}", DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30"},
	}, runA); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: dID, LUN: 0, Caching: "None"},
	}, runA); err != nil {
		t.Fatalf("upsert disk attachments: %v", err)
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		{Key: model.DiskMetricKey(dID, 0, "P14D"), ResourceID: dID, LUN: 0, Window: "P14D", TargetIOPS: 5000},
	}, runA); err != nil {
		t.Fatalf("upsert run A metric: %v", err)
	}
	if cands, err := st.DiskRightsizeCandidates(ctx, runA.ID, "2026-05"); err != nil || len(cands) != 1 || !cands[0].HasMetric {
		t.Fatalf("run A read = %+v, %v; want 1 candidate with a metric", cands, err)
	}

	// Run B: the ingest found nothing to write.
	if err := st.UpsertDiskMetrics(ctx, nil, runB); err != nil {
		t.Fatalf("empty run B upsert: %v", err)
	}
	cands, err := st.DiskRightsizeCandidates(ctx, runB.ID, "2026-05")
	if err != nil {
		t.Fatalf("run B read: %v", err)
	}
	if len(cands) != 1 || cands[0].HasMetric {
		t.Fatalf("run B read = %+v, want the disk with HasMetric false (run A's metric not read)", cands)
	}
}

// TestIntegration_DiskAttachmentsSweepStale proves the freshness gate: a
// re-run with a different attachment set DELETEs the prior run's edge.
func TestIntegration_DiskAttachmentsSweepStale(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	const vmID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
	const dA = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/da"
	const dB = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/db"
	run1 := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dA, IDRaw: dA, Type: "microsoft.compute/disks", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dB, IDRaw: dB, Type: "microsoft.compute/disks", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
	}, run1); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	// run-1 attaches disk A.
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{{VMResourceID: vmID, DiskResourceID: dA, LUN: 0, Caching: "None"}}, run1); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	if n := countAttachEdges(t, st, vmID); n != 1 {
		t.Fatalf("after run-1: %d edges, want 1", n)
	}
	// run-2 attaches disk B only — disk A's edge is stale and must be swept.
	run2 := model.SyncRun{ID: "run-2", Timestamp: run1.Timestamp.Add(time.Minute), TenantID: "tenant"}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{{VMResourceID: vmID, DiskResourceID: dB, LUN: 1, Caching: "None"}}, run2); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if n := countAttachEdges(t, st, vmID); n != 1 {
		t.Fatalf("after run-2: %d edges, want 1 (run-1 edge swept)", n)
	}
	// The surviving edge points at disk B (run-2), not disk A (run-1).
	if dst := attachTarget(t, st, vmID); dst != dB {
		t.Fatalf("surviving edge → %q, want disk B (run-1 stale edge must be gone)", dst)
	}
}

func seedCostLine(t *testing.T, st *Store, resourceID, billingPeriod string, amount float64, currency string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	_, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $rid})
		 CREATE (c:CostLine {billing_period: $bp, metric: 'actual', amount: $amt, currency: $ccy})
		 CREATE (r)-[:INCURS]->(c)`,
		map[string]any{"rid": resourceID, "bp": billingPeriod, "amt": amount, "ccy": currency})
	if err != nil {
		t.Fatalf("seeding cost line: %v", err)
	}
}

func countAttachEdges(t *testing.T, st *Store, vmID string) int64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	res, err := session.Run(context.Background(),
		`MATCH (vm:AzureResource {resource_id: $vm})-[r:ATTACHES_DISK]->() RETURN count(r) AS n`, map[string]any{"vm": vmID})
	if err != nil {
		t.Fatalf("count edges: %v", err)
	}
	rec, err := res.Single(context.Background())
	if err != nil {
		t.Fatalf("count edges single: %v", err)
	}
	v, _ := rec.Get("n")
	return v.(int64)
}

func attachTarget(t *testing.T, st *Store, vmID string) string {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	res, err := session.Run(context.Background(),
		`MATCH (vm:AzureResource {resource_id: $vm})-[:ATTACHES_DISK]->(d) RETURN d.resource_id AS id`, map[string]any{"vm": vmID})
	if err != nil {
		t.Fatalf("attach target: %v", err)
	}
	rec, err := res.Single(context.Background())
	if err != nil {
		t.Fatalf("attach target single: %v", err)
	}
	v, _ := rec.Get("id")
	return v.(string)
}
