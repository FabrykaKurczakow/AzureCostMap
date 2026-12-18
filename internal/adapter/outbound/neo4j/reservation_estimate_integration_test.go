//go:build integration

package neo4j

import (
	"context"
	"strings"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_ReservationEstimateCandidates proves the eligible-resource read across
// both reservable types (VM and VM Scale Set):
//   - returns an UNCOVERED VM (>=1 on-demand line, no reservation line) with its type,
//     region, ARM SKU name, and per-line on-demand EUR amounts;
//   - returns an UNCOVERED VMSS carrying its sku bag JSON (sku.name) and type;
//   - guards the 1:N fan-out — a VM with THREE on-demand cost lines yields ONE candidate
//     whose amounts list sums to the known EUR (no cross-product);
//   - returns a VM that ALSO carries a reservation line for the period with that line
//     counted (the service skips it as reservation-covered);
//   - excludes a VM with no on-demand line.
func TestIntegration_ReservationEstimateCandidates(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		uncoveredVM = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-uncovered"
		coveredVM   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-covered"
		costlessVM  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-costless"
		uncoveredSS = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachinescalesets/vmss-uncovered"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: uncoveredVM, IDRaw: uncoveredVM, Name: "vm-uncovered", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "Standard_D4s_v5", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: coveredVM, IDRaw: coveredVM, Name: "vm-covered", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "Standard_D4s_v5", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: costlessVM, IDRaw: costlessVM, Name: "vm-costless", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "Standard_D4s_v5", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: uncoveredSS, IDRaw: uncoveredSS, Name: "vmss-uncovered", Type: "microsoft.compute/virtualmachinescalesets", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "", SKUJSON: `{"name":"Standard_B4als_v2","tier":"Standard","capacity":3}`, TagsJSON: "{}"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	// The uncovered VM has THREE on-demand lines summing to 40+35+25 = 100.00 — the fan-out
	// guard: the read must collapse them into ONE candidate whose amounts list has 3 entries.
	seedPricedCostLine(t, st, uncoveredVM, "2026-05", 40.00, "EUR", "on-demand")
	seedPricedCostLine(t, st, uncoveredVM, "2026-05", 35.00, "EUR", "on-demand")
	seedPricedCostLine(t, st, uncoveredVM, "2026-05", 25.00, "EUR", "on-demand")
	// Partial savings-plan coverage: counted on the candidate, not filtered,
	// and not added to the on-demand amounts.
	seedPricedCostLine(t, st, uncoveredVM, "2026-05", 0, "EUR", "savings-plan")

	// The covered VM has an on-demand line AND a reservation line — returned, line counted.
	seedPricedCostLine(t, st, coveredVM, "2026-05", 50.00, "EUR", "on-demand")
	seedPricedCostLine(t, st, coveredVM, "2026-05", 10.00, "EUR", "reservation")

	// The costless VM has no cost line at all — excluded (no on-demand spend).

	// The uncovered VMSS has one on-demand line (the instance-aggregated EUR) and no
	// reservation line — a candidate.
	seedPricedCostLine(t, st, uncoveredSS, "2026-05", 75.00, "EUR", "on-demand")

	cands, err := st.ReservationEstimateCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("ReservationEstimateCandidates: %v", err)
	}
	if len(cands) != 3 {
		t.Fatalf("got %d candidates, want 3 (the uncovered VM, the covered VM and the VMSS): %+v", len(cands), cands)
	}
	byID := make(map[string]model.ReservationEstimateCandidate, len(cands))
	for _, c := range cands {
		byID[c.ResourceID] = c
	}
	if c := byID[coveredVM]; c.ReservationLines != 1 || len(c.CostAmounts) != 1 {
		t.Errorf("covered VM = %+v, want 1 reservation line and its 1 on-demand amount", c)
	}
	if c := byID[uncoveredVM]; c.ReservationLines != 0 {
		t.Errorf("uncovered VM reservation lines = %d, want 0", c.ReservationLines)
	}

	vm, ok := byID[uncoveredVM]
	if !ok {
		t.Fatalf("uncovered VM missing from candidates: %+v", cands)
	}
	if vm.Type != "microsoft.compute/virtualmachines" {
		t.Errorf("vm type = %q, want microsoft.compute/virtualmachines", vm.Type)
	}
	if vm.Region != "polandcentral" || vm.ARMSKUName != "Standard_D4s_v5" {
		t.Errorf("vm region/sku = %q/%q, want polandcentral/Standard_D4s_v5", vm.Region, vm.ARMSKUName)
	}
	// Fan-out guard: exactly the three on-demand amounts, summing to 100 — NOT multiplied.
	if len(vm.CostAmounts) != 3 {
		t.Fatalf("vm on-demand amounts = %v, want 3 entries (no fan-out)", vm.CostAmounts)
	}
	var sum float64
	for _, a := range vm.CostAmounts {
		sum += a
	}
	if sum != 100.00 {
		t.Errorf("vm on-demand amounts sum = %v, want 100.00", sum)
	}
	if vm.SavingsPlanLines != 1 {
		t.Errorf("vm savings-plan lines = %d, want 1", vm.SavingsPlanLines)
	}

	ss, ok := byID[uncoveredSS]
	if !ok {
		t.Fatalf("uncovered VMSS missing from candidates: %+v", cands)
	}
	if ss.Type != "microsoft.compute/virtualmachinescalesets" {
		t.Errorf("vmss type = %q, want microsoft.compute/virtualmachinescalesets", ss.Type)
	}
	if ss.Region != "polandcentral" {
		t.Errorf("vmss region = %q, want polandcentral", ss.Region)
	}
	if ss.SavingsPlanLines != 0 {
		t.Errorf("vmss savings-plan lines = %d, want 0", ss.SavingsPlanLines)
	}
	if !strings.Contains(ss.SKUJSON, "Standard_B4als_v2") {
		t.Errorf("vmss sku_json = %q, want it to carry the sku name Standard_B4als_v2", ss.SKUJSON)
	}
}

