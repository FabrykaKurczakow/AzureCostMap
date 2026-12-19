package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ErrMonthNotComplete marks an export refused because the month is not complete
// (only complete months are exported).
var ErrMonthNotComplete = errors.New("month is not complete")

// ExportService builds the focus-subset export of one complete month: it maps
// every cost line to a FOCUS 1.4 row, checks the
// mapped sums against independent graph totals, and only then hands the rows to a
// writer. A refused month, an unmappable line or a failed check writes nothing.
type ExportService struct {
	months *TreeService // the complete-month rule
	reader port.CostExportReader
	logger zerolog.Logger
}

// NewExportService builds an ExportService from the tree read port (for the
// complete-month check), the export read port and a logger.
func NewExportService(tree port.TreeReader, reader port.CostExportReader, logger zerolog.Logger) *ExportService {
	return &ExportService{months: NewTreeService(tree, logger), reader: reader, logger: logger}
}

// ExportFOCUS maps month's cost lines to FOCUS rows and passes them to w once the
// three self-checks hold. It fails with ErrMonthNotComplete, before reading any
// row, for a month that is not complete.
func (s *ExportService) ExportFOCUS(ctx context.Context, month string, w port.FOCUSWriter) error {
	reason, err := s.months.incompleteReason(ctx, month) // IsCompleteMonth's rule, with the failed clause
	if err != nil {
		return fmt.Errorf("checking that %s is complete: %w", month, err)
	}
	if reason != "" {
		return fmt.Errorf("refusing to export %s: %w: %s; only complete months are exported (synced, before the current UTC month, and with no in-progress estimate)",
			month, ErrMonthNotComplete, reason)
	}

	ccy, found, err := s.months.BillingCurrency(ctx)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("refusing to export %s: no billing currency recorded: run sync --month YYYY-MM: %w", month, model.ErrNoCurrency)
	}

	keys, err := s.months.HierarchyKeys(ctx)
	if err != nil {
		return fmt.Errorf("refusing to export %s: %w", month, err)
	}
	in, err := s.reader.CostExportRows(ctx, month)
	if err != nil {
		return fmt.Errorf("reading cost lines for %s: %w", month, err)
	}
	rows, err := mapFOCUSRows(month, in, ccy, keys)
	if err != nil {
		return fmt.Errorf("mapping %s: %w", month, err)
	}
	if err := s.selfCheck(ctx, month, rows, ccy); err != nil {
		return err
	}
	if err := w.WriteFOCUS(ctx, keys, rows); err != nil {
		return fmt.Errorf("writing export of %s: %w", month, err)
	}
	return nil
}

// The self-checks compare a Money sum (each row rounded to the micro) with the
// graph's float sum of the same lines, or with another Money sum, so the only
// legitimate gap is that rounding, at most half a micro per row, plus float noise.
// This is used instead of reconcileTolerance (100 minor units), under which a dropped
// or doubled small line would export green; it is a float-noise bound, independent of
// currency. At 1,000 rows the tolerance is 0.0055 units; a 0.01 drift fails up
// to 10,000 rows.
const (
	exportRowRounding = 5e-7  // half a Money micro, the most one row's rounding moves a Money sum
	exportSumMargin   = 0.005 // fixed margin for float summation noise in the graph sum
)

// exportSumTolerance is the allowed drift of the three self-checks for an
// export of rows rows.
func exportSumTolerance(rows int) float64 {
	return float64(rows)*exportRowRounding + exportSumMargin
}

// selfCheck sums BilledCost and EffectiveCost with model.Money in ccy, logs both at
// 6 dp, and requires Σ BilledCost = SumCost, Σ EffectiveCost = SumAmortizedView and
// Σ EffectiveCost = Σ BilledCost, each within exportSumTolerance.
func (s *ExportService) selfCheck(ctx context.Context, month string, rows []model.FOCUSRow, ccy model.Currency) error {
	billed, effective := model.NewMoney(0, ccy), model.NewMoney(0, ccy)
	for _, r := range rows {
		var err error
		if billed, err = billed.Add(model.NewMoney(r.BilledCost, ccy)); err != nil {
			return fmt.Errorf("summing BilledCost for %s: %w", month, err)
		}
		if effective, err = effective.Add(model.NewMoney(r.EffectiveCost, ccy)); err != nil {
			return fmt.Errorf("summing EffectiveCost for %s: %w", month, err)
		}
	}
	s.logger.Info().
		Str("billing_period", month).
		Str("currency", string(ccy)).
		Int("rows", len(rows)).
		Str("billed_cost_amount", strconv.FormatFloat(billed.Amount(), 'f', 6, 64)).
		Str("effective_cost_amount", strconv.FormatFloat(effective.Amount(), 'f', 6, 64)).
		Msg("focus export sums")

	actual, _, err := s.reader.SumCost(ctx, month)
	if err != nil {
		return fmt.Errorf("summing actual cost for %s: %w", month, err)
	}
	view, _, _, err := s.reader.SumAmortizedView(ctx, month)
	if err != nil {
		return fmt.Errorf("summing amortized view for %s: %w", month, err)
	}

	tol := exportSumTolerance(len(rows))
	checks := []struct {
		name string
		a, b float64
	}{
		{"Σ BilledCost vs SumCost", billed.Amount(), actual},
		{"Σ EffectiveCost vs SumAmortizedView", effective.Amount(), view},
		{"Σ EffectiveCost vs Σ BilledCost", effective.Amount(), billed.Amount()},
	}
	for _, c := range checks {
		if drift := math.Abs(c.a - c.b); drift > tol {
			return fmt.Errorf("export self-check failed for %s: %s: %.6f vs %.6f %s, drift %.6f > %.6f tolerance; nothing written",
				month, c.name, c.a, c.b, ccy, drift, tol)
		}
	}
	return nil
}

