package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// hoursPerYear is the annualization factor for an on-demand HOURLY retail rate (VM/DB). The
// reservation row's retailPrice is already a full-term total and is NOT multiplied by it
// (multiplying the reserved figure by 8760 is wrong).
const hoursPerYear = 8760.0

// monthsPerYear is the annualization factor for an on-demand MONTHLY retail rate (managed
// disks, unit 1/Month). A disk's on-demand price is per-month, so it annualizes
// ×12, NOT ×8760: reusing the hourly factor on a monthly rate is a 730× error that fakes a
// ~100% saving. The reservation row's retailPrice is the full 1-Year term total and is NOT
// multiplied by it.
const monthsPerYear = 12.0

// reservationTerm1Year is the term label recorded in detail_json. Estimates are
// 1-Year only.
const reservationTerm1Year = "1 Year"

// ReservationEstimateCandidate is one reservable resource the reservation-savings
// estimator evaluates (a VM or a VM Scale Set today): its identity + ARM type + region,
// the type-specific SKU source the armSkuName is resolved from, and its raw per-:CostLine
// on-demand amounts (the amount the saving is computed against). The SERVICE sums the raw
// amounts through model.Money into Cost/CostCurrency before the decision runs — same
// shape as DiskRightsizeCandidate.
//
// SKU source is type-specific (model.ReservableTypeFor resolves it): VMs carry the
// armSkuName on ARMSKUName (the dedicated arm_sku_name property); VM Scale Sets carry it
// inside SKUJSON (the top-level sku bag, sku.name). A candidate populates EITHER ARMSKUName
// (VMs) OR SKUJSON (VMSS).
type ReservationEstimateCandidate struct {
	ResourceID string
	Type       string // ARM type, e.g. "microsoft.compute/virtualmachinescalesets"
	Region     string // resource location, e.g. "polandcentral" — keys the retail lookup
	ARMSKUName string // VM-direct armSkuName, e.g. "Standard_D4s_v5" ("" for VMSS)
	SKUJSON    string // VMSS top-level sku bag JSON (sku.name), "{}" for VMs
	// MeterSubCategory is the compute :CostLine's sub-category = the retail reservation
	// productName for a DB candidate (the DB pricing path's join key); empty for VMs/VMSS.
	MeterSubCategory string

	// DiskTier and DiskStorageType are MANAGED-DISK-ONLY: the disk's P-tier (e.g.
	// "P30", the RAW disk_tier property — null/"" for a disk at its size-default tier, then
	// derived from SizeGiB by the service via model.EffectiveDiskTier) and its Premium SSD
	// storage type (e.g. "LRS", resolved by the service from the sku bag via
	// ResolveDiskStorageType). They key the disk retail lookup (tier|storageType|region) and
	// flow into the finding's detail_json. Empty for VMs/VMSS/DBs.
	DiskTier        string
	DiskStorageType string
	// SizeGiB is MANAGED-DISK-ONLY (disk_size_gb): the provisioned capacity used to derive the
	// effective P-tier when DiskTier is null (ARG reports properties.tier=null for a disk at its
	// size-default tier). 0 for VMs/VMSS/DBs.
	SizeGiB int64

	// CostAmounts / CostCurrencies are the raw per-:CostLine ON-DEMAND amounts the
	// store read returns; the service sums them through model.Money (currency-checked,
	// fail-loud) into Cost / CostCurrency before the decision runs.
	CostAmounts    []float64
	CostCurrencies []string
	Cost           float64
	CostCurrency   string // the billed currency of the cost lines (the estate's)

	// ISFFamilyGroup is the resource's IN_ISF_FAMILY :ISFFamily.group,
	// empty when the resource has no such edge. The corroboration fold matches it
	// against a reservation row's InstanceFlexibilityGroup to attach Azure's
	// family-level NetSavings as a cross-check.
	ISFFamilyGroup string

	// ReservationLines counts the resource's actual reservation lines in the period (for a
	// PostgreSQL flexible server, compute-category lines only: a storage reservation does
	// not cover vCore compute). A resource with any gets no finding (SkipReservationCovered).
	ReservationLines int
	// SavingsPlanLines counts the resource's actual savings-plan lines in the period. A
	// VM or VMSS with any gets no finding (SkipSavingsPlanCovered).
	SavingsPlanLines int
}

