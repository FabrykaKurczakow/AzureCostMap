package model

// UnderReservedTargetID builds the stable synthetic target_resource_id for an
// under-reserved-family finding. The identity is the (subscription, ISF-family
// slug) pair under a provider path DISTINCT from the raw coverage sources:
// reservation-api (Microsoft.Consumption), benefit-api, and advisor
// (Microsoft.Advisor) all use different provider segments, so a consolidated
// under-reserved finding can never collide with a raw per-row API finding even
// when both describe the same family. The path is ARM-shaped (so the serve layer
// can derive the owning subscription) and GUID-free.
func UnderReservedTargetID(sub, familySlug string) string {
	return "/subscriptions/" + sub +
		"/providers/AzureCostMap.Derived/underReserved/" + familySlug
}

// UnderReservedScopeMarkerID builds the synthetic target_resource_id for the
// per-subscription under-reserved EVALUATED marker (StatusEvaluatedEmpty) — one
// zero-savings node emitted for every in-scope subscription each run so the serve
// `evaluated` flag can report "checked, nothing to reserve". This is distinct from
// the per-family UnderReservedTargetID: the trailing path segment is the literal
// `_scope` rather than a family slug.
//
// The `_scope` literal can NEVER collide with a real per-family target because
// SlugifyFlexGroup treats `_` as a non-alphanumeric separator and DROPS it from its
// output (underscores never appear in a slug), so no real familySlug can equal
// `_scope`. The marker target is therefore guaranteed disjoint from every
// UnderReservedTargetID in the same subscription.
func UnderReservedScopeMarkerID(sub string) string {
	return "/subscriptions/" + sub +
		"/providers/AzureCostMap.Derived/underReserved/_scope"
}
