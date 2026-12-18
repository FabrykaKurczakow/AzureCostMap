package model

import "strings"

// BenefitRecommendationRow is one raw row from Azure's benefitRecommendations API
// (the primary savings-plan under-reservation signal), decoded into a typed domain
// value. The adapter only transcribes Azure JSON into this shape and stamps
// QueriedSubscriptionID; the application layer maps it to a Recommendation.
//
// SavingsAmount and the cost figures are in CurrencyCode, whichever ISO code Azure
// reports, and are carried as-is — no FX is applied here, and they are never summed
// with another currency. A blank CurrencyCode is rejected upstream (fail loud).
type BenefitRecommendationRow struct {
	QueriedSubscriptionID string
	ArmSkuName            string
	Term                  string
	LookBackPeriod        string
	Scope                 string
	CurrencyCode          string
	CommitmentGranularity string
	CostWithoutBenefit    float64
	FirstConsumptionDate  string
	LastConsumptionDate   string
	TotalHours            int64

	// recommendationDetails (a single object in the observed API shape).
	SavingsAmount                float64
	BenefitCost                  float64
	CommitmentAmount             float64
	CoveragePercentage           float64
	AverageUtilizationPercentage float64
	OverageCost                  float64
	SavingsPercentage            float64
	TotalCost                    float64
	WastageCost                  float64
}

// BenefitContextTargetID builds the synthetic target_resource_id for a deduped
// savings-plan context datapoint (KindSavingsPlanContext). The
// identity branches on scope:
//
//   - Shared scope (or an empty sub) is TENANT-WIDE: every subscription returns the
//     same row, so keying per-subscription copied one number N times. The target omits
//     the subscription segment — (scope, slugified sku, term) — collapsing the fan-out
//     to exactly one synthetic://savings-plan node.
//   - Single / ResourceGroup scope is PER-SUBSCRIPTION: each subscription returns its
//     OWN row with its OWN dollar figure for the same (sku, term). The target therefore
//     carries the subscription — (sub, scope, slugified sku, term) — so distinct
//     subscriptions yield distinct nodes and neither figure is collapsed away.
//
// The id is GUID-free (run-stable) and is NOT ARM-shaped: ParseARMID returns an empty
// subscription for it in BOTH branches (the synthetic:// prefix is not an ARM id). That
// is correct for the tenant-wide Shared case and acceptable for the per-sub case (the
// subscription is recovered from the row, not from the synthetic target).
func BenefitContextTargetID(sub, scope, armSkuSlug, term string) string {
	if strings.EqualFold(scope, "Shared") || sub == "" {
		return "synthetic://savings-plan/" + scope + "/" + armSkuSlug + "/" + term
	}
	return "synthetic://savings-plan/" + sub + "/" + scope + "/" + armSkuSlug + "/" + term
}
