package focuscsv

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Placeholder ids and names only: no tenant data in fixtures.
const placeholderResource = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-example/providers/Microsoft.Compute/virtualMachines/vm-example"

func sampleRow(key string, billed, effective float64) model.FOCUSRow {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	return model.FOCUSRow{
		Key:                key,
		BillingPeriodStart: start,
		BillingPeriodEnd:   end,
		ChargePeriodStart:  start,
		ChargePeriodEnd:    end,
		BilledCost:         billed,
		EffectiveCost:      effective,
		BillingCurrency:    "EUR",
		ChargeCategory:     "Usage",
		ResourceID:         placeholderResource,
		ResourceName:       "vm-example",
		ResourceType:       "microsoft.compute/virtualmachines",
		SubAccountID:       "00000000-0000-0000-0000-000000000000",
		SubAccountName:     "sub-example",
		RegionID:           "westeurope",
		PricingCategory:    "Standard",
		ServiceCategory:    "Compute",
		Environment:        "dev",
		Hierarchy:          []string{"example", "compute"},
	}
}

// testKeys is the hierarchy sampleRow is written against.
var testKeys = []string{"solution", "component"}

// writeStdout runs the writer in stdout mode and parses the result.
func writeStdout(t *testing.T, rows []model.FOCUSRow) (raw string, recs [][]string) {
	t.Helper()
	var buf bytes.Buffer
	if err := New("", &buf).WriteFOCUS(context.Background(), testKeys, rows); err != nil {
		t.Fatalf("WriteFOCUS: %v", err)
	}
	recs, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	if err != nil {
		t.Fatalf("reading written csv: %v", err)
	}
	return buf.String(), recs
}

func colIndex(t *testing.T, name string) int {
	t.Helper()
	i := slices.Index(model.FOCUSColumns(testKeys), name)
	if i < 0 {
		t.Fatalf("column %q not in FOCUSColumns", name)
	}
	return i
}

func TestWriteFOCUS_HeaderIsColumnList(t *testing.T) {
	t.Parallel()
	out, recs := writeStdout(t, []model.FOCUSRow{sampleRow("k1", 1, 1)})
	wantHeader := strings.Join(model.FOCUSColumns(testKeys), ",")
	if first, _, _ := strings.Cut(out, "\n"); first != wantHeader {
		t.Fatalf("first line = %q, want %q", first, wantHeader)
	}
	if len(recs) != 2 {
		t.Fatalf("records = %d, want header + 1 row", len(recs))
	}
	if len(recs[1]) != len(model.FOCUSColumns(testKeys)) {
		t.Fatalf("row has %d fields, want %d", len(recs[1]), len(model.FOCUSColumns(testKeys)))
	}
}

func TestWriteFOCUS_FieldsInColumnOrder(t *testing.T) {
	t.Parallel()
	r := sampleRow("k1", 1.5, 2.5)
	r.ChargeClass = "Correction"
	r.CommitmentDiscountCategory = "Usage"
	r.CommitmentDiscountID = "/providers/Microsoft.Capacity/reservationOrders/order-example"
	r.CommitmentDiscountStatus = "Used"
	r.CommitmentDiscountType = "Reservation"
	r.ChargeDescription = "Usage (Compute)"
	r.HostProviderName = "host-example"
	r.RegionName = "West Europe"
	r.ServiceProviderName = "provider-example"
	r.SubAccountType = "Subscription"
	r.Tags = `{"env":"dev","note":"a, \"quoted\" value"}`
	_, recs := writeStdout(t, []model.FOCUSRow{r})
	got := recs[1]
	want := map[string]string{
		"BillingPeriodStart":         "2026-01-01T00:00:00Z",
		"BillingPeriodEnd":           "2026-02-01T00:00:00Z",
		"ChargePeriodStart":          "2026-01-01T00:00:00Z",
		"ChargePeriodEnd":            "2026-02-01T00:00:00Z",
		"BilledCost":                 "1.5",
		"EffectiveCost":              "2.5",
		"BillingCurrency":            "EUR",
		"ChargeCategory":             "Usage",
		"ChargeClass":                "Correction",
		"ResourceId":                 placeholderResource,
		"ResourceName":               "vm-example",
		"ResourceType":               "microsoft.compute/virtualmachines",
		"SubAccountId":               "00000000-0000-0000-0000-000000000000",
		"SubAccountName":             "sub-example",
		"RegionId":                   "westeurope",
		"CommitmentDiscountCategory": "Usage",
		"CommitmentDiscountId":       "/providers/Microsoft.Capacity/reservationOrders/order-example",
		"CommitmentDiscountStatus":   "Used",
		"CommitmentDiscountType":     "Reservation",
		"PricingCategory":            "Standard",
		"ServiceCategory":            "Compute",
		"ChargeDescription":          "Usage (Compute)",
		"HostProviderName":           "host-example",
		"RegionName":                 "West Europe",
		"ServiceProviderName":        "provider-example",
		"SubAccountType":             "Subscription",
		"Tags":                       `{"env":"dev","note":"a, \"quoted\" value"}`,
		"x_Environment":              "dev",
		"x_Solution":                 "example",
		"x_Component":                "compute",
	}
	if len(want) != len(model.FOCUSColumns(testKeys)) {
		t.Fatalf("test covers %d columns, FOCUSColumns has %d", len(want), len(model.FOCUSColumns(testKeys)))
	}
	for name, w := range want {
		if g := got[colIndex(t, name)]; g != w {
			t.Errorf("%s = %q, want %q", name, g, w)
		}
	}
}

