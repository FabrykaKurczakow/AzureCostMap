//go:build integration

// Integration tests for the neo4j store, run against a live Neo4j. Run them with
// ./scripts/pre-push.sh, which starts the disposable neo4j-test instance and sets:
//
//	AZURECOSTMAP_TEST_NEO4J_URI=bolt://localhost:7689 \
//	AZURECOSTMAP_TEST_NEO4J_PASSWORD=azurecostmaptest \
//	AZURECOSTMAP_TEST_ALLOW_WIPE=1 \
//	go test -race -tags=integration ./internal/adapter/outbound/neo4j/...
//
// Each test wipes the AzureCostMap node labels at start, so it must only run
// against the throwaway neo4j-test instance, never the dev graph.
package neo4j

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	uri := os.Getenv("AZURECOSTMAP_TEST_NEO4J_URI")
	pw := os.Getenv("AZURECOSTMAP_TEST_NEO4J_PASSWORD")
	if uri == "" || pw == "" {
		t.Skip("set AZURECOSTMAP_TEST_NEO4J_URI and AZURECOSTMAP_TEST_NEO4J_PASSWORD to run store integration tests")
	}
	if os.Getenv("AZURECOSTMAP_TEST_ALLOW_WIPE") != "1" {
		t.Fatalf("integration tests wipe their target database; refusing to run without AZURECOSTMAP_TEST_ALLOW_WIPE=1 — run via ./scripts/pre-push.sh, which targets the disposable neo4j-test instance")
	}
	st, err := Open(context.Background(), Config{URI: uri, Username: "neo4j", Password: pw}, zerolog.Nop())
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	wipe(t, st)
	return st
}

func wipe(t *testing.T, st *Store) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	_, err := session.Run(context.Background(),
		`MATCH (n) WHERE n:Tenant OR n:Subscription OR n:ResourceGroup OR n:AzureResource
		   OR n:MonthForecast OR n:ReservationPurchases OR n:CostLine DETACH DELETE n`, nil)
	if err != nil {
		t.Fatalf("wiping graph: %v", err)
	}
}

// seedRun writes one full hierarchy for a given run id. resourceNames are attached
// to rg1 under sub s1.
func seedRun(t *testing.T, st *Store, runID string, ts time.Time, resourceNames []string) {
	t.Helper()
	ctx := context.Background()
	run := model.SyncRun{ID: runID, Timestamp: ts}

	if err := st.UpsertTenant(ctx, model.TenantNode{TenantID: "tenant", Name: "root"}); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	if err := st.UpsertSubscriptions(ctx, "tenant", []model.SubscriptionNode{
		{SubscriptionID: "s1", Name: "Sub1", State: "Enabled", IDRaw: "/subscriptions/s1"},
	}); err != nil {
		t.Fatalf("subs: %v", err)
	}
	if err := st.UpsertResourceGroups(ctx, []model.ResourceGroupNode{
		{ID: "/subscriptions/s1/resourcegroups/rg1", Name: "rg1", IDRaw: "/subscriptions/s1/resourceGroups/rg1",
			SubscriptionID: "s1", ResourceGroup: "rg1", Location: "we"},
	}, run); err != nil {
		t.Fatalf("rgs: %v", err)
	}

	rows := make([]model.ResourceNode, 0, len(resourceNames))
	for _, name := range resourceNames {
		rows = append(rows, model.ResourceNode{
			ResourceID:     "/subscriptions/s1/resourcegroups/rg1/providers/p/r/" + name,
			IDRaw:          "/subscriptions/s1/resourceGroups/rg1/providers/p/r/" + name,
			Name:           name,
			Type:           "p/r",
			SubscriptionID: "s1",
			ResourceGroup:  "rg1",
			TagsJSON:       "{}",
		})
	}
	if err := st.UpsertResources(ctx, rows, run); err != nil {
		t.Fatalf("resources: %v", err)
	}
}

func TestIntegration_UpsertIdempotentAndArchiveStale(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	ts1 := time.Now().UTC()
	seedRun(t, st, "run-1", ts1, []string{"a", "b", "c"})

	c1, err := st.Census(ctx)
	if err != nil {
		t.Fatalf("census 1: %v", err)
	}
	if c1.Resources != 3 || c1.LiveResources != 3 || c1.ResourceGroups != 1 || c1.Subscriptions != 1 || c1.Tenants != 1 {
		t.Fatalf("census after run1 = %+v, want 3 res / 1 rg / 1 sub / 1 tenant", c1)
	}
	if c1.Orphans != 0 {
		t.Fatalf("orphans after run1 = %d, want 0", c1.Orphans)
	}

	// Re-run the SAME set with the same run id semantics (new run id, same data):
	// idempotent — no dupes, nothing archived.
	ts2 := ts1.Add(time.Minute)
	seedRun(t, st, "run-2", ts2, []string{"a", "b", "c"})

	res, err := st.ArchiveStale(ctx, model.SyncRun{ID: "run-2", Timestamp: ts2}, []string{"s1"})
	if err != nil {
		t.Fatalf("archive after idempotent run: %v", err)
	}
	if res.Resources != 0 || res.ResourceGroups != 0 {
		t.Fatalf("idempotent re-run archived %+v, want 0/0", res)
	}
	c2, err := st.Census(ctx)
	if err != nil {
		t.Fatalf("census 2: %v", err)
	}
	if c2.Resources != 3 || c2.LiveResources != 3 {
		t.Fatalf("census after idempotent run = %+v, want 3/3 (no dupes)", c2)
	}

	// Now run3 drops resource "c": it must be archived (not deleted), retained as
	// history, and excluded from the live count.
	ts3 := ts2.Add(time.Minute)
	seedRun(t, st, "run-3", ts3, []string{"a", "b"})
	res, err = st.ArchiveStale(ctx, model.SyncRun{ID: "run-3", Timestamp: ts3}, []string{"s1"})
	if err != nil {
		t.Fatalf("archive after drop: %v", err)
	}
	if res.Resources != 1 {
		t.Fatalf("archived %d resources, want 1 (c)", res.Resources)
	}
	c3, err := st.Census(ctx)
	if err != nil {
		t.Fatalf("census 3: %v", err)
	}
	if c3.Resources != 3 {
		t.Fatalf("total resources = %d, want 3 (archived node retained)", c3.Resources)
	}
	if c3.LiveResources != 2 {
		t.Fatalf("live resources = %d, want 2", c3.LiveResources)
	}

	// run4 reintroduces "c": it must flip back to live.
	ts4 := ts3.Add(time.Minute)
	seedRun(t, st, "run-4", ts4, []string{"a", "b", "c"})
	c4, err := st.Census(ctx)
	if err != nil {
		t.Fatalf("census 4: %v", err)
	}
	if c4.LiveResources != 3 {
		t.Fatalf("live resources after reappearance = %d, want 3", c4.LiveResources)
	}
}

