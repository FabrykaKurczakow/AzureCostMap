package model

import (
	"encoding/json"
	"math"
	"testing"
)

// TestReservationEstimateRecommendation_WorkedExample drives a worked D4s_v5 example
// and asserts the savings math + detail_json (including the type + arm_sku_name
// fields), for a VM and a VMSS that share the same SKU/rates — proving the math and detail
// are byte-for-byte identical across the two reservable types. Worked numbers (cost=100,
// ondemandHourlyUSD=0.23, reservedAnnualUSD=1243):
//
//	ondemandAnnualUSD = 0.23 × 8760     = 2014.80
//	fraction          = 1 − 1243/2014.80 = 0.38306531665674015
//	savings_amount       = 100 × fraction   = 38.306531665674015
func TestReservationEstimateRecommendation_WorkedExample(t *testing.T) {
	// fraction = 1 − 1243/2014.80 = 0.38306531665674015 (full-precision); Savings is
	// 100 × fraction = 38.306531665674015, rounded to micros by model.Money → 38.306532.
	const wantFraction = 0.38306531665674015
	const wantSavings = 38.306532

	cases := []struct {
		name    string
		cand    ReservationEstimateCandidate
		wantSKU string
	}{
		{
			name: "vm",
			cand: ReservationEstimateCandidate{
				ResourceID:   "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1",
				Type:         "microsoft.compute/virtualmachines",
				Region:       "polandcentral",
				ARMSKUName:   "Standard_D4s_v5",
				Cost:         100.00,
				CostCurrency: "EUR",
			},
			wantSKU: "Standard_D4s_v5",
		},
		{
			// A VMSS reaches the recommendation with its armSkuName already RESOLVED onto
			// ARMSKUName by the service; the VM numbers stay identical.
			name: "vmss",
			cand: ReservationEstimateCandidate{
				ResourceID:   "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachinescalesets/vmss1",
				Type:         "microsoft.compute/virtualmachinescalesets",
				Region:       "polandcentral",
				ARMSKUName:   "Standard_D4s_v5",
				Cost:         100.00,
				CostCurrency: "EUR",
			},
			wantSKU: "Standard_D4s_v5",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.cand
			rec, ok, err := ReservationEstimateRecommendation(c, 0.23, 1243.0, "2026-05", "run-1")
			if err != nil {
				t.Fatalf("ReservationEstimateRecommendation: %v", err)
			}
			if !ok {
				t.Fatal("ok = false, want true (a positive saving is warranted)")
			}

			if math.Abs(rec.Savings-wantSavings) > 1e-9 {
				t.Errorf("Savings = %v, want %v (micro-rounded)", rec.Savings, wantSavings)
			}
			if rec.Kind != KindUnderReservedResource {
				t.Errorf("Kind = %q, want %q", rec.Kind, KindUnderReservedResource)
			}
			if rec.TargetResourceID != c.ResourceID {
				t.Errorf("TargetResourceID = %q, want the real resource id %q", rec.TargetResourceID, c.ResourceID)
			}
			if rec.Source != SourceRetailEstimate {
				t.Errorf("Source = %q, want %q", rec.Source, SourceRetailEstimate)
			}
			if rec.Currency != "EUR" {
				t.Errorf("Currency = %q, want EUR", rec.Currency)
			}
			if rec.Lookback != "2026-05" || rec.AsOfRun != "run-1" {
				t.Errorf("lookback/run = %q/%q, want 2026-05/run-1", rec.Lookback, rec.AsOfRun)
			}
			if rec.Key != RecommendationKey(KindUnderReservedResource, c.ResourceID) {
				t.Errorf("Key = %q, want sha1(kind|target)", rec.Key)
			}
			if rec.Status != "" {
				t.Errorf("Status = %q, want empty (writer defaults to open)", rec.Status)
			}

			var detail reservationEstimateDetail
			if err := json.Unmarshal([]byte(rec.DetailJSON), &detail); err != nil {
				t.Fatalf("unmarshaling detail_json: %v", err)
			}
			if detail.SKU != tc.wantSKU || detail.Region != "polandcentral" {
				t.Errorf("detail sku/region = %q/%q, want %s/polandcentral", detail.SKU, detail.Region, tc.wantSKU)
			}
			if detail.Type != c.Type {
				t.Errorf("detail type = %q, want %q", detail.Type, c.Type)
			}
			if detail.ARMSKUName != tc.wantSKU {
				t.Errorf("detail arm_sku_name = %q, want %q", detail.ARMSKUName, tc.wantSKU)
			}
			if detail.Term != "1 Year" {
				t.Errorf("detail term = %q, want \"1 Year\"", detail.Term)
			}
			if detail.OndemandHourlyUSD != 0.23 || detail.ReservedAnnualUSD != 1243.0 {
				t.Errorf("detail rates = %v/%v, want 0.23/1243", detail.OndemandHourlyUSD, detail.ReservedAnnualUSD)
			}
			if math.Abs(detail.Fraction-wantFraction) > 1e-9 {
				t.Errorf("detail fraction = %v, want %v", detail.Fraction, wantFraction)
			}
			if detail.OndemandCost != 100.00 {
				t.Errorf("detail ondemand_cost_amount = %v, want 100", detail.OndemandCost)
			}
			if !detail.OSAgnosticBase {
				t.Error("detail os_agnostic_baseline = false, want true")
			}
		})
	}
}