// TestWriteFOCUS_BillingCurrencyAsGiven: a JPY row is written with its own currency and
// its whole-yen amounts unchanged.
func TestWriteFOCUS_BillingCurrencyAsGiven(t *testing.T) {
	t.Parallel()
	r := sampleRow("k1", 3150, 3150)
	r.BillingCurrency = "JPY"
	_, recs := writeStdout(t, []model.FOCUSRow{r})
	if got := recs[1][colIndex(t, "BillingCurrency")]; got != "JPY" {
		t.Errorf("BillingCurrency = %q, want JPY", got)
	}
	if got := recs[1][colIndex(t, "BilledCost")]; got != "3150" {
		t.Errorf("BilledCost = %q, want 3150", got)
	}
}

func TestWriteFOCUS_TimestampsRFC3339UTC(t *testing.T) {
	t.Parallel()
	r := sampleRow("k1", 0, 0)
	warsaw := time.FixedZone("UTC+1", 3600)
	r.BillingPeriodStart = time.Date(2026, 1, 1, 1, 0, 0, 0, warsaw) // same instant as 00:00Z
	_, recs := writeStdout(t, []model.FOCUSRow{r})
	if g := recs[1][colIndex(t, "BillingPeriodStart")]; g != "2026-01-01T00:00:00Z" {
		t.Fatalf("BillingPeriodStart = %q, want 2026-01-01T00:00:00Z", g)
	}
}

func TestWriteFOCUS_AmountsFullPrecisionRoundTrip(t *testing.T) {
	t.Parallel()
	x, y := 0.1, 0.2 // float64 variables: the constant 0.1 + 0.2 would be exactly 0.3
	amounts := []struct {
		v    float64
		want string // exact text, where pinned
	}{
		{-0.3, "-0.3"},
		{x + y, "0.30000000000000004"},
		{0.40, "0.4"},
		{0, "0"},
		{12.123456789, "12.123456789"}, // more than 6 decimals, not rounded to the micro
		{1234.5678901234, ""},
		{-64.85, "-64.85"},
		{5e-7, ""},
	}
	rows := make([]model.FOCUSRow, 0, len(amounts))
	for i, a := range amounts {
		rows = append(rows, sampleRow("k"+strconv.Itoa(i), a.v, -a.v))
	}
	_, recs := writeStdout(t, rows)
	billed, effective := colIndex(t, "BilledCost"), colIndex(t, "EffectiveCost")
	for i, a := range amounts {
		rec := recs[i+1]
		if a.want != "" && rec[billed] != a.want {
			t.Errorf("BilledCost text for %v = %q, want %q", a.v, rec[billed], a.want)
		}
		for _, c := range []struct {
			text string
			want float64
		}{{rec[billed], a.v}, {rec[effective], -a.v}} {
			got, err := strconv.ParseFloat(c.text, 64)
			if err != nil {
				t.Fatalf("ParseFloat(%q): %v", c.text, err)
			}
			if math.Float64bits(got) != math.Float64bits(c.want) {
				t.Errorf("ParseFloat(%q) = %v, want exactly %v", c.text, got, c.want)
			}
		}
	}
}

