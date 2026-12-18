package model

import "testing"

// TestBenefitContextTargetID pins both branches of the savings-plan target shape: a
// Shared-scope target is subscription-FREE so N identical per-sub rows collapse to one
// node, while a Single-scope target carries the subscription so DISTINCT subscriptions
// yield DISTINCT nodes and neither dollar is collapsed away.
func TestBenefitContextTargetID(t *testing.T) {
	t.Parallel()

	got := BenefitContextTargetID("", "Shared", "compute-savings-plan", "P3Y")
	want := "synthetic://savings-plan/Shared/compute-savings-plan/P3Y"
	if got != want {
		t.Errorf("BenefitContextTargetID = %q, want %q", got, want)
	}

	// The same (scope, sku, term) Shared row yields the SAME target (no per-sub
	// segment), which is exactly what collapses the tenant-wide fan-out.
	if again := BenefitContextTargetID("", "Shared", "compute-savings-plan", "P3Y"); again != got {
		t.Errorf("target is not subscription-stable: %q vs %q", again, got)
	}

	// Single scope is per-subscription: two subscriptions with the same (sku, term)
	// MUST yield DISTINCT targets, and both MUST differ from the Shared target.
	subA := BenefitContextTargetID("sub-a", "Single", "compute-savings-plan", "P3Y")
	subB := BenefitContextTargetID("sub-b", "Single", "compute-savings-plan", "P3Y")
	if subA == subB {
		t.Errorf("per-sub Single targets collapsed: %q == %q", subA, subB)
	}
	if subA == got || subB == got {
		t.Errorf("per-sub Single target collides with the Shared target: subA=%q subB=%q shared=%q", subA, subB, got)
	}
}
