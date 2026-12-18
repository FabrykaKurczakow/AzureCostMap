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
	Tags                       string // a JSON object, or empty (null)
	Environment                string // x_Environment
	Solution                   string // x_Solution
	Component                  string // x_Component
}

// FOCUSColumns returns the ordered column ids of the focus-subset export, the
// header a writer emits (verified against FOCUS 1.4).
func FOCUSColumns() []string {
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
		"x_Solution",
		"x_Component",
	}
}