// TestWriteFOCUS_FreeTextEscaped: plain text round-trips unchanged; a free-text value
// starting with a formula character gets a leading "'" in every free-text column.
func TestWriteFOCUS_FreeTextEscaped(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"name, with comma", "name, with comma"},
		{`name "with" quotes`, `name "with" quotes`},
		{"name\nwith newline", "name\nwith newline"},
		{"zażółć gęślą jaźń ✓", "zażółć gęślą jaźń ✓"},
		{" leading space", " leading space"},
		{"", ""},
		{"a=b", "a=b"},
		{`=HYPERLINK("http://x","y")`, `'=HYPERLINK("http://x","y")`},
		{"+1", "'+1"},
		{"@cmd", "'@cmd"},
		{"-2", "'-2"},
		{"\tx", "'\tx"},
		{"\rx", "'\rx"},
	}
	rows := make([]model.FOCUSRow, 0, len(cases))
	for i, c := range cases {
		r := sampleRow("k"+strconv.Itoa(i), -1, -1)
		r.ResourceName, r.SubAccountName, r.Tags = c.in, c.in, c.in
		r.Environment, r.Hierarchy = c.in, []string{c.in, c.in}
		r.ChargeDescription = c.in // not a free-text column in scope: written as stored
		rows = append(rows, r)
	}
	_, recs := writeStdout(t, rows)
	cols := []string{"ResourceName", "SubAccountName", "Tags", "x_Environment", "x_Solution", "x_Component"}
	for i, c := range cases {
		rec := recs[i+1]
		for _, col := range cols {
			if got := rec[colIndex(t, col)]; got != c.want {
				t.Errorf("row %d %s = %q, want %q", i, col, got, c.want)
			}
		}
		if got := rec[colIndex(t, "ChargeDescription")]; got != c.in {
			t.Errorf("row %d ChargeDescription = %q, want unchanged %q", i, got, c.in)
		}
		if got := rec[colIndex(t, "BilledCost")]; got != "-1" {
			t.Errorf("row %d BilledCost = %q, want -1 (amounts never escaped)", i, got)
		}
	}
}

// TestWriteFOCUS_HierarchyColumns: one x_<level> column per key, in key order, after
// x_Environment — none with 0 levels; a row with the wrong number of values fails
// before anything is written.
func TestWriteFOCUS_HierarchyColumns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		keys     []string
		values   []string
		wantCols []string
	}{
		{"zero levels", []string{}, nil, []string{"x_Environment"}},
		{"four levels", []string{"bu", "solution", "team-name", "component"}, []string{"retail", "shop", "web", "frontend"},
			[]string{"x_Environment", "x_Bu", "x_Solution", "x_Team_name", "x_Component"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := sampleRow("k1", 1, 1)
			r.Hierarchy = tc.values
			var buf bytes.Buffer
			if err := New("", &buf).WriteFOCUS(context.Background(), tc.keys, []model.FOCUSRow{r}); err != nil {
				t.Fatalf("WriteFOCUS: %v", err)
			}
			recs, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
			if err != nil {
				t.Fatalf("reading csv: %v", err)
			}
			header, row := recs[0], recs[1]
			envAt := slices.Index(header, "x_Environment")
			if got := header[envAt:]; !slices.Equal(got, tc.wantCols) {
				t.Fatalf("trailing header = %v, want %v", got, tc.wantCols)
			}
			if got := row[envAt+1:]; len(got) != len(tc.values) || (len(got) > 0 && !slices.Equal(got, tc.values)) {
				t.Fatalf("level values = %v, want %v", got, tc.values)
			}
		})
	}

	var buf bytes.Buffer
	short := sampleRow("short-key", 1, 1)
	short.Hierarchy = []string{"only-one"}
	err := New("", &buf).WriteFOCUS(context.Background(), testKeys, []model.FOCUSRow{short})
	if err == nil || !strings.Contains(err.Error(), "short-key") || buf.Len() != 0 {
		t.Fatalf("err = %v, %d bytes written; want an error naming the key and nothing written", err, buf.Len())
	}
}

func TestWriteFOCUS_NonFiniteAmountFailsAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		var buf bytes.Buffer
		rows := []model.FOCUSRow{sampleRow("good", 1, 1), sampleRow("bad-key", v, 1)}
		err := New("", &buf).WriteFOCUS(context.Background(), testKeys, rows)
		if err == nil || !strings.Contains(err.Error(), "bad-key") {
			t.Fatalf("amount %v: err = %v, want an error naming the key", v, err)
		}
		if buf.Len() != 0 {
			t.Fatalf("amount %v: %d bytes reached stdout, want 0", v, buf.Len())
		}
	}
}