// TestIntegration_ReservationEstimateCandidates_DBAnchorsComputeOnly proves the
// over-credit guard at the store boundary: a PostgreSQL flexible server with
// compute, storage, AND backup on-demand lines yields ONE candidate whose CostAmounts is
// COMPUTE-ONLY (the Cypher category='compute' gate excludes storage/backup), and whose
// MeterSubCategory carries the compute line's sub-category — the retail reservation join key.
func TestIntegration_ReservationEstimateCandidates_DBAnchorsComputeOnly(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		pg         = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.dbforpostgresql/flexibleservers/pg1"
		computeSub = "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute"
		storageSub = "Azure Database for PostgreSQL Flexible Server Storage"
		backupSub  = "Azure Database for PostgreSQL Flexible Server Backup Storage"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: pg, IDRaw: pg, Name: "pg1", Type: "microsoft.dbforpostgresql/flexibleservers", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "", SKUJSON: "{}", TagsJSON: "{}"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	// THREE on-demand lines: compute 213.42 (the only one the vCore reservation discounts),
	// plus storage 47.23 and backup 10.00 (NOT discounted by a vCore reservation). The read
	// must anchor to the compute line only — 213.42, NOT 260.65.
	seedCategorizedCostLine(t, st, pg, "2026-05", 213.42, "EUR", "on-demand", "compute", computeSub)
	seedCategorizedCostLine(t, st, pg, "2026-05", 47.23, "EUR", "on-demand", "storage", storageSub)
	seedCategorizedCostLine(t, st, pg, "2026-05", 10.00, "EUR", "on-demand", "storage", backupSub)

	cands, err := st.ReservationEstimateCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("ReservationEstimateCandidates: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1 (the uncovered DB): %+v", len(cands), cands)
	}
	c := cands[0]
	if c.ResourceID != pg {
		t.Fatalf("candidate = %q, want %q", c.ResourceID, pg)
	}
	var sum float64
	for _, a := range c.CostAmounts {
		sum += a
	}
	if sum != 213.42 {
		t.Errorf("on-demand amounts sum = %v, want 213.42 (compute-only; storage/backup excluded — NOT 260.65)", sum)
	}
	if c.MeterSubCategory != computeSub {
		t.Errorf("MeterSubCategory = %q, want %q (the compute line's sub-category)", c.MeterSubCategory, computeSub)
	}
}

