package model

import "strings"

// AdvisorRecommendationRow is one raw cost recommendation from Azure Advisor
// (advisorresources / microsoft.advisor/recommendations), decoded into a typed
// domain value. The adapter only transcribes the flat-projected ARG JSON into
// this shape and stamps the classified Category; the application layer maps it to
// a Recommendation.
//
// Advisor is the FALLBACK coverage signal: for a (subscription,
// coverage-category) pair where the primary reservation/benefit API already
// produced a finding, the advisor row is suppressed by the precedence lattice
// (see precedence.go); where the primary is silent, the advisor row is emitted.
//
// SavingsAmount is carried natively in SavingsCurrency — no FX is applied here
// (never summed with another currency). An empty or invalid SavingsCurrency is
// REJECTED upstream (fail loud); it is never defaulted.
type AdvisorRecommendationRow struct {
	// ResourceID is the subscription-scoped target Advisor reports the
	// recommendation against (the /subscriptions/<sub> form). The KQL filters to
	// resourceType microsoft.subscriptions/subscriptions, so this is always a
	// subscription id, never a per-resource id.
	ResourceID string
	// RecommendationID is the Advisor recommendation's unique ARG `id` — the only
	// guaranteed-unique discriminator per rec within a subscription. It is carried
	// into the synthetic target id's slug to keep distinct same-category recs from
	// collapsing onto one node.
	RecommendationID string
	// SavingsAmount is the recommendation's projected saving in SavingsCurrency.
	SavingsAmount float64
	// SavingsCurrency is the ISO 4217 code the saving is reported in (e.g. "USD").
	SavingsCurrency string
	// Problem is the recommendation's short-description problem text.
	Problem string
	// Solution is the recommendation's short-description solution text.
	Solution string
	// Impact is Advisor's impact rating (High/Medium/Low), a display field only;
	// no longer part of the synthetic target id.
	Impact string
	// RecommendationStatus is Advisor's status (New/InProgress for active recs).
	RecommendationStatus string
	// Category is the coverage category classified from the problem+solution text
	// by ClassifyAdvisorCoverageCategory — CoverageCategoryReservation or
	// CoverageCategorySavingsPlan. It is the second component of the precedence key.
	Category string
}

// Advisor coverage-category values. A cost recommendation is classified into
// exactly one of these (or skipped) by ClassifyAdvisorCoverageCategory; the
// category is the second component of the (subscription, category) precedence key
// and is encoded into the synthetic target id so the resolver can recover it.
const (
	// CoverageCategoryReservation marks an advisor rec advising reserved-instance
	// (reservation) coverage.
	CoverageCategoryReservation = "reservation"
	// CoverageCategorySavingsPlan marks an advisor rec advising savings-plan coverage.
	CoverageCategorySavingsPlan = "savings-plan"
)

// ClassifyAdvisorCoverageCategory maps an advisor cost recommendation's text (the
// combined problem + solution / short-description) to a coverage category. The
// rule, case-insensitive:
//
//   - if the text contains "savings plan" -> (CoverageCategorySavingsPlan, true)
//   - else if it contains "reserved instance" OR "reservation" ->
//     (CoverageCategoryReservation, true)
//   - otherwise -> ("", false)
//
// Savings-plan is checked BEFORE reservation deliberately: a savings-plan
// recommendation's text may also mention reservations, and the savings-plan
// intent must win. A (_, false) result means the rec is neither a reservation nor
// a savings-plan coverage rec (e.g. a per-resource rightsize/shutdown rec that
// slipped the type filter); the caller skips it rather than emitting a finding.
func ClassifyAdvisorCoverageCategory(text string) (string, bool) {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "savings plan"):
		return CoverageCategorySavingsPlan, true
	case strings.Contains(lower, "reserved instance") || strings.Contains(lower, "reservation"):
		return CoverageCategoryReservation, true
	default:
		return "", false
	}
}

// AdvisorRecommendationTargetID builds the synthetic target_resource_id for an
// advisor coverage recommendation finding. It sits on a DISTINCT provider path
// (Microsoft.Advisor/recommendations) so it can never collide with a
// reservation (Microsoft.Consumption) or benefit (Microsoft.CostManagement)
// finding about the same subscription. The category is encoded
// as the FIRST underscore-delimited component of the last path segment so the
// precedence resolver can recover the (subscription, category) key by re-parsing
// the target (see precedence.go). recTypeSlug distinguishes distinct advisor recs
// for the same (subscription, category) so they do not collapse onto one node;
// the caller now passes a unique per-rec id-derived slug.
func AdvisorRecommendationTargetID(sub, category, recTypeSlug string) string {
	return "/subscriptions/" + sub +
		"/providers/Microsoft.Advisor/recommendations/" +
		category + "_" + recTypeSlug
}