// dirEntries returns the exact names in dir.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func TestNew_CreatesNoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_ = New(filepath.Join(dir, "export.csv"), io.Discard)
	if got := dirEntries(t, dir); len(got) != 0 {
		t.Fatalf("New created %v, want nothing before WriteFOCUS", got)
	}
}

func TestWriteFOCUS_OutWritesFileAndNoTemp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "export.csv")
	var stdout bytes.Buffer
	if err := New(out, &stdout).WriteFOCUS(context.Background(), testKeys, []model.FOCUSRow{sampleRow("k1", -0.3, -0.3)}); err != nil {
		t.Fatalf("WriteFOCUS: %v", err)
	}
	if got := dirEntries(t, dir); !slices.Equal(got, []string{"export.csv"}) {
		t.Fatalf("dir = %v, want only export.csv", got)
	}
	if stdout.Len() != 0 {
		t.Fatalf("%d bytes went to stdout with --out set", stdout.Len())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), strings.Join(model.FOCUSColumns(testKeys), ",")+"\n") {
		t.Fatalf("file does not start with the header")
	}
}

func TestWriteFOCUS_OutReplacesExistingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "export.csv")
	if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(out, io.Discard).WriteFOCUS(context.Background(), testKeys, []model.FOCUSRow{sampleRow("k1", 1, 1)}); err != nil {
		t.Fatalf("WriteFOCUS: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == "old" {
		t.Fatal("existing --out was not replaced")
	}
	if got := dirEntries(t, dir); !slices.Equal(got, []string{"export.csv"}) {
		t.Fatalf("dir = %v, want only export.csv", got)
	}
}

func TestWriteFOCUS_OutFormatFailureLeavesOutUnchanged(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		dir := t.TempDir()
		out := filepath.Join(dir, "export.csv")
		want := []string{}
		if existing {
			if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			want = []string{"export.csv"}
		}
		rows := []model.FOCUSRow{sampleRow("good", 1, 1), sampleRow("bad-key", math.NaN(), 1)}
		if err := New(out, io.Discard).WriteFOCUS(context.Background(), testKeys, rows); err == nil {
			t.Fatal("want an error for a NaN amount")
		}
		assertOutUnchanged(t, dir, out, existing, want)
	}
}

// assertOutUnchanged checks dir holds exactly want and that an existing out still
// holds "old".
func assertOutUnchanged(t *testing.T, dir, out string, existing bool, want []string) {
	t.Helper()
	if got := dirEntries(t, dir); !slices.Equal(got, want) {
		t.Fatalf("dir = %v, want %v (no temp file)", got, want)
	}
	if !existing {
		return
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "old" {
		t.Fatalf("existing --out content = %q, want %q", b, "old")
	}
}

func TestWriteFileAtomic_MidWriteFailure(t *testing.T) {
	t.Parallel()
	errDisk := errors.New("disk full")
	for _, existing := range []bool{false, true} {
		dir := t.TempDir()
		out := filepath.Join(dir, "export.csv")
		want := []string{}
		if existing {
			if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			want = []string{"export.csv"}
		}
		err := writeFileAtomic(out, func(w io.Writer) error {
			if _, err := io.WriteString(w, "partial,row\n"); err != nil {
				return err
			}
			return errDisk
		})
		if !errors.Is(err, errDisk) {
			t.Fatalf("existing=%v: err = %v, want %v", existing, err, errDisk)
		}
		assertOutUnchanged(t, dir, out, existing, want)
	}
}

func TestWriteFileAtomic_RenameFailureRemovesTemp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "export.csv")
	if err := os.Mkdir(out, 0o700); err != nil { // a directory with content cannot be replaced by a file
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomic(out, func(w io.Writer) error {
		_, werr := io.WriteString(w, "data\n")
		return werr
	})
	if err == nil {
		t.Fatal("want a rename error when --out is a non-empty directory")
	}
	if got := dirEntries(t, dir); !slices.Equal(got, []string{"export.csv"}) {
		t.Fatalf("dir = %v, want only the original export.csv directory", got)
	}
	if got := dirEntries(t, out); !slices.Equal(got, []string{"keep"}) {
		t.Fatalf("--out directory = %v, want it untouched", got)
	}
}

func TestWriteFileAtomic_MissingDirFails(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "no-such-dir", "export.csv")
	if err := writeFileAtomic(out, func(io.Writer) error { return nil }); err == nil {
		t.Fatal("want an error for a missing directory")
	}
}
