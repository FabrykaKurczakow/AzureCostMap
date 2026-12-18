package model

import (
	"sort"
	"testing"
)

const (
	precSubX = "11111111-1111-1111-1111-111111111111"
	precSubY = "22222222-2222-2222-2222-222222222222"
)

// reservationPrimary builds a primary RI coverage finding (reservation-api) for a
// subscription, using the real reservation synthetic target so the precedence
// resolver derives the same sub from it as from an advisor target.
func reservationPrimary(sub string) Recommendation {
	target := ReservationRecommendationTargetID(sub, "Single", "basv2-series", "P1Y", "Last7Days")
	return Recommendation{
		Key:              RecommendationKey(KindUnderReserved, target),
		Kind:             KindUnderReserved,
		TargetResourceID: target,
		Source:           SourceReservationAPI,
	}
}

// benefitPrimary builds a primary SP coverage finding (benefit-api) for a sub. The
// target is a benefitRecommendations-shaped ARM id (the now-removed
// BenefitRecommendationTargetID builder no longer exists); ParseARMID recovers the
// sub from the /subscriptions/<sub>/ infix exactly as the real benefit target does.
func benefitPrimary(sub string) Recommendation {
	target := "/subscriptions/" + sub + "/providers/Microsoft.CostManagement/benefitRecommendations/Shared_compute-savings-plan_P3Y"
	return Recommendation{
		Key:              RecommendationKey(KindSavingsPlanContext, target),
		Kind:             KindSavingsPlanContext,
		TargetResourceID: target,
		Source:           SourceBenefitAPI,
	}
}

// estimatorPrimary builds a primary reservation-coverage finding from the per-resource
// estimator (SourceRetailEstimate, KindUnderReservedResource) on a REAL VM ARM id, so
// ParseARMID recovers the sub from the /subscriptions/<sub>/ infix. This is the
// reservation PRIMARY shape (it replaced the family-level reservation-api primary).
func estimatorPrimary(sub string) Recommendation {
	target := "/subscriptions/" + sub + "/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1"
	return Recommendation{
		Key:              RecommendationKey(KindUnderReservedResource, target),
		Kind:             KindUnderReservedResource,
		TargetResourceID: target,
		Source:           SourceRetailEstimate,
	}
}

// advisorRec builds an advisor finding for a (sub, category) with the real
// advisor synthetic target so the resolver recovers the category by re-parsing.
func advisorRec(sub, category string) Recommendation {
	target := AdvisorRecommendationTargetID(sub, category, "medium")
	return Recommendation{
		Key:              RecommendationKey(KindUnderReserved, target),
		Kind:             KindUnderReserved,
		TargetResourceID: target,
		Source:           SourceAdvisor,
	}
}

func targets(recs []Recommendation) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.TargetResourceID)
	}
	sort.Strings(out)
	return out
}