// chargeTypeMapping is how one stored charge type is emitted: its FOCUS 1.4
// ChargeCategory (§3.1.16) and the start of its ChargeDescription (§3.1.18, a
// self-contained summary of the charge's purpose).
type chargeTypeMapping struct {
	category    string
	description string
}

// chargeTypes maps the five stored charge types. Reservation and
// UnusedReservation are AzureCostMap's amortized consumer and waste lines, both
// consumption of a commitment.
var chargeTypes = map[string]chargeTypeMapping{
	"Usage":             {"Usage", "Usage"},
	"Purchase":          {"Purchase", "Purchase"},
	"Refund":            {"Purchase", "Refund of a purchase"},
	"Reservation":       {"Usage", "Reservation usage, amortized from the reservation purchase"},
	"UnusedReservation": {"Usage", "Unused reservation, amortized from the reservation purchase"},
}

// providerName is ServiceProviderName (§3.1.54) and HostProviderName (§3.1.36) of
// every row: AzureCostMap ingests Microsoft's Azure cost only, and the host is the
// service provider. The CSP partner is the invoice issuer, not the provider
// (FOCUS 1.4 appendix 8.10, 3.4.x). Marketplace sellers are not distinguished.
const providerName = "Microsoft"

// subAccountType is SubAccountType (§3.1.64) when SubAccountId (a subscription)
// is set.
const subAccountType = "Subscription"

// regionNameByID maps RegionId to RegionName (§3.1.50), the host provider's
// display name: every public-cloud region on Microsoft Learn "List of Azure
// Regions" (learn.microsoft.com/azure/reliability/regions-list, updated
// 2026-12-08), plus "global". The four names first read from ARM GET
// /subscriptions/{id}/locations (Poland Central, Sweden Central, West Europe,
// West US 2) match that list. A region not listed here still exports: see
// regionName.
var regionNameByID = map[string]string{
	"global":             "Global",
	"australiacentral":   "Australia Central",
	"australiacentral2":  "Australia Central 2",
	"australiaeast":      "Australia East",
	"australiasoutheast": "Australia Southeast",
	"austriaeast":        "Austria East",
	"belgiumcentral":     "Belgium Central",
	"brazilsouth":        "Brazil South",
	"brazilsoutheast":    "Brazil Southeast",
	"canadacentral":      "Canada Central",
	"canadaeast":         "Canada East",
	"centralindia":       "Central India",
	"centralus":          "Central US",
	"chilecentral":       "Chile Central",
	"denmarkeast":        "Denmark East",
	"eastasia":           "East Asia",
	"eastus":             "East US",
	"eastus2":            "East US 2",
	"francecentral":      "France Central",
	"francesouth":        "France South",
	"germanynorth":       "Germany North",
	"germanywestcentral": "Germany West Central",
	"indiasouthcentral":  "India South Central",
	"indonesiacentral":   "Indonesia Central",
	"israelcentral":      "Israel Central",
	"italynorth":         "Italy North",
	"japaneast":          "Japan East",
	"japanwest":          "Japan West",
	"koreacentral":       "Korea Central",
	"koreasouth":         "Korea South",
	"malaysiawest":       "Malaysia West",
	"mexicocentral":      "Mexico Central",
	"newzealandnorth":    "New Zealand North",
	"northcentralus":     "North Central US",
	"northeurope":        "North Europe",
	"norwayeast":         "Norway East",
	"norwaywest":         "Norway West",
	"polandcentral":      "Poland Central",
	"qatarcentral":       "Qatar Central",
	"saudiarabiaeast":    "Saudi Arabia East",
	"southafricanorth":   "South Africa North",
	"southafricawest":    "South Africa West",
	"southcentralus":     "South Central US",
	"southindia":         "South India",
	"southeastasia":      "Southeast Asia",
	"southeastasia3":     "Southeast Asia 3",
	"spaincentral":       "Spain Central",
	"swedencentral":      "Sweden Central",
	"switzerlandnorth":   "Switzerland North",
	"switzerlandwest":    "Switzerland West",
	"taiwannorth":        "Taiwan North",
	"uaecentral":         "UAE Central",
	"uaenorth":           "UAE North",
	"uksouth":            "UK South",
	"ukwest":             "UK West",
	"westcentralus":      "West Central US",
	"westeurope":         "West Europe",
	"westindia":          "West India",
	"westus":             "West US",
	"westus2":            "West US 2",
	"westus3":            "West US 3",
}

