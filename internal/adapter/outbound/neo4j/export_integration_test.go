//go:build integration

package neo4j

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var _ port.CostExportReader = (*Store)(nil)

const (
	exMonth  = "2026-11"
	exRG     = "/subscriptions/s1/resourcegroups/rg1"
	exVM     = exRG + "/providers/microsoft.compute/virtualmachines/vm1"
	exDisk   = exRG + "/providers/microsoft.compute/disks/gone-disk"
	exSPStub = "/providers/microsoft.billingbenefits/savingsplanorders/sp-order"
)

// seedExportEstate writes tenant → s1 → rg1 → vm1 plus a cost line of every owner
// kind for exMonth: real resource (on-demand, reservation-priced usage and an
// amortized consumer), a cost-only stub under rg1, a cost-only savings-plan stub
// (tenant-scope id, linked under s1, the subscription its row was billed in), the reservations lump (Purchase and Refund), per-order waste
// and unmatched, unattributed and m365. Actual total 208; amortized view 208 (the
// lump's net 40 is re-expressed as consumer 30 + waste 8 + unmatched 2). It returns
// the number of lines written.
func seedExportEstate(t *testing.T, st *Store) int {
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
		{ID: exRG, Name: "rg1", SubscriptionID: "s1", ResourceGroup: "rg1", Location: "westeurope"},
	}, run); err != nil {
		t.Fatalf("rgs: %v", err)
	}
	if err := st.UpsertResources(ctx, []model.ResourceNode{{
		ResourceID: exVM, IDRaw: exVM, Name: "vm1", Type: "microsoft.compute/virtualmachines",
		Location: "westeurope", SubscriptionID: "s1", ResourceGroup: "rg1",
		Hierarchy: []string{"shop", "web"}, Environment: "prod", SKUJSON: "{}", TagsJSON: `{"env":"prod"}`,
	}}, run); err != nil {
		t.Fatalf("resources: %v", err)
	}

	resv := model.SyntheticReservationsID("s1")
	waste := model.SyntheticReservationWasteID("order-1")
	unmatched := model.SyntheticReservationUnmatchedID("order-1")
	unattr := model.SyntheticUnattributedID("s1")
	m365 := model.SyntheticM365ID()
	synth := func(id, name, sub string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id, IDRaw: id, Name: name, Type: "synthetic", SubscriptionID: sub}
	}
	owners := []model.ResourceNode{
		{ResourceID: exDisk, IDRaw: exDisk, Name: exDisk, Type: "cost-only", SubscriptionID: "s1", ResourceGroup: "rg1"},
		{ResourceID: exSPStub, IDRaw: exSPStub, Name: exSPStub, Type: "cost-only", SubscriptionID: "s1"},
		synth(resv, "reservations (s1)", "s1"),
		synth(waste, "reservation-waste D2s (order-1)", "s1"),
		synth(unmatched, "reservation-unmatched (order-1)", "s1"),
		synth(unattr, "unattributed (s1)", "s1"),
		synth(m365, "Microsoft 365 (tenant-level)", ""),
	}
	line := func(owner, charge, metric, category, pricing, status string, amount float64) model.CostLineNode {
		return model.CostLineNode{Key: model.CostLineKey(owner, exMonth, charge, category, metric, pricing),
			ResourceID: owner, BillingPeriod: exMonth, ChargeType: charge, Metric: metric, Category: category,
			PricingCategory: pricing, CommitmentStatus: status, Amount: amount, Currency: "EUR"}
	}
	a, am := model.MetricActual, model.MetricAmortized
	lines := []model.CostLineNode{
		line(exVM, "Usage", a, model.CategoryCompute, model.PricingOnDemand, "", 100),
		line(exVM, "Usage", a, model.CategoryCompute, model.PricingReservation, "", 0),
		line(exVM, "Reservation", am, model.CategoryReservation, model.PricingReservation, model.CommitmentStatusUsed, 30),
		line(exDisk, "Usage", a, model.CategoryStorage, model.PricingOnDemand, "", 5),
		line(exSPStub, "Purchase", a, model.CategoryOther, model.PricingSavingsPlan, "", 40),
		line(resv, "Purchase", a, model.CategoryReservation, model.PricingReservation, "", 50),
		line(resv, "Refund", a, model.CategoryReservation, model.PricingReservation, "", -10),
		line(waste, "UnusedReservation", am, model.CategoryReservation, model.PricingReservation, model.CommitmentStatusUnused, 8),
		line(unmatched, "Reservation", am, model.CategoryReservation, model.PricingReservation, model.CommitmentStatusUsed, 2),
		line(unattr, "Usage", a, model.CategoryOther, model.PricingUnknown, "", 3),
		line(m365, "Usage", a, model.CategoryOther, model.PricingUnknown, "", 20),
	}
	if err := st.ReplaceCostLines(ctx, exMonth, owners, lines, run); err != nil {
		t.Fatalf("cost lines: %v", err)
	}
	return len(lines)
}