func TestIntegration_ArchiveScopeSuppressesUnseenSubscription(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"a", "b"})

	// A later run that scopes archive-stale to a DIFFERENT subscription (s1
	// dropped out of SP visibility) must leave s1's resources live — the
	// suppress-don't-mass-archive control.
	res, err := st.ArchiveStale(ctx, model.SyncRun{ID: "run-2", Timestamp: ts.Add(time.Minute)}, []string{"s-other"})
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if res.Resources != 0 {
		t.Fatalf("archived %d resources for an out-of-scope subscription, want 0", res.Resources)
	}
	c, err := st.Census(ctx)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if c.LiveResources != 2 {
		t.Fatalf("live resources = %d, want 2 (unseen sub suppressed)", c.LiveResources)
	}
}

// TestIntegration_CostOwnersExcludedFromArchiveAndHealed asserts the two halves of
// the cost-owner safety contract: (1) ArchiveStale skips synthetic owners by the
// type exclusion, so a live reservations owner is never archived for being absent
// from the inventory run; and (2) the upsert heal converges an owner that was left
// stranded on status='archived' (a pre-fix state) back to status='live', clearing
// archived_at, so its live cost is never orphaned.
func TestIntegration_CostOwnersExcludedFromArchiveAndHealed(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	ts1 := time.Now().UTC()
	seedRun(t, st, "run-1", ts1, []string{"a"})

	ownerID := model.SyntheticReservationsID("s1")
	synthetic := model.ResourceNode{
		ResourceID:     ownerID,
		IDRaw:          ownerID,
		Name:           "reservations (s1)",
		Type:           "synthetic",
		SubscriptionID: "s1",
		Hierarchy:      model.SyntheticHierarchy(2, model.BucketReservations),
	}
	key := model.CostLineKey(ownerID, "2026-05", "Purchase", model.CategoryReservation, model.MetricActual, model.PricingUnknown)
	line := model.CostLineNode{
		Key:           key,
		ResourceID:    ownerID,
		BillingPeriod: "2026-05",
		ChargeType:    "Purchase",
		Metric:        model.MetricActual,
		Category:      model.CategoryReservation,
		Amount:        2187.40,
		Currency:      "EUR",
	}

	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, TenantID: "tenant"}
	if err := st.ReplaceCostLines(ctx, "2026-05", []model.ResourceNode{synthetic}, []model.CostLineNode{line}, run1); err != nil {
		t.Fatalf("replace cost lines run1: %v", err)
	}

	// ArchiveStale on a later run must skip the synthetic owner (type exclusion),
	// leaving it live even though it was not part of the inventory run.
	ts2 := ts1.Add(time.Minute)
	if _, err := st.ArchiveStale(ctx, model.SyncRun{ID: "run-2", Timestamp: ts2}, []string{"s1"}); err != nil {
		t.Fatalf("archive stale: %v", err)
	}
	if status, _ := readOwnerState(t, st, ownerID); status != "live" {
		t.Fatalf("owner status after archive = %q, want live (type exclusion should skip it)", status)
	}

	// Simulate the pre-fix stranded state: force the synthetic owner to archived.
	archiveOwnerInline(t, st, ownerID)
	if status, _ := readOwnerState(t, st, ownerID); status != "archived" {
		t.Fatalf("owner status after forced archive = %q, want archived", status)
	}

	// A later cost run must heal the stranded owner back to live and clear archived_at.
	ts3 := ts2.Add(time.Minute)
	run3 := model.SyncRun{ID: "run-3", Timestamp: ts3, TenantID: "tenant"}
	if err := st.ReplaceCostLines(ctx, "2026-05", []model.ResourceNode{synthetic}, []model.CostLineNode{line}, run3); err != nil {
		t.Fatalf("replace cost lines run3: %v", err)
	}
	status, archivedAtNull := readOwnerState(t, st, ownerID)
	if status != "live" {
		t.Fatalf("owner status after heal = %q, want live", status)
	}
	if !archivedAtNull {
		t.Fatalf("owner archived_at after heal not null, want null")
	}

	// The live cost still ties to the now-healed owner.
	if got := sumLiveCostInline(t, st, "2026-05"); math.Abs(got-2187.40) > 1e-6 {
		t.Fatalf("live cost sum = %v, want 2187.40", got)
	}
}

// TestIntegration_ArchivedBilledResourceCountedByTreeAndReconciliation guards the
// seam where a resource that was deleted mid-month — archived by the pre-cost
// archive-stale sweep but still carrying its first-N-days actual CostLine — must
// surface in BOTH the tree (CostRollupRows root) and the reconciliation
// (SumAmortizedView). Neither view gates on resource status; both bound rows by
// the CostLine billing_period. The invariant under test is tree total ==
// reconciliation total even when the billed resource is archived.
func TestIntegration_ArchivedBilledResourceCountedByTreeAndReconciliation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"archibald"})

	resID := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/archibald"
	key := model.CostLineKey(resID, "2026-05", "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown)
	line := model.CostLineNode{
		Key:           key,
		ResourceID:    resID,
		BillingPeriod: "2026-05",
		ChargeType:    "Usage",
		Metric:        model.MetricActual,
		Category:      model.CategoryCompute,
		Amount:        1000.0,
		Currency:      "EUR",
	}

	// Actual reservation Purchase and Refund lumps are re-expressed by the
	// amortized lines (P_order is net of refunds), so BOTH views must exclude them:
	// totals stay 1000.0, not 1000 + 260.70 − 64.85.
	resvID := model.SyntheticReservationsID("s1")
	resv := model.ResourceNode{ResourceID: resvID, IDRaw: resvID, Type: "synthetic", SubscriptionID: "s1", Hierarchy: model.SyntheticHierarchy(2, model.BucketReservations)}
	lines := []model.CostLineNode{line}
	for charge, amount := range map[string]float64{"Purchase": 260.70, "Refund": -64.85} {
		lines = append(lines, model.CostLineNode{
			Key:           model.CostLineKey(resvID, "2026-05", charge, model.CategoryReservation, model.MetricActual, model.PricingUnknown),
			ResourceID:    resvID,
			BillingPeriod: "2026-05",
			ChargeType:    charge,
			Metric:        model.MetricActual,
			Category:      model.CategoryReservation,
			Amount:        amount,
			Currency:      "EUR",
		})
	}

	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}
	if err := st.ReplaceCostLines(ctx, "2026-05", []model.ResourceNode{resv}, lines, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}

	archiveOwnerInline(t, st, resID)
	if status, _ := readOwnerState(t, st, resID); status != "archived" {
		t.Fatalf("resource status after forced archive = %q, want archived", status)
	}

	total, _, _, err := st.SumAmortizedView(ctx, "2026-05")
	if err != nil {
		t.Fatalf("sum amortized view: %v", err)
	}

	rows, err := st.CostRollupRows(ctx, "2026-05")
	if err != nil {
		t.Fatalf("cost rollup rows: %v", err)
	}
	var treeTotal float64
	for _, row := range rows {
		treeTotal += row.Amount
		// The rollup carries status so the tree can mark the node deleted.
		if row.ResourceID == resID && row.Status != "archived" {
			t.Fatalf("rollup status for %s = %q, want archived", resID, row.Status)
		}
	}

	if math.Abs(total-1000.0) > 1e-6 {
		t.Fatalf("reconciliation total = %v, want 1000.0 (archived-but-billed resource must be counted)", total)
	}
	if math.Abs(treeTotal-1000.0) > 1e-6 {
		t.Fatalf("tree total = %v, want 1000.0 (archived-but-billed resource must be counted)", treeTotal)
	}
	if math.Abs(total-treeTotal) > 1e-6 {
		t.Fatalf("tree total %v != reconciliation total %v (invariant broken)", treeTotal, total)
	}
}