// reservationEstimateDetail is the detail_json payload for an under-reserved-resource
// finding. Type and ARMSKUName carry the resource's ARM type and the RESOLVED armSkuName;
// SKU holds the same resolved armSkuName.
type reservationEstimateDetail struct {
	SKU               string                    `json:"sku"`
	Type              string                    `json:"type"`
	ARMSKUName        string                    `json:"arm_sku_name"`
	Region            string                    `json:"region"`
	Term              string                    `json:"term"`
	OndemandHourlyUSD float64                   `json:"ondemand_hourly_usd"`
	ReservedAnnualUSD float64                   `json:"reserved_annual_usd"`
	Fraction          float64                   `json:"fraction"`
	OndemandCost      float64                   `json:"ondemand_cost_amount"`
	OSAgnosticBase    bool                      `json:"os_agnostic_baseline"`
	Corroboration     *reservationCorroboration `json:"corroboration,omitempty"`

	// Series and ComputeOndemand are DB-only, absent from the VM marshal via
	// omitempty: Series is the compute-line MeterSubCategory the retail join used, and
	// ComputeOndemand is the compute-only on-demand amount the saving is anchored to.
	Series          string  `json:"series,omitempty"`
	ComputeOndemand float64 `json:"compute_ondemand_amount,omitempty"`

	// DiskTier, StorageType, and OndemandMonthlyUSD are MANAGED-DISK-only, absent
	// from the VM/DB marshal via omitempty: the disk's P-tier, its Premium SSD storage type, and
	// the on-demand MONTHLY USD rate the disk fraction annualized ×12 (kept SEPARATE from
	// OndemandHourlyUSD — a disk monthly rate must never be read as an hourly rate).
	DiskTier           string  `json:"disk_tier,omitempty"`
	StorageType        string  `json:"storage_type,omitempty"`
	OndemandMonthlyUSD float64 `json:"ondemand_monthly_usd,omitempty"`
}

// reservationCorroboration is the cross-check Azure's reservationRecommendations
// (the family-level NetSavings / RecommendedQuantityNormalized) folded into a
// per-resource finding's detail_json. It is a CROSS-CHECK at a
// DIFFERENT granularity (one aggregate family number vs many resources): it is NEVER
// summed into savings_amount and never prorated/split across the family's members — the
// verbatim family number is recorded on each member. When no (subscription, ISF-family)
// reservation row corroborates a finding, Available is false and the numeric fields are
// omitted (so only `available:false` serializes).
type reservationCorroboration struct {
	Available                     bool    `json:"available"`
	NetSavings                    float64 `json:"net_savings,omitempty"`
	RecommendedQuantityNormalized float64 `json:"recommended_quantity_normalized,omitempty"`
	Source                        string  `json:"source,omitempty"`
	Family                        string  `json:"family,omitempty"`
}

// ReservationEstimateRecommendation decides the under-reserved-resource finding for one
// reservable resource (a VM or VM Scale Set), given its summed on-demand amount (c.Cost)
// and the retail rates. The resolved armSkuName is passed on c.ARMSKUName (the service
// sets it to the type-resolved value before calling). It is PURE (no I/O): the service
// orchestrates the fetch + sum + persistence and calls this for the savings math + detail
// JSON.
//
// The no-FX saving (the same approach as disk right-sizing): a dimensionless USD ratio
// applied to the resource's real billed on-demand spend. With the worked D4s_v5 example
// (cost=100, ondemandHourlyUSD=0.23, reservedAnnualUSD=1243):
//
//	ondemandAnnualUSD = 0.23 × 8760     = 2014.80
//	fraction          = 1 − 1243/2014.80 = 0.382907...   (~38%)
//	savings_amount       = 100 × 0.382907   = 38.2907...
//
// Returns (rec, true, nil) when a positive-saving finding is warranted; (zero, false, nil)
// when there is no finding (non-positive on-demand annual, or fraction <= 0 — reserved
// costs at least as much as on-demand annual, never a negative/zero saving). An error is
// returned only if the detail JSON cannot be marshaled.
func ReservationEstimateRecommendation(c ReservationEstimateCandidate, ondemandHourlyUSD, reservedAnnualUSD float64, lookback, runID string) (Recommendation, bool, error) {
	fraction, savings, ok := reservationFractionMoney(c.Cost, ondemandHourlyUSD, reservedAnnualUSD, Currency(c.CostCurrency))
	if !ok {
		return Recommendation{}, false, nil
	}

	detail, err := json.Marshal(reservationEstimateDetail{
		SKU:               c.ARMSKUName,
		Type:              c.Type,
		ARMSKUName:        c.ARMSKUName,
		Region:            c.Region,
		Term:              reservationTerm1Year,
		OndemandHourlyUSD: ondemandHourlyUSD,
		ReservedAnnualUSD: reservedAnnualUSD,
		Fraction:          fraction,
		OndemandCost:      c.Cost,
		OSAgnosticBase:    true,
	})
	if err != nil {
		return Recommendation{}, false, err
	}

	return Recommendation{
		Key:              RecommendationKey(KindUnderReservedResource, c.ResourceID),
		Kind:             KindUnderReservedResource,
		TargetResourceID: c.ResourceID,
		Savings:          savings,
		Currency:         c.CostCurrency,
		Source:           SourceRetailEstimate,
		Lookback:         lookback,
		AsOfRun:          runID,
		DetailJSON:       string(detail),
	}, true, nil
}