// runCypher runs a statement against the test database and returns its first
// column of the single record, or nil when the statement returns nothing.
func runCypher(t *testing.T, st *Store, query string, params map[string]any) any {
	t.Helper()
	ctx := context.Background()
	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(ctx) }()
	result, err := session.Run(ctx, query, params)
	if err != nil {
		t.Fatalf("running %q: %v", query, err)
	}
	recs, err := result.Collect(ctx)
	if err != nil {
		t.Fatalf("collecting %q: %v", query, err)
	}
	if len(recs) == 0 {
		return nil
	}
	return recs[0].Values[0]
}

func TestIntegration_CostExportRows_EveryOwnerKindOnce(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	written := seedExportEstate(t, st)

	rows, err := st.CostExportRows(ctx, exMonth)
	if err != nil {
		t.Fatalf("CostExportRows: %v", err)
	}

	incurs := runCypher(t, st, `MATCH (:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp}) RETURN count(*)`,
		map[string]any{"bp": exMonth}).(int64)
	lines := runCypher(t, st, `MATCH (c:CostLine {billing_period: $bp}) RETURN count(c)`,
		map[string]any{"bp": exMonth}).(int64)
	if len(rows) != written || int64(len(rows)) != incurs || int64(len(rows)) != lines {
		t.Fatalf("rows %d, written %d, INCURS matches %d, :CostLine count %d: want all equal", len(rows), written, incurs, lines)
	}

	seen := map[string]bool{}
	var inView, actual float64
	byOwnerCharge := map[string]model.CostExportRow{}
	for _, r := range rows {
		if seen[r.Key] {
			t.Fatalf("key %s returned twice", r.Key)
		}
		seen[r.Key] = true
		if r.InAmortizedView {
			inView += r.Amount
		}
		if r.Metric == model.MetricActual {
			actual += r.Amount
		}
		byOwnerCharge[r.OwnerID+"|"+r.ChargeType+"|"+r.PricingCategory] = r
	}

	wantView, _, _, err := st.SumAmortizedView(ctx, exMonth)
	if err != nil {
		t.Fatalf("SumAmortizedView: %v", err)
	}
	wantActual, _, err := st.SumCost(ctx, exMonth)
	if err != nil {
		t.Fatalf("SumCost: %v", err)
	}
	if math.Abs(inView-wantView) > 0.01 || math.Abs(inView-208) > 1e-9 {
		t.Fatalf("Σ in_amortized_view %v, SumAmortizedView %v, want both 208", inView, wantView)
	}
	if math.Abs(actual-wantActual) > 0.01 || math.Abs(actual-208) > 1e-9 {
		t.Fatalf("Σ actual %v, SumCost %v, want both 208", actual, wantActual)
	}

	get := func(owner, charge, pricing string) model.CostExportRow {
		t.Helper()
		r, ok := byOwnerCharge[owner+"|"+charge+"|"+pricing]
		if !ok {
			t.Fatalf("no row for %s %s %s", owner, charge, pricing)
		}
		return r
	}
	type want struct {
		ownerType, ownerName, location, subID, subName string
		inView                                         bool
	}
	cases := []struct {
		desc string
		row  model.CostExportRow
		want want
	}{
		{"real resource", get(exVM, "Usage", model.PricingOnDemand),
			want{"microsoft.compute/virtualmachines", "vm1", "westeurope", "s1", "Sub1", true}},
		{"amortized consumer", get(exVM, "Reservation", model.PricingReservation),
			want{"microsoft.compute/virtualmachines", "vm1", "westeurope", "s1", "Sub1", true}},
		{"cost-only stub", get(exDisk, "Usage", model.PricingOnDemand),
			want{"microsoft.compute/disks", "gone-disk", "", "s1", "Sub1", true}},
		{"savings-plan stub, tenant-scope id under its billed subscription", get(exSPStub, "Purchase", model.PricingSavingsPlan),
			want{"microsoft.billingbenefits/savingsplanorders", "Savings plan sp-order", "", "s1", "Sub1", true}},
		{"reservation purchase lump", get(model.SyntheticReservationsID("s1"), "Purchase", model.PricingReservation),
			want{"", "reservation purchases", "", "s1", "Sub1", false}},
		{"reservation refund lump", get(model.SyntheticReservationsID("s1"), "Refund", model.PricingReservation),
			want{"", "reservation purchases", "", "s1", "Sub1", false}},
		{"waste", get(model.SyntheticReservationWasteID("order-1"), "UnusedReservation", model.PricingReservation),
			want{"", "reservation-waste D2s (order-1)", "", "s1", "Sub1", true}},
		{"unmatched", get(model.SyntheticReservationUnmatchedID("order-1"), "Reservation", model.PricingReservation),
			want{"", "reservation-unmatched (order-1)", "", "s1", "Sub1", true}},
		{"unattributed", get(model.SyntheticUnattributedID("s1"), "Usage", model.PricingUnknown),
			want{"", "unattributed", "", "s1", "Sub1", true}},
		{"m365", get(model.SyntheticM365ID(), "Usage", model.PricingUnknown),
			want{"", "Microsoft 365", "", "", "", true}},
	}
	for _, c := range cases {
		got := want{c.row.OwnerType, c.row.OwnerName, c.row.Location, c.row.SubscriptionID, c.row.SubscriptionName, c.row.InAmortizedView}
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.desc, got, c.want)
		}
	}

	vm := get(exVM, "Usage", model.PricingOnDemand)
	if vm.Environment != "prod" || !slices.Equal(vm.Hierarchy, []string{"shop", "web"}) || vm.BillingPeriod != exMonth ||
		vm.Metric != model.MetricActual || vm.Category != model.CategoryCompute || vm.Amount != 100 {
		t.Errorf("real resource row fields = %+v", vm)
	}
	if vm.TagsJSON != `{"env":"prod"}` {
		t.Errorf("real resource TagsJSON = %q, want the stored tags_json", vm.TagsJSON)
	}
	if s := get(exDisk, "Usage", model.PricingOnDemand); s.TagsJSON != "" {
		t.Errorf("cost-only stub TagsJSON = %q, want empty (none stored)", s.TagsJSON)
	}
	if w := get(model.SyntheticReservationWasteID("order-1"), "UnusedReservation", model.PricingReservation); w.CommitmentStatus != model.CommitmentStatusUnused {
		t.Errorf("waste commitment status = %q, want %q", w.CommitmentStatus, model.CommitmentStatusUnused)
	}
}