func TestResolveAdvisorPrecedence(t *testing.T) {
	t.Parallel()

	advReservationX := advisorRec(precSubX, CoverageCategoryReservation)
	advSavingsPlanX := advisorRec(precSubX, CoverageCategorySavingsPlan)

	tests := []struct {
		name    string
		primary []Recommendation
		advisor []Recommendation
		want    []Recommendation // expected emitted subset
	}{
		{
			// (1) primary present same key -> advisor suppressed.
			name:    "primary_covers_same_key_suppresses_advisor",
			primary: []Recommendation{reservationPrimary(precSubX)},
			advisor: []Recommendation{advReservationX},
			want:    nil,
		},
		{
			// (1b) the per-resource estimator (SourceRetailEstimate) is the reservation
			// PRIMARY: it maps to CoverageCategoryReservation, so it suppresses the
			// advisor RI fallback for the same sub exactly as the old reservation-api primary.
			name:    "estimator_primary_covers_reservation_suppresses_advisor",
			primary: []Recommendation{estimatorPrimary(precSubX)},
			advisor: []Recommendation{advReservationX},
			want:    nil,
		},
		{
			// (2) primary empty -> all advisor emitted (the fallback branch is live).
			name:    "no_primary_emits_all_advisor",
			primary: nil,
			advisor: []Recommendation{advReservationX, advSavingsPlanX},
			want:    []Recommendation{advReservationX, advSavingsPlanX},
		},
		{
			// (3) partial: an RI primary for sub X covers ONLY the reservation
			// category. The SP advisor for the same sub is EMITTED (uncovered
			// category); the RI advisor is SUPPRESSED. Proves (sub,category) granularity.
			name:    "primary_partial_category_granularity",
			primary: []Recommendation{reservationPrimary(precSubX)},
			advisor: []Recommendation{advSavingsPlanX, advReservationX},
			want:    []Recommendation{advSavingsPlanX},
		},
		{
			// (4) both empty -> nothing emitted.
			name:    "both_empty",
			primary: nil,
			advisor: nil,
			want:    nil,
		},
		{
			// Non-coverage primaries (orphan/graph) do NOT gate advisor.
			name: "non_coverage_primary_does_not_suppress",
			primary: []Recommendation{
				{TargetResourceID: "/subscriptions/" + precSubX + "/x", Source: SourceGraph, Kind: KindOrphan},
			},
			advisor: []Recommendation{advReservationX},
			want:    []Recommendation{advReservationX},
		},
		{
			// A benefit primary for sub X covers savings-plan only; an advisor RI
			// for the SAME sub and a different sub both stay emitted.
			name:    "benefit_primary_covers_only_savings_plan",
			primary: []Recommendation{benefitPrimary(precSubX)},
			advisor: []Recommendation{advReservationX, advisorRec(precSubY, CoverageCategorySavingsPlan)},
			want:    []Recommendation{advReservationX, advisorRec(precSubY, CoverageCategorySavingsPlan)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ResolveAdvisorPrecedence(tt.primary, tt.advisor)
			if len(got) != len(tt.want) {
				t.Fatalf("emitted %d recs, want %d (got targets %v, want %v)",
					len(got), len(tt.want), targets(got), targets(tt.want))
			}
			gotT, wantT := targets(got), targets(tt.want)
			for i := range gotT {
				if gotT[i] != wantT[i] {
					t.Errorf("emitted target[%d] = %q, want %q", i, gotT[i], wantT[i])
				}
			}
		})
	}
}

// TestResolveAdvisorPrecedence_OrderPreserved pins that the emitted subset keeps
// the advisor input order (not the sorted order the table test compares).
func TestResolveAdvisorPrecedence_OrderPreserved(t *testing.T) {
	t.Parallel()

	a := advisorRec(precSubX, CoverageCategorySavingsPlan)
	b := advisorRec(precSubY, CoverageCategoryReservation)
	got := ResolveAdvisorPrecedence(nil, []Recommendation{a, b})
	if len(got) != 2 || got[0].TargetResourceID != a.TargetResourceID || got[1].TargetResourceID != b.TargetResourceID {
		t.Fatalf("input order not preserved: %v", targets(got))
	}
}

// TestPrecedenceSubscriptionParity pins that the reservation primary target
// and the advisor target for the SAME subscription yield the SAME subscription id
// when re-parsed — the precedence key joins on it.
func TestPrecedenceSubscriptionParity(t *testing.T) {
	t.Parallel()

	resTarget := ReservationRecommendationTargetID(precSubX, "Single", "basv2-series", "P1Y", "Last7Days")
	advTarget := AdvisorRecommendationTargetID(precSubX, CoverageCategoryReservation, "medium")

	resSub := ParseARMID(resTarget).SubscriptionID
	advSub := ParseARMID(advTarget).SubscriptionID
	if resSub != advSub {
		t.Fatalf("subscription parity broken: reservation %q vs advisor %q", resSub, advSub)
	}
	if resSub != precSubX {
		t.Fatalf("derived sub %q, want %q", resSub, precSubX)
	}
}

func TestClassifyAdvisorCoverageCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		text    string
		wantCat string
		wantOK  bool
	}{
		{"savings_plan", "Consider Compute savings plan to save on your compute", CoverageCategorySavingsPlan, true},
		{"reserved_instance", "Buy reserved instances to save", CoverageCategoryReservation, true},
		{"reservation_word", "Consider a reservation for your VMs", CoverageCategoryReservation, true},
		{"rightsize_none", "rightsize your VM", "", false},
		{"savings_plan_wins_over_reservation", "Buy a savings plan instead of a reservation", CoverageCategorySavingsPlan, true},
		{"case_insensitive_sp", "CONSIDER A SAVINGS PLAN", CoverageCategorySavingsPlan, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cat, ok := ClassifyAdvisorCoverageCategory(tt.text)
			if cat != tt.wantCat || ok != tt.wantOK {
				t.Fatalf("ClassifyAdvisorCoverageCategory(%q) = (%q, %v), want (%q, %v)", tt.text, cat, ok, tt.wantCat, tt.wantOK)
			}
		})
	}
}
