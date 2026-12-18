package model

import (
	"reflect"
	"testing"
)

func TestCoverageTally_SortsSkipsAndChecksTheSum(t *testing.T) {
	tally := NewCoverageTally(CheckDiskRetier)
	tally.Flag()
	tally.Pass()
	tally.Pass()
	tally.Skip(SkipOSDisk)
	tally.Skip(SkipNoMetric)
	tally.Skip(SkipOSDisk)

	got := tally.Coverage(6)
	want := Coverage{
		Check: CheckDiskRetier, Examined: 6, Flagged: 1, NotFlagged: 2,
		Skipped: []CoverageSkip{{Reason: SkipNoMetric, Count: 1}, {Reason: SkipOSDisk, Count: 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("coverage = %+v, want %+v", got, want)
	}
	if err := got.Balanced(); err != nil {
		t.Errorf("Balanced: %v", err)
	}

	// An item the detector read but never recorded is reported.
	if err := tally.Coverage(7).Balanced(); err == nil {
		t.Error("Coverage(7) with 6 recorded: Balanced want an error, got nil")
	}
}

// TestSweepKinds: a kind is swept only when every check that emits it has a record. The
// expected kinds are written out by hand, not derived from checkKinds.
func TestSweepKinds(t *testing.T) {
	rec := func(checks ...string) []Coverage {
		out := make([]Coverage, 0, len(checks))
		for _, c := range checks {
			out = append(out, Coverage{Check: c})
		}
		return out
	}
	allOrphans := []string{CheckOrphanDisk, CheckOrphanPublicIP, CheckOrphanLoadBalancer, CheckOrphanSnapshot}
	tests := []struct {
		name     string
		coverage []Coverage
		want     []string
	}{
		{"no records sweeps nothing", nil, []string{}},
		{"every check", rec(append(allOrphans, CheckDiskRetier, CheckReservationEstimate, CheckReservationWaste,
			CheckSavingsPlanContext, CheckAdvisor)...),
			[]string{"disk-retier", "orphan", "reservation-waste", "savings-plan-context", "under-reserved", "under-reserved-resource"}},
		{"three of four orphan checks keep orphan out", rec(CheckOrphanDisk, CheckOrphanPublicIP, CheckOrphanSnapshot, CheckReservationWaste),
			[]string{"reservation-waste"}},
		{"all four orphan checks sweep orphan", rec(allOrphans...), []string{"orphan"}},
		{"re-tier and estimator missing (no pricing source)", rec(append(allOrphans, CheckReservationWaste, CheckSavingsPlanContext, CheckAdvisor)...),
			[]string{"orphan", "reservation-waste", "savings-plan-context", "under-reserved"}},
		{"unknown check ignored", rec("not-a-check"), []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SweepKinds(tt.coverage); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SweepKinds = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestEveryCheckHasKinds: every Check* constant has a checkKinds entry, so a new check
// cannot ship without a kind (it would never be swept and serve no ui_kind). Add each
// new constant here.
func TestEveryCheckHasKinds(t *testing.T) {
	all := []string{CheckOrphanDisk, CheckOrphanPublicIP, CheckOrphanLoadBalancer, CheckOrphanSnapshot,
		CheckDiskRetier, CheckReservationEstimate, CheckReservationWaste, CheckSavingsPlanContext, CheckAdvisor}
	for _, c := range all {
		if CheckKind(c) == "" || CheckUIKind(c) == "" {
			t.Errorf("check %q has no checkKinds entry", c)
		}
	}
	if len(checkKinds) != len(all) {
		t.Errorf("checkKinds has %d entries, the constant list %d: add the new constant to this test", len(checkKinds), len(all))
	}
}

// TestSweepsUnmapped: kinds no check emits are swept only when every mapped kind is.
func TestSweepsUnmapped(t *testing.T) {
	mapped := []string{"disk-retier", "orphan", "reservation-waste", "savings-plan-context", "under-reserved", "under-reserved-resource"}
	if got := MappedKinds(); !reflect.DeepEqual(got, mapped) {
		t.Fatalf("MappedKinds = %v, want %v", got, mapped)
	}
	if !SweepsUnmapped(mapped) {
		t.Error("all mapped kinds: want true")
	}
	if SweepsUnmapped(mapped[1:]) {
		t.Error("disk-retier missing: want false")
	}
	if SweepsUnmapped(nil) {
		t.Error("no kinds: want false")
	}
}

// TestCheckKinds pins the check → recommendation kind and check → UI kind maps.
func TestCheckKinds(t *testing.T) {
	tests := []struct{ check, kind, ui string }{
		{"orphan-disk", "orphan", "orphan"},
		{"orphan-public-ip", "orphan", "orphan"},
		{"orphan-load-balancer", "orphan", "orphan"},
		{"orphan-snapshot", "orphan", "orphan"},
		{"disk-retier", "disk-retier", "disk-retier"},
		{"reservation-estimate", "under-reserved-resource", "reservation-resource"},
		{"reservation-waste", "reservation-waste", "reservation-waste"},
		{"savings-plan-context", "savings-plan-context", "all"},
		{"advisor", "under-reserved", "all"},
		{"unknown", "", ""},
	}
	for _, tt := range tests {
		if k, ui := CheckKind(tt.check), CheckUIKind(tt.check); k != tt.kind || ui != tt.ui {
			t.Errorf("%s: kind %q ui %q, want %q %q", tt.check, k, ui, tt.kind, tt.ui)
		}
	}
}

// A current tier priced at 0 on the sheet is skipped as no-retail-price, not passed.
func TestRetierRecommendations_ZeroCurrentPriceIsNoRetailPrice(t *testing.T) {
	c := retierDisk("P30", 1024, 5000, 200, 0, 0)
	sheet := PremiumV1PriceSheet{Region: "westeurope", MonthlyUSD: map[string]float64{"P30 LRS": 0}}

	recs, skip, err := RetierRecommendations(c, sheet, realV2Rates(), stdSheet(), thr(40), "2026-11", "run-1")
	if err != nil {
		t.Fatalf("RetierRecommendations: %v", err)
	}
	if len(recs) != 0 || skip != SkipNoRetailPrice {
		t.Errorf("recs %+v skip %q, want none and %q", recs, skip, SkipNoRetailPrice)
	}
}