func TestIntegration_CostExportRows_OrphanLineFails(t *testing.T) {
	st := testStore(t)
	seedExportEstate(t, st)
	runCypher(t, st, `CREATE (:CostLine {key: 'export-orphan', billing_period: $bp, metric: 'actual',
		charge_type: 'Usage', category: 'other', amount: 1.0})`, map[string]any{"bp": exMonth})

	_, err := st.CostExportRows(context.Background(), exMonth)
	if err == nil || !strings.Contains(err.Error(), "export-orphan") {
		t.Fatalf("CostExportRows error = %v, want one naming key export-orphan", err)
	}
}

func TestIntegration_CostExportRows_NonResourceOwnerFails(t *testing.T) {
	st := testStore(t)
	seedExportEstate(t, st)
	runCypher(t, st, `MATCH (s:Subscription {subscription_id: 's1'})
		CREATE (s)-[:INCURS]->(:CostLine {key: 'export-sub-owned', billing_period: $bp, metric: 'actual',
		charge_type: 'Usage', category: 'other', amount: 1.0})`, map[string]any{"bp": exMonth})

	_, err := st.CostExportRows(context.Background(), exMonth)
	if err == nil || !strings.Contains(err.Error(), "export-sub-owned") || !strings.Contains(err.Error(), "AzureResource") {
		t.Fatalf("CostExportRows error = %v, want one naming key export-sub-owned and :AzureResource", err)
	}
}

func TestIntegration_CostExportRows_OwnerUnderTwoSubscriptionsFails(t *testing.T) {
	st := testStore(t)
	seedExportEstate(t, st)
	runCypher(t, st, `MATCH (r:AzureResource {resource_id: $vm}) MERGE (:Subscription {subscription_id: 's2'})-[:CONTAINS]->(r)`,
		map[string]any{"vm": exVM})

	_, err := st.CostExportRows(context.Background(), exMonth)
	if err == nil || !strings.Contains(err.Error(), "2 subscriptions") {
		t.Fatalf("CostExportRows error = %v, want one naming an owner under 2 subscriptions", err)
	}
}

func TestIntegration_CostExportRows_DoubleOwnedLineFails(t *testing.T) {
	st := testStore(t)
	seedExportEstate(t, st)
	key := model.CostLineKey(exDisk, exMonth, "Usage", model.CategoryStorage, model.MetricActual, model.PricingOnDemand)
	runCypher(t, st, `MATCH (r:AzureResource {resource_id: $vm}), (c:CostLine {key: $key}) MERGE (r)-[:INCURS]->(c)`,
		map[string]any{"vm": exVM, "key": key})

	_, err := st.CostExportRows(context.Background(), exMonth)
	if err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("CostExportRows error = %v, want one naming key %s", err, key)
	}
}
