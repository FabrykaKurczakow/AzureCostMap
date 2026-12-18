package model

import "strings"

// ResolveAdvisorPrecedence applies the advisor precedence lattice:
// Azure Advisor is the FALLBACK coverage signal, suppressed wherever a PRIMARY
// (reservation-api or benefit-api) finding already covers the same
// (subscription, coverage-category) pair, and emitted wherever the primary is
// silent. It returns the SUBSET of advisor to emit, preserving input order.
//
// The precedence key is (subscription_id, coverage_category):
//
//   - subscription_id is ParseARMID(rec.TargetResourceID).SubscriptionID for BOTH
//     primary and advisor recs (the reservation/benefit synthetic targets and the
//     advisor synthetic target all carry /subscriptions/<sub>/..., so the same sub
//     yields the same key — see the parity test).
//   - coverage_category for a PRIMARY rec comes from rec.Source:
//     SourceReservationAPI -> CoverageCategoryReservation,
//     SourceBenefitAPI -> CoverageCategorySavingsPlan. Any other source is NOT a
//     coverage primary (orphan/graph/etc.) and is SKIPPED — its key never enters P.
//   - coverage_category for an ADVISOR rec is recovered by re-parsing the category
//     encoded into its synthetic target path (see advisorCategoryFromTarget).
//
// Design choice — encode-in-path-and-reparse: the category is written into the
// advisor target id by AdvisorRecommendationTargetID and recovered here, so the
// resolver needs only []Recommendation (the pinned contract), not a side channel.
//
// Rejected alt: key=subscription_id alone over-suppresses (a single VM-RI primary
// would hide an unrelated SP advisor rec for the same sub); (sub,category) is the
// minimal correct granularity.
func ResolveAdvisorPrecedence(primary, advisor []Recommendation) []Recommendation {
	// P = set of (sub, category) keys covered by a primary coverage finding.
	covered := make(map[string]struct{}, len(primary))
	for _, rec := range primary {
		category, ok := primaryCoverageCategory(rec.Source)
		if !ok {
			continue // not a coverage primary (e.g. orphan/graph) — do not gate.
		}
		sub := ParseARMID(rec.TargetResourceID).SubscriptionID
		covered[precedenceKey(sub, category)] = struct{}{}
	}

	emitted := make([]Recommendation, 0, len(advisor))
	for _, rec := range advisor {
		sub := ParseARMID(rec.TargetResourceID).SubscriptionID
		category := advisorCategoryFromTarget(rec.TargetResourceID)
		if category == "" {
			// Unreachable given upstream classify-and-skip (the adapter only emits
			// rows it could classify, and the producer always encodes the category
			// into the target). Dropping silently would lose a finding, so emit it.
			emitted = append(emitted, rec)
			continue
		}
		if _, ok := covered[precedenceKey(sub, category)]; ok {
			continue // primary covers this (sub, category) — suppress the fallback.
		}
		emitted = append(emitted, rec)
	}
	return emitted
}

// primaryCoverageCategory maps a primary recommendation's Source to its coverage
// category, reporting false for any non-coverage source (so it is excluded from
// the precedence set P). The mapped sources are:
//   - SourceReservationAPI  -> CoverageCategoryReservation
//   - SourceRetailEstimate  -> CoverageCategoryReservation (the per-resource
//     estimator is the reservation-coverage primary now that reservation-api no longer
//     emits; its real-resource target carries a resolvable subscription so per-sub
//     suppression of the Advisor reservation-fallback is preserved)
//   - SourceBenefitAPI      -> CoverageCategorySavingsPlan
func primaryCoverageCategory(source string) (string, bool) {
	switch source {
	case SourceReservationAPI, SourceRetailEstimate:
		return CoverageCategoryReservation, true
	case SourceBenefitAPI:
		return CoverageCategorySavingsPlan, true
	default:
		return "", false
	}
}

// advisorCategoryFromTarget recovers the coverage category encoded by
// AdvisorRecommendationTargetID into the last path segment (the substring before
// the first '_'). It returns "" when the target is not in the expected
// advisor-target shape.
func advisorCategoryFromTarget(target string) string {
	idx := strings.LastIndex(target, "/")
	if idx < 0 {
		return ""
	}
	lastSegment := target[idx+1:]
	if u := strings.IndexByte(lastSegment, '_'); u >= 0 {
		return lastSegment[:u]
	}
	return ""
}

// precedenceKey composes the (sub, category) precedence key.
func precedenceKey(sub, category string) string {
	return sub + "|" + category
}