// reservationFractionMoney computes the saving fraction and rounded amount for a
// reservable resource priced on an HOURLY on-demand rate (the VM and DB recommendation
// builders). It annualizes the hourly rate ×8760 and delegates to
// reservationFractionMoneyAnnualized.
func reservationFractionMoney(cost, ondemandHourlyUSD, reservedAnnualUSD float64, ccy Currency) (fraction, savings float64, ok bool) {
	return reservationFractionMoneyAnnualized(cost, ondemandHourlyUSD*hoursPerYear, reservedAnnualUSD, ccy)
}

// reservationFractionMoneyMonthly computes the saving fraction and rounded amount for a
// managed disk priced on a MONTHLY on-demand rate. It annualizes the monthly rate ×12 (NOT
// ×8760 — a disk rate is per-month) and delegates to the SAME shared core, so the guards and
// rounding match the VM/DB path exactly.
func reservationFractionMoneyMonthly(cost, ondemandMonthlyUSD, reservedAnnualUSD float64, ccy Currency) (fraction, savings float64, ok bool) {
	return reservationFractionMoneyAnnualized(cost, ondemandMonthlyUSD*monthsPerYear, reservedAnnualUSD, ccy)
}

// reservationFractionMoneyAnnualized is the shared savings core: given the ALREADY-
// annualized on-demand USD and the full-term reserved annual USD, it returns the dimensionless
// fraction and the saving, cost × fraction, rounded through Money in ccy (the billed currency
// of cost). The USD/USD ratio is currency-agnostic, so the saving is correct in any billing
// currency. Callers supply the annualization factor (×8760 hourly for VM/DB, ×12 monthly for
// disks) so the factor cannot be mismatched to the rate. Returns (fraction, savings, true) when
// positive, else (_, _, false) — non-positive on-demand annual, fraction<=0 (reserved costs at
// least as much as on-demand annual), or a rounded Money<=0 (a zero saving is noise, same as
// the rightsize/orphan doctrine). Money rounds to micros, so a vanishingly small positive
// fraction (a float ULP artifact when reserved ≈ on-demand annual) rounds to zero and is not
// a finding.
func reservationFractionMoneyAnnualized(cost, ondemandAnnualUSD, reservedAnnualUSD float64, ccy Currency) (fraction, savings float64, ok bool) {
	if ondemandAnnualUSD <= 0 {
		return 0, 0, false // defensive: division-by-zero guard.
	}
	fraction = 1 - reservedAnnualUSD/ondemandAnnualUSD
	if fraction <= 0 {
		return 0, 0, false // reserved costs >= on-demand annual — not a saving.
	}
	m := NewMoney(cost*fraction, ccy)
	if m.Amount() <= 0 {
		return 0, 0, false
	}
	return fraction, m.Amount(), true
}

