package model

import (
	"encoding/json"
	"math"
	"slices"
	"testing"
)

/*
Frozen full-subsystem reconciliation estate (CI-defended).

This gate exercises the production reconciliation pipeline end to end —
ResolveMutualExclusion → ClassifyFinding → TotalSavings — over a frozen,
hand-authored set of recommendations spanning EVERY emitted finding kind, WITH
mandatory cross-kind overlaps so the resolver's mutual-exclusion is the trip-wire
(not dead weight). NO function here re-implements resolution; it all runs through
the real model.* functions.

The estate also carries the per-resource reservation kind (KindUnderReservedResource) and a
projected-vs-NetSavings reconciliation: the resolved Σ savings_amount over SURVIVING
under-reserved-resource findings is checked against the Σ of Azure's family-level
NetSavings corroboration carried in each finding's detail_json, within a ±10% band.
NetSavings is a COMPARED ORACLE ONLY — never summed into any EUR total, never
FX-converted (no FX).

EUR estate (Currency "EUR"):

  orphan                  O1   disks/orphan-1            80.00   (X1, clean orphan winner)
  orphan                  OV   disks/overlap-disk       120.00   (A, OVERLAP winner)
  disk-retier          OV   disks/overlap-disk       300.00   (B, OVERLAP loser — DROPPED)
  disk-retier                disks/v2-candidate        45.50   (Cv2)
  disk-retier              disks/rightsize-clean     60.00   (Crs, clean rightsize winner)
  under-reserved              reservation .../ur-1     200.00   (Dur, FAMILY kind)
  reservation-waste           reservation .../rw-1      33.25   (Erw)
  under-reserved-resource URC  vms/urr-clean           100.00   (URR_CLEAN, clean per-resource winner;
                                                                 corroboration NetSavings = 95.00)
  under-reserved-resource URU  vms/urr-uncorroborated   40.00   (URR_UNCORR, clean per-resource winner;
                                                                 corroboration NOT available — counts toward
                                                                 the headline total, EXCLUDED from the band)
  orphan                  URO  vms/urr-overlap           70.00   (URR_OVERLAP orphan, rank-0 WINNER)
  under-reserved-resource URO  vms/urr-overlap           50.00   (URR_OVERLAP per-resource, rank-2 — DROPPED;
                                                                 corroboration NetSavings = 55.00, never counted)

Kept by tag (azurecostmap=keep on the resource, KeptByTag true):

  orphan                  KO   disks/kept-orphan         25.00   (KEPT_ORPHAN — set aside, NOT counted)
  orphan                  KD   disks/kept-disk           90.00   (KEPT_DISK orphan — set aside, NOT counted)
  disk-retier             KD   disks/kept-disk           35.00   (KEPT_DISK re-tier — COUNTS: keep removes
                                                                 delete-type advice only, and the orphan is
                                                                 set aside BEFORE resolution, so the re-tier
                                                                 has no rank-0 rival on its target)

USD estate (Currency "USD", segregated, NEVER converted, NEVER in the EUR total):

  under-reserved              benefit .../sp-1         500.00   (Uusd, FAMILY kind)

THE OVERLAPS.
  - OV = disks/overlap-disk is emitted TWICE: orphan A=120 (rank 0) and
    disk-retier B=300 (rank 1). B is DELIBERATELY larger so the naive
    pre-resolution sum is strictly larger AND it proves the resolver picks by RANK,
    NOT by savings. After resolution ONLY orphan A=120 survives; B=300 is DROPPED.
  - URO = vms/urr-overlap is emitted TWICE: orphan 70.00 (rank 0) and
    under-reserved-resource 50.00 (rank 2). The orphan wins; the per-resource
    finding (rank 2) is DROPPED, so it contributes to NEITHER the projected sum NOR
    the NetSavings sum — proving a corroborated per-resource finding that loses
    resolution is excluded from BOTH sides of the headline-vs-band check.

Frozen EUR winners (post-resolution):

  X1(80) + A(120) + Cv2(45.50) + Crs(60) + Dur(200) + Erw(33.25)
        + URR_CLEAN(100) + URR_UNCORR(40) + URR_OVERLAP_ORPHAN(70)
        + KEPT_DISK re-tier(35)
    = 80 + 120 + 45.50 + 60 + 200 + 33.25 + 100 + 40 + 70 + 35
    = 783.75                                                       (frozenTotal)

  kept (set aside) = KEPT_ORPHAN(25) + KEPT_DISK orphan(90) = 115.00 (frozenKept)

  USD bucket  = Uusd(500.00)                                       (frozenForeignTotal)

  naive EUR (Σ of ALL EUR recs, before set-aside and resolution) =
        winners 783.75 + dropped B(300) + dropped URR_OVERLAP(50) + kept 115
    = 1248.75                                                      (naiveTotal)

  totalDropped = overlapDrop(300) + URR_OVERLAP(50) = 350.00 (totalDropped)
  naiveTotal − frozenTotal = 1248.75 − 783.75 = 465.00
    = totalDropped(350) + frozenKept(115) ✓
  (URR_UNCORR survives — it drops nothing, so totalDropped is unchanged.)

  distinct targets across the WHOLE input = 12
    (O1, OV, v2-candidate, rightsize-clean, ur-1, rw-1, urr-clean,
     urr-uncorroborated, urr-overlap, sp-1, kept-orphan, kept-disk)
  Resolution runs over the counted set (after the set-aside, before currency
  segregation), so the USD rec survives too: 15 input recs − 2 kept = 13 counted →
  11 survivors (OV collapses 2→1, URO collapses 2→1; kept-orphan has no counted
  finding, kept-disk keeps its re-tier).

The actual figures come from the production Headline function; every expected
figure above is a hand-computed literal (the expected side never calls Headline, so
a bug in Headline cannot also hide in the expectation).

Headline total vs band ("where both exist"):
  HEADLINE — frozenProjectedReservation = Σ savings_amount over ALL SURVIVING
    under-reserved-resource findings, corroborated or NOT (the estimator total the
    unified view shows):
            = URR_CLEAN(100) + URR_UNCORR(40)  [URR_OVERLAP dropped]
            = 140.00                                                (frozenProjectedReservation)

  BAND — the ±10% reconciliation compares the CORROBORATED SUBSET on BOTH sides.
  An uncorroborated finding (URR_UNCORR) is structurally absent from Azure's
  family-level NetSavings oracle, so adding its EUR to the projected side ONLY would
  make the band apples-to-oranges; it is therefore EXCLUDED from BOTH sides:
    projectedCorroborated = Σ savings_amount over surviving URRs WHERE corroboration
                            is available
            = URR_CLEAN(100)  [URR_UNCORR excluded, URR_OVERLAP dropped]
            = 100.00                                                (frozenProjectedCorroborated)
    ΣNetSavings = Σ corroboration.net_savings over those SAME corroborated survivors
            = URR_CLEAN(95)   [URR_UNCORR has no oracle, URR_OVERLAP dropped]
            = 95.00
    band = reconcileToleranceFraction × ΣNetSavings = 0.10 × 95.00 = 9.50
    |projectedCorroborated − ΣNetSavings| = |100 − 95| = 5.00 ≤ 9.50 → INSIDE ✓

  The asymmetry is the point: URR_UNCORR (40) counts toward the HEADLINE (140) but is
  excluded from BOTH sides of the BAND (100 vs 95) — proving the "where both exist"
  exclusion branch is LIVE, not dead code.
*/

