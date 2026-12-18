package model

import "strings"

// ReservationRecommendationRow is one raw row from Azure's
// reservationRecommendations API (the primary RI under-reservation signal),
// decoded into a typed domain value. The adapter only transcribes Azure JSON into
// this shape and stamps QueriedSubscriptionID; the application layer maps it to a
// Recommendation. PropertySubscriptionID is the subscription Azure reports inside
// properties; QueriedSubscriptionID is the (lowercased) subscription the row was
// fetched under. NetSavings and the cost figures are carried in the tenant billing
// currency Azure computed them in — no FX is applied here.
type ReservationRecommendationRow struct {
	QueriedSubscriptionID          string
	PropertySubscriptionID         string
	Scope                          string
	InstanceFlexibilityGroup       string
	Term                           string
	LookBackPeriod                 string
	NormalizedSize                 string
	SKU                            string
	ResourceType                   string
	MeterID                        string
	FirstUsageDate                 string
	LastUsageDate                  string
	InstanceFlexibilityRatio       float64
	RecommendedQuantityNormalized  float64
	NetSavings                     float64
	CostWithNoReservedInstances    float64
	TotalCostWithReservedInstances float64
	RecommendedQuantity            int64
	TotalHours                     int64
}

// SlugifyFlexGroup turns an instance-flexibility-group display name into a
// URL-safe slug for use in a synthetic reservation-recommendation target id. It
// lowercases the input, collapses each run of non-alphanumeric characters into a
// single '-', and trims leading/trailing separators (e.g. "Basv2 Series" ->
// "basv2-series", "BS Series High Memory" -> "bs-series-high-memory"). An empty
// input yields an empty string. It uses a byte loop and a strings.Builder rather
// than a regexp to keep the domain free of heavier dependencies.
func SlugifyFlexGroup(group string) string {
	var b strings.Builder
	b.Grow(len(group))
	emitted := false
	pendingSep := false
	for i := 0; i < len(group); i++ {
		ch := group[i]
		switch {
		case ch >= 'A' && ch <= 'Z':
			if pendingSep && emitted {
				b.WriteByte('-')
			}
			b.WriteByte(ch + ('a' - 'A'))
			emitted = true
			pendingSep = false
		case (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9'):
			if pendingSep && emitted {
				b.WriteByte('-')
			}
			b.WriteByte(ch)
			emitted = true
			pendingSep = false
		default:
			pendingSep = true
		}
	}
	return b.String()
}

// ReservationRecommendationTargetID builds the synthetic target_resource_id for a
// reservation-recommendation finding. The identity is the subscription, the
// recommendation scope, the slugified instance-flexibility group, the term, and
// the lookback period — so two terms (e.g. P1Y and P3Y) of the same flex group
// produce distinct findings.
func ReservationRecommendationTargetID(sub, scope, flexGroupSlug, term, lookback string) string {
	return "/subscriptions/" + sub +
		"/providers/Microsoft.Consumption/reservationRecommendations/" +
		scope + "_" + flexGroupSlug + "_" + term + "_" + lookback
}
