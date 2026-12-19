package model

import (
	"math"
	"strings"
	"testing"
)

// TestRouteCostRows_KeepsMeterBreakdownPerLine covers the meter grouping: rows summed
// into one line keep their meters grouped by (sub-category, meter), unrounded, with an
// empty meter and a 0 meter kept, and one meter name under two sub-categories kept
// apart. Σ meters = line.
func TestRouteCostRows_KeepsMeterBreakdownPerLine(t *testing.T) {
	t.Parallel()
	const lb = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.network/loadbalancers/lb1"
	row := func(sub, meter string, amount float64) CostRow {
		return CostRow{ResourceID: lb, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Load Balancer",
			MeterSubCategory: sub, Meter: meter, PricingModel: "OnDemand", Amount: amount, Currency: "EUR"}
	}
	rows := []CostRow{
		row("Standard", "Data Processed", 1.004),
		row("Standard", "Rule", 2.5),
		row("Standard", "Data Processed", 0.003), // same (sub, meter): summed
		row("Gateway", "Data Processed", 0.7),    // same name, other sub-category: kept apart
		row("Standard", "", 3.1),                 // empty meter: kept, raw name stays ""
		row("Standard", "Idle", 0),               // 0 EUR: kept
	}

	got := RouteCostRows(rows, "2026-11", 2)
	if len(got.Lines) != 1 {
		t.Fatalf("lines = %d, want 1 (all rows share one key)", len(got.Lines))
	}
	l := got.Lines[0]
	want := []MeterAmount{
		{SubCategory: "Standard", Name: "Data Processed", Amount: 1.004 + 0.003},
		{SubCategory: "Standard", Name: "Rule", Amount: 2.5},
		{SubCategory: "Gateway", Name: "Data Processed", Amount: 0.7},
		{SubCategory: "Standard", Name: "", Amount: 3.1},
		{SubCategory: "Standard", Name: "Idle", Amount: 0},
	}
	if len(l.Meters) != len(want) {
		t.Fatalf("meters = %+v, want %+v", l.Meters, want)
	}
	var sum float64
	for i, m := range l.Meters {
		if m.SubCategory != want[i].SubCategory || m.Name != want[i].Name || math.Abs(m.Amount-want[i].Amount) > 1e-12 {
			t.Errorf("meter %d = %+v, want %+v", i, m, want[i])
		}
		sum += m.Amount
	}
	if math.Abs(sum-l.Amount) > 1e-12 {
		t.Errorf("Σ meters = %v, line = %v", sum, l.Amount)
	}
	if err := CheckMeterConservation(got.Lines); err != nil {
		t.Errorf("gate on routed lines: %v", err)
	}
}

// TestRouteCostRows_MetersStayOnTheirLine checks rows of different lines (categories)
// never mix meters.
func TestRouteCostRows_MetersStayOnTheirLine(t *testing.T) {
	t.Parallel()
	const sa = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.storage/storageaccounts/sa"
	rows := []CostRow{
		{ResourceID: sa, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", MeterSubCategory: "Blob", Meter: "LRS Data Stored", Amount: 4},
		{ResourceID: sa, SubscriptionID: "s1", ChargeType: "Usage", MeterCategory: "Storage", MeterSubCategory: "Blob", Meter: "Read Operations", Amount: 1},
	}
	got := RouteCostRows(rows, "2026-11", 2)
	if len(got.Lines) != 2 {
		t.Fatalf("lines = %d, want 2 (storage + operations)", len(got.Lines))
	}
	for _, l := range got.Lines {
		if len(l.Meters) != 1 || l.Meters[0].Amount != l.Amount {
			t.Errorf("%s line meters = %+v, want its one meter", l.Category, l.Meters)
		}
	}
}

func TestCheckMeterConservation(t *testing.T) {
	t.Parallel()
	actual := func(amount float64, meters ...float64) CostLineNode {
		l := CostLineNode{Key: "k", ResourceID: "r", Category: CategoryNetwork, Metric: MetricActual, Amount: amount}
		for _, m := range meters {
			l.Meters = append(l.Meters, MeterAmount{Name: "m", Amount: m})
		}
		return l
	}
	tests := []struct {
		name    string
		lines   []CostLineNode
		wantErr string
	}{
		{"sums match unrounded", []CostLineNode{actual(0.03, 0.014, 0.016)}, ""},
		{"float noise passes", []CostLineNode{actual(0.3, 0.1, 0.2)}, ""}, // 0.1+0.2 != 0.3 exactly
		{"just under 1e-6 passes", []CostLineNode{actual(10, 10-0.9e-6)}, ""},
		{"just over 1e-6 fails", []CostLineNode{actual(10, 10-1.1e-6)}, "Σ meters"},
		{"sub-cent drift fails", []CostLineNode{actual(10, 9.991)}, "Σ meters"},
		{"off by more than a cent", []CostLineNode{actual(10, 9.98)}, "Σ meters"},
		{"actual line with no meters", []CostLineNode{actual(10)}, "has no meters"},
		{"NaN amount fails", []CostLineNode{actual(math.NaN(), math.NaN())}, "Σ meters"},
		{"amortized line skipped", []CostLineNode{{Key: "a", Metric: MetricAmortized, Amount: 5}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckMeterConservation(tt.lines)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}