const (
	frozenTotal         = 783.75
	frozenKept          = 115.00
	frozenForeignTotal  = 500.00
	naiveTotal          = 1248.75
	survivorCount       = 11
	distinctTargetCount = 12

	// Kept-by-tag targets. keptOrphanTarget carries only a kept orphan;
	// keptDiskTarget carries a kept orphan (set aside) and a re-tier (counts).
	keptOrphanTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept-orphan"
	keptDiskTarget   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept-disk"
	keptDiskRetier   = 35.00

	overlapTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/overlap-disk"
	overlapWin    = 120.00 // A — orphan, the rank-0 winner.
	overlapDrop   = 300.00 // B — disk-retier, the dropped loser.
	usdTarget     = "/subscriptions/s1/providers/microsoft.billingbenefits/benefitRecommendations/sp-1"

	// Per-resource reservation targets. urrCleanTarget carries a clean
	// KindUnderReservedResource survivor; urrOverlapTarget carries BOTH an orphan
	// (rank-0 winner) and a KindUnderReservedResource (rank-2, dropped). Both are
	// referenced by the estate builder AND the test body, so they live at package
	// scope (mirroring overlapTarget / usdTarget) to avoid duplicate string literals.
	urrCleanTarget   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/urr-clean"
	urrOverlapTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/urr-overlap"
	urrOverlapWin    = 70.00 // the orphan on urrOverlapTarget — rank-0 winner over the rank-2 per-resource finding.

	// urrUncorroboratedTarget carries a clean (no-overlap) KindUnderReservedResource
	// survivor whose corroboration.available == false. It exercises the band's "where both
	// exist" exclusion branch: its savings_amount (40) counts toward the HEADLINE total but
	// is excluded from BOTH sides of the ±10% band. Referenced by the estate builder AND
	// the test body, so it lives at package scope alongside urrCleanTarget / urrOverlapTarget.
	urrUncorroboratedTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/urr-uncorroborated"

	// totalDropped is the Σ EUR dropped by mutual-exclusion across BOTH overlaps:
	// the disk-retier B (300) on overlapTarget plus the under-reserved-resource
	// (50) on urrOverlapTarget = 350.00. naiveTotal − frozenTotal must equal it.
	totalDropped = overlapDrop + 50.00

	// reconcileToleranceFraction is the projected-vs-NetSavings divergence band for the
	// headline-vs-band reconciliation. It is NOT the float epsilon (1e-6 remains the
	// epsilon for exact frozen comparisons) — it is the allowed fractional drift between
	// the estimator's projected savings_amount and Azure's family-level NetSavings
	// oracle, which are computed differently and so never agree exactly.
	reconcileToleranceFraction = 0.10
)