// TestIntegration_BillingPeriodsDistinctAscending asserts BillingPeriods lists each
// resource-linked billing period once, ascending, regardless of write order.
func TestIntegration_BillingPeriodsDistinctAscending(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"a", "b"})
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	for _, bp := range []string{"2026-06", "2026-05"} {
		var lines []model.CostLineNode
		for _, name := range []string{"a", "b"} {
			resID := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/" + name
			lines = append(lines, model.CostLineNode{
				Key:           model.CostLineKey(resID, bp, "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown),
				ResourceID:    resID,
				BillingPeriod: bp,
				ChargeType:    "Usage",
				Metric:        model.MetricActual,
				Category:      model.CategoryCompute,
				Amount:        1,
				Currency:      "EUR",
			})
		}
		if err := st.ReplaceCostLines(ctx, bp, nil, lines, run); err != nil {
			t.Fatalf("replace cost lines %s: %v", bp, err)
		}
	}

	got, err := st.BillingPeriods(ctx)
	if err != nil {
		t.Fatalf("billing periods: %v", err)
	}
	if len(got) != 2 || got[0] != "2026-05" || got[1] != "2026-06" {
		t.Fatalf("billing periods = %v, want [2026-05 2026-06]", got)
	}
}

// TestIntegration_ForecastPersistence covers the current-month estimate's storage:
// the per-order purchase record (absent vs empty vs populated, replace-not-append),
// the per-order amortized-by-environment weights (only amortized reservation lines
// carrying an order id), and the :MonthForecast round trip, replace, and delete.
func TestIntegration_ForecastPersistence(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"a"})
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// Purchase record: absent → not found; empty → found; replace overwrites.
	if _, found, err := st.ReservationPurchases(ctx, "2026-11"); err != nil || found {
		t.Fatalf("unrecorded period: found=%v err=%v, want not found", found, err)
	}
	if err := st.ReplaceReservationPurchases(ctx, "2026-11", map[string]float64{}); err != nil {
		t.Fatalf("replace empty purchases: %v", err)
	}
	if got, found, err := st.ReservationPurchases(ctx, "2026-11"); err != nil || !found || len(got) != 0 {
		t.Fatalf("empty record: got=%v found=%v err=%v, want found and empty", got, found, err)
	}
	if err := st.ReplaceReservationPurchases(ctx, "2026-11", map[string]float64{"o2": 64.10, "o1": 520.40}); err != nil {
		t.Fatalf("replace purchases: %v", err)
	}
	got, found, err := st.ReservationPurchases(ctx, "2026-11")
	if err != nil || !found || len(got) != 2 || got["o1"] != 520.40 || got["o2"] != 64.10 {
		t.Fatalf("purchases = %v found=%v err=%v, want o1=520.40 o2=64.10", got, found, err)
	}

	// Amortized weights by order and environment.
	owner := func(id, env string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id, IDRaw: id, Name: id, Type: "synthetic", SubscriptionID: "s1",
			Hierarchy: []string{model.GroupShared, "c"}, Environment: env}
	}
	line := func(owner, chargeType, metric, rid string, amount float64) model.CostLineNode {
		return model.CostLineNode{Key: model.CostLineKey(owner, "2026-11", chargeType, model.CategoryReservation, metric, model.PricingReservation),
			ResourceID: owner, BillingPeriod: "2026-11", ChargeType: chargeType, Metric: metric,
			Category: model.CategoryReservation, PricingCategory: model.PricingReservation, ReservationID: rid, Amount: amount, Currency: "EUR"}
	}
	if err := st.ReplaceCostLines(ctx, "2026-11",
		[]model.ResourceNode{owner("synthetic://p", "prod"), owner("synthetic://w", model.EnvironmentUnknown), owner("synthetic://blend", "prod")},
		[]model.CostLineNode{
			line("synthetic://p", "Reservation", model.MetricAmortized, "o1", 500),
			line("synthetic://w", "UnusedReservation", model.MetricAmortized, "o1", 20.40),
			line("synthetic://blend", "Reservation", model.MetricAmortized, "", 99), // blended: no order id
			line("synthetic://w", "Purchase", model.MetricActual, "o1", 1000),       // actual: not a weight
		}, run); err != nil {
		t.Fatalf("seed cost lines: %v", err)
	}
	weights, err := st.ReservationAmortizedByEnvironment(ctx, "2026-11")
	if err != nil {
		t.Fatalf("amortized by environment: %v", err)
	}
	if len(weights) != 1 || weights["o1"]["prod"] != 500 || math.Abs(weights["o1"][model.EnvironmentUnknown]-20.40) > 1e-9 {
		t.Fatalf("weights = %v, want only o1 {prod:500 unknown:20.40}", weights)
	}

	// :MonthForecast round trip, replace (single node), delete.
	if f, err := st.MonthForecast(ctx, "2026-12"); err != nil || f != nil {
		t.Fatalf("absent forecast = %+v err=%v, want nil", f, err)
	}
	want := model.MonthForecast{
		BillingPeriod: "2026-12", DataThroughDay: 4, DaysInMonth: 31, UsageThroughDay: 749.60, UsageMTD: 801.75,
		PendingStatus:        model.PendingStatusOK,
		PendingOrders:        []model.PendingReservation{{OrderID: "o1", Amount: 520.40}, {OrderID: "o2", Amount: 64.10}},
		PendingByEnvironment: map[string]float64{"prod": 500, model.EnvironmentUnknown: 84.50},
	}
	for range 2 {
		if err := st.ReplaceMonthForecast(ctx, want); err != nil {
			t.Fatalf("replace forecast: %v", err)
		}
	}
	f, err := st.MonthForecast(ctx, "2026-12")
	if err != nil || f == nil {
		t.Fatalf("read forecast: f=%v err=%v", f, err)
	}
	if f.DataThroughDay != 4 || f.DaysInMonth != 31 || f.UsageThroughDay != 749.60 || f.UsageMTD != 801.75 ||
		f.PendingStatus != model.PendingStatusOK || len(f.PendingOrders) != 2 || f.PendingOrders[1] != want.PendingOrders[1] ||
		f.PendingByEnvironment["prod"] != 500 || f.PendingByEnvironment[model.EnvironmentUnknown] != 84.50 {
		t.Fatalf("forecast = %+v, want %+v", *f, want)
	}
	if n := countParentEdge(t, st, `MATCH (f:MonthForecast {billing_period: '2026-12'}) RETURN count(f) AS n`, nil); n != 1 {
		t.Fatalf("got %d :MonthForecast nodes after two replaces, want 1", n)
	}
	if err := st.DeleteMonthForecast(ctx, "2026-12"); err != nil {
		t.Fatalf("delete forecast: %v", err)
	}
	if f, err := st.MonthForecast(ctx, "2026-12"); err != nil || f != nil {
		t.Fatalf("deleted forecast = %+v err=%v, want nil", f, err)
	}
	if err := st.DeleteMonthForecast(ctx, "2026-12"); err != nil {
		t.Fatalf("deleting an absent forecast must be a no-op: %v", err)
	}
}

