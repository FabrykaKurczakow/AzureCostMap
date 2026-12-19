package model

import "time"

// FOCUSRow is one row of the focus-subset export: one :CostLine mapped to FOCUS
// 1.4 column semantics. Fields are in FOCUSColumns order; an empty string is an
// absent (null) value. Amounts are the stored floats, unrounded. Key is the source
// :CostLine key; it is not an emitted column, it only traces a row to its line.
type FOCUSRow struct {
	Key string

	BillingPeriodStart         time.Time
	BillingPeriodEnd           time.Time
	ChargePeriodStart          time.Time
	ChargePeriodEnd            time.Time
	BilledCost                 float64
	EffectiveCost              float64
	BillingCurrency            string
	ChargeCategory             string
	ChargeClass                string
	ResourceID                 string
	ResourceName               string
	ResourceType               string
	SubAccountID               string
	SubAccountName             string
	RegionID                   string
	CommitmentDiscountCategory string
	CommitmentDiscountID       string
	CommitmentDiscountStatus   string
	CommitmentDiscountType     string
	PricingCategory            string
	ServiceCategory            string
	ChargeDescription          string
	HostProviderName           string
	RegionName                 string
	ServiceProviderName        string
	SubAccountType             string
	Tags                       string   // a JSON object, or empty (null)
	Environment                string   // x_Environment
	Hierarchy                  []string // one x_<Tag> column per hierarchy level (FOCUSLevelColumn)
}

// FOCUSColumns returns the ordered column ids of the focus-subset export for the
// given hierarchy keys, the header a writer emits: the fixed columns (verified against
// FOCUS 1.4), x_Environment, then one FOCUSLevelColumn per key.
func FOCUSColumns(keys []string) []string {
	cols := focusFixedColumns()
	for _, k := range keys {
		cols = append(cols, FOCUSLevelColumn(k))
	}
	return cols
}

// FOCUSLevelColumn is the export column of a hierarchy level: "x_" + the tag with every
// rune outside [A-Za-z0-9_] replaced by '_' and its first rune upper-cased (solution →
// x_Solution).
func FOCUSLevelColumn(tag string) string {
	out := make([]byte, 0, len(tag))
	for _, r := range tag {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			out = append(out, byte(r)) // #nosec G115 -- the case above admits only ASCII runes, which fit a byte.
		default:
			out = append(out, '_')
		}
	}
	if len(out) > 0 && out[0] >= 'a' && out[0] <= 'z' {
		out[0] -= 'a' - 'A'
	}
	return "x_" + string(out)
}

// focusFixedColumns returns the columns every export has, x_Environment last.
func focusFixedColumns() []string {
	return []string{
		"BillingPeriodStart",
		"BillingPeriodEnd",
		"ChargePeriodStart",
		"ChargePeriodEnd",
		"BilledCost",
		"EffectiveCost",
		"BillingCurrency",
		"ChargeCategory",
		"ChargeClass",
		"ResourceId",
		"ResourceName",
		"ResourceType",
		"SubAccountId",
		"SubAccountName",
		"RegionId",
		"CommitmentDiscountCategory",
		"CommitmentDiscountId",
		"CommitmentDiscountStatus",
		"CommitmentDiscountType",
		"PricingCategory",
		"ServiceCategory",
		"ChargeDescription",
		"HostProviderName",
		"RegionName",
		"ServiceProviderName",
		"SubAccountType",
		"Tags",
		"x_Environment",
	}
}
