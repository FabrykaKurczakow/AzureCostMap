//go:build integration

package neo4j

import (
	"context"
	"errors"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_BillingCurrencyRoundTrip: no currency before a cost sync, the set one
// after, and a second tenant with a different currency fails instead of picking one.
func TestIntegration_BillingCurrencyRoundTrip(t *testing.T) {
	st := testStore(t)
	t.Cleanup(func() { wipe(t, st) })
	ctx := context.Background()

	if _, found, err := st.BillingCurrency(ctx); err != nil || found {
		t.Fatalf("empty graph: found %v err %v, want not found", found, err)
	}
	if err := st.UpsertTenant(ctx, model.TenantNode{TenantID: "tenant", Name: "root"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBillingCurrency(ctx, "tenant", "PLN"); err != nil {
		t.Fatalf("SetBillingCurrency: %v", err)
	}
	if c, found, err := st.BillingCurrency(ctx); err != nil || !found || c != "PLN" {
		t.Fatalf("BillingCurrency = %q %v %v, want PLN", c, found, err)
	}
	if err := st.SetBillingCurrency(ctx, "other", "JPY"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.BillingCurrency(ctx); !errors.Is(err, model.ErrCurrencyMismatch) {
		t.Fatalf("two currencies err = %v, want ErrCurrencyMismatch", err)
	}
}

// TestIntegration_ReplaceCostLinesAmountProperty: a cost line stores amount and
// currency, and none of the old amount_eur / amount_usd / fx_rate properties.
func TestIntegration_ReplaceCostLinesAmountProperty(t *testing.T) {
	st := testStore(t)
	t.Cleanup(func() { wipe(t, st) })
	ctx := context.Background()
	seedRun(t, st, "run-1", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), []string{"a"})

	routing := model.RouteCostRows([]model.CostRow{{ResourceID: "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a",
		SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", Meter: "LRS", Amount: 1234, Currency: "JPY"}}, "2026-05", 2)
	if err := st.ReplaceCostLines(ctx, "2026-05", routing.Synthetics, routing.Lines, model.SyncRun{ID: "run-1"}); err != nil {
		t.Fatalf("ReplaceCostLines: %v", err)
	}

	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(ctx, session, "read cost line")
	res, err := session.Run(ctx, `MATCH (c:CostLine {billing_period: '2026-05'})
RETURN c.amount AS amount, c.currency AS currency, keys(c) AS keys`, nil)
	if err != nil {
		t.Fatal(err)
	}
	row, err := res.Single(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(mustGet(row, "amount")) != 1234 || asString(mustGet(row, "currency")) != "JPY" {
		t.Fatalf("line = %v %v, want 1234 JPY", mustGet(row, "amount"), mustGet(row, "currency"))
	}
	for _, k := range asStringSlice(mustGet(row, "keys")) {
		if k == "amount_eur" || k == "amount_usd" || k == "fx_rate" || k == "meter_amounts_eur" {
			t.Errorf("cost line carries the removed property %q", k)
		}
	}
}

// TestIntegration_SyncRunForeignContextCounts: the foreign and context counts of a run
// summary round-trip through :SyncRun.
func TestIntegration_SyncRunForeignContextCounts(t *testing.T) {
	st := testStore(t)
	wipeSyncRuns(t, st)
	t.Cleanup(func() { wipeSyncRuns(t, st) })
	ctx := context.Background()

	summary := model.RunSummary{FirstRun: true, Currency: "PLN", HeadlineTo: 40, OpenCount: 4,
		NewKeys: []string{"a", "b", "c", "d"}, ReopenedKeys: []string{"e"}, ResolvedKeys: []string{"f", "g"},
		NewAmount: 40, NewForeign: 1, NewContext: 2, ReopenedContext: 1, ResolvedForeign: 2}
	if err := st.RecordRun(ctx, model.SyncRun{ID: "run-1", Timestamp: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), ChecksRan: true}, nil, &summary); err != nil {
		t.Fatalf("RecordRun: %v", err)
	}
	got, ok, err := st.LatestChanges(ctx)
	s := got.Summary
	if err != nil || !ok || s.NewForeign != 1 || s.NewContext != 2 || s.ReopenedForeign != 0 || s.ReopenedContext != 1 ||
		s.ResolvedForeign != 2 || s.ResolvedContext != 0 || s.NewAmount != 40 {
		t.Fatalf("LatestChanges summary = %+v ok %v err %v, want the counts written", s, ok, err)
	}
}

// TestIntegration_VMSKUNamesNoAPOC: VM sku names are decoded in Go from the stored sku
// JSON (no APOC); an empty name is dropped and malformed JSON fails naming the VM.
func TestIntegration_VMSKUNamesNoAPOC(t *testing.T) {
	st := testStore(t)
	t.Cleanup(func() { wipe(t, st) })
	ctx := context.Background()
	vm := func(name, sku string) model.ResourceNode {
		id := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/" + name
		return model.ResourceNode{ResourceID: id, IDRaw: id, Name: name, Type: "microsoft.compute/virtualmachines",
			SubscriptionID: "s1", ResourceGroup: "rg1", SKUJSON: sku, TagsJSON: "{}"}
	}
	run := model.SyncRun{ID: "run-1", Timestamp: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	if err := st.UpsertResources(ctx, []model.ResourceNode{vm("named", `{"name":"Standard_D4s_v5","tier":"Standard"}`), vm("unnamed", `{}`)}, run); err != nil {
		t.Fatal(err)
	}
	refs, err := st.VMSKUNames(ctx)
	if err != nil || len(refs) != 1 || refs[0].SKUName != "Standard_D4s_v5" {
		t.Fatalf("VMSKUNames = %+v, %v; want only the named VM", refs, err)
	}

	if err := st.UpsertResources(ctx, []model.ResourceNode{vm("broken", `{"name":`)}, run); err != nil {
		t.Fatal(err)
	}
	if _, err := st.VMSKUNames(ctx); err == nil {
		t.Fatal("malformed sku JSON: want an error naming the VM")
	}
}
