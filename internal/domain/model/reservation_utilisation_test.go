package model

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

// TestGroupUtilisationByOrder checks grouping, the SKU-then-order-id order, ascending
// months, absent (not zero-filled) months and the newest month's SKU on the order.
func TestGroupUtilisationByOrder(t *testing.T) {
	t.Parallel()
	row := func(order, bp, sku string, util float64) ReservationUtilisation {
		return ReservationUtilisation{Key: order + "|" + bp, OrderID: order, BillingPeriod: bp, SKU: sku,
			Purchase: 100, Used: util, Waste: 100 - util, UtilPct: util, Currency: "EUR"}
	}
	tests := []struct {
		name string
		rows []ReservationUtilisation
		want []OrderUtilisation
	}{
		{name: "empty", rows: nil, want: []OrderUtilisation{}},
		{
			name: "grouped, sorted by sku then order id, months ascending",
			rows: []ReservationUtilisation{
				row("ffffffff-2222", "2026-11", "Standard_B2ats_v2", 75),
				row("aaaaaaaa-1111", "2026-11", "Standard_D4s_v5", 100),
				row("ffffffff-2222", "2026-09", "Standard_B2ats_v2", 80),
				row("bbbbbbbb-3333", "2026-11", "Standard_B2ats_v2", 90),
			},
			want: []OrderUtilisation{
				{OrderID: "bbbbbbbb-3333", ShortID: "bbbbbbbb", SKU: "Standard_B2ats_v2", Currency: "EUR",
					Months: []ReservationUtilisation{row("bbbbbbbb-3333", "2026-11", "Standard_B2ats_v2", 90)}},
				{OrderID: "ffffffff-2222", ShortID: "ffffffff", SKU: "Standard_B2ats_v2", Currency: "EUR",
					Months: []ReservationUtilisation{
						row("ffffffff-2222", "2026-09", "Standard_B2ats_v2", 80),
						row("ffffffff-2222", "2026-11", "Standard_B2ats_v2", 75),
					}},
				{OrderID: "aaaaaaaa-1111", ShortID: "aaaaaaaa", SKU: "Standard_D4s_v5", Currency: "EUR",
					Months: []ReservationUtilisation{row("aaaaaaaa-1111", "2026-11", "Standard_D4s_v5", 100)}},
			},
		},
		{
			name: "order sku is the newest month's",
			rows: []ReservationUtilisation{
				row("cccccccc-4444", "2026-10", "Old_SKU", 50),
				row("cccccccc-4444", "2026-11", "New_SKU", 60),
			},
			want: []OrderUtilisation{
				{OrderID: "cccccccc-4444", ShortID: "cccccccc", SKU: "New_SKU", Currency: "EUR",
					Months: []ReservationUtilisation{
						row("cccccccc-4444", "2026-10", "Old_SKU", 50),
						row("cccccccc-4444", "2026-11", "New_SKU", 60),
					}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := GroupUtilisationByOrder(tt.rows)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("GroupUtilisationByOrder =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

// TestBuildReservationUtilisation feeds Amortize's real per-order output into the
// builder and checks every row against hand-computed figures.
func TestBuildReservationUtilisation(t *testing.T) {
	t.Parallel()

	expiryA := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	orders := []ReservationOrder{
		// Mixed-case id; 800 net, 75% used → used 600, waste 200.
		{OrderID: "Ord-A", SubscriptionID: "s1", SKU: "Standard_B2ats_v2", Purchase: 800, AvgUtilizationPercentage: 75, Weights: map[string]float64{"vm1": 1}},
		// Purchase with no usage row: 0% used → full waste, no lifecycle facts.
		{OrderID: "ord-b", SubscriptionID: "s1", Purchase: 120},
		// Usage but no purchase this month: skipped.
		{OrderID: "ord-c", SKU: "Standard_D2s_v5", AvgUtilizationPercentage: 50, Weights: map[string]float64{"vm2": 1}},
		// Fully used: waste 0.
		{OrderID: "ord-d", SubscriptionID: "s2", SKU: "Standard_E4s_v5", Purchase: 49.99, AvgUtilizationPercentage: 100, Weights: map[string]float64{"vm3": 1}},
		// Purchase and refund cancel to exactly zero: skipped.
		{OrderID: "ord-e", SubscriptionID: "s1", SKU: "Standard_D4s_v5", Purchase: 0, AvgUtilizationPercentage: 80, Weights: map[string]float64{"vm4": 1}},
		// Net slightly negative but inside the service's −0.01 tolerance: skipped.
		{OrderID: "ORD-F", SubscriptionID: "s1", SKU: "Standard_D4s_v5", Purchase: -0.005, AvgUtilizationPercentage: 80, Weights: map[string]float64{"vm5": 1}},
	}
	usages := []ReservationUsage{
		{OrderID: "ord-a", ProvisioningState: "Succeeded", ExpiryDate: expiryA},
		{OrderID: "ord-c", ProvisioningState: "Succeeded", ExpiryDate: expiryA},
		{OrderID: "ord-d", ProvisioningState: "Cancelled"},
	}
	perOrder := Amortize(orders, "2026-11", map[string]struct{}{}, "EUR", 2).PerOrder

	got, skipped := BuildReservationUtilisation("2026-11", perOrder, usages, "EUR")

	if want := []string{"ord-c", "ord-e", "ord-f"}; len(skipped) != len(want) ||
		skipped[0] != want[0] || skipped[1] != want[1] || skipped[2] != want[2] {
		t.Errorf("skipped = %v, want %v (usage-only, zero net, net within tolerance)", skipped, want)
	}

	want := []ReservationUtilisation{
		{Key: "ord-a|2026-11", OrderID: "ord-a", BillingPeriod: "2026-11", SKU: "Standard_B2ats_v2",
			Purchase: 800, Used: 600, Waste: 200, UtilPct: 75, Currency: "EUR",
			ExpiryDate: expiryA, ProvisioningState: "Succeeded"},
		{Key: "ord-b|2026-11", OrderID: "ord-b", BillingPeriod: "2026-11",
			Purchase: 120, Used: 0, Waste: 120, UtilPct: 0, Currency: "EUR"},
		{Key: "ord-d|2026-11", OrderID: "ord-d", BillingPeriod: "2026-11", SKU: "Standard_E4s_v5",
			Purchase: 49.99, Used: 49.99, Waste: 0, UtilPct: 100, Currency: "EUR",
			ProvisioningState: "Cancelled"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(got), len(want), got)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	var sumPurchase float64
	for i, w := range want {
		g := got[i]
		if g.Key != w.Key || g.OrderID != w.OrderID || g.BillingPeriod != w.BillingPeriod || g.SKU != w.SKU ||
			g.Currency != w.Currency || g.ProvisioningState != w.ProvisioningState || !g.ExpiryDate.Equal(w.ExpiryDate) {
			t.Errorf("row %d identity = %+v, want %+v", i, g, w)
		}
		if !near(g.Purchase, w.Purchase) || !near(g.Used, w.Used) || !near(g.Waste, w.Waste) || !near(g.UtilPct, w.UtilPct) {
			t.Errorf("row %d money = purchase %v used %v waste %v util %v, want %v %v %v %v",
				i, g.Purchase, g.Used, g.Waste, g.UtilPct, w.Purchase, w.Used, w.Waste, w.UtilPct)
		}
		if math.Abs(g.Used+g.Waste-g.Purchase) > 0.01 {
			t.Errorf("row %d used+waste = %v, want purchase %v within 0.01 EUR", i, g.Used+g.Waste, g.Purchase)
		}
		sumPurchase += g.Purchase
	}
	if !near(sumPurchase, 969.99) {
		t.Errorf("Σ purchase = %v, want 969.99 (800 + 120 + 49.99)", sumPurchase)
	}
}

// TestSummariseUtilisation pins per-currency totals of one month, util_pct
// purchase-weighted. Hand-computed, binary-exact values:
//
//	EUR 2026-11: o1 100/25/75 + o2 300/300/0 (100%, no waste) → 2 orders, 400/325/75,
//	             325/400 = 81.25% (the mean of 25% and 100% would be 62.5%).
//	USD 2026-11: u1 50/40/10 + u2 14/8/6 → 2 orders, 64/48/16, 48/64 = 75% (mean ≈ 68.6%).
//	EUR 2026-10: o1 1000/0/1000 — another month, excluded.
func TestSummariseUtilisation(t *testing.T) {
	t.Parallel()
	row := func(order, bp, cur string, purchase, used float64) ReservationUtilisation {
		return ReservationUtilisation{OrderID: order, BillingPeriod: bp, Currency: cur,
			Purchase: purchase, Used: used, Waste: purchase - used, UtilPct: used / purchase * 100}
	}
	rows := []ReservationUtilisation{
		row("u2", "2026-11", "USD", 14, 8),
		row("o1", "2026-11", "EUR", 100, 25),
		row("o1", "2026-10", "EUR", 1000, 0),
		row("u1", "2026-11", "USD", 50, 40),
		row("o2", "2026-11", "EUR", 300, 300),
		row("blank", "2026-10", "", 500, 0), // another month: never read, so its blank currency is not checked
	}
	want := &UtilisationSummary{BillingPeriod: "2026-11", ByCurrency: []CurrencyUtilisation{
		{Currency: "EUR", Orders: 2, Purchase: 400, Used: 325, Waste: 75, UtilPct: 81.25},
		{Currency: "USD", Orders: 2, Purchase: 64, Used: 48, Waste: 16, UtilPct: 75},
	}}
	if got, err := SummariseUtilisation(rows, "2026-11"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("SummariseUtilisation =\n%+v (err %v)\nwant\n%+v", got, err, want)
	}

	for _, month := range []string{"2026-12", ""} {
		if got, err := SummariseUtilisation(rows, month); err != nil || got != nil {
			t.Errorf("SummariseUtilisation(%q) = %+v (err %v), want nil (no rows that month)", month, got, err)
		}
	}
	if got, err := SummariseUtilisation(nil, "2026-11"); err != nil || got != nil {
		t.Errorf("SummariseUtilisation(nil) = %+v (err %v), want nil", got, err)
	}
	if _, err := SummariseUtilisation([]ReservationUtilisation{row("blank", "2026-11", "", 500, 0)}, "2026-11"); !errors.Is(err, ErrNoCurrency) {
		t.Errorf("SummariseUtilisation(blank currency) err = %v, want ErrNoCurrency", err)
	}
}