// TestIntegration_CostOwnerWithResourceGroupRoutedThroughRG asserts the shared
// parent-linking fragment routes a cost-only owner that carries a resource_group
// through its :ResourceGroup (no direct :Subscription edge), and that the 1..2-hop
// subscription lookup in costRollupQuery still attributes that owner to its
// subscription name through the extra RG hop. It also asserts a tenant-level
// synthetic (blank subscription) still links under :Tenant with a coalesced-"" name.
func TestIntegration_CostOwnerWithResourceGroupRoutedThroughRG(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"a"})
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// A cost-only owner carrying a valid resource_group must route through rg1.
	rgOwnerID := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/costonly"
	rgOwner := model.ResourceNode{
		ResourceID:     rgOwnerID,
		IDRaw:          rgOwnerID,
		Name:           "costonly",
		Type:           "cost-only",
		SubscriptionID: "s1",
		ResourceGroup:  "rg1",
		Hierarchy:      model.SyntheticHierarchy(2, model.BucketUnattributed),
	}
	rgKey := model.CostLineKey(rgOwnerID, "2026-05", "Usage", model.CategoryCompute, model.MetricActual, model.PricingUnknown)
	rgLine := model.CostLineNode{
		Key:           rgKey,
		ResourceID:    rgOwnerID,
		BillingPeriod: "2026-05",
		ChargeType:    "Usage",
		Metric:        model.MetricActual,
		Category:      model.CategoryCompute,
		Amount:        50.0,
		Currency:      "EUR",
	}

	// A tenant-level synthetic (blank subscription) must link under :Tenant.
	m365ID := model.SyntheticM365ID()
	m365Owner := model.ResourceNode{
		ResourceID: m365ID,
		IDRaw:      m365ID,
		Name:       "Microsoft 365 (tenant-level)",
		Type:       "synthetic",
		Hierarchy:  model.SyntheticHierarchy(2, model.BucketM365),
	}
	m365Key := model.CostLineKey(m365ID, "2026-05", "Usage", model.CategoryOther, model.MetricActual, model.PricingUnknown)
	m365Line := model.CostLineNode{
		Key:           m365Key,
		ResourceID:    m365ID,
		BillingPeriod: "2026-05",
		ChargeType:    "Usage",
		Metric:        model.MetricActual,
		Category:      model.CategoryOther,
		Amount:        20.0,
		Currency:      "EUR",
	}

	owners := []model.ResourceNode{rgOwner, m365Owner}
	lines := []model.CostLineNode{rgLine, m365Line}
	if err := st.ReplaceCostLines(ctx, "2026-05", owners, lines, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}

	// The RG-bearing owner hangs under rg1 and has NO direct :Subscription edge.
	const rgID = "/subscriptions/s1/resourcegroups/rg1"
	if got := countParentEdge(t, st,
		`MATCH (rg:ResourceGroup {id: $rgid})-[:CONTAINS]->(r:AzureResource {resource_id: $id}) RETURN count(*) AS n`,
		map[string]any{"rgid": rgID, "id": rgOwnerID}); got != 1 {
		t.Fatalf("rg->owner edge count = %d, want 1", got)
	}
	if got := countParentEdge(t, st,
		`MATCH (sub:Subscription)-[:CONTAINS]->(r:AzureResource {resource_id: $id}) RETURN count(*) AS n`,
		map[string]any{"id": rgOwnerID}); got != 0 {
		t.Fatalf("direct sub->owner edge count = %d, want 0 (must route through RG only)", got)
	}

	// The tenant-level synthetic hangs under :Tenant.
	if got := countParentEdge(t, st,
		`MATCH (t:Tenant)-[:CONTAINS]->(r:AzureResource {resource_id: $id}) RETURN count(*) AS n`,
		map[string]any{"id": m365ID}); got != 1 {
		t.Fatalf("tenant->m365 edge count = %d, want 1", got)
	}

	// The 1..2-hop subscription lookup reaches the sub through the RG: the RG-bearing
	// owner is attributed to "Sub1"; the tenant-level synthetic to "".
	rows, err := st.CostRollupRows(ctx, "2026-05")
	if err != nil {
		t.Fatalf("cost rollup rows: %v", err)
	}
	var sawRGOwner, sawM365 bool
	for _, row := range rows {
		switch row.ResourceID {
		case rgOwnerID:
			sawRGOwner = true
			if row.SubscriptionName != "Sub1" {
				t.Fatalf("rg owner subscription_name = %q, want Sub1 (1..2 hop through RG)", row.SubscriptionName)
			}
			if row.ResourceGroup != "rg1" {
				t.Fatalf("rg owner resource_group = %q, want rg1", row.ResourceGroup)
			}
		case m365ID:
			sawM365 = true
			if row.SubscriptionName != "" {
				t.Fatalf("m365 subscription_name = %q, want \"\" (tenant-level, no sub)", row.SubscriptionName)
			}
			if row.ResourceGroup != "" {
				t.Fatalf("m365 resource_group = %q, want \"\" (tenant-level synthetic, no RG)", row.ResourceGroup)
			}
		}
	}
	if !sawRGOwner {
		t.Fatalf("rg owner %q missing from cost rollup rows", rgOwnerID)
	}
	if !sawM365 {
		t.Fatalf("m365 owner %q missing from cost rollup rows", m365ID)
	}
}

