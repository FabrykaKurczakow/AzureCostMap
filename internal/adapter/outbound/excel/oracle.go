// Package excel is an outbound adapter that parses the resource-granular cost
// export (the "oracle") the reconcile command ties the graph against. The export
// is an .xlsx with one header row; columns are located by header NAME, never by
// position, so a re-ordered or extra-column export still parses.
package excel

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Required header names in the oracle export. Columns are mapped by these names,
// not by position — a missing one is a fail-loud error.
const (
	headerSubscriptionID   = "SubscriptionId"
	headerSubscriptionName = "subscriptionName"
	headerChargeType       = "chargeType"
	headerAmount           = "paygCostInBillingCurrency"
	headerCurrency         = "billingCurrency"
)

// SubChargeKey identifies one (subscription, charge-type) cell of the oracle: the
// finest grain the export is summed to per subscription.
type SubChargeKey struct {
	SubscriptionID string // lowercased GUID; "" is the tenant-gap bucket, never keyed here
	ChargeType     string
}

// OracleResult is the parsed, summed oracle export. Amounts are
// paygCostInBillingCurrency, in currency (the billingCurrency every row, gap rows
// included, carries). Blank-SubscriptionId rows (M365 / tenant-level
// spend that is not REST-extractable per resource) are pooled into gap, separate
// from the per-subscription, reconcilable totals.
type OracleResult struct {
	byKey       map[SubChargeKey]float64 // per (subID, chargeType) amount, non-blank subs only
	displayName map[string]string        // subID → subscriptionName (display only)
	gap         float64                  // Σ blank-SubscriptionId rows (M365 / tenant gap)
	currency    model.Currency
}

// ParseOracle opens the .xlsx at path, reads the FIRST sheet by index, maps the
// five required columns by header name, and returns the summed result. A missing
// required header, an unreadable file, a non-empty unparseable amount, or a row
// (blank-subscription gap rows included) whose billingCurrency is not a valid code or
// differs from the first row's is a fail-loud (%w-wrapped) error. Empty amounts are treated as
// 0.0. The amount column (paygCostInBillingCurrency) must be an UNFORMATTED numeric
// cell; a currency-formatted re-save makes strconv.ParseFloat fail loud. Amounts per
// (subscription, charge-type) are ACCUMULATED, never overwritten — a single
// subscription can contribute many rows of the same charge type.
func ParseOracle(path string) (res *OracleResult, err error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("opening oracle %q: %w", path, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("closing oracle %q: %w", path, cerr)
		}
	}()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, fmt.Errorf("oracle %q has no sheets", path)
	}
	sheet := sheets[0]

	rows, err := f.GetRows(sheet)
	if err != nil {
		return nil, fmt.Errorf("reading rows from sheet %q: %w", sheet, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("oracle sheet %q is empty (no header row)", sheet)
	}

	idx, err := headerIndices(rows[0])
	if err != nil {
		return nil, err
	}

	res = &OracleResult{
		byKey:       make(map[SubChargeKey]float64),
		displayName: make(map[string]string),
	}
	for i, row := range rows[1:] {
		if aerr := res.addRow(row, idx, i+2); aerr != nil {
			return nil, aerr
		}
	}
	return res, nil
}

// headerIndices scans the header row and returns the column index of each
// required header by name. A missing header is a fail-loud error naming it.
func headerIndices(header []string) (map[string]int, error) {
	pos := make(map[string]int, len(header))
	for i, cell := range header {
		pos[strings.TrimSpace(cell)] = i
	}
	required := []string{headerSubscriptionID, headerSubscriptionName, headerChargeType, headerAmount, headerCurrency}
	idx := make(map[string]int, len(required))
	for _, name := range required {
		i, ok := pos[name]
		if !ok {
			return nil, fmt.Errorf("oracle is missing required header %q: %w", name, errMissingHeader)
		}
		idx[name] = i
	}
	return idx, nil
}

// errMissingHeader sentinels a required-column absence so callers/tests can match
// it with errors.Is.
var errMissingHeader = fmt.Errorf("required header not found")

// addRow parses one data row and accumulates its amount into the right bucket.
// rowNum is the 1-based spreadsheet row (for error messages). A short row (fewer
// cells than the needed index) reads the missing cell as empty.
func (r *OracleResult) addRow(row []string, idx map[string]int, rowNum int) error {
	subID := strings.ToLower(strings.TrimSpace(cellAt(row, idx[headerSubscriptionID])))
	name := strings.TrimSpace(cellAt(row, idx[headerSubscriptionName]))
	chargeType := strings.TrimSpace(cellAt(row, idx[headerChargeType]))
	raw := strings.TrimSpace(cellAt(row, idx[headerAmount]))

	var amount float64
	if raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return fmt.Errorf("parsing %s %q at row %d: %w", headerAmount, raw, rowNum, err)
		}
		amount = v
	}

	ccy, err := model.ParseCurrency(cellAt(row, idx[headerCurrency]))
	if err != nil {
		return fmt.Errorf("%s at row %d: %w", headerCurrency, rowNum, err)
	}
	switch {
	case r.currency == "":
		r.currency = ccy
	case ccy != r.currency:
		return fmt.Errorf("%s at row %d is %s but earlier rows are %s: %w", headerCurrency, rowNum, ccy, r.currency, model.ErrCurrencyMismatch)
	}

	if subID == "" {
		// Blank SubscriptionId ⇒ M365 / tenant-level gap bucket (SUM).
		r.gap += amount
		return nil
	}

	r.byKey[SubChargeKey{SubscriptionID: subID, ChargeType: chargeType}] += amount
	if name != "" {
		r.displayName[subID] = name
	}
	return nil
}

// cellAt returns the cell at i, or "" when the row is too short.
func cellAt(row []string, i int) string {
	if i < 0 || i >= len(row) {
		return ""
	}
	return row[i]
}

// Currency returns the billingCurrency of the export's rows; "" when it has no data
// rows.
func (r *OracleResult) Currency() model.Currency {
	return r.currency
}

// ByKey returns the per-(subscription, charge-type) sums for non-blank
// subscriptions. The returned map is the live internal map; treat it as read-only.
func (r *OracleResult) ByKey() map[SubChargeKey]float64 {
	return r.byKey
}

// PerSubTotals returns the total per subscription across all charge types
// (non-blank subscriptions only).
func (r *OracleResult) PerSubTotals() map[string]float64 {
	out := make(map[string]float64)
	for k, amount := range r.byKey {
		out[k.SubscriptionID] += amount
	}
	return out
}

// DisplayName returns the subscriptionName carried for a subscription id (display
// only), or "" when none was seen.
func (r *OracleResult) DisplayName(subID string) string {
	return r.displayName[subID]
}

// Reconcilable returns the grand total of the per-subscription (non-blank) buckets
// — the portion that must tie to the graph.
func (r *OracleResult) Reconcilable() float64 {
	var total float64
	for _, amount := range r.byKey {
		total += amount
	}
	return total
}

// Gap returns the blank-SubscriptionId total (M365 / tenant-level spend that is
// not REST-extractable per resource). It is reported as an explained gap, never a
// reconciliation failure.
func (r *OracleResult) Gap() float64 {
	return r.gap
}

// Grand returns the full export total: Reconcilable + Gap.
func (r *OracleResult) Grand() float64 {
	return r.Reconcilable() + r.gap
}
