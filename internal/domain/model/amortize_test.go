package model

import (
	"math"
	"slices"
	"testing"
)

// inv builds an inventory set from a list of (already-lowercased) resource ids.
func inv(ids ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return m
}

// sumAmount totals a slice of cost lines.
func sumAmount(lines []CostLineNode) float64 {
	var t float64
	for _, l := range lines {
		t += l.Amount
	}
	return t
}

// approx reports whether a and b are within eps.
func approx(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

const cents = 0.005

func TestAmortize(t *testing.T) {
	t.Parallel()

	const bp = "2026-05"

	t.Run("fully used order splits to consumers by weight, no waste", func(t *testing.T) {
		t.Parallel()
		orders := []ReservationOrder{{
			OrderID: "ord1", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
			Purchase: 100, AvgUtilizationPercentage: 100,
			Weights: map[string]float64{"/sub/vm-51": 558, "/sub/vm-52": 186}, // 75% / 25%
		}}
		res := Amortize(orders, bp, inv("/sub/vm-51", "/sub/vm-52"), "EUR", 2)

		if len(res.WasteLines) != 0 {
			t.Fatalf("expected no waste at 100%% util, got %d waste lines", len(res.WasteLines))
		}
		if len(res.Lines) != 2 {
			t.Fatalf("got %d consumer lines, want 2", len(res.Lines))
		}
		// Sorted by resource id: vm-51 (75) then vm-52 (25).
		if !approx(res.Lines[0].Amount, 75, cents) || !approx(res.Lines[1].Amount, 25, cents) {
			t.Fatalf("weight split wrong: %v / %v", res.Lines[0].Amount, res.Lines[1].Amount)
		}
		for _, l := range res.Lines {
			if l.Metric != MetricAmortized || l.Category != CategoryReservation || l.ChargeType != reservationChargeTypeUsed {
				t.Errorf("consumer line shape wrong: %+v", l)
			}
			// Single source order ⇒ reservation_id/sku carried.
			if l.ReservationID != "ord1" || l.SKU != "Standard_D2s_v3" {
				t.Errorf("single-source consumer line should carry reservation_id/sku: %+v", l)
			}
			// FOCUS CommitmentDiscount: consumer line is a Used reservation, single
			// source ⇒ CommitmentID is the order id.
			if l.PricingCategory != PricingReservation {
				t.Errorf("consumer line pricing_category = %q, want %q", l.PricingCategory, PricingReservation)
			}
			if l.CommitmentStatus != CommitmentStatusUsed {
				t.Errorf("consumer line commitment_status = %q, want %q", l.CommitmentStatus, CommitmentStatusUsed)
			}
			if l.CommitmentType != CommitmentTypeReservation {
				t.Errorf("consumer line commitment_type = %q, want %q", l.CommitmentType, CommitmentTypeReservation)
			}
			if l.CommitmentID != "ord1" {
				t.Errorf("single-source consumer commitment_id = %q, want %q", l.CommitmentID, "ord1")
			}
		}
		assertConservation(t, res, 100)
	})

	t.Run("sub-cent positive waste is still emitted and conserved", func(t *testing.T) {
		t.Parallel()
		// util = 999970/1000000 = 0.99997 ⇒ waste = 100×(1−0.99997) = 0.003,
		// in (0, 0.005]. The old wasteEpsilon=0.005 gate dropped this real waste,
		// shorting the FinOps total and tripping the split-tolerance abort. The
		// single in-inventory consumer absorbs the whole used so nothing leaks.
		orders := []ReservationOrder{{
			OrderID: "ordTiny", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
			Purchase: 100, AvgUtilizationPercentage: 99.997,
			Weights: map[string]float64{"/sub/only": 999970},
		}}
		res := Amortize(orders, bp, inv("/sub/only"), "EUR", 2)

		// (a) the sub-cent waste line IS emitted (the fix).
		if len(res.WasteLines) != 1 {
			t.Fatalf("sub-cent positive waste must emit 1 waste line, got %d", len(res.WasteLines))
		}
		util := 99.997 / 100
		wantWaste := 100 * (1 - util) // ≈ 0.003 EUR
		if !approx(res.WasteLines[0].Amount, wantWaste, 1e-9) {
			t.Errorf("waste = %v, want %v", res.WasteLines[0].Amount, wantWaste)
		}
		// (b) tight conservation: Σ(consumer)+Σ(waste)+Σ(unmatched) == P within
		// 1e-6. The cent-tolerance assertConservation would pass even with the
		// bug (the missing 0.003 < 0.005), so this tight check locks the fix.
		got := sumAmount(res.Lines) + sumAmount(res.WasteLines) + sumAmount(res.UnmatchedLines)
		if !approx(got, 100, 1e-6) {
			t.Fatalf("tight conservation broken: consumer+waste+unmatched = %v, want 100", got)
		}
		assertConservation(t, res, 100) // sibling-consistent cent-tolerance check
	})

	t.Run("idle order is full waste on its own per-order synthetic with sku", func(t *testing.T) {
		t.Parallel()
		orders := []ReservationOrder{{
			OrderID: "ord-idle", SubscriptionID: "s1", SKU: "Standard_B4ms",
			Purchase: 251.40, AvgUtilizationPercentage: 0,
			Weights: map[string]float64{},
		}}
		res := Amortize(orders, bp, inv(), "EUR", 2)

		if len(res.Lines) != 0 {
			t.Fatalf("idle order must amortize 0 EUR to consumers, got %d lines", len(res.Lines))
		}
		if len(res.WasteLines) != 1 || len(res.WasteOwners) != 1 {
			t.Fatalf("expected 1 waste line + owner, got %d / %d", len(res.WasteLines), len(res.WasteOwners))
		}
		w := res.WasteLines[0]
		if !approx(w.Amount, 251.40, cents) {
			t.Errorf("waste = %v, want 251.40", w.Amount)
		}
		if w.ResourceID != SyntheticReservationWasteID("ord-idle") {
			t.Errorf("waste owner = %q, want per-order waste synthetic", w.ResourceID)
		}
		if w.SKU != "Standard_B4ms" || w.ChargeType != reservationChargeTypeWaste || w.Metric != MetricAmortized {
			t.Errorf("waste line shape wrong: %+v", w)
		}
		// FOCUS CommitmentDiscount: waste line is the Unused reservation, keyed on
		// the order id.
		if w.PricingCategory != PricingReservation {
			t.Errorf("waste line pricing_category = %q, want %q", w.PricingCategory, PricingReservation)
		}
		if w.CommitmentStatus != CommitmentStatusUnused {
			t.Errorf("waste line commitment_status = %q, want %q", w.CommitmentStatus, CommitmentStatusUnused)
		}
		if w.CommitmentType != CommitmentTypeReservation {
			t.Errorf("waste line commitment_type = %q, want %q", w.CommitmentType, CommitmentTypeReservation)
		}
		if w.CommitmentID != "ord-idle" {
			t.Errorf("waste line commitment_id = %q, want %q", w.CommitmentID, "ord-idle")
		}
		if !slices.Equal(res.WasteOwners[0].Hierarchy, []string{GroupShared, BucketReservationWaste}) || res.WasteOwners[0].Type != "synthetic" {
			t.Errorf("waste owner shape wrong: %+v", res.WasteOwners[0])
		}
		// The waste owner MUST carry the order's home subscription so the tree rule
		// files it under the real subscription, not directly under the :Tenant.
		if res.WasteOwners[0].SubscriptionID != "s1" {
			t.Errorf("waste owner subscription = %q, want %q", res.WasteOwners[0].SubscriptionID, "s1")
		}
		assertConservation(t, res, 251.40)
	})

	t.Run("partial util splits used to consumers and remainder to waste", func(t *testing.T) {
		t.Parallel()
		// 66.7% util: 744 reserved, 496 used (≈0.6667).
		orders := []ReservationOrder{{
			OrderID: "ord-partial", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
			Purchase: 129.27, AvgUtilizationPercentage: 496.0 / 744.0 * 100,
			Weights: map[string]float64{"/sub/vm1": 248, "/sub/vm2": 248},
		}}
		res := Amortize(orders, bp, inv("/sub/vm1", "/sub/vm2"), "EUR", 2)

		util := 496.0 / 744.0
		wantUsed := 129.27 * util
		wantWaste := 129.27 * (1 - util)
		if !approx(sumAmount(res.Lines), wantUsed, cents) {
			t.Errorf("consumer total = %v, want %v", sumAmount(res.Lines), wantUsed)
		}
		if !approx(sumAmount(res.WasteLines), wantWaste, cents) {
			t.Errorf("waste total = %v, want %v", sumAmount(res.WasteLines), wantWaste)
		}
		// Even weights ⇒ equal consumer shares.
		if !approx(res.Lines[0].Amount, res.Lines[1].Amount, cents) {
			t.Errorf("equal weights should split evenly: %v / %v", res.Lines[0].Amount, res.Lines[1].Amount)
		}
		assertConservation(t, res, 129.27)
	})

	t.Run("unmatched consumer routes to per-order unmatched bucket, not dropped", func(t *testing.T) {
		t.Parallel()
		orders := []ReservationOrder{{
			OrderID: "ord9", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
			Purchase: 100, AvgUtilizationPercentage: 100,
			Weights: map[string]float64{"/sub/live": 372, "/sub/ghost": 372},
		}}
		res := Amortize(orders, bp, inv("/sub/live"), "EUR", 2) // ghost not in inventory

		if len(res.Lines) != 1 {
			t.Fatalf("got %d matched consumer lines, want 1", len(res.Lines))
		}
		if !approx(res.Lines[0].Amount, 50, cents) {
			t.Errorf("matched consumer = %v, want 50", res.Lines[0].Amount)
		}
		if len(res.UnmatchedLines) != 1 || len(res.UnmatchedOwners) != 1 {
			t.Fatalf("expected 1 unmatched line + owner, got %d / %d", len(res.UnmatchedLines), len(res.UnmatchedOwners))
		}
		um := res.UnmatchedLines[0]
		if !approx(um.Amount, 50, cents) {
			t.Errorf("unmatched = %v, want 50", um.Amount)
		}
		if um.ResourceID != SyntheticReservationUnmatchedID("ord9") {
			t.Errorf("unmatched owner = %q, want per-order unmatched synthetic", um.ResourceID)
		}
		// FOCUS CommitmentDiscount: unmatched line is consumed capacity whose
		// consumer is not in inventory, so it is Used (not waste), keyed on the
		// order id.
		if um.PricingCategory != PricingReservation {
			t.Errorf("unmatched line pricing_category = %q, want %q", um.PricingCategory, PricingReservation)
		}
		if um.CommitmentStatus != CommitmentStatusUsed {
			t.Errorf("unmatched line commitment_status = %q, want %q", um.CommitmentStatus, CommitmentStatusUsed)
		}
		if um.CommitmentType != CommitmentTypeReservation {
			t.Errorf("unmatched line commitment_type = %q, want %q", um.CommitmentType, CommitmentTypeReservation)
		}
		if um.CommitmentID != "ord9" {
			t.Errorf("unmatched line commitment_id = %q, want %q", um.CommitmentID, "ord9")
		}
		// The unmatched owner MUST carry the order's home subscription.
		if res.UnmatchedOwners[0].SubscriptionID != "s1" {
			t.Errorf("unmatched owner subscription = %q, want %q", res.UnmatchedOwners[0].SubscriptionID, "s1")
		}
		// PerOrder must flag the unmatched amounts.
		if !res.PerOrder[0].Unmatched {
			t.Error("PerOrder must flag Unmatched when unmatched amounts present")
		}
		assertConservation(t, res, 100)
	})

	t.Run("per-order not blended: A idle, B fully used", func(t *testing.T) {
		t.Parallel()
		orders := []ReservationOrder{
			{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 300, AvgUtilizationPercentage: 0, Weights: map[string]float64{}},
			{OrderID: "ordB", SubscriptionID: "s1", SKU: "skuB", Purchase: 100, AvgUtilizationPercentage: 100, Weights: map[string]float64{"/sub/x": 744}},
		}
		res := Amortize(orders, bp, inv("/sub/x"), "EUR", 2)

		// A → 300 waste, 0 to consumers. B → 0 waste, 100 to consumers. A blended
		// (tenant-average) model would have spread differently; per-order does not.
		if !approx(sumAmount(res.WasteLines), 300, cents) {
			t.Errorf("waste total = %v, want 300 (all from A)", sumAmount(res.WasteLines))
		}
		if !approx(sumAmount(res.Lines), 100, cents) {
			t.Errorf("consumer total = %v, want 100 (all from B)", sumAmount(res.Lines))
		}
		// Exactly one waste line (A only; B has no waste).
		if len(res.WasteLines) != 1 {
			t.Errorf("got %d waste lines, want 1 (only A)", len(res.WasteLines))
		}
		assertConservation(t, res, 400)
	})

	t.Run("cross-order same consumer aggregates to one blank-source line", func(t *testing.T) {
		t.Parallel()
		// Two orders both credit /sub/shared (in inventory).
		orders := []ReservationOrder{
			{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 60, AvgUtilizationPercentage: 100, Weights: map[string]float64{"/sub/shared": 744}},
			{OrderID: "ordB", SubscriptionID: "s1", SKU: "skuB", Purchase: 40, AvgUtilizationPercentage: 100, Weights: map[string]float64{"/sub/shared": 744}},
		}
		res := Amortize(orders, bp, inv("/sub/shared"), "EUR", 2)

		if len(res.Lines) != 1 {
			t.Fatalf("cross-order same consumer must yield ONE line, got %d", len(res.Lines))
		}
		l := res.Lines[0]
		if !approx(l.Amount, 100, cents) {
			t.Errorf("aggregated consumer = %v, want 100 (60+40)", l.Amount)
		}
		// More than one source order ⇒ reservation_id/sku blank.
		if l.ReservationID != "" || l.SKU != "" {
			t.Errorf("multi-source consumer line must blank reservation_id/sku: %+v", l)
		}
		// Multi-source ⇒ CommitmentID is blank (the line is a blend), but it is still
		// a Used reservation.
		if l.CommitmentID != "" {
			t.Errorf("multi-source consumer commitment_id = %q, want blank", l.CommitmentID)
		}
		if l.CommitmentStatus != CommitmentStatusUsed {
			t.Errorf("multi-source consumer commitment_status = %q, want %q", l.CommitmentStatus, CommitmentStatusUsed)
		}
		if l.PricingCategory != PricingReservation {
			t.Errorf("multi-source consumer pricing_category = %q, want %q", l.PricingCategory, PricingReservation)
		}
		assertConservation(t, res, 100)
	})

	t.Run("zero-purchase order emits PerOrder entry but no lines", func(t *testing.T) {
		t.Parallel()
		orders := []ReservationOrder{{
			OrderID: "ordZ", SubscriptionID: "s1", SKU: "skuZ",
			Purchase: 0, AvgUtilizationPercentage: 100,
			Weights: map[string]float64{"/sub/x": 744},
		}}
		res := Amortize(orders, bp, inv("/sub/x"), "EUR", 2)

		if len(res.Lines) != 0 || len(res.WasteLines) != 0 || len(res.UnmatchedLines) != 0 {
			t.Fatalf("zero-purchase order must emit no lines: %+v", res)
		}
		if len(res.PerOrder) != 1 || res.PerOrder[0].Purchase != 0 {
			t.Fatalf("zero-purchase order must still appear in PerOrder: %+v", res.PerOrder)
		}
	})
}

// TestAmortize_UsesAvgUtilizationNotReservedHoursRatio pins the money-critical
// invariant: utilization (and therefore the waste split) is Azure's
// server-computed average utilization, NOT the naive summed-hours ratio. The order
// below has AvgUtilizationPercentage=60 ⇒ waste 40 and used 60. (During the red
// step it also carried a 500/1000=0.50 summed-hours ratio that would have produced
// 50; that ratio is no longer part of the model and is gone from the fixture.)
func TestAmortize_UsesAvgUtilizationNotReservedHoursRatio(t *testing.T) {
	t.Parallel()

	const bp = "2026-05"
	orders := []ReservationOrder{{
		OrderID: "ordAvg", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
		Purchase: 100, AvgUtilizationPercentage: 60,
		Weights: map[string]float64{"/sub/c1": 500},
	}}
	res := Amortize(orders, bp, inv("/sub/c1"), "EUR", 2)

	waste := sumAmount(res.WasteLines)
	if !approx(waste, 40, cents) {
		t.Errorf("waste total = %v, want 40 (from avgUtilizationPercentage 60%%)", waste)
	}
	if approx(waste, 50, cents) {
		t.Errorf("waste total = %v must NOT be 50 (the summed-hours ratio 500/1000)", waste)
	}
	used := sumAmount(res.Lines)
	if !approx(used, 60, cents) {
		t.Errorf("consumer total = %v, want 60 (from avgUtilizationPercentage 60%%)", used)
	}
}

// TestReservationOrder_Utilization_FromAvgUtilizationPercentage pins that
// Utilization divides Azure's 0..100 avgUtilizationPercentage by 100 to a 0..1
// used fraction, CLAMPING out-of-range inputs to [0,1] so the money split never
// produces negative waste or >100% used.
func TestReservationOrder_Utilization_FromAvgUtilizationPercentage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		avgPct   float64
		wantUtil float64
	}{
		{"sixty percent", 60, 0.60},
		{"fully used", 100, 1.0},
		{"idle", 0, 0.0},
		{"above 100 clamps to 1", 120, 1.0},
		{"negative clamps to 0", -5, 0.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := ReservationOrder{AvgUtilizationPercentage: tt.avgPct}
			if got := o.Utilization(); !approx(got, tt.wantUtil, 1e-9) {
				t.Errorf("Utilization() = %v, want %v", got, tt.wantUtil)
			}
		})
	}
}