// TestIntegration_RecommendationSupersedeByRun exercises the supersede-by-run
// lifecycle of :Recommendation: a finding emitted in a run is open; one not
// re-emitted in a later run goes stale (retained) when its kind is swept; a re-emit
// flips it back to open onto the SAME node (proving the key excludes as_of_run); an
// empty batch with no swept kinds is a no-op; and a kind
// outside the swept kinds is never staled, while an empty batch still sweeps the
// kinds it is given.
func TestIntegration_RecommendationSupersedeByRun(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	const targetA = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a"
	keyA := model.RecommendationKey(model.KindOrphan, targetA)
	recA := func(run string) model.Recommendation {
		return model.Recommendation{
			Key:              keyA,
			Kind:             model.KindOrphan,
			TargetResourceID: targetA,
			Savings:          12.5,
			Currency:         "EUR",
			Source:           model.SourceGraph,
			Lookback:         "30d",
			AsOfRun:          run,
			DetailJSON:       "{}",
		}
	}

	const targetB = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/b"
	keyB := model.RecommendationKey(model.KindUnderReserved, targetB)
	recB := model.Recommendation{
		Key:              keyB,
		Kind:             model.KindUnderReserved,
		TargetResourceID: targetB,
		Savings:          7.0,
		Currency:         "EUR",
		Source:           model.SourceReservationAPI,
		Lookback:         "30d",
		DetailJSON:       "{}",
	}

	both := []string{model.KindOrphan, model.KindUnderReserved}
	ts1 := time.Now().UTC()
	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{recA("run-1")}, run1, both); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	if status, asOf := readRecommendationState(t, st, keyA); status != "open" || asOf != "run-1" {
		t.Fatalf("recA after run-1 = (%q,%q), want (open,run-1)", status, asOf)
	}

	// run-2 WITHOUT recA: recA must go stale, recB must be open.
	ts2 := ts1.Add(time.Minute)
	run2 := model.SyncRun{ID: "run-2", Timestamp: ts2, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{recB}, run2, both); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if status, _ := readRecommendationState(t, st, keyA); status != "stale" {
		t.Fatalf("recA after run-2 = %q, want stale (not re-emitted)", status)
	}
	if status, asOf := readRecommendationState(t, st, keyB); status != "open" || asOf != "run-2" {
		t.Fatalf("recB after run-2 = (%q,%q), want (open,run-2)", status, asOf)
	}

	// run-3 RE-EMIT recA: it must flip back to open with as_of_run=run-3, onto the
	// SAME node (count by key stays 1 — MERGE, not a new node).
	ts3 := ts2.Add(time.Minute)
	run3 := model.SyncRun{ID: "run-3", Timestamp: ts3, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{recA("run-3")}, run3, both); err != nil {
		t.Fatalf("upsert run-3: %v", err)
	}
	if status, asOf := readRecommendationState(t, st, keyA); status != "open" || asOf != "run-3" {
		t.Fatalf("recA after run-3 re-emit = (%q,%q), want (open,run-3)", status, asOf)
	}
	if n := countRecommendations(t, st, keyA); n != 1 {
		t.Fatalf("recA node count = %d, want 1 (MERGE onto same node, not a new one)", n)
	}
	// run-3's sweep must also stale recB (open, as_of_run=run-2 <> run-3): the sweep
	// stales every OTHER still-open finding, not merely leave the re-emitted one open.
	if status, _ := readRecommendationState(t, st, keyB); status != "stale" {
		t.Fatalf("recB after run-3 = %q, want stale (not re-emitted in run-3)", status)
	}

	// run-4 EMPTY batch, no swept kinds (no check evaluated): nothing is staled — recA,
	// the currently-open finding, stays open.
	ts4 := ts3.Add(time.Minute)
	run4 := model.SyncRun{ID: "run-4", Timestamp: ts4, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, nil, run4, nil); err != nil {
		t.Fatalf("upsert run-4 empty: %v", err)
	}
	if status, asOf := readRecommendationState(t, st, keyA); status != "open" || asOf != "run-3" {
		t.Fatalf("recA after empty run-4 = (%q,%q), want (open,run-3) — empty batch must not stale", status, asOf)
	}

	// run-5: recB re-emitted, only under-reserved swept (the orphan check failed or did
	// not run). recA is not re-emitted but its kind is not swept, so it stays open.
	ts5 := ts4.Add(time.Minute)
	run5 := model.SyncRun{ID: "run-5", Timestamp: ts5, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{recB}, run5, []string{model.KindUnderReserved}); err != nil {
		t.Fatalf("upsert run-5: %v", err)
	}
	if status, asOf := readRecommendationState(t, st, keyA); status != "open" || asOf != "run-3" {
		t.Fatalf("recA after run-5 = (%q,%q), want (open,run-3) — a kind whose check did not run is not swept", status, asOf)
	}

	// run-6: EMPTY batch with orphan swept (the orphan check evaluated and flagged
	// nothing). recA goes stale; recB, of an unswept kind, stays open.
	ts6 := ts5.Add(time.Minute)
	run6 := model.SyncRun{ID: "run-6", Timestamp: ts6, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, nil, run6, []string{model.KindOrphan}); err != nil {
		t.Fatalf("upsert run-6 empty: %v", err)
	}
	if status, _ := readRecommendationState(t, st, keyA); status != "stale" {
		t.Fatalf("recA after empty run-6 = %q, want stale — an evaluated check with no findings sweeps its kind", status)
	}
	if status, asOf := readRecommendationState(t, st, keyB); status != "open" || asOf != "run-5" {
		t.Fatalf("recB after run-6 = (%q,%q), want (open,run-5) — its kind was not swept", status, asOf)
	}
	if n := countOpenRecommendationsOfKinds(t, st, []string{model.KindOrphan, model.KindUnderReserved}); n != 1 {
		t.Fatalf("open findings after run-6 = %d, want 1 (recB)", n)
	}
}

// TestIntegration_RecommendationAKSClusterRoundTrip: aks_cluster is
// written, read back by both readers, and cleared by a later upsert without it (the
// SET is unconditional).
func TestIntegration_RecommendationAKSClusterRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)
	t.Cleanup(func() { wipeRecommendations(t, st) })

	const target = "/subscriptions/s1/resourcegroups/mc_nodes/providers/microsoft.compute/disks/pvc-1"
	rec := func(cluster string) model.Recommendation {
		return model.Recommendation{
			Key: model.RecommendationKey(model.KindOrphan, target), Kind: model.KindOrphan, TargetResourceID: target,
			Savings: 4.2, Currency: "EUR", Source: model.SourceGraph, Lookback: "2026-11", DetailJSON: "{}", AKSCluster: cluster,
		}
	}
	read := func(stage string) (list, unified string) {
		t.Helper()
		recs, _, err := st.ListRecommendations(ctx, model.RecommendationFilter{})
		if err != nil || len(recs) != 1 {
			t.Fatalf("%s: list = %d recs, err %v; want 1", stage, len(recs), err)
		}
		rows, _, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: rollup = %d rows, err %v; want 1", stage, len(rows), err)
		}
		return recs[0].AKSCluster, rows[0].AKSCluster
	}

	ts := time.Now().UTC()
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec("aks-prod")}, model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}, nil); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	if list, unified := read("run-1"); list != "aks-prod" || unified != "aks-prod" {
		t.Fatalf("run-1 aks_cluster = list %q / rollup %q, want aks-prod", list, unified)
	}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec("")}, model.SyncRun{ID: "run-2", Timestamp: ts.Add(time.Minute), TenantID: "tenant"}, nil); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if list, unified := read("run-2"); list != "" || unified != "" {
		t.Fatalf("run-2 aks_cluster = list %q / rollup %q, want cleared", list, unified)
	}
}