// mustMarshalDetail marshals a reservationEstimateDetail to JSON for the frozen
// estate, panicking on error. Marshaling a static struct of plain scalars cannot
// fail, but the error is handled fail-loud rather than ignored with `_` (a silent
// marshal failure would corrupt a amount-bearing fixture). It is test-only.
func mustMarshalDetail(d reservationEstimateDetail) string {
	b, err := json.Marshal(d)
	if err != nil {
		panic("reconcile_gate_test: marshaling reservationEstimateDetail: " + err.Error())
	}
	return string(b)
}

// frozenReconcileEstate returns the frozen, hand-authored recommendation set the
// gate resolves. It is a fixed golden estate — every figure in the header above is
// encoded here exactly once.
func frozenReconcileEstate() []Recommendation {
	const (
		o1Target = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/orphan-1"
		v2Target = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/v2-candidate"
		rsTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/rightsize-clean"
		urTarget = "/subscriptions/s1/providers/microsoft.capacity/reservationRecommendations/ur-1"
		rwTarget = "/subscriptions/s1/providers/microsoft.capacity/reservationRecommendations/rw-1"
	)

	// Per-resource reservation detail payloads. Only corroboration.available +
	// corroboration.net_savings matter to the gate; all other detail fields stay
	// zero/empty. Built via typed struct + json.Marshal (NEVER string-edited JSON).
	urrCleanDetail := mustMarshalDetail(reservationEstimateDetail{
		Corroboration: &reservationCorroboration{
			Available:  true,
			NetSavings: 95.00, // ΣNetSavings oracle for URR_CLEAN (the surviving finding).
			Source:     SourceReservationAPI,
			Family:     "standard_dsv5",
		},
	})
	urrOverlapDetail := mustMarshalDetail(reservationEstimateDetail{
		Corroboration: &reservationCorroboration{
			Available:  true,
			NetSavings: 55.00, // present but NEVER counted: this finding is dropped by the orphan.
			Source:     SourceReservationAPI,
			Family:     "standard_esv5",
		},
	})
	// URR_UNCORR detail: corroboration present but Available == false (exercise the
	// !Available leg of the exclusion branch, NOT the Corroboration==nil leg). No
	// net_savings — there is no family-level oracle for this finding.
	urrUncorroboratedDetail := mustMarshalDetail(reservationEstimateDetail{
		Corroboration: &reservationCorroboration{
			Available: false,
		},
	})

	return []Recommendation{
		{
			Key:              RecommendationKey(KindOrphan, o1Target),
			Kind:             KindOrphan,
			TargetResourceID: o1Target,
			Savings:          80.00, // X1
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		// THE DISK OVERLAP, emitted twice on overlapTarget:
		// (a) orphan A=120 — rank 0, the winner.
		{
			Key:              RecommendationKey(KindOrphan, overlapTarget),
			Kind:             KindOrphan,
			TargetResourceID: overlapTarget,
			Savings:          overlapWin, // A = 120, SMALLER than B but rank-0 wins.
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		// (b) disk-retier B=300 — rank 1, the DROPPED loser despite the larger savings.
		{
			Key:              RecommendationKey(KindDiskRetier, overlapTarget),
			Kind:             KindDiskRetier,
			TargetResourceID: overlapTarget,
			Savings:          overlapDrop, // B = 300, larger than A — proves rank beats savings.
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		{
			Key:              RecommendationKey(KindDiskRetier, v2Target),
			Kind:             KindDiskRetier,
			TargetResourceID: v2Target,
			Savings:          45.50, // Cv2
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		{
			Key:              RecommendationKey(KindDiskRetier, rsTarget),
			Kind:             KindDiskRetier,
			TargetResourceID: rsTarget,
			Savings:          60.00, // Crs, clean rightsize winner on its own target.
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		{
			Key:              RecommendationKey(KindUnderReserved, urTarget),
			Kind:             KindUnderReserved,
			TargetResourceID: urTarget,
			Savings:          200.00, // Dur — FAMILY kind (under-reserved), distinct from the per-resource kind.
			Currency:         "EUR",
			Source:           SourceReservationAPI,
		},
		{
			Key:              RecommendationKey(KindReservationWaste, rwTarget),
			Kind:             KindReservationWaste,
			TargetResourceID: rwTarget,
			Savings:          33.25, // Erw
			Currency:         "EUR",
			Source:           SourceReservationAPI,
		},
		// URR_CLEAN — clean per-resource reservation finding on its OWN target (no
		// overlap). SURVIVES → contributes to BOTH the projected sum (100) AND the
		// NetSavings oracle sum (95).
		{
			Key:              RecommendationKey(KindUnderReservedResource, urrCleanTarget),
			Kind:             KindUnderReservedResource,
			TargetResourceID: urrCleanTarget,
			Savings:          100.00,
			Currency:         "EUR",
			Source:           SourceRetailEstimate,
			DetailJSON:       urrCleanDetail,
		},
		// URR_UNCORR — clean per-resource reservation finding on its OWN target (no
		// overlap). SURVIVES → contributes to the HEADLINE projected total (40) but, because
		// its corroboration is NOT available, is EXCLUDED from BOTH sides of the ±10% band.
		// This makes the "where both exist" exclusion branch LIVE.
		{
			Key:              RecommendationKey(KindUnderReservedResource, urrUncorroboratedTarget),
			Kind:             KindUnderReservedResource,
			TargetResourceID: urrUncorroboratedTarget,
			Savings:          40.00,
			Currency:         "EUR",
			Source:           SourceRetailEstimate,
			DetailJSON:       urrUncorroboratedDetail,
		},
		// THE PER-RESOURCE OVERLAP, emitted twice on urrOverlapTarget:
		// (a) orphan 70 — rank 0, the WINNER.
		{
			Key:              RecommendationKey(KindOrphan, urrOverlapTarget),
			Kind:             KindOrphan,
			TargetResourceID: urrOverlapTarget,
			Savings:          urrOverlapWin, // 70, rank-0 winner.
			Currency:         "EUR",
			Source:           SourceGraph,
		},
		// (b) under-reserved-resource 50 — rank 2, the DROPPED loser. Its corroboration
		// (net_savings=55) is present but must be counted in NEITHER the projected sum
		// NOR the NetSavings sum, because the finding does not survive resolution.
		{
			Key:              RecommendationKey(KindUnderReservedResource, urrOverlapTarget),
			Kind:             KindUnderReservedResource,
			TargetResourceID: urrOverlapTarget,
			Savings:          50.00,
			Currency:         "EUR",
			Source:           SourceRetailEstimate,
			DetailJSON:       urrOverlapDetail,
		},
		// KEPT_ORPHAN — azurecostmap=keep, delete-type, set aside (25 leaves the total).
		{
			Key:              RecommendationKey(KindOrphan, keptOrphanTarget),
			Kind:             KindOrphan,
			TargetResourceID: keptOrphanTarget,
			Savings:          25.00,
			Currency:         "EUR",
			Source:           SourceGraph,
			KeptByTag:        true,
		},
		// KEPT_DISK: the orphan (90, rank 0) is set aside BEFORE resolution, so the
		// re-tier (35) has no rival on the target and counts.
		{
			Key:              RecommendationKey(KindOrphan, keptDiskTarget),
			Kind:             KindOrphan,
			TargetResourceID: keptDiskTarget,
			Savings:          90.00,
			Currency:         "EUR",
			Source:           SourceGraph,
			KeptByTag:        true,
		},
		{
			Key:              RecommendationKey(KindDiskRetier, keptDiskTarget),
			Kind:             KindDiskRetier,
			TargetResourceID: keptDiskTarget,
			Savings:          keptDiskRetier,
			Currency:         "EUR",
			Source:           SourceGraph,
			KeptByTag:        true,
		},
		// USD rec: segregated, never converted, never in the EUR total. Its target does
		// NOT collide with any EUR rec.
		{
			Key:              RecommendationKey(KindUnderReserved, usdTarget),
			Kind:             KindUnderReserved,
			TargetResourceID: usdTarget,
			Savings:          500.00, // Uusd
			Currency:         "USD",
			Source:           SourceBenefitAPI,
		},
	}
}

// TestReconcileGate_FullSubsystem is the CI-defended full-subsystem reconciliation
// gate: it runs the production resolve → segregate → sum pipeline over a frozen
// multi-kind estate with two cross-kind overlaps and asserts the resolved EUR total,
// the empty kind-violation set, the rank-wins-not-savings collapse, the USD
// segregation (no FX), that summing BEFORE resolution would over-count by the dropped
// losers, AND that the projected per-resource reservation savings reconcile
// to Azure's family-level NetSavings oracle within ±10%.
func TestReconcileGate_FullSubsystem(t *testing.T) {
	all := frozenReconcileEstate()

	// Production pipeline, exactly as the serve/rollup path runs it: the headline
	// definition. The expected figures stay hand-computed literals.
	headline, err := Headline(all, testEUR)
	if err != nil {
		t.Fatalf("computing headline: %v", err)
	}
	countedRecs, foreignRecs := headline.Counted, headline.Foreign
	survivors := append(slices.Clone(countedRecs), foreignRecs...)
	countedTotal := headline.Total
	foreignTotal, err := TotalSavings(foreignRecs, USD)
	if err != nil {
		t.Fatalf("totalling USD survivors: %v", err)
	}

	// The resolved EUR total is the frozen winners' sum.
	if math.Abs(countedTotal-frozenTotal) > 1e-6 {
		t.Fatalf("countedTotal = %v, want %v (frozen EUR winners)", countedTotal, frozenTotal)
	}

	// The kept orphans are set aside (25 + 90 = 115, not counted) and the
	// kept disk's re-tier counts (35, the survivor on its target).
	var keptAmount float64
	for _, r := range headline.Kept {
		if !r.KeptByTag || r.Kind != KindOrphan {
			t.Fatalf("kept %+v, want only kept orphans", r)
		}
		keptAmount += r.Savings
	}
	if len(headline.Kept) != 2 || math.Abs(keptAmount-frozenKept) > 1e-6 {
		t.Fatalf("kept = %d findings, %v; want 2, %v", len(headline.Kept), keptAmount, frozenKept)
	}
	if _, present := findSurvivor(survivors, keptOrphanTarget); present {
		t.Fatalf("kept orphan target %q among the counted survivors, want set aside", keptOrphanTarget)
	}
	keptDisk, ok := findSurvivor(survivors, keptDiskTarget)
	if !ok || keptDisk.Kind != KindDiskRetier || math.Abs(keptDisk.Savings-keptDiskRetier) > 1e-6 {
		t.Fatalf("kept disk survivor = %+v (present %v), want its re-tier %v", keptDisk, ok, keptDiskRetier)
	}

	// --- Projected per-resource reservation savings vs NetSavings oracle ---
	//
	// The authoritative per-resource reconciliation and mutual-exclusion checks live
	// HERE, in this CI-defended domain-model gate, which runs the REAL
	// resolve→segregate→sum pipeline over the frozen estate. The Neo4j integration gate
	// (reconcile_gate_integration_test.go) is NOT run in CI (it needs a live Neo4j and
	// is gated locally only), so mirroring these assertions there would only duplicate
	// coverage behind a build tag — this domain gate is the trip-wire.

	// The check distinguishes a HEADLINE total from a ±10% BAND, and they are NOT the same set:
	//
	//   HEADLINE (frozenProjectedReservation) = Σ savings_amount over ALL surviving
	//     under-reserved-resource findings, corroborated or NOT — the estimator total the
	//     unified view shows. Survivors: URR_CLEAN(100) + URR_UNCORR(40) = 140.00.
	//     (URR_OVERLAP lost resolution to the rank-0 orphan and is dropped.)
	//
	//   BAND compares only the CORROBORATED SUBSET on BOTH sides ("where both exist"):
	//     projectedCorroborated = Σ savings_amount over survivors WHERE corroboration is
	//       available = URR_CLEAN(100) = 100.00 (frozenProjectedCorroborated);
	//     ΣNetSavings = Σ net_savings over those SAME survivors = URR_CLEAN(95) = 95.00.
	//     URR_UNCORR (corroboration NOT available) is structurally absent from Azure's
	//     family-level oracle, so it is EXCLUDED from BOTH sides — counting its EUR on the
	//     projected side only would make the band apples-to-oranges. This asymmetry (it
	//     COUNTS toward the headline, is EXCLUDED from the band) is what makes the
	//     "where both exist" exclusion branch LIVE rather than dead code.
	const (
		frozenProjectedReservation  = 140.00 // headline: URR_CLEAN(100) + URR_UNCORR(40).
		frozenProjectedCorroborated = 100.00 // band projected side: URR_CLEAN(100) only.
	)

	// Single pass over the surviving per-resource findings, parsing each survivor's
	// DetailJSON exactly once via typed-struct json.Unmarshal (NEVER string parsing):
	//   - projectedReservationSavings (HEADLINE): every surviving URR, corroborated or not.
	//   - projectedCorroborated + sumNetSavings (BAND): only survivors WHERE corroboration is
	//     available; the else-branch (Corroboration==nil || !Available) skips — this is the
	//     now-LIVE exclusion branch exercised by URR_UNCORR. NetSavings is a cross-check
	//     oracle ONLY — never summed into any EUR total nor FX-converted.
	// Plain float accumulates are correct here: a handful of survivors, exact frozen amount
	// figures compared with the 1e-6 epsilon below.
	var (
		projectedReservationSavings float64
		projectedCorroborated       float64
		sumNetSavings               float64
	)
	for _, r := range survivors {
		if r.Kind != KindUnderReservedResource {
			continue
		}
		projectedReservationSavings += r.Savings // headline: ALL surviving URRs.

		var detail reservationEstimateDetail
		if err := json.Unmarshal([]byte(r.DetailJSON), &detail); err != nil {
			t.Fatalf("unmarshaling reservation estimate detail for surviving %q: %v", r.TargetResourceID, err)
		}
		if detail.Corroboration == nil || !detail.Corroboration.Available {
			continue // not corroborated — excluded from BOTH band sides ("where both exist").
		}
		projectedCorroborated += r.Savings
		sumNetSavings += detail.Corroboration.NetSavings
	}

	// HEADLINE: Σ savings_amount over ALL surviving URRs = 140.00.
	if math.Abs(projectedReservationSavings-frozenProjectedReservation) > 1e-6 {
		t.Fatalf("headline projected under-reserved-resource savings = %v, want %v "+
			"(Σ savings_amount over ALL SURVIVING per-resource findings = URR_CLEAN 100 + URR_UNCORR 40; URR_OVERLAP dropped)",
			projectedReservationSavings, frozenProjectedReservation)
	}
	// BAND projected side: Σ savings_amount over the CORROBORATED subset = 100.00.
	if math.Abs(projectedCorroborated-frozenProjectedCorroborated) > 1e-6 {
		t.Fatalf("corroborated projected savings = %v, want %v "+
			"(Σ savings_amount over surviving URRs WHERE corroboration available = URR_CLEAN 100; URR_UNCORR excluded, URR_OVERLAP dropped)",
			projectedCorroborated, frozenProjectedCorroborated)
	}
	if sumNetSavings == 0 {
		t.Fatalf("ΣNetSavings == 0: expected at least one corroborated surviving per-resource finding " +
			"(URR_CLEAN net_savings = 95.00); the reconciliation band is undefined without an oracle")
	}

	// BAND: the CORROBORATED projected subset must land within ±10% of the NetSavings
	// oracle over that SAME subset. The band is written as a MULTIPLY (fraction × ΣNetSavings),
	// NEVER a divide. |100 − 95| = 5.00 ≤ 0.10 × 95.00 = 9.50 → INSIDE. URR_UNCORR is on
	// NEITHER side of this comparison.
	band := reconcileToleranceFraction * sumNetSavings
	if math.Abs(projectedCorroborated-sumNetSavings) > band {
		t.Fatalf("corroborated projected per-resource reservation savings %v diverge from NetSavings oracle %v by %v, "+
			"exceeding the ±%.0f%% band (%v = %.2f × %v)",
			projectedCorroborated, sumNetSavings,
			math.Abs(projectedCorroborated-sumNetSavings),
			reconcileToleranceFraction*100, band, reconcileToleranceFraction, sumNetSavings)
	}

	// Mutual exclusion: after resolution NO target carries more than one kind. With the two
	// overlaps (disk OV, per-resource URO) this is non-vacuous.
	if viol := KindViolations(survivors); len(viol) != 0 {
		t.Fatalf("kind violations after resolution = %v, want none", viol)
	}
	// The disk overlap collapsed to the ORPHAN (rank 0), carrying A=120 — NOT the
	// disk-retier B=300. This proves priority-by-rank, not priority-by-savings.
	overlapSurvivor, ok := findSurvivor(survivors, overlapTarget)
	if !ok {
		t.Fatalf("overlap target %q absent from survivors", overlapTarget)
	}
	if overlapSurvivor.Kind != KindOrphan {
		t.Fatalf("overlap survivor kind = %q, want %q (orphan rank 0 wins over disk-retier)", overlapSurvivor.Kind, KindOrphan)
	}
	if math.Abs(overlapSurvivor.Savings-overlapWin) > 1e-6 {
		t.Fatalf("overlap survivor savings = %v, want %v (orphan A, NOT rightsize B=%v)", overlapSurvivor.Savings, overlapWin, overlapDrop)
	}

	// The per-resource overlap collapsed to the ORPHAN (rank 0, 70.00)
	// — NOT the under-reserved-resource (rank 2, 50.00). This proves the rank-2
	// per-resource finding was dropped, so it contributes to neither the projected sum
	// nor the NetSavings oracle above.
	uroSurvivor, ok := findSurvivor(survivors, urrOverlapTarget)
	if !ok {
		t.Fatalf("per-resource overlap target %q absent from survivors", urrOverlapTarget)
	}
	if uroSurvivor.Kind != KindOrphan {
		t.Fatalf("per-resource overlap survivor kind = %q, want %q "+
			"(orphan rank 0 wins over under-reserved-resource rank 2)", uroSurvivor.Kind, KindOrphan)
	}
	if math.Abs(uroSurvivor.Savings-urrOverlapWin) > 1e-6 {
		t.Fatalf("per-resource overlap survivor savings = %v, want %v "+
			"(orphan winner, NOT the dropped under-reserved-resource 50.00)", uroSurvivor.Savings, urrOverlapWin)
	}

	// Survivor identity: assert the URR_CLEAN survivor EXACTLY — not merely "some
	// per-resource finding summing to 100 survives". findSurvivor returns the FIRST rec on
	// urrCleanTarget (there is exactly one), which MUST be the per-resource reservation
	// kind carrying savings_amount = 100.00.
	urrCleanSurvivor, ok := findSurvivor(survivors, urrCleanTarget)
	if !ok {
		t.Fatalf("clean per-resource target %q absent from survivors", urrCleanTarget)
	}
	if urrCleanSurvivor.Kind != KindUnderReservedResource {
		t.Fatalf("clean per-resource survivor kind = %q, want %q", urrCleanSurvivor.Kind, KindUnderReservedResource)
	}
	if math.Abs(urrCleanSurvivor.Savings-100.00) > 1e-6 {
		t.Fatalf("clean per-resource survivor savings = %v, want %v (URR_CLEAN)", urrCleanSurvivor.Savings, 100.00)
	}

	// Kind absence: prove the rank-2 under-reserved-resource on
	// urrOverlapTarget was DROPPED. findSurvivor returns the FIRST match by target only, and
	// urrOverlapTarget still has a surviving ORPHAN, so findSurvivor cannot prove that NO
	// under-reserved-resource survives on that target. An EXPLICIT loop is required: NO
	// survivor may be both on urrOverlapTarget AND of the per-resource reservation kind.
	for _, r := range survivors {
		if r.TargetResourceID == urrOverlapTarget && r.Kind == KindUnderReservedResource {
			t.Fatalf("under-reserved-resource on overlap target %q survived (savings %v), "+
				"want DROPPED by the rank-0 orphan", urrOverlapTarget, r.Savings)
		}
	}

	// Currency, no FX: the USD bucket is the frozen USD total, the USD target is
	// absent from the EUR bucket, and the two overlaps each collapse 2→1 — so 15 input
	// recs, 2 of them kept, yield 11 survivors over 12 distinct targets.
	if math.Abs(foreignTotal-frozenForeignTotal) > 1e-6 {
		t.Fatalf("foreignTotal = %v, want %v (no conversion into EUR)", foreignTotal, frozenForeignTotal)
	}
	if _, present := findSurvivor(countedRecs, usdTarget); present {
		t.Fatalf("USD target %q present among EUR survivors, want segregated out", usdTarget)
	}
	if len(survivors) != survivorCount {
		t.Fatalf("survivor count = %d, want %d (two overlaps each collapse 2→1, the kept orphans set aside)", len(survivors), survivorCount)
	}
	targets := make(map[string]bool)
	for _, r := range all {
		targets[r.TargetResourceID] = true
	}
	if len(targets) != distinctTargetCount {
		t.Fatalf("distinct input targets = %d, want %d", len(targets), distinctTargetCount)
	}

	// Resolve-before-sum proof: summing the EUR slice of the FULL input — BEFORE
	// resolution, so it still carries BOTH disk-overlap losers (orphan A + rightsize B)
	// AND the per-resource-overlap loser (orphan + under-reserved-resource) — over-counts.
	// naive would be 1248.75 and fail the frozen-total check; the headline is 783.75. The difference is
	// exactly the two dropped losers, B(300) + URR_OVERLAP(50) = 350, plus the kept
	// orphans set aside, 25 + 90 = 115 (URR_UNCORR survives, so it drops nothing).
	var estateAll []Recommendation
	for _, r := range all {
		if r.Currency == string(testEUR) {
			estateAll = append(estateAll, r)
		}
	}
	naiveAmount, err := TotalSavings(estateAll, testEUR)
	if err != nil {
		t.Fatalf("totalling pre-resolution EUR: %v", err)
	}
	if math.Abs(naiveAmount-naiveTotal) > 1e-6 {
		t.Fatalf("naiveAmount = %v, want %v (winners + dropped B + dropped URR_OVERLAP)", naiveAmount, naiveTotal)
	}
	if !(countedTotal < naiveAmount) {
		t.Fatalf("countedTotal (%v) not strictly < naiveAmount (%v); resolution must shrink the sum", countedTotal, naiveAmount)
	}
	if math.Abs((naiveAmount-countedTotal)-(totalDropped+frozenKept)) > 1e-6 {
		t.Fatalf("naiveAmount − countedTotal = %v, want %v (the dropped losers: disk-retier B %v + under-reserved-resource %v; plus the kept %v)",
			naiveAmount-countedTotal, totalDropped+frozenKept, overlapDrop, totalDropped-overlapDrop, frozenKept)
	}

	// Non-vacuous coverage: every other emitted kind AND the per-resource reservation kind is
	// represented among the survivors (URR_CLEAN keeps KindUnderReservedResource live).
	assertKindPresent(t, survivors, KindOrphan)
	assertKindPresent(t, survivors, KindDiskRetier)
	assertKindPresent(t, survivors, KindDiskRetier)
	assertKindPresent(t, survivors, KindUnderReserved)
	assertKindPresent(t, survivors, KindReservationWaste)
	assertKindPresent(t, survivors, KindUnderReservedResource)
}

// findSurvivor returns the recommendation in recs whose TargetResourceID matches
// target, and whether one was found.
func findSurvivor(recs []Recommendation, target string) (Recommendation, bool) {
	for _, r := range recs {
		if r.TargetResourceID == target {
			return r, true
		}
	}
	return Recommendation{}, false
}

// assertKindPresent fails the test if no recommendation of kind appears in recs.
func assertKindPresent(t *testing.T, recs []Recommendation, kind string) {
	t.Helper()
	for _, r := range recs {
		if r.Kind == kind {
			return
		}
	}
	t.Fatalf("kind %q absent from survivors, want represented", kind)
}
