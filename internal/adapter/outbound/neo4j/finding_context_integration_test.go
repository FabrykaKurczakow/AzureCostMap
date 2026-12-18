//go:build integration

package neo4j

import (
	"context"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_FindingContext checks the bill and coverage counts against
// hand-computed fixture values, and the reservation total against a separate Cypher
// count. Partial coverage (on-demand plus reservation and savings-plan lines), a
// PostgreSQL server with a storage and a compute reservation line, a resource with no
// lines and an id with no node are covered; an amortized line and another period's line
// must not count.
func TestIntegration_FindingContext(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	run := model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}
	const (
		vm      = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-mixed"
		pg      = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.dbforpostgresql/flexibleservers/pg1"
		pip     = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.network/publicipaddresses/pip-nolines"
		missing = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/not-in-graph"
	)
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vm, IDRaw: vm, Name: "vm-mixed", Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: pg, IDRaw: pg, Name: "pg1", Type: "microsoft.dbforpostgresql/flexibleservers", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: pip, IDRaw: pip, Name: "pip-nolines", Type: "microsoft.network/publicipaddresses", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	// vm: 40.00 + 35.50 on demand, one reservation and one savings-plan line at 0.
	seedCategorizedCostLine(t, st, vm, "2026-11", 40.00, "EUR", "on-demand", "compute", "")
	seedCategorizedCostLine(t, st, vm, "2026-11", 35.50, "eur", "on-demand", "network", "") // ingest accepts any case
	seedCategorizedCostLine(t, st, vm, "2026-11", 0, "EUR", "reservation", "compute", "")
	seedCategorizedCostLine(t, st, vm, "2026-11", 0, "EUR", "savings-plan", "compute", "")
	// Noise that must not count: another period, and an amortized line.
	seedCategorizedCostLine(t, st, vm, "2026-10", 500.00, "EUR", "on-demand", "compute", "")
	seedAmortizedCostLine(t, st, vm, "2026-11", 999.00, "reservation")

	// pg: 12.25 compute on demand; a storage and a compute reservation line.
	seedCategorizedCostLine(t, st, pg, "2026-11", 12.25, "EUR", "on-demand", "compute", "")
	seedCategorizedCostLine(t, st, pg, "2026-11", 0, "EUR", "reservation", "storage", "")
	seedCategorizedCostLine(t, st, pg, "2026-11", 0, "EUR", "reservation", "compute", "")

	got, err := st.FindingContext(ctx, "2026-11", []string{vm, pg, pip, missing})
	if err != nil {
		t.Fatalf("FindingContext: %v", err)
	}
	want := map[string]model.FindingContext{
		vm:      {Found: true, Bill: model.NewMoney(75.50, "EUR"), ReservationLines: 1, ComputeReservationLines: 1, SavingsPlanLines: 1},
		pg:      {Found: true, Bill: model.NewMoney(12.25, "EUR"), ReservationLines: 2, ComputeReservationLines: 1},
		pip:     {Found: true},
		missing: {Found: false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for id, w := range want {
		g, ok := got[id]
		if !ok {
			t.Errorf("no entry for %s", id)
			continue
		}
		if g != w {
			t.Errorf("%s = %+v, want %+v", id, g, w)
		}
	}

	// Independent count: the 2026-11 actual reservation lines of the fixture.
	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(ctx) }()
	res, err := session.Run(ctx,
		`MATCH (:AzureResource)-[:INCURS]->(c:CostLine {billing_period: '2026-11', metric: 'actual', pricing_category: 'reservation'})
		 RETURN count(c) AS n`, nil)
	if err != nil {
		t.Fatalf("counting reservation lines: %v", err)
	}
	row, err := res.Single(ctx)
	if err != nil {
		t.Fatalf("reading count: %v", err)
	}
	var sum int
	for _, g := range got {
		sum += g.ReservationLines
	}
	if n := int(asInt64(mustGet(row, "n"))); sum != n {
		t.Errorf("Σ ReservationLines = %d, separate Cypher count = %d", sum, n)
	}
}

// TestIntegration_FindingContext_NullAmountFails checks a cost line with no amount
// fails the read instead of counting as 0.
func TestIntegration_FindingContext_NullAmountFails(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	const disk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d-null"
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: disk, IDRaw: disk, Name: "d-null", Type: "microsoft.compute/disks", SubscriptionID: "s1", SKUJSON: "{}", TagsJSON: "{}"},
	}, model.SyncRun{ID: "run-1", Timestamp: time.Now().UTC(), TenantID: "tenant"}); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	seedCategorizedCostLine(t, st, disk, "2026-11", 9.00, "EUR", "on-demand", "storage", "")
	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(ctx) }()
	if _, err := session.Run(ctx,
		`MATCH (r:AzureResource {resource_id: $rid})
		 CREATE (c:CostLine {billing_period: '2026-11', metric: 'actual', currency: 'EUR', pricing_category: 'on-demand'})
		 CREATE (r)-[:INCURS]->(c)`, map[string]any{"rid": disk}); err != nil {
		t.Fatalf("seeding null-amount line: %v", err)
	}
	if _, err := st.FindingContext(ctx, "2026-11", []string{disk}); err == nil {
		t.Fatal("want an error for a cost line with no amount")
	}
}

// TestIntegration_FindingContext_NoIDs checks an empty request returns an empty map.
func TestIntegration_FindingContext_NoIDs(t *testing.T) {
	st := testStore(t)
	got, err := st.FindingContext(context.Background(), "2026-11", nil)
	if err != nil {
		t.Fatalf("FindingContext: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %+v, want empty", got)
	}
}

// seedAmortizedCostLine writes one metric='amortized' cost line onto a resource.
func seedAmortizedCostLine(t *testing.T, st *Store, resourceID, billingPeriod string, amount float64, pricingCategory string) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	_, err := session.Run(context.Background(),
		`MATCH (r:AzureResource {resource_id: $rid})
		 CREATE (c:CostLine {billing_period: $bp, metric: 'amortized', amount: $amt, currency: 'EUR', pricing_category: $pc})
		 CREATE (r)-[:INCURS]->(c)`,
		map[string]any{"rid": resourceID, "bp": billingPeriod, "amt": amount, "pc": pricingCategory})
	if err != nil {
		t.Fatalf("seeding amortized cost line: %v", err)
	}
}