// TestIntegration_RecommendationKeptByTagRoundTrip: kept_by_tag is
// written, read back by both readers, and cleared by a later upsert once the tag is
// removed (the SET is unconditional).
func TestIntegration_RecommendationKeptByTagRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)
	t.Cleanup(func() { wipeRecommendations(t, st) })

	const target = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/keeper"
	rec := func(kept bool) model.Recommendation {
		return model.Recommendation{
			Key: model.RecommendationKey(model.KindOrphan, target), Kind: model.KindOrphan, TargetResourceID: target,
			Savings: 4.2, Currency: "EUR", Source: model.SourceGraph, Lookback: "2026-11", DetailJSON: "{}", KeptByTag: kept,
		}
	}
	read := func(stage string) (list, unified bool) {
		t.Helper()
		recs, _, err := st.ListRecommendations(ctx, model.RecommendationFilter{})
		if err != nil || len(recs) != 1 {
			t.Fatalf("%s: list = %d recs, err %v; want 1", stage, len(recs), err)
		}
		rows, _, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: rollup = %d rows, err %v; want 1", stage, len(rows), err)
		}
		return recs[0].KeptByTag, rows[0].KeptByTag
	}

	ts := time.Now().UTC()
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec(true)}, model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}, nil); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	if list, unified := read("run-1"); !list || !unified {
		t.Fatalf("run-1 kept_by_tag = list %v / rollup %v, want true", list, unified)
	}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec(false)}, model.SyncRun{ID: "run-2", Timestamp: ts.Add(time.Minute), TenantID: "tenant"}, nil); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if list, unified := read("run-2"); list || unified {
		t.Fatalf("run-2 kept_by_tag = list %v / rollup %v, want cleared", list, unified)
	}
}

// TestIntegration_RetiredDiskKindsGoStale: open findings of the two retired kinds stay open while any check lacks a
// record (a run whose sweep kinds miss one mapped kind), and go stale on the first run
// in which every check evaluated (sweep kinds = every mapped kind). The kind strings are
// literals because their constants were deleted.
func TestIntegration_RetiredDiskKindsGoStale(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)
	t.Cleanup(func() { wipeRecommendations(t, st) })

	const disk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1"
	rec := func(kind string) model.Recommendation {
		return model.Recommendation{
			Key: model.RecommendationKey(kind, disk), Kind: kind, TargetResourceID: disk,
			Savings: 10, Currency: "EUR", Source: model.SourceAzureMonitor, Lookback: "2026-11", DetailJSON: "{}",
		}
	}
	retired := []string{"disk-v1-to-v2", "disk-rightsize"}
	ts := time.Now().UTC()
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec(retired[0]), rec(retired[1])},
		model.SyncRun{ID: "run-old", Timestamp: ts}, nil); err != nil {
		t.Fatalf("upsert retired kinds: %v", err)
	}

	// Every mapped kind but orphan (one orphan check had no record): retired stay open.
	allButOrphan := []string{"disk-retier", "reservation-waste", "savings-plan-context", "under-reserved", "under-reserved-resource"}
	retier := rec(model.KindDiskRetier)
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{retier}, model.SyncRun{ID: "run-partial", Timestamp: ts.Add(time.Minute)}, allButOrphan); err != nil {
		t.Fatalf("upsert partial run: %v", err)
	}
	if n := countOpenRecommendationsOfKinds(t, st, retired); n != 2 {
		t.Fatalf("retired open after a partial run = %d, want 2 (not every check evaluated)", n)
	}

	// Every mapped kind (every check evaluated): the retired kinds go stale.
	every := append([]string{model.KindOrphan}, allButOrphan...)
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{retier}, model.SyncRun{ID: "run-full", Timestamp: ts.Add(2 * time.Minute)}, every); err != nil {
		t.Fatalf("upsert full run: %v", err)
	}
	for _, k := range retired {
		if status, _ := readRecommendationState(t, st, model.RecommendationKey(k, disk)); status != "stale" {
			t.Errorf("%s after a full run = %q, want stale", k, status)
		}
	}
	if status, asOf := readRecommendationState(t, st, retier.Key); status != "open" || asOf != "run-full" {
		t.Errorf("disk-retier = (%q,%q), want (open,run-full)", status, asOf)
	}
}

// countOpenRecommendationsOfKinds counts open :Recommendation nodes of the given kinds.
func countOpenRecommendationsOfKinds(t *testing.T, st *Store, kinds []string) int64 {
	t.Helper()
	ctx := context.Background()
	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(ctx, session, "count open recommendations")
	res, err := session.Run(ctx, `MATCH (r:Recommendation) WHERE r.kind IN $kinds AND r.status = 'open' RETURN count(r) AS n`, map[string]any{"kinds": kinds})
	if err != nil {
		t.Fatalf("counting open recommendations: %v", err)
	}
	row, err := res.Single(ctx)
	if err != nil {
		t.Fatalf("reading open count: %v", err)
	}
	n, _ := row.Get("n")
	return n.(int64)
}