// regionName returns RegionName for a non-null RegionId: the display name when
// known, else the id itself. §3.1.50 requires RegionName to be a non-null string
// whenever RegionId is set, and §3.1.49 requires RegionId whenever the resource has
// a region, so neither may be dropped; the id is the only value known for a region
// newer than the table (or a sovereign-cloud one). Failing would block every
// estate that uses such a region.
func regionName(id string) string {
	if name, ok := regionNameByID[id]; ok {
		return name
	}
	return id
}

// serviceCategoryByCategory maps the stored cost category to FOCUS 1.4
// ServiceCategory (§3.1.55). operations is the storage-transactions split;
// reservation follows the FinOps toolkit's mapping of Azure
// Reservations.
var serviceCategoryByCategory = map[string]string{
	model.CategoryCompute:     "Compute",
	model.CategoryStorage:     "Storage",
	model.CategoryOperations:  "Storage",
	model.CategoryNetwork:     "Networking",
	model.CategoryOther:       "Other",
	model.CategoryReservation: "Management and Governance",
}

// pricingCategoryByCategory maps the stored pricing_category to FOCUS 1.4
// PricingCategory (§3.1.42) for a non-purchase row. unknown maps to Other: the
// column MUST NOT be null on a non-Correction Usage or Purchase row, and Other is
// the allowed value for a pricing model no other value covers.
var pricingCategoryByCategory = map[string]string{
	model.PricingOnDemand:    "Standard",
	model.PricingSpot:        "Dynamic",
	model.PricingReservation: "Committed",
	model.PricingSavingsPlan: "Committed",
	model.PricingUnknown:     "Other",
}

// reservationOrderType is the ResourceType of a waste row, whose ResourceId is the
// reservation order id (FOCUS 1.4 §3.1.23, §3.1.53).
const reservationOrderType = "microsoft.capacity/reservationorders"

// mapFOCUSRows maps every cost line of month to one FOCUS row, in input order. Any
// value outside the verified mapping, or a line not in ccy (the estate's billing
// currency), fails the whole export with an error naming the value and the line key.
// A line whose owner's hierarchy does not have one value per key in keys fails with
// ErrHierarchyMismatch, naming the owner: it is never padded or truncated.
func mapFOCUSRows(month string, in []model.CostExportRow, ccy model.Currency, keys []string) ([]model.FOCUSRow, error) {
	start, err := time.Parse("2006-01", month)
	if err != nil {
		return nil, fmt.Errorf("parsing month %q (want YYYY-MM): %w", month, err)
	}
	end := start.AddDate(0, 1, 0) // FOCUS period ends are exclusive

	out := make([]model.FOCUSRow, 0, len(in))
	for _, r := range in {
		if len(r.Hierarchy) != len(keys) {
			return nil, fmt.Errorf("cost line %s: %w: resource %s has hierarchy %q, the recorded keys are %q; wipe the graph and re-sync every month",
				r.Key, ErrHierarchyMismatch, r.OwnerID, r.Hierarchy, keys)
		}
		row, err := mapFOCUSRow(r, start, end, ccy)
		if err != nil {
			return nil, fmt.Errorf("cost line %s: %w", r.Key, err)
		}
		out = append(out, row)
	}
	return out, nil
}