// TestReservationEstimateRecommendationDisk_WorkedExample drives the worked P30/P40 LRS disk
// examples and asserts the savings math + detail_json. The CRITICAL assertion is that the
// fraction is ~0.05 (MONTHLY ×12 annualization) and NOT ~0.999 (the ×8760 hourly bug): a ×8760
// annualization of a monthly rate is a 730× error that would fake a ~100% saving. It also proves
// the reservation retailPrice is recorded AS-IS (1695.0, NOT ×12=20340).
func TestReservationEstimateRecommendationDisk_WorkedExample(t *testing.T) {
	cases := []struct {
		name               string
		tier               string
		ondemandMonthlyUSD float64
		reservedAnnualUSD  float64
	}{
		// P30: fraction = 1 − 1695/(148.68×12) = 0.0499730965832661 (~5%).
		{name: "p30", tier: "P30", ondemandMonthlyUSD: 148.68, reservedAnnualUSD: 1695.0},
		// P40: fraction = 1 − 3248/(284.9371×12) = 0.050082749257058246 (~5%).
		{name: "p40", tier: "P40", ondemandMonthlyUSD: 284.9371, reservedAnnualUSD: 3248.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Compute the expected fraction in Go (×12 monthly), NOT a hard-coded constant, so the
			// test asserts the formula. A ×8760 (hourly) annualization would give fraction≈0.999 —
			// this test locks the ×12 monthly factor.
			wantFraction := 1 - tc.reservedAnnualUSD/(tc.ondemandMonthlyUSD*12)
			wantSavings := NewMoney(200.0*wantFraction, testEUR).Amount()

			c := ReservationEstimateCandidate{
				ResourceID:      "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1",
				Type:            "microsoft.compute/disks",
				Region:          "westeurope",
				DiskTier:        tc.tier,
				DiskStorageType: "LRS",
				Cost:            200.00,
				CostCurrency:    "EUR",
			}

			rec, ok, err := ReservationEstimateRecommendationDisk(c, tc.ondemandMonthlyUSD, tc.reservedAnnualUSD, "2026-05", "run-1")
			if err != nil {
				t.Fatalf("ReservationEstimateRecommendationDisk: %v", err)
			}
			if !ok {
				t.Fatal("ok = false, want true (a positive saving is warranted)")
			}

			// CRITICAL: ~0.05, NOT ~0.999 (the ×8760 bug).
			if wantFraction < 0.04 || wantFraction > 0.06 {
				t.Fatalf("computed fraction = %v, want ~0.05 — the worked example is off (a ×8760 bug gives ~0.999)", wantFraction)
			}
			if math.Abs(rec.Savings-wantSavings) > 1e-9 {
				t.Errorf("Savings = %v, want %v (micro-rounded, MONTHLY ×12)", rec.Savings, wantSavings)
			}
			if rec.Kind != KindUnderReservedResource {
				t.Errorf("Kind = %q, want %q", rec.Kind, KindUnderReservedResource)
			}
			if rec.Source != SourceRetailEstimate {
				t.Errorf("Source = %q, want %q", rec.Source, SourceRetailEstimate)
			}
			if rec.TargetResourceID != c.ResourceID {
				t.Errorf("TargetResourceID = %q, want %q", rec.TargetResourceID, c.ResourceID)
			}
			if rec.Key != RecommendationKey(KindUnderReservedResource, c.ResourceID) {
				t.Errorf("Key = %q, want sha1(kind|target)", rec.Key)
			}

			var detail reservationEstimateDetail
			if err := json.Unmarshal([]byte(rec.DetailJSON), &detail); err != nil {
				t.Fatalf("unmarshaling detail_json: %v", err)
			}
			if detail.DiskTier != tc.tier {
				t.Errorf("detail disk_tier = %q, want %q", detail.DiskTier, tc.tier)
			}
			// SKU must NOT be overloaded with the tier for disks: the tier lives in DiskTier,
			// SKU is reserved for an ARM sku name (as the VM/DB builders set it).
			if detail.SKU != "" {
				t.Errorf("detail sku = %q, want empty (tier belongs in disk_tier, not sku)", detail.SKU)
			}
			if detail.StorageType != "LRS" {
				t.Errorf("detail storage_type = %q, want LRS", detail.StorageType)
			}
			if detail.Term != "1 Year" {
				t.Errorf("detail term = %q, want \"1 Year\"", detail.Term)
			}
			if detail.ReservedAnnualUSD != tc.reservedAnnualUSD {
				t.Errorf("detail reserved_annual_usd = %v, want %v (AS-IS, NOT ×12)", detail.ReservedAnnualUSD, tc.reservedAnnualUSD)
			}
			if detail.OndemandMonthlyUSD != tc.ondemandMonthlyUSD {
				t.Errorf("detail ondemand_monthly_usd = %v, want %v", detail.OndemandMonthlyUSD, tc.ondemandMonthlyUSD)
			}
			if math.Abs(detail.Fraction-wantFraction) > 1e-9 {
				t.Errorf("detail fraction = %v, want %v (~0.05)", detail.Fraction, wantFraction)
			}
			if detail.OndemandCost != 200.00 {
				t.Errorf("detail ondemand_cost_amount = %v, want 200", detail.OndemandCost)
			}
			// os_agnostic_baseline is the VM-only flag; the disk path never sets it.
			if detail.OSAgnosticBase {
				t.Error("detail os_agnostic_baseline = true, want false for the disk path")
			}
			// The disk monthly rate must NOT leak into the hourly field.
			if detail.OndemandHourlyUSD != 0 {
				t.Errorf("detail ondemand_hourly_usd = %v, want 0 (a disk uses ondemand_monthly_usd)", detail.OndemandHourlyUSD)
			}
		})
	}
}