// ReservationEstimateRecommendationDB decides the under-reserved-resource finding for one
// managed-database flexible-server candidate. It anchors the no-FX saving to the
// candidate's COMPUTE-only on-demand amount (c.Cost — the store gated the candidate's cost
// lines to category='compute'), and joins the retail reservation on the compute-line series
// (c.MeterSubCategory = the retail productName). It is PURE (no I/O): the service orchestrates
// the fetch + sum + persistence and calls this for the savings math + detail JSON.
//
// The savings math is identical to the VM path (reservationFractionMoney): a dimensionless USD
// ratio applied to the resource's real billed on-demand spend, both per-vCore rates so the vCore
// count cancels. The honest join value is the series, so SKU/ARMSKUName/Series all carry
// c.MeterSubCategory (there is no separate DB armSkuName). Returns (rec, true, nil) for a
// positive-saving finding; (zero, false, nil) when there is no finding; an error only if the
// detail JSON cannot be marshaled.
func ReservationEstimateRecommendationDB(c ReservationEstimateCandidate, ondemandHourlyUSD, reservedAnnualUSD float64, lookback, runID string) (Recommendation, bool, error) {
	fraction, savings, ok := reservationFractionMoney(c.Cost, ondemandHourlyUSD, reservedAnnualUSD, Currency(c.CostCurrency))
	if !ok {
		return Recommendation{}, false, nil
	}

	detail, err := json.Marshal(reservationEstimateDetail{
		SKU:               c.MeterSubCategory,
		Type:              c.Type,
		ARMSKUName:        c.MeterSubCategory,
		Region:            c.Region,
		Term:              reservationTerm1Year,
		OndemandHourlyUSD: ondemandHourlyUSD,
		ReservedAnnualUSD: reservedAnnualUSD,
		Fraction:          fraction,
		Series:            c.MeterSubCategory,
		ComputeOndemand:   c.Cost,
	})
	if err != nil {
		return Recommendation{}, false, err
	}

	return Recommendation{
		Key:              RecommendationKey(KindUnderReservedResource, c.ResourceID),
		Kind:             KindUnderReservedResource,
		TargetResourceID: c.ResourceID,
		Savings:          savings,
		Currency:         c.CostCurrency,
		Source:           SourceRetailEstimate,
		Lookback:         lookback,
		AsOfRun:          runID,
		DetailJSON:       string(detail),
	}, true, nil
}

// ReservationEstimateRecommendationDisk decides the under-reserved-resource finding for one
// Premium SSD managed disk. It anchors the no-FX saving to the disk's real billed
// on-demand spend (c.Cost) and joins the retail reservation on tier|storageType|region (the
// service resolved c.DiskTier + c.DiskStorageType before calling). It is PURE (no I/O).
//
// The KEY difference from the VM/DB path is the annualization factor: a disk's on-demand rate
// is MONTHLY (unit 1/Month), so it is annualized ×12 (reservationFractionMoneyMonthly), NOT
// ×8760. Reusing the hourly factor on a monthly rate would be a 730× error that fakes a ~100%
// saving. The reservation row's retailPrice is still the full 1-Year term total, used AS-IS.
//
// Worked example (P30 LRS, cost=200, ondemandMonthlyUSD=148.68, reservedAnnualUSD=1695):
//
//	ondemandAnnualUSD = 148.68 × 12          = 1784.16
//	fraction          = 1 − 1695/1784.16     = 0.049973...   (~5%)
//	savings_amount       = 200 × 0.049973       = 9.994619...   (micro-rounded)
//
// (A ×8760 annualization would give fraction ≈ 0.9987 — a fake ~100% saving.)
//
// Returns (rec, true, nil) for a positive-saving finding; (zero, false, nil) when there is no
// finding; an error only if the detail JSON cannot be marshaled.
func ReservationEstimateRecommendationDisk(c ReservationEstimateCandidate, ondemandMonthlyUSD, reservedAnnualUSD float64, lookback, runID string) (Recommendation, bool, error) {
	fraction, savings, ok := reservationFractionMoneyMonthly(c.Cost, ondemandMonthlyUSD, reservedAnnualUSD, Currency(c.CostCurrency))
	if !ok {
		return Recommendation{}, false, nil
	}

	detail, err := json.Marshal(reservationEstimateDetail{
		// SKU intentionally left empty for disks: the tier lives in DiskTier; SKU is
		// reserved for an ARM sku name (as the VM/DB builders set it).
		Type:               c.Type,
		Region:             c.Region,
		Term:               reservationTerm1Year,
		ReservedAnnualUSD:  reservedAnnualUSD,
		Fraction:           fraction,
		OndemandCost:       c.Cost,
		DiskTier:           c.DiskTier,
		StorageType:        c.DiskStorageType,
		OndemandMonthlyUSD: ondemandMonthlyUSD,
	})
	if err != nil {
		return Recommendation{}, false, err
	}

	return Recommendation{
		Key:              RecommendationKey(KindUnderReservedResource, c.ResourceID),
		Kind:             KindUnderReservedResource,
		TargetResourceID: c.ResourceID,
		Savings:          savings,
		Currency:         c.CostCurrency,
		Source:           SourceRetailEstimate,
		Lookback:         lookback,
		AsOfRun:          runID,
		DetailJSON:       string(detail),
	}, true, nil
}

