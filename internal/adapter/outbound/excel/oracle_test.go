package excel

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const eps = 1e-9

// writeXLSX builds a synthetic .xlsx in a temp dir from a header row + data rows,
// writing into the first (index-0) sheet, and returns its path. The header is
// placed with leading/extra columns so the parser MUST map by name, not position.
func writeXLSX(t *testing.T, header []string, rows [][]string) string {
	t.Helper()
	f := excelize.NewFile()
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("closing builder file: %v", err)
		}
	}()

	sheet := f.GetSheetList()[0] // "Sheet1" — the first sheet by index
	all := append([][]string{header}, rows...)
	for r, row := range all {
		for c, val := range row {
			cell, err := excelize.CoordinatesToCellName(c+1, r+1)
			if err != nil {
				t.Fatalf("cell name: %v", err)
			}
			if err := f.SetCellValue(sheet, cell, val); err != nil {
				t.Fatalf("set cell %s: %v", cell, err)
			}
		}
	}

	path := filepath.Join(t.TempDir(), "oracle.xlsx")
	if err := f.SaveAs(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	return path
}

// goodHeader places the five required columns at non-trivial, non-sequential
// positions with leading/interleaved decoy columns, proving header-NAME mapping.
func goodHeader() []string {
	return []string{
		"lead-decoy-0",         // 0
		"another-decoy-1",      // 1
		headerChargeType,       // 2  chargeType
		"mid-decoy-3",          // 3
		headerAmount,           // 4  paygCostInBillingCurrency
		"mid-decoy-5",          // 5
		headerSubscriptionName, // 6  subscriptionName
		"mid-decoy-7",          // 7
		headerSubscriptionID,   // 8  SubscriptionId
		headerCurrency,         // 9  billingCurrency
		"trail-decoy-10",       // 10
	}
}

// row builds an EUR data row aligned to goodHeader's positions.
func row(chargeType, amount, subName, subID string) []string {
	return rowIn("EUR", chargeType, amount, subName, subID)
}

// rowIn builds a data row in currency ccy aligned to goodHeader's positions.
func rowIn(ccy, chargeType, amount, subName, subID string) []string {
	return []string{"x", "x", chargeType, "x", amount, "x", subName, "x", subID, ccy, "x"}
}

func TestOracle_RequiresBillingCurrency(t *testing.T) {
	t.Parallel()
	header := goodHeader()
	header[9] = "not-the-currency-column"
	if _, err := ParseOracle(writeXLSX(t, header, [][]string{row("Usage", "1.00", "x", "SUB-AAA")})); !errors.Is(err, errMissingHeader) {
		t.Fatalf("err = %v, want errMissingHeader", err)
	}
}

func TestOracle_CurrencyMismatchFails(t *testing.T) {
	t.Parallel()
	res, err := ParseOracle(writeXLSX(t, goodHeader(), [][]string{
		rowIn("PLN", "Usage", "1.00", "x", "SUB-AAA"),
		rowIn("PLN", "Usage", "2.00", "", ""),
	}))
	if err != nil || res.Currency() != "PLN" {
		t.Fatalf("currency = %v, err %v; want PLN", res, err)
	}
	_, err = ParseOracle(writeXLSX(t, goodHeader(), [][]string{
		rowIn("PLN", "Usage", "1.00", "x", "SUB-AAA"),
		rowIn("EUR", "Usage", "2.00", "x", "SUB-BBB"),
	}))
	if !errors.Is(err, model.ErrCurrencyMismatch) || !contains(err.Error(), "row 3") {
		t.Fatalf("err = %v, want ErrCurrencyMismatch naming row 3", err)
	}
}

// TestOracle_GapRowCurrencyChecked: blank-subscription gap rows count toward Grand, so
// their currency is parsed and checked like every other row's.
func TestOracle_GapRowCurrencyChecked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		rows    [][]string
		wantErr error
	}{
		{"gap row in another currency", [][]string{rowIn("PLN", "Usage", "1.00", "x", "SUB-AAA"), rowIn("EUR", "Usage", "2.00", "", "")},
			model.ErrCurrencyMismatch},
		{"gap row before the subscription rows", [][]string{rowIn("EUR", "Usage", "2.00", "", ""), rowIn("PLN", "Usage", "1.00", "x", "SUB-AAA")},
			model.ErrCurrencyMismatch},
		{"gap row with a blank currency", [][]string{rowIn("PLN", "Usage", "1.00", "x", "SUB-AAA"), rowIn("", "Usage", "2.00", "", "")},
			model.ErrNoCurrency},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseOracle(writeXLSX(t, goodHeader(), tt.rows))
			if !errors.Is(err, tt.wantErr) || !contains(err.Error(), "row 3") {
				t.Fatalf("err = %v, want %v naming row 3", err, tt.wantErr)
			}
		})
	}
	res, err := ParseOracle(writeXLSX(t, goodHeader(), [][]string{rowIn("JPY", "Usage", "5", "", "")}))
	if err != nil || res.Currency() != "JPY" {
		t.Fatalf("gap-only export currency = %v, err %v; want JPY", res, err)
	}
}