// reservationEstimateSentinel is the fixed Savings a corroboration-fold fixture carries
// in (the micro-rounded worked-example saving). The fold is a cross-check at a different
// granularity and MUST NEVER touch it — every subtest asserts it is unchanged afterward.
const reservationEstimateSentinel = 38.306532

// estimatorRecForTarget builds an under-reserved-resource estimator Recommendation for the
// given target and Savings, marshaling a plausible reservationEstimateDetail (with a nil
// Corroboration) into DetailJSON — exactly the shape FoldReservationCorroboration consumes.
func estimatorRecForTarget(t *testing.T, target string, savings float64) Recommendation {
	t.Helper()
	detail, err := json.Marshal(reservationEstimateDetail{
		SKU:               "Standard_D4s_v5",
		Type:              "microsoft.compute/virtualmachines",
		ARMSKUName:        "Standard_D4s_v5",
		Region:            "polandcentral",
		Term:              reservationTerm1Year,
		OndemandHourlyUSD: 0.23,
		ReservedAnnualUSD: 1243.0,
		Fraction:          0.38306531665674015,
		OndemandCost:      100.00,
		OSAgnosticBase:    true,
	})
	if err != nil {
		t.Fatalf("marshaling estimator detail for %s: %v", target, err)
	}
	return Recommendation{
		Key:              RecommendationKey(KindUnderReservedResource, target),
		Kind:             KindUnderReservedResource,
		TargetResourceID: target,
		Savings:          savings,
		Currency:         "EUR",
		Source:           SourceRetailEstimate,
		DetailJSON:       string(detail),
	}
}

// corroborationOf unmarshals a returned rec's DetailJSON and returns the attached
// corroboration (failing the test if it is absent).
func corroborationOf(t *testing.T, rec Recommendation) reservationCorroboration {
	t.Helper()
	var detail reservationEstimateDetail
	if err := json.Unmarshal([]byte(rec.DetailJSON), &detail); err != nil {
		t.Fatalf("unmarshaling corroborated detail: %v", err)
	}
	if detail.Corroboration == nil {
		t.Fatalf("detail.corroboration is nil, want an attached corroboration")
	}
	return *detail.Corroboration
}