// FoldReservationCorroboration attaches Azure's family-level reservation NetSavings /
// RecommendedQuantityNormalized to each per-resource under-reserved-resource finding as a
// cross-check in detail_json, WITHOUT ever touching Savings (cross-check only, different
// granularity — never summed/prorated). It returns a NEW non-nil slice; input is not mutated.
// Match key is (subscription, ISF-family): family = familyByResourceID[rec.TargetResourceID];
// sub = ParseARMID(rec.TargetResourceID).SubscriptionID; a reservation row matches when
// row.InstanceFlexibilityGroup == family AND its sub (lower(PropertySubscriptionID) or
// QueriedSubscriptionID when the former is empty) == sub. When several rows match, the pick is a
// TOTAL order: MAX RecommendedQuantityNormalized, then larger NetSavings, then SKU ascending.
// family=="" or no matching row => Corroboration{Available:false}.
func FoldReservationCorroboration(estimatorRecs []Recommendation, rows []ReservationRecommendationRow, familyByResourceID map[string]string) ([]Recommendation, error) {
	out := make([]Recommendation, 0, len(estimatorRecs))
	for _, rec := range estimatorRecs {
		if rec.Kind != KindUnderReservedResource {
			out = append(out, rec)
			continue
		}
		var detail reservationEstimateDetail
		if err := json.Unmarshal([]byte(rec.DetailJSON), &detail); err != nil {
			return nil, fmt.Errorf("unmarshaling reservation estimate detail for %s: %w", rec.TargetResourceID, err)
		}
		family := familyByResourceID[rec.TargetResourceID]
		if family == "" {
			detail.Corroboration = &reservationCorroboration{Available: false}
		} else {
			sub := ParseARMID(rec.TargetResourceID).SubscriptionID
			var best *ReservationRecommendationRow
			for i := range rows {
				row := rows[i]
				rowSub := strings.ToLower(row.PropertySubscriptionID)
				if rowSub == "" {
					rowSub = row.QueriedSubscriptionID
				}
				if rowSub != sub || row.InstanceFlexibilityGroup != family {
					continue
				}
				if best == nil || moreCorroborative(row, *best) {
					r := row
					best = &r
				}
			}
			if best == nil {
				detail.Corroboration = &reservationCorroboration{Available: false}
			} else {
				detail.Corroboration = &reservationCorroboration{
					Available:                     true,
					NetSavings:                    best.NetSavings,
					RecommendedQuantityNormalized: best.RecommendedQuantityNormalized,
					Source:                        SourceReservationAPI,
					Family:                        family,
				}
			}
		}
		b, err := json.Marshal(detail)
		if err != nil {
			return nil, fmt.Errorf("marshaling corroborated detail for %s: %w", rec.TargetResourceID, err)
		}
		rec.DetailJSON = string(b)
		out = append(out, rec)
	}
	return out, nil
}

// moreCorroborative reports whether a outranks b under the total order documented on
// FoldReservationCorroboration (max RQN, then max NetSavings, then SKU ascending).
func moreCorroborative(a, b ReservationRecommendationRow) bool {
	if a.RecommendedQuantityNormalized != b.RecommendedQuantityNormalized {
		return a.RecommendedQuantityNormalized > b.RecommendedQuantityNormalized
	}
	if a.NetSavings != b.NetSavings {
		return a.NetSavings > b.NetSavings
	}
	return a.SKU < b.SKU
}
