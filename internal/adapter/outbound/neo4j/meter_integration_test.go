//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_MeterListsRoundTrip writes routed actual lines (with meters) and an
// amortized line (without) through the real write paths, then reads them back through
// costRollupQuery: meters survive unrounded with the empty name and the 0 meter, the
// amortized line has no lists, and the rollup EUR is unchanged. testStore's wipe covers
// every label written here, so the test is re-runnable.
func TestIntegration_MeterListsRoundTrip(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	const month = "2026-11"
	ts := time.Now().UTC()
	seedRun(t, st, "run-meter", ts, []string{"lb"})
	run := model.SyncRun{ID: "run-meter", Timestamp: ts}
	lb := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/lb"

	row := func(sub, meter string, amount float64) model.CostRow {
		return model.CostRow{ResourceID: lb, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Load Balancer",
			MeterSubCategory: sub, Meter: meter, PricingModel: "OnDemand", Amount: amount, Currency: "EUR"}
	}
	routing := model.RouteCostRows([]model.CostRow{
		row("Standard", "Data Processed", 1.0049),
		row("Standard", "Rule", 2.5),
		row("Standard", "", 0.3),
		row("Standard", "Idle", 0),
	}, month, 2)
	if err := model.CheckMeterConservation(routing.Lines); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if err := st.ReplaceCostLines(ctx, month, routing.Synthetics, routing.Lines, run); err != nil {
		t.Fatalf("ReplaceCostLines: %v", err)
	}
	amortized := model.CostLineNode{
		Key:        model.CostLineKey(lb, month, "Reservation", model.CategoryReservation, model.MetricAmortized, model.PricingReservation),
		ResourceID: lb, BillingPeriod: month, ChargeType: "Reservation", Metric: model.MetricAmortized,
		Category: model.CategoryReservation, PricingCategory: model.PricingReservation, SKU: "Standard_D4s_v5",
		Amount: 4, Currency: "EUR",
	}
	if err := st.WriteAmortization(ctx, month, nil, []model.CostLineNode{amortized}, run); err != nil {
		t.Fatalf("WriteAmortization: %v", err)
	}

	rows, err := st.CostRollupRows(ctx, month)
	if err != nil {
		t.Fatalf("CostRollupRows: %v", err)
	}
	byCat := map[string]model.CostRollupRow{}
	for _, r := range rows {
		byCat[r.Category] = r
	}

	net := byCat[model.CategoryNetwork]
	if len(net.Lines) != 1 || math.Abs(net.Amount-3.8049) > 1e-9 {
		t.Fatalf("network row = %+v, want one line 3.8049 EUR", net)
	}
	want := []model.MeterAmount{
		{SubCategory: "Standard", Name: "Data Processed", Amount: 1.0049},
		{SubCategory: "Standard", Name: "Rule", Amount: 2.5},
		{SubCategory: "Standard", Name: "", Amount: 0.3},
		{SubCategory: "Standard", Name: "Idle", Amount: 0},
	}
	got := net.Lines[0].Meters
	if len(got) != len(want) {
		t.Fatalf("meters = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("meter %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	res := byCat[model.CategoryReservation]
	if len(res.Lines) != 1 || res.Lines[0].Metric != model.MetricAmortized || res.Lines[0].SKU != "Standard_D4s_v5" ||
		res.Lines[0].Meters != nil || res.Amount != 4 {
		t.Fatalf("reservation row = %+v, want one amortized line, SKU set, no meters, 4 EUR", res)
	}
}