// TestIntegration_ReservationEstimateCandidates_DBStorageReservationDoesNotCoverCompute proves
// the coverage check is compute-symmetric for DBs: a PostgreSQL flexible server with
// an on-demand COMPUTE line and a STORAGE reservation line (but NO compute reservation line) is
// still returned as a candidate — its genuinely-uncovered vCore compute is flagged, because only a
// category='compute' reservation line marks a DB's compute as covered. A second DB with a COMPUTE
// reservation line IS excluded (already covered). This mirrors the on-demand anchor's compute gate.
func TestIntegration_ReservationEstimateCandidates_DBStorageReservationDoesNotCoverCompute(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		pgStorageRes = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.dbforpostgresql/flexibleservers/pg-storage-res"
		pgComputeRes = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.dbforpostgresql/flexibleservers/pg-compute-res"
		computeSub   = "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute"
		storageSub   = "Azure Database for PostgreSQL Flexible Server Storage"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: pgStorageRes, IDRaw: pgStorageRes, Name: "pg-storage-res", Type: "microsoft.dbforpostgresql/flexibleservers", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: pgComputeRes, IDRaw: pgComputeRes, Name: "pg-compute-res", Type: "microsoft.dbforpostgresql/flexibleservers", SubscriptionID: "s1", Location: "polandcentral", ARMSKUName: "", SKUJSON: "{}", TagsJSON: "{}"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	// pgStorageRes: on-demand COMPUTE line (213.42) + a STORAGE reservation line. NO compute
	// reservation line — its compute is still UNCOVERED, so it MUST surface as a candidate.
	seedCategorizedCostLine(t, st, pgStorageRes, "2026-05", 213.42, "EUR", "on-demand", "compute", computeSub)
	seedCategorizedCostLine(t, st, pgStorageRes, "2026-05", 47.23, "EUR", "reservation", "storage", storageSub)

	// pgComputeRes: on-demand compute line + a COMPUTE reservation line — covered: returned
	// with the line counted, so the service skips it as reservation-covered.
	seedCategorizedCostLine(t, st, pgComputeRes, "2026-05", 213.42, "EUR", "on-demand", "compute", computeSub)
	seedCategorizedCostLine(t, st, pgComputeRes, "2026-05", 200.00, "EUR", "reservation", "compute", computeSub)

	cands, err := st.ReservationEstimateCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("ReservationEstimateCandidates: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2 (both DBs have on-demand compute): %+v", len(cands), cands)
	}
	byID := make(map[string]model.ReservationEstimateCandidate, len(cands))
	for _, c := range cands {
		byID[c.ResourceID] = c
	}
	c, ok := byID[pgStorageRes]
	if !ok {
		t.Fatalf("storage-reservation DB missing from candidates (its compute is uncovered): %+v", cands)
	}
	if c.ReservationLines != 0 {
		t.Errorf("storage-reservation DB reservation lines = %d, want 0 (a storage reservation does not cover compute)", c.ReservationLines)
	}
	if covered := byID[pgComputeRes]; covered.ReservationLines != 1 {
		t.Errorf("compute-reservation DB reservation lines = %d, want 1: %+v", covered.ReservationLines, cands)
	}
	var sum float64
	for _, a := range c.CostAmounts {
		sum += a
	}
	if sum != 213.42 {
		t.Errorf("on-demand amounts sum = %v, want 213.42 (compute-only; storage reservation does not cover compute)", sum)
	}
	if c.MeterSubCategory != computeSub {
		t.Errorf("MeterSubCategory = %q, want %q (the compute line's sub-category)", c.MeterSubCategory, computeSub)
	}
}