// TestIntegration_UnderReservedEvaluatedMarker exercises the three contract roles of
// an under-reserved scope marker (an evaluated-empty, zero-saving node carrying as_of_run):
// (1) the list query's `status <> 'evaluated-empty'` filter hides it from
// ListRecommendations under BOTH include_stale=false and include_stale=true; (2) it
// still makes the evaluated count query report evaluated=true for its
// (kind,subscription) scope because it carries a non-empty as_of_run; and (3) it
// survives the run-over-run stale sweep, which targets only status='open' nodes, so a
// later non-empty batch staling open findings leaves the marker untouched.
func TestIntegration_UnderReservedEvaluatedMarker(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	markerTarget := model.UnderReservedScopeMarkerID("s1")
	markerKey := model.RecommendationKey(model.KindUnderReserved, markerTarget)

	ts1 := time.Now().UTC()
	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, TenantID: "tenant"}
	marker := model.Recommendation{
		Key:              markerKey,
		Kind:             model.KindUnderReserved,
		TargetResourceID: markerTarget,
		Savings:          0,
		Currency:         "EUR",
		Source:           model.SourceGraph,
		Status:           model.StatusEvaluatedEmpty,
		AsOfRun:          "run-1",
		DetailJSON:       "{}",
	}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{marker}, run1, []string{model.KindUnderReserved}); err != nil {
		t.Fatalf("upsert marker run-1: %v", err)
	}

	markerPresent := func(recs []model.RecommendationRecord) bool {
		for _, rec := range recs {
			if rec.TargetResourceID == markerTarget {
				return true
			}
		}
		return false
	}

	// Behavior 1: the list query filters `status <> 'evaluated-empty'`, so the marker
	// must be absent from the list under both include_stale values.
	recs, evaluated, err := st.ListRecommendations(ctx, model.RecommendationFilter{
		Kind: model.KindUnderReserved, Subscription: "s1", IncludeStale: false,
	})
	if err != nil {
		t.Fatalf("list (include_stale=false): %v", err)
	}
	if markerPresent(recs) {
		t.Fatalf("marker present in list (include_stale=false), want hidden regardless of include_stale")
	}

	staleRecs, _, err := st.ListRecommendations(ctx, model.RecommendationFilter{
		Kind: model.KindUnderReserved, Subscription: "s1", IncludeStale: true,
	})
	if err != nil {
		t.Fatalf("list (include_stale=true): %v", err)
	}
	if markerPresent(staleRecs) {
		t.Fatalf("marker present in list (include_stale=true), want hidden regardless of include_stale")
	}

	// Behavior 2: the evaluated count query ignores status but requires a non-empty
	// as_of_run, so the marker makes evaluated=true for its (kind,subscription) scope.
	if !evaluated {
		t.Fatalf("evaluated = false, want evaluated true (scope marker carries as_of_run)")
	}

	// Behavior 3: the stale sweep targets only status='open' AND as_of_run <> $run.
	// A later NON-EMPTY batch (an open finding for a DIFFERENT sub, so the marker is not
	// re-emitted) drives the sweep; the marker, being evaluated-empty, must survive.
	target2 := model.UnderReservedTargetID("s2", "someslug")
	rec2 := model.Recommendation{
		Key:              model.RecommendationKey(model.KindUnderReserved, target2),
		Kind:             model.KindUnderReserved,
		TargetResourceID: target2,
		Savings:          9.0,
		Currency:         "EUR",
		Source:           model.SourceGraph,
		AsOfRun:          "run-2",
		DetailJSON:       "{}",
	}
	ts2 := ts1.Add(time.Minute)
	run2 := model.SyncRun{ID: "run-2", Timestamp: ts2, TenantID: "tenant"}
	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{rec2}, run2, []string{model.KindUnderReserved}); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if status, _ := readRecommendationState(t, st, markerKey); status != "evaluated-empty" {
		t.Fatalf("marker status after run-2 sweep = %q, want \"evaluated-empty\" (markers are not swept)", status)
	}
}

// seedDisk writes one managed disk (microsoft.compute/disks) under rg1/s1 for a
// given run. It first seeds the tenant/sub/rg hierarchy with no resources (nil
// names), then upserts the single disk node carrying its disk-only scalar signals.
func seedDisk(t *testing.T, st *Store, runID string, ts time.Time, diskName, managedBy, diskState string) {
	t.Helper()
	ctx := context.Background()
	seedRun(t, st, runID, ts, nil)

	diskID := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/" + diskName
	run := model.SyncRun{ID: runID, Timestamp: ts, TenantID: "tenant"}
	if err := st.UpsertResources(ctx, []model.ResourceNode{{
		ResourceID:     diskID,
		IDRaw:          diskID,
		Name:           diskName,
		Type:           "microsoft.compute/disks",
		ManagedBy:      managedBy,
		DiskState:      diskState,
		SubscriptionID: "s1",
		ResourceGroup:  "rg1",
		TagsJSON:       "{}",
	}}, run); err != nil {
		t.Fatalf("seed disk %q: %v", diskName, err)
	}
}

// TestIntegration_OrphanDiskCostJoinNoDoubleCount asserts the CALL-subquery cost
// join returns ONE row per disk with the disk's three cost lines collected into a
// three-element list summing to 60 — not a 3x fan-out (180) and not a single line.
func TestIntegration_OrphanDiskCostJoinNoDoubleCount(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	ts := time.Now().UTC()
	seedDisk(t, st, "run-1", ts, "orphan", "", "Unattached")

	diskID := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/orphan"
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// Three DISTINCT actual cost lines on the same disk (distinct category → distinct
	// CostLineKey) totalling 60.
	lines := make([]model.CostLineNode, 0, 3)
	for _, lc := range []struct {
		category string
		amount   float64
	}{
		{model.CategoryCompute, 10},
		{model.CategoryStorage, 20},
		{model.CategoryNetwork, 30},
	} {
		lines = append(lines, model.CostLineNode{
			Key:           model.CostLineKey(diskID, "2026-05", "Usage", lc.category, model.MetricActual, model.PricingUnknown),
			ResourceID:    diskID,
			BillingPeriod: "2026-05",
			ChargeType:    "Usage",
			Metric:        model.MetricActual,
			Category:      lc.category,
			Amount:        lc.amount,
			Currency:      "EUR",
		})
	}
	if err := st.ReplaceCostLines(ctx, "2026-05", nil, lines, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}

	cands, err := st.OrphanDiskCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("orphan disk candidates: %v", err)
	}
	var found *model.OrphanDiskCandidate
	for i := range cands {
		if cands[i].ResourceID == diskID {
			found = &cands[i]
		}
	}
	if found == nil {
		t.Fatalf("disk %q missing from candidates", diskID)
	}
	if len(found.CostAmounts) != 3 {
		t.Fatalf("cost line count = %d, want 3 (no fan-out, no collapse)", len(found.CostAmounts))
	}
	var sum float64
	for _, a := range found.CostAmounts {
		sum += a
	}
	if math.Abs(sum-60.0) > 1e-6 {
		t.Fatalf("cost sum = %v, want 60.0 (not 180 fan-out, not 10/20/30 alone)", sum)
	}
}

// TestIntegration_OrphanDiskDetection asserts the store returns ALL disks of the
// type (attached and unattached alike, no attachment filter) and that the domain
// predicate then selects exactly the unattached one.
func TestIntegration_OrphanDiskDetection(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	ts := time.Now().UTC()
	seedDisk(t, st, "run-1", ts, "unattached-disk", "", "Unattached")
	seedDisk(t, st, "run-1", ts, "attached-disk",
		"/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1", "Attached")

	cands, err := st.OrphanDiskCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("orphan disk candidates: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("got %d disk candidates, want 2 (store returns all disks, no attachment filter)", len(cands))
	}

	orphans := 0
	for _, c := range cands {
		if model.IsOrphanDiskCandidate("microsoft.compute/disks", c.DiskState, c.Name) {
			orphans++
		}
	}
	if orphans != 1 {
		t.Fatalf("orphan predicate passed %d disks, want 1 (only the unattached one)", orphans)
	}
}

