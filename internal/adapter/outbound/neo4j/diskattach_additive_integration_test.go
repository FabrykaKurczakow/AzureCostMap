//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_AttachesDiskIsAdditiveToCostAndContainment proves the additivity invariant:
// creating :ATTACHES_DISK edges is PURELY ADDITIVE. The cost rollup (costRollupQuery)
// traverses [:INCURS] + [:CONTAINS*1..2] and does NOT traverse :ATTACHES_DISK, and the
// [:CONTAINS] containment hierarchy is untouched by UpsertDiskAttachments. So both the
// cost rollup total and the reconciliation total (SumAmortizedView), and the
// :CONTAINS edge count, must be identical before and after the attachment upsert — while
// a sanity check confirms the :ATTACHES_DISK edge was actually written.
func TestIntegration_AttachesDiskIsAdditiveToCostAndContainment(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	ts := time.Now().UTC()
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// Seed tenant→s1→rg1 with a single VM under rg1.
	seedRun(t, st, "run-1", ts, []string{"vm1"})

	const (
		vmID       = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/vm1"
		osDiskID   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/osdisk"
		dataDiskID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d0"
	)

	// Upsert the two disk nodes (mirrors the seedDisk node shape) so the attachment
	// edges have real endpoints.
	diskNodes := []model.ResourceNode{
		{ResourceID: osDiskID, IDRaw: osDiskID, Name: "osdisk", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: dataDiskID, IDRaw: dataDiskID, Name: "d0", Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg1", SKUJSON: "{}", TagsJSON: "{}"},
	}
	if err := st.UpsertResources(ctx, diskNodes, run); err != nil {
		t.Fatalf("upsert disk nodes: %v", err)
	}

	// One actual compute cost line on the VM so the rollup has a non-zero total.
	costKey := model.CostLineKey(vmID, "2026-05", "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown)
	line := model.CostLineNode{
		Key:           costKey,
		ResourceID:    vmID,
		BillingPeriod: "2026-05",
		ChargeType:    "Usage",
		Metric:        model.MetricActual,
		Category:      model.CategoryCompute,
		Amount:        100.0,
		Currency:      "EUR",
	}
	// nil synthetics: empty slice = no-op (no-mass-wipe).
	if err := st.ReplaceCostLines(ctx, "2026-05", nil, []model.CostLineNode{line}, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}

	// SNAPSHOT BEFORE upserting attachments.
	rollupBefore := sumRollup(t, st, ctx)
	reconBefore, _, _, err := st.SumAmortizedView(ctx, "2026-05")
	if err != nil {
		t.Fatalf("sum amortized view before: %v", err)
	}
	containsBefore := countParentEdge(t, st, "MATCH ()-[c:CONTAINS]->() RETURN count(c) AS n", nil)

	// Upsert the attachment edges (both endpoints are real nodes).
	edges := []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: osDiskID, LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: vmID, DiskResourceID: dataDiskID, LUN: 0, Caching: "None"},
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, edges, run); err != nil {
		t.Fatalf("upsert disk attachments: %v", err)
	}

	// ASSERT AFTER — every snapshot is unchanged; the edges did not perturb cost or
	// containment.
	rollupAfter := sumRollup(t, st, ctx)
	if math.Abs(rollupAfter-rollupBefore) > 1e-6 {
		t.Fatalf("rollup total changed: before %v, after %v (attachments must be additive)", rollupBefore, rollupAfter)
	}

	reconAfter, _, _, err := st.SumAmortizedView(ctx, "2026-05")
	if err != nil {
		t.Fatalf("sum amortized view after: %v", err)
	}
	if math.Abs(reconAfter-reconBefore) > 1e-6 {
		t.Fatalf("reconciliation total changed: before %v, after %v (attachments must be additive)", reconBefore, reconAfter)
	}

	containsAfter := countParentEdge(t, st, "MATCH ()-[c:CONTAINS]->() RETURN count(c) AS n", nil)
	if containsAfter != containsBefore {
		t.Fatalf("CONTAINS edge count changed: before %d, after %d (containment must be untouched)", containsBefore, containsAfter)
	}

	// Sanity: the attachment write actually happened — exactly the 2 edges upserted
	// (osDisk LUN -1 + dataDisk LUN 0), so a silently-dropped edge is caught, not tolerated.
	if attaches := countParentEdge(t, st, "MATCH ()-[a:ATTACHES_DISK]->() RETURN count(a) AS n", nil); attaches != 2 {
		t.Fatalf("ATTACHES_DISK edge count = %d, want exactly 2 (both upserted edges must be written)", attaches)
	}
}

// sumRollup totals the EUR across every cost-rollup row for the test billing period.
func sumRollup(t *testing.T, st *Store, ctx context.Context) float64 {
	t.Helper()
	rows, err := st.CostRollupRows(ctx, "2026-05")
	if err != nil {
		t.Fatalf("cost rollup rows: %v", err)
	}
	var total float64
	for _, row := range rows {
		total += row.Amount
	}
	return total
}