func TestParseOracle_SumsAndBuckets(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		// sub-aaa: Usage 100.50 + 0.50 = 101.00, Purchase 25.25 ⇒ per-sub 126.25
		row("Usage", "100.50", "Alpha Sub", "SUB-AAA"),
		row("Purchase", "25.25", "Alpha Sub", "SUB-AAA"),
		// a second Usage row on sub-aaa proves accumulation (SUM not overwrite)
		row("Usage", "0.50", "Alpha Sub", "SUB-AAA"),
		// sub-bbb: Usage 40.00
		row("Usage", "40.00", "Beta Sub", "SUB-BBB"),
		// blank SubscriptionId ⇒ M365 / tenant gap bucket
		row("Usage", "7.00", "", ""),
	}
	path := writeXLSX(t, goodHeader(), rows)

	res, err := ParseOracle(path)
	if err != nil {
		t.Fatalf("ParseOracle: %v", err)
	}

	// (1) per-(sub, charge-type) sums exact; Usage 100.50+0.50 = 101.00.
	if got := res.ByKey()[SubChargeKey{"sub-aaa", "Usage"}]; !nearly(got, 101.00) {
		t.Errorf("sub-aaa Usage = %v, want 101.00", got)
	}
	if got := res.ByKey()[SubChargeKey{"sub-aaa", "Purchase"}]; !nearly(got, 25.25) {
		t.Errorf("sub-aaa Purchase = %v, want 25.25", got)
	}
	if got := res.ByKey()[SubChargeKey{"sub-bbb", "Usage"}]; !nearly(got, 40.00) {
		t.Errorf("sub-bbb Usage = %v, want 40.00", got)
	}

	// per-sub totals across charge types: 101.00 + 25.25 = 126.25.
	if got := res.PerSubTotals()["sub-aaa"]; !nearly(got, 126.25) {
		t.Errorf("sub-aaa total = %v, want 126.25", got)
	}

	// (2) blank-SubscriptionId ⇒ gap bucket exact.
	if got := res.Gap(); !nearly(got, 7.00) {
		t.Errorf("gap = %v, want 7.00", got)
	}

	// reconcilable = 126.25 + 40.00 = 166.25.
	if got := res.Reconcilable(); !nearly(got, 166.25) {
		t.Errorf("reconcilable = %v, want 166.25", got)
	}

	// (3) tie-out: reconcilable + gap == grand = 166.25 + 7.00 = 173.25.
	if got := res.Grand(); !nearly(got, 173.25) {
		t.Errorf("grand = %v, want 173.25", got)
	}
	if !nearly(res.Reconcilable()+res.Gap(), res.Grand()) {
		t.Errorf("reconcilable+gap (%v) != grand (%v)", res.Reconcilable()+res.Gap(), res.Grand())
	}

	// display names carried (lowercased GUID key).
	if got := res.DisplayName("sub-aaa"); got != "Alpha Sub" {
		t.Errorf("display name sub-aaa = %q, want %q", got, "Alpha Sub")
	}
	if got := res.DisplayName("sub-bbb"); got != "Beta Sub" {
		t.Errorf("display name sub-bbb = %q, want %q", got, "Beta Sub")
	}
}

func TestParseOracle_MissingHeaderFailsLoud(t *testing.T) {
	t.Parallel()

	// Drop the SubscriptionId header (replace it with a decoy) — must fail loud.
	header := goodHeader()
	header[8] = "not-the-sub-id-column"
	path := writeXLSX(t, header, [][]string{row("Usage", "1.00", "x", "SUB-AAA")})

	_, err := ParseOracle(path)
	if err == nil {
		t.Fatal("expected error for missing SubscriptionId header")
	}
	if !errors.Is(err, errMissingHeader) {
		t.Errorf("error not errMissingHeader: %v", err)
	}
	if !contains(err.Error(), headerSubscriptionID) {
		t.Errorf("error %q does not name the missing header %q", err, headerSubscriptionID)
	}
}

func nearly(a, b float64) bool {
	d := a - b
	return d < eps && d > -eps
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