// TestIntegration_OrphanCandidatesSkipArchived: an archived resource is gone
// from the estate, so an archived unattached disk or snapshot is no orphan candidate; the
// live one of each still is.
func TestIntegration_OrphanCandidatesSkipArchived(t *testing.T) {
	st := testStore(t)
	t.Cleanup(func() { wipe(t, st) })
	ctx := context.Background()

	ts := time.Now().UTC()
	seedDisk(t, st, "run-1", ts, "live-orphan", "", "Unattached")
	seedDisk(t, st, "run-1", ts, "archived-orphan", "", "Unattached")
	const diskPrefix = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/"
	liveDisk, archivedDisk := diskPrefix+"live-orphan", diskPrefix+"archived-orphan"

	const snapPrefix = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/snapshots/"
	liveSnap, archivedSnap := snapPrefix+"live-snap", snapPrefix+"archived-snap"
	snaps := make([]model.ResourceNode, 0, 2)
	for _, id := range []string{liveSnap, archivedSnap} {
		snaps = append(snaps, model.ResourceNode{
			ResourceID: id, IDRaw: id, Name: id[len(snapPrefix):], Type: "microsoft.compute/snapshots",
			SnapshotTimeCreated: ts.Add(-90 * 24 * time.Hour).Format(time.RFC3339), SnapshotSKUTier: "Standard",
			SubscriptionID: "s1", ResourceGroup: "rg1", TagsJSON: "{}",
		})
	}
	if err := st.UpsertResources(ctx, snaps, model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}); err != nil {
		t.Fatalf("seed snapshots: %v", err)
	}
	archiveOwnerInline(t, st, archivedDisk)
	archiveOwnerInline(t, st, archivedSnap)

	disks, err := st.OrphanDiskCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("orphan disk candidates: %v", err)
	}
	if len(disks) != 1 || disks[0].ResourceID != liveDisk {
		t.Fatalf("disk candidates = %+v, want only %s", disks, liveDisk)
	}
	if !model.IsOrphanDiskCandidate("microsoft.compute/disks", disks[0].DiskState, disks[0].Name) {
		t.Fatalf("live unattached disk no longer passes the orphan predicate: %+v", disks[0])
	}

	snapCands, err := st.OrphanSnapshotCandidates(ctx, "2026-05")
	if err != nil {
		t.Fatalf("orphan snapshot candidates: %v", err)
	}
	if len(snapCands) != 1 || snapCands[0].ResourceID != liveSnap {
		t.Fatalf("snapshot candidates = %+v, want only %s", snapCands, liveSnap)
	}
}

// wipeRecommendations removes any :Recommendation nodes so a supersede test starts
// clean without disturbing the inventory wipe used by the other tests.
func wipeRecommendations(t *testing.T, st *Store) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	if _, err := session.Run(context.Background(), `MATCH (r:Recommendation) DETACH DELETE r`, nil); err != nil {
		t.Fatalf("wiping recommendations: %v", err)
	}
}

// readRecommendationState reads the status and as_of_run for one :Recommendation.
func readRecommendationState(t *testing.T, st *Store, key string) (status, asOfRun string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (r:Recommendation {key: $key}) RETURN r.status AS status, r.as_of_run AS as_of_run`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running recommendation state query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading recommendation state: %v", err)
	}

	statusVal, ok := rec.Get("status")
	if !ok {
		t.Fatalf("recommendation state missing status column")
	}
	status, ok = statusVal.(string)
	if !ok {
		t.Fatalf("recommendation status is %T, want string", statusVal)
	}

	asOfVal, ok := rec.Get("as_of_run")
	if !ok {
		t.Fatalf("recommendation state missing as_of_run column")
	}
	asOfRun, ok = asOfVal.(string)
	if !ok {
		t.Fatalf("recommendation as_of_run is %T, want string", asOfVal)
	}
	return status, asOfRun
}

// countRecommendations returns how many :Recommendation nodes carry the given key.
func countRecommendations(t *testing.T, st *Store, key string) int64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (r:Recommendation {key: $key}) RETURN count(r) AS n`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running recommendation count query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading recommendation count: %v", err)
	}
	v, ok := rec.Get("n")
	if !ok {
		t.Fatalf("count result missing n column")
	}
	n, ok := v.(int64)
	if !ok {
		t.Fatalf("count n is %T, want int64", v)
	}
	return n
}

// countParentEdge runs a count query (returning a single column `n`) and returns it.
func countParentEdge(t *testing.T, st *Store, query string, params map[string]any) int64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(), query, params)
	if err != nil {
		t.Fatalf("running count query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading count: %v", err)
	}
	v, ok := rec.Get("n")
	if !ok {
		t.Fatalf("count result missing n column")
	}
	n, ok := v.(int64)
	if !ok {
		t.Fatalf("count n is %T, want int64", v)
	}
	return n
}

// readOwnerState reads the status and archived_at-is-null flag for one owner node.
func readOwnerState(t *testing.T, st *Store, resourceID string) (status string, archivedAtNull bool) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $id}) RETURN r.status AS status, r.archived_at IS NULL AS archived_at_null`,
		map[string]any{"id": resourceID})
	if err != nil {
		t.Fatalf("running owner state query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading owner state: %v", err)
	}

	statusVal, ok := rec.Get("status")
	if !ok {
		t.Fatalf("owner state missing status column")
	}
	status, ok = statusVal.(string)
	if !ok {
		t.Fatalf("owner status is %T, want string", statusVal)
	}

	nullVal, ok := rec.Get("archived_at_null")
	if !ok {
		t.Fatalf("owner state missing archived_at_null column")
	}
	archivedAtNull, ok = nullVal.(bool)
	if !ok {
		t.Fatalf("owner archived_at_null is %T, want bool", nullVal)
	}
	return status, archivedAtNull
}

// archiveOwnerInline forces an owner node into the archived state to simulate a
// pre-fix stranded node, so the heal path can be exercised.
func archiveOwnerInline(t *testing.T, st *Store, resourceID string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $id}) SET r.status='archived', r.archived_at=datetime(), r.last_seen_run='old'`,
		map[string]any{"id": resourceID})
	if err != nil {
		t.Fatalf("running archive owner: %v", err)
	}
	if _, err := result.Consume(context.Background()); err != nil {
		t.Fatalf("consuming archive owner: %v", err)
	}
}

// sumLiveCostInline returns the total EUR of cost lines incurred by live resources
// for a billing period.
func sumLiveCostInline(t *testing.T, st *Store, billingPeriod string) float64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {status:'live'})-[:INCURS]->(c:CostLine {billing_period: $bp}) RETURN sum(c.amount) AS amount`,
		map[string]any{"bp": billingPeriod})
	if err != nil {
		t.Fatalf("running live cost sum: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading live cost sum: %v", err)
	}
	amountVal, ok := rec.Get("amount")
	if !ok {
		t.Fatalf("live cost sum missing amount column")
	}
	amount, ok := amountVal.(float64)
	if !ok {
		t.Fatalf("live cost sum amount is %T, want float64", amountVal)
	}
	return amount
}