// mapFOCUSRow applies the row rule and the verified column mapping to one line.
func mapFOCUSRow(r model.CostExportRow, start, end time.Time, ccy model.Currency) (model.FOCUSRow, error) {
	if math.IsNaN(r.Amount) || math.IsInf(r.Amount, 0) {
		return model.FOCUSRow{}, fmt.Errorf("non-finite amount %v", r.Amount)
	}
	if r.Currency != string(ccy) {
		return model.FOCUSRow{}, fmt.Errorf("currency %q is not the billing currency %s: %w", r.Currency, ccy, model.ErrCurrencyMismatch)
	}
	charge, ok := chargeTypes[r.ChargeType]
	if !ok {
		return model.FOCUSRow{}, fmt.Errorf("unknown charge type %q", r.ChargeType)
	}
	chargeCategory := charge.category
	serviceCategory, ok := serviceCategoryByCategory[r.Category]
	if !ok {
		return model.FOCUSRow{}, fmt.Errorf("unknown cost category %q", r.Category)
	}
	pricingCategory, ok := pricingCategoryByCategory[r.PricingCategory]
	if !ok {
		return model.FOCUSRow{}, fmt.Errorf("unknown pricing category %q", r.PricingCategory)
	}
	if chargeCategory == "Purchase" && pricingCategory == "Committed" {
		pricingCategory = "Standard" // buying the commitment is not covered by it (§3.1.42)
	}

	row := model.FOCUSRow{
		Key:                 r.Key,
		BillingPeriodStart:  start,
		BillingPeriodEnd:    end,
		ChargePeriodStart:   start,
		ChargePeriodEnd:     end,
		BillingCurrency:     string(ccy),
		ChargeCategory:      chargeCategory,
		ResourceName:        r.OwnerName,
		SubAccountID:        r.SubscriptionID,
		SubAccountName:      r.SubscriptionName,
		PricingCategory:     pricingCategory,
		ServiceCategory:     serviceCategory,
		ChargeDescription:   charge.description + " (" + serviceCategory + ")",
		HostProviderName:    providerName,
		ServiceProviderName: providerName,
		Environment:         r.Environment,
		Hierarchy:           r.Hierarchy,
	}
	switch r.Metric {
	case model.MetricActual:
		row.BilledCost = r.Amount
	case model.MetricAmortized:
	default:
		return model.FOCUSRow{}, fmt.Errorf("unknown metric %q", r.Metric)
	}
	if r.InAmortizedView {
		row.EffectiveCost = r.Amount
	}
	if r.ChargeType == "Refund" {
		row.ChargeClass = "Correction"
	}
	// Category, status and type are null whenever the id is (§3.1.22, §3.1.26,
	// §3.1.27), so a consumer blended from several orders carries none of the four.
	// A reservation is a usage commitment (Category Usage); a savings plan would be
	// Spend, but no stored commitment type is a savings plan, so it is not mapped.
	if r.CommitmentID != "" {
		if r.CommitmentType != model.CommitmentTypeReservation {
			return model.FOCUSRow{}, fmt.Errorf("unknown commitment type %q", r.CommitmentType)
		}
		if r.CommitmentStatus != model.CommitmentStatusUsed && r.CommitmentStatus != model.CommitmentStatusUnused {
			return model.FOCUSRow{}, fmt.Errorf("unknown commitment status %q", r.CommitmentStatus)
		}
		row.CommitmentDiscountCategory = "Usage"
		row.CommitmentDiscountID = r.CommitmentID
		row.CommitmentDiscountStatus = r.CommitmentStatus
		row.CommitmentDiscountType = "Reservation"
	}

	kind, _, _ := model.ResolveExportOwner(r.OwnerID, r.OwnerType, r.OwnerName)
	switch {
	case r.OwnerID == "" || kind == model.ExportOwnerUnknown:
		return model.FOCUSRow{}, fmt.Errorf("owner %q matches no owner kind", r.OwnerID)
	case kind == model.ExportOwnerResource || kind == model.ExportOwnerCostOnly:
		row.ResourceID = r.OwnerID
		row.ResourceType = r.OwnerType
		row.RegionID = strings.ToLower(strings.ReplaceAll(r.Location, " ", ""))
	case kind == model.ExportOwnerReservationWaste && r.CommitmentID != "":
		row.ResourceID = r.CommitmentID // §3.1.23: equals CommitmentDiscountId on unused rows
		row.ResourceType = reservationOrderType
	}
	if row.RegionID != "" { // §3.1.50: RegionName is null exactly when RegionId is
		row.RegionName = regionName(row.RegionID)
	}
	if row.SubAccountID != "" { // §3.1.64: null exactly when SubAccountId is
		row.SubAccountType = subAccountType
	}
	// §3.1.65: Tags, when not null, holds every tag, so only an owner's stored
	// tags_json is emitted (inventory resources); cost-only stubs and synthetic
	// owners store none, so their Tags is null rather than a false "{}".
	if r.TagsJSON != "" {
		if err := checkTagsJSON(r.TagsJSON); err != nil {
			return model.FOCUSRow{}, err
		}
		row.Tags = r.TagsJSON
	}
	return row, nil
}

// checkTagsJSON requires tags to be a JSON object whose values are scalars
// (FOCUS 1.4 KeyValueFormat); it is emitted unchanged, never re-encoded.
func checkTagsJSON(tags string) error {
	var m map[string]any
	if err := json.Unmarshal([]byte(tags), &m); err != nil || m == nil {
		return fmt.Errorf("tags %q are not a JSON object", tags)
	}
	for k, v := range m {
		switch v.(type) {
		case map[string]any, []any:
			return fmt.Errorf("tag %q has a non-scalar value in %q", k, tags)
		}
	}
	return nil
}