// TestFoldReservationCorroboration exercises FoldReservationCorroboration: the (subscription,
// ISF-family) join that attaches Azure's family-level reservation NetSavings /
// RecommendedQuantityNormalized to each per-resource finding as a cross-check, never touching
// Savings. ParseARMID lowercases the whole id, so the join fires only when the row's
// PropertySubscriptionID (lowercased) equals the lowercase sub — fixtures set it to "s1".
func TestFoldReservationCorroboration(t *testing.T) {
	const target = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"

	t.Run("vm_in_family_F_gets_F", func(t *testing.T) {
		rec := estimatorRecForTarget(t, target, reservationEstimateSentinel)
		rows := []ReservationRecommendationRow{
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", NetSavings: 123.45, RecommendedQuantityNormalized: 2.5},
		}
		family := map[string]string{target: "F"}

		out, err := FoldReservationCorroboration([]Recommendation{rec}, rows, family)
		if err != nil {
			t.Fatalf("FoldReservationCorroboration: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}
		corr := corroborationOf(t, out[0])
		if !corr.Available {
			t.Error("corroboration available = false, want true")
		}
		if corr.NetSavings != 123.45 {
			t.Errorf("net_savings = %v, want 123.45", corr.NetSavings)
		}
		if corr.RecommendedQuantityNormalized != 2.5 {
			t.Errorf("recommended_quantity_normalized = %v, want 2.5", corr.RecommendedQuantityNormalized)
		}
		if corr.Source != SourceReservationAPI {
			t.Errorf("source = %q, want %q", corr.Source, SourceReservationAPI)
		}
		if corr.Family != "F" {
			t.Errorf("family = %q, want \"F\"", corr.Family)
		}
		if out[0].Savings != reservationEstimateSentinel {
			t.Errorf("Savings = %v, want unchanged %v", out[0].Savings, reservationEstimateSentinel)
		}
	})

	t.Run("vm_no_family_edge_available_false", func(t *testing.T) {
		rec := estimatorRecForTarget(t, target, reservationEstimateSentinel)
		rows := []ReservationRecommendationRow{
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", NetSavings: 123.45, RecommendedQuantityNormalized: 2.5},
		}

		out, err := FoldReservationCorroboration([]Recommendation{rec}, rows, map[string]string{})
		if err != nil {
			t.Fatalf("FoldReservationCorroboration: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}
		corr := corroborationOf(t, out[0])
		if corr.Available {
			t.Error("corroboration available = true, want false (no family edge)")
		}

		// omitempty proof: only `available:false` serializes — the numeric/string fields
		// MUST be absent from the corroboration object in the raw JSON.
		var raw struct {
			Corroboration map[string]any `json:"corroboration"`
		}
		if err := json.Unmarshal([]byte(out[0].DetailJSON), &raw); err != nil {
			t.Fatalf("unmarshaling raw detail: %v", err)
		}
		for _, key := range []string{"net_savings", "recommended_quantity_normalized", "source", "family"} {
			if _, present := raw.Corroboration[key]; present {
				t.Errorf("corroboration key %q present, want absent (omitempty)", key)
			}
		}
		if avail, ok := raw.Corroboration["available"]; !ok || avail != false {
			t.Errorf("corroboration available = %v (present=%v), want false present", avail, ok)
		}
		if out[0].Savings != reservationEstimateSentinel {
			t.Errorf("Savings = %v, want unchanged %v", out[0].Savings, reservationEstimateSentinel)
		}
	})

	t.Run("two_vms_in_F_both_get_F", func(t *testing.T) {
		const target2 = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm2"
		rec1 := estimatorRecForTarget(t, target, reservationEstimateSentinel)
		rec2 := estimatorRecForTarget(t, target2, reservationEstimateSentinel)
		rows := []ReservationRecommendationRow{
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", NetSavings: 200, RecommendedQuantityNormalized: 4},
		}
		family := map[string]string{target: "F", target2: "F"}

		out, err := FoldReservationCorroboration([]Recommendation{rec1, rec2}, rows, family)
		if err != nil {
			t.Fatalf("FoldReservationCorroboration: %v", err)
		}
		if len(out) != 2 {
			t.Fatalf("len(out) = %d, want 2", len(out))
		}
		// The verbatim family number is recorded on EACH member — never split/prorated.
		for i, rec := range out {
			corr := corroborationOf(t, rec)
			if !corr.Available {
				t.Errorf("rec[%d] available = false, want true", i)
			}
			if corr.NetSavings != 200 {
				t.Errorf("rec[%d] net_savings = %v, want 200 verbatim", i, corr.NetSavings)
			}
			if corr.RecommendedQuantityNormalized != 4 {
				t.Errorf("rec[%d] recommended_quantity_normalized = %v, want 4 verbatim", i, corr.RecommendedQuantityNormalized)
			}
			if corr.Family != "F" {
				t.Errorf("rec[%d] family = %q, want \"F\"", i, corr.Family)
			}
			if rec.Savings != reservationEstimateSentinel {
				t.Errorf("rec[%d] Savings = %v, want unchanged %v", i, rec.Savings, reservationEstimateSentinel)
			}
		}
	})

	t.Run("family_present_but_no_matching_row_available_false", func(t *testing.T) {
		rec := estimatorRecForTarget(t, target, reservationEstimateSentinel)
		// Row's family "F" does not match the finding's family "G" — no corroboration.
		rows := []ReservationRecommendationRow{
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", NetSavings: 123.45, RecommendedQuantityNormalized: 2.5},
		}
		family := map[string]string{target: "G"}

		out, err := FoldReservationCorroboration([]Recommendation{rec}, rows, family)
		if err != nil {
			t.Fatalf("FoldReservationCorroboration: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}
		corr := corroborationOf(t, out[0])
		if corr.Available {
			t.Error("corroboration available = true, want false (no matching row)")
		}
		if out[0].Savings != reservationEstimateSentinel {
			t.Errorf("Savings = %v, want unchanged %v", out[0].Savings, reservationEstimateSentinel)
		}
	})

	t.Run("tie_break_picks_max_rqn_then_netsavings_then_sku", func(t *testing.T) {
		rec := estimatorRecForTarget(t, target, reservationEstimateSentinel)
		// rowA has the larger NetSavings but a smaller RQN; rowB wins on RQN (the primary
		// key of the total order), so its (smaller) NetSavings is the one recorded.
		rows := []ReservationRecommendationRow{
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", RecommendedQuantityNormalized: 1, NetSavings: 500, SKU: "Standard_D2"},
			{PropertySubscriptionID: "s1", InstanceFlexibilityGroup: "F", RecommendedQuantityNormalized: 3, NetSavings: 100, SKU: "Standard_D8"},
		}
		family := map[string]string{target: "F"}

		out, err := FoldReservationCorroboration([]Recommendation{rec}, rows, family)
		if err != nil {
			t.Fatalf("FoldReservationCorroboration: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}
		corr := corroborationOf(t, out[0])
		if !corr.Available {
			t.Error("corroboration available = false, want true")
		}
		if corr.RecommendedQuantityNormalized != 3 {
			t.Errorf("recommended_quantity_normalized = %v, want 3 (max RQN wins)", corr.RecommendedQuantityNormalized)
		}
		if corr.NetSavings != 100 {
			t.Errorf("net_savings = %v, want 100 (rowB's, the max-RQN pick)", corr.NetSavings)
		}
	})
}

// TestReservationEstimateRecommendation_NoFinding proves the skip paths produce no finding:
// a non-positive fraction (reserved >= on-demand annual) and a zero on-demand annual.
func TestReservationEstimateRecommendation_NoFinding(t *testing.T) {
	c := ReservationEstimateCandidate{
		ResourceID: "/subscriptions/s1/.../vm1",
		Type:       "microsoft.compute/virtualmachines",
		Region:     "polandcentral",
		ARMSKUName: "Standard_D4s_v5",
		Cost:       100.00,
	}

	cases := []struct {
		name              string
		ondemandHourlyUSD float64
		reservedAnnualUSD float64
	}{
		{
			// reserved ≈ ondemand annual → fraction is 0 (or a vanishing positive float ULP
			// artifact) → savings rounds to 0.00 → no finding (a 0 saving is noise).
			name:              "fraction_zero",
			ondemandHourlyUSD: 0.23,
			reservedAnnualUSD: 0.23 * hoursPerYear,
		},
		{
			// reserved > ondemand annual → fraction < 0 → no finding (not a saving).
			name:              "fraction_negative",
			ondemandHourlyUSD: 0.23,
			reservedAnnualUSD: 0.23*hoursPerYear + 1,
		},
		{
			// zero on-demand hourly → zero annual → division-by-zero guard → no finding.
			name:              "zero_ondemand_annual",
			ondemandHourlyUSD: 0,
			reservedAnnualUSD: 1243.0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, ok, err := ReservationEstimateRecommendation(c, tc.ondemandHourlyUSD, tc.reservedAnnualUSD, "2026-05", "run-1")
			if err != nil {
				t.Fatalf("ReservationEstimateRecommendation: %v", err)
			}
			if ok {
				t.Fatalf("ok = true, want false (no finding); rec = %+v", rec)
			}
		})
	}
}