// TestAmortize_OverHundredUtilizationClampsNoNegativeWaste guards the
// "money mis-splits while the per-order conservation gate reports green" class.
// An avgUtilizationPercentage of 120 would, without the clamp, make
// waste = P×(1−1.2) = −20: the waste producer's `> 0` gate drops it, yet
// used+waste = 120−20 = 100 still equals P, so the conservation gate stays
// green while consumers are over-attributed (used = 120 against a 100 order).
// With the clamp util==1 ⇒ used==100, waste==0, and conservation holds honestly.
func TestAmortize_OverHundredUtilizationClampsNoNegativeWaste(t *testing.T) {
	t.Parallel()

	const bp = "2026-05"
	orders := []ReservationOrder{{
		OrderID: "ordOver", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
		Purchase: 100, AvgUtilizationPercentage: 120,
		Weights: map[string]float64{"/sub/c1": 744},
	}}
	res := Amortize(orders, bp, inv("/sub/c1"), "EUR", 2)

	// No waste line: clamped util==1 ⇒ waste == 0 (NOT negative).
	if len(res.WasteLines) != 0 {
		t.Fatalf("clamped 100%% util must emit no waste line, got %d", len(res.WasteLines))
	}
	if used := sumAmount(res.Lines); !approx(used, 100, cents) {
		t.Errorf("consumer total = %v, want 100 (clamped, never 120)", used)
	}
	// Per-order conservation at the clamped value: used==100, waste==0.
	if len(res.PerOrder) != 1 {
		t.Fatalf("got %d PerOrder entries, want 1", len(res.PerOrder))
	}
	oc := res.PerOrder[0]
	if !approx(oc.Used, 100, cents) || !approx(oc.Waste, 0, cents) {
		t.Errorf("per-order split = used %v / waste %v, want 100 / 0", oc.Used, oc.Waste)
	}
	if oc.Waste < 0 {
		t.Errorf("waste = %v must NOT be negative", oc.Waste)
	}
	assertConservation(t, res, 100)
}