// TestIntegration_ReservationEstimateCandidates_Disk proves the managed-disk read:
//   - a P30 LRS disk with an on-demand storage cost line and NO reservation line is returned as
//     a candidate carrying DiskTier=="P30" and SKUJSON carrying "Premium_LRS" (the service parses
//     the storage type from the bag);
//   - a disk that ALSO carries a reservation line for the period is excluded (already covered).
//
// disk_tier is a first-class ResourceNode field (model.ResourceNode.DiskTier) that UpsertResources
// persists as the disk_tier property, so it is seeded directly on the node — no inline SET needed.
func TestIntegration_ReservationEstimateCandidates_Disk(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		uncoveredDisk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/disk-uncovered"
		coveredDisk   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/disk-covered"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: uncoveredDisk, IDRaw: uncoveredDisk, Name: "disk-uncovered", Type: "microsoft.compute/disks", SubscriptionID: "s1", Location: "westeurope", SKUJSON: `{"name":"Premium_LRS"}`, DiskTier: "P30", TagsJSON: "{}"},
		{ResourceID: coveredDisk, IDRaw: coveredDisk, Name: "disk-covered", Type: "microsoft.compute/disks", SubscriptionID: "s1", Location: "westeurope", SKUJSON: `{"name":"Premium_LRS"}`, DiskTier: "P30", TagsJSON: "{}"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	// The uncovered disk has an on-demand storage cost line and no reservation line — a candidate.
	seedPricedCostLine(t, st, uncoveredDisk, "2026-05", 148.68, "EUR", "on-demand")
	// The covered disk has an on-demand line AND a reservation line — returned, line counted.
	seedPricedCostLine(t, st, coveredDisk, "2026-05", 148.68, "EUR", "on-demand")
	seedPricedCostLine(t, st, coveredDisk, "2026-05", 141.25, "EUR", "reservation")

	cands, err := st.ReservationEstimateCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("ReservationEstimateCandidates: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2 (both disks have on-demand cost): %+v", len(cands), cands)
	}
	byID := make(map[string]model.ReservationEstimateCandidate, len(cands))
	for _, cand := range cands {
		byID[cand.ResourceID] = cand
	}
	if byID[coveredDisk].ReservationLines != 1 {
		t.Errorf("covered disk reservation lines = %d, want 1", byID[coveredDisk].ReservationLines)
	}
	c, ok := byID[uncoveredDisk]
	if !ok || c.ReservationLines != 0 {
		t.Fatalf("uncovered disk = %+v (present %v), want it with 0 reservation lines", c, ok)
	}
	if c.Type != "microsoft.compute/disks" {
		t.Errorf("type = %q, want microsoft.compute/disks", c.Type)
	}
	if c.DiskTier != "P30" {
		t.Errorf("DiskTier = %q, want P30", c.DiskTier)
	}
	if c.Region != "westeurope" {
		t.Errorf("region = %q, want westeurope", c.Region)
	}
	if !strings.Contains(c.SKUJSON, "Premium_LRS") {
		t.Errorf("sku_json = %q, want it to carry Premium_LRS (the storage type source)", c.SKUJSON)
	}
}

// seedPricedCostLine creates one actual :CostLine with a pricing_category for a resource.
func seedPricedCostLine(t *testing.T, st *Store, resourceID, billingPeriod string, amount float64, currency, pricingCategory string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	_, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $rid})
		 CREATE (c:CostLine {billing_period: $bp, metric: 'actual', amount: $amt, currency: $ccy, pricing_category: $pc})
		 CREATE (r)-[:INCURS]->(c)`,
		map[string]any{"rid": resourceID, "bp": billingPeriod, "amt": amount, "ccy": currency, "pc": pricingCategory})
	if err != nil {
		t.Fatalf("seeding priced cost line: %v", err)
	}
}

// seedCategorizedCostLine mirrors seedPricedCostLine but also sets category and
// meter_sub_category — the properties the DB compute-only gate and the reservation join key
// read.
func seedCategorizedCostLine(t *testing.T, st *Store, resourceID, billingPeriod string, amount float64, currency, pricingCategory, category, meterSubCategory string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	_, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $rid})
		 CREATE (c:CostLine {billing_period: $bp, metric: 'actual', amount: $amt, currency: $ccy, pricing_category: $pc, category: $cat, meter_sub_category: $msc})
		 CREATE (r)-[:INCURS]->(c)`,
		map[string]any{"rid": resourceID, "bp": billingPeriod, "amt": amount, "ccy": currency, "pc": pricingCategory, "cat": category, "msc": meterSubCategory})
	if err != nil {
		t.Fatalf("seeding categorized cost line: %v", err)
	}
}