// TestAmortize_ReservationWasteReconcilesToOracleExact is the audit proof: the reservation-waste component reconciles into the amortized view to the
// 8607.75 oracle EXACTLY — within 1e-9, NOT the looser cent tolerance the sibling
// tests use. Conservation must hold to ±0, so every assertion below uses approx(..., 1e-9).
//
// Fixture (all amounts integer-cent; utils in {0,50,100} so float64 arithmetic is
// exact for the per-order used/waste split):
//
//   - baseline: ONE fully-used order (util=100) of P=6420.35 with a single
//     in-inventory consumer. Its entire 6420.35 lands in res.Lines as used consumer
//     amount and produces ZERO waste. This models the "contoso-db" amortized-into-
//     consumers baseline.
//   - R1: P=600.00  util=0   → full waste 600.00, used 0.
//   - R2: P=1200.00 util=50  → used 600.00 to its own in-inventory consumer,
//     waste 600.00. (50% of 1200.00 = 600.00, exact in float64.)
//   - R3: P=387.40  util=0   → full waste 387.40, used 0.
//
// Each order's matched consumer instanceId is DISTINCT and in inventory, and the
// orders share no consumer (per-order independence — R1 and R3 share nothing with
// anyone and each other). Σ reservation purchase = 600.00 + 1200.00 + 387.40 =
// 2187.40.
//
// Tie-out arithmetic:
//
//	6420.35 (consumer baseline used)
//	+ Σ reservation used  (0 + 600.00 + 0)           = 600.00
//	+ Σ reservation waste (600.00 + 600.00 + 387.40) = 1587.40
//	= 6420.35 + 2187.40 = 8607.75
//
// equivalently: Σ P_order over ALL orders (incl. baseline) = 6420.35 + 2187.40 =
// 8607.75.
func TestAmortize_ReservationWasteReconcilesToOracleExact(t *testing.T) {
	t.Parallel()

	const (
		bp     = "2026-05"
		oracle = 8607.75
	)

	// One combined Amortize call over ALL orders (baseline + reservations) and a
	// single inventory set containing every consumer instanceId (all distinct).
	orders := []ReservationOrder{
		{
			OrderID: "baseline", SubscriptionID: "s1", SKU: "Standard_E8s_v3",
			Purchase: 6420.35, AvgUtilizationPercentage: 100,
			Weights: map[string]float64{"/sub/contoso-db": 744},
		},
		{
			OrderID: "r1", SubscriptionID: "s1", SKU: "Standard_D2s_v3",
			Purchase: 600.00, AvgUtilizationPercentage: 0,
			Weights: map[string]float64{},
		},
		{
			OrderID: "r2", SubscriptionID: "s1", SKU: "Standard_D4s_v3",
			Purchase: 1200.00, AvgUtilizationPercentage: 50,
			Weights: map[string]float64{"/sub/r2-consumer": 372},
		},
		{
			OrderID: "r3", SubscriptionID: "s1", SKU: "Standard_D8s_v3",
			Purchase: 387.40, AvgUtilizationPercentage: 0,
			Weights: map[string]float64{},
		},
	}
	inventory := inv("/sub/contoso-db", "/sub/r2-consumer")
	res := Amortize(orders, bp, inventory, "EUR", 2)

	// (a) Per-order conservation EXACTLY: used + waste == P for every order.
	var sumPOrder float64
	for _, oc := range res.PerOrder {
		sumPOrder += oc.Purchase
		if !approx(oc.Used+oc.Waste, oc.Purchase, 1e-9) {
			t.Errorf("order %q: used %v + waste %v != P %v (within 1e-9)", oc.OrderID, oc.Used, oc.Waste, oc.Purchase)
		}
	}
	// Σ P_order over ALL orders (incl. baseline) must be the oracle.
	if !approx(sumPOrder, oracle, 1e-9) {
		t.Errorf("Σ P_order over all orders = %v, want %v (within 1e-9)", sumPOrder, oracle)
	}

	// Guard the proof against leaking amount to the unmatched bucket: every consumer
	// is in inventory, so there must be ZERO unmatched lines. Σ unmatched stays in
	// the (b)/(c) sums for completeness regardless.
	if len(res.UnmatchedLines) != 0 {
		t.Fatalf("expected 0 unmatched lines (every consumer in inventory), got %d", len(res.UnmatchedLines))
	}

	// (b) Σ(Lines) + Σ(WasteLines) + Σ(UnmatchedLines) == Σ P_order EXACTLY.
	emitted := sumAmount(res.Lines) + sumAmount(res.WasteLines) + sumAmount(res.UnmatchedLines)
	if !approx(emitted, sumPOrder, 1e-9) {
		t.Errorf("emitted Σ(consumer)+Σ(waste)+Σ(unmatched) = %v, want Σ P_order = %v (within 1e-9)", emitted, sumPOrder)
	}

	// (c) The assembled amortized-view total reconciles to the 8607.75 oracle.
	// Here it == consumer used + reservation used + reservation waste + unmatched,
	// which is exactly the emitted sum above.
	consumerUsed := sumAmount(res.Lines)
	reservationWaste := sumAmount(res.WasteLines)
	unmatched := sumAmount(res.UnmatchedLines)
	amortizedView := consumerUsed + reservationWaste + unmatched
	if !approx(amortizedView, oracle, 1e-9) {
		t.Errorf("amortized-view total = %v, want oracle %v (within 1e-9)", amortizedView, oracle)
	}

	// Cross-check the component breakdown ties out exactly as documented:
	// 6420.35 consumer baseline + 600.00 reservation used + 1587.40 reservation
	// waste = 8607.75. consumerUsed here = baseline 6420.35 + r2 used 600.00.
	//
	// NOTE: these two cross-checks — NOT the amortized-view total above — are what
	// pin the used/waste SPLIT. The view total is by construction == ΣP_order
	// (conservation guarantees every P fully splits into used+waste+unmatched), so it
	// only proves the fixture's purchase inputs sum to the oracle; a wrong utilization
	// (e.g. a reservedHours-ratio regression) shifts used↔waste while keeping the sum.
	// Do NOT delete this block thinking the view-total assertion covers the split.
	if !approx(consumerUsed, 7020.35, 1e-9) {
		t.Errorf("consumer used total = %v, want 7020.35 (6420.35 baseline + 600.00 r2)", consumerUsed)
	}
	if !approx(reservationWaste, 1587.40, 1e-9) {
		t.Errorf("reservation waste total = %v, want 1587.40 (600.00 r1 + 600.00 r2 + 387.40 r3)", reservationWaste)
	}
}

// assertConservation asserts Σ(consumer) + Σ(waste) + Σ(unmatched) == Σ P_order to
// the cent.
func assertConservation(t *testing.T, res AmortizationResult, wantPurchase float64) {
	t.Helper()
	got := sumAmount(res.Lines) + sumAmount(res.WasteLines) + sumAmount(res.UnmatchedLines)
	if !approx(got, wantPurchase, cents) {
		t.Fatalf("conservation broken: consumer+waste+unmatched = %v, want Σ P_order = %v", got, wantPurchase)
	}
}
