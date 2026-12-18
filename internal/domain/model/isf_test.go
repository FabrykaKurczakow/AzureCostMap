package model

import (
	"encoding/json"
	"errors"
	"testing"
)

// dsv2Rows returns the DSv2 Series premium group rows (ratios 1,2,4,8,16).
func dsv2Rows() []CatalogSKURow {
	return []CatalogSKURow{
		{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1},
		{ArmSKUName: "Standard_DS2_v2", Group: "DSv2 Series", Ratio: 2},
		{ArmSKUName: "Standard_DS3_v2", Group: "DSv2 Series", Ratio: 4},
		{ArmSKUName: "Standard_DS4_v2", Group: "DSv2 Series", Ratio: 8},
		{ArmSKUName: "Standard_DS5_v2", Group: "DSv2 Series", Ratio: 16},
	}
}

// fourGroupRows returns four DISTINCT groups: premium DSv2 + ESv4 and non-premium
// Dv2 + Ev4. Total SKU count = 5 + 2 + 5 + 2 = 14.
func fourGroupRows() []CatalogSKURow {
	rows := dsv2Rows()
	rows = append(rows,
		CatalogSKURow{ArmSKUName: "Standard_D1_v2", Group: "Dv2 Series", Ratio: 1},
		CatalogSKURow{ArmSKUName: "Standard_D2_v2", Group: "Dv2 Series", Ratio: 2},
		CatalogSKURow{ArmSKUName: "Standard_D3_v2", Group: "Dv2 Series", Ratio: 4},
		CatalogSKURow{ArmSKUName: "Standard_D4_v2", Group: "Dv2 Series", Ratio: 8},
		CatalogSKURow{ArmSKUName: "Standard_D5_v2", Group: "Dv2 Series", Ratio: 16},
		CatalogSKURow{ArmSKUName: "Standard_E2s_v4", Group: "Esv4 Series", Ratio: 1},
		CatalogSKURow{ArmSKUName: "Standard_E4s_v4", Group: "Esv4 Series", Ratio: 2},
		CatalogSKURow{ArmSKUName: "Standard_E2_v4", Group: "Ev4 Series", Ratio: 1},
		CatalogSKURow{ArmSKUName: "Standard_E4_v4", Group: "Ev4 Series", Ratio: 2},
	)
	return rows
}

func familyByGroup(t *testing.T, families []ISFFamily, group string) ISFFamily {
	t.Helper()
	for _, f := range families {
		if f.Group == group {
			return f
		}
	}
	t.Fatalf("family %q not found", group)
	return ISFFamily{}
}

func decodeRatios(t *testing.T, f ISFFamily) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	if err := json.Unmarshal([]byte(f.RatiosJSON), &out); err != nil {
		t.Fatalf("decoding ratios_json %q: %v", f.RatiosJSON, err)
	}
	return out
}

// TestDeriveISFFamilies_RatioMath pins that the ratio relationship is preserved exactly within DSv2 Series.
func TestDeriveISFFamilies_RatioMath(t *testing.T) {
	t.Parallel()

	families, err := DeriveISFFamilies(dsv2Rows())
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	dsv2 := familyByGroup(t, families, "DSv2 Series")
	ratios := decodeRatios(t, dsv2)

	if ratios["Standard_DS4_v2"] != 8 {
		t.Errorf("DS4_v2 ratio = %v, want 8", ratios["Standard_DS4_v2"])
	}
	if ratios["Standard_DS1_v2"] != 1 {
		t.Errorf("DS1_v2 ratio = %v, want 1", ratios["Standard_DS1_v2"])
	}
	if ratios["Standard_DS4_v2"] != 8*ratios["Standard_DS1_v2"] {
		t.Errorf("DS4_v2 (%v) != 8 x DS1_v2 (%v)", ratios["Standard_DS4_v2"], ratios["Standard_DS1_v2"])
	}
	if dsv2.NormalizedUnit != "Standard_DS1_v2" {
		t.Errorf("NormalizedUnit = %q, want Standard_DS1_v2 (the ratio-1 SKU)", dsv2.NormalizedUnit)
	}
}

// TestDeriveISFFamilies_PremiumNonPremiumDistinct pins group separation and
// conservation: four distinct groups stay four distinct families, every SKU
// preserved, no SKU in two groups.
func TestDeriveISFFamilies_PremiumNonPremiumDistinct(t *testing.T) {
	t.Parallel()

	rows := fourGroupRows()
	families, err := DeriveISFFamilies(rows)
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}

	if len(families) != 4 {
		t.Fatalf("got %d families, want 4 distinct groups", len(families))
	}

	// Conservation: total SKU count across families equals the input row count, and
	// no SKU appears in more than one group.
	seen := map[string]string{}
	total := 0
	for _, f := range families {
		for sku := range decodeRatios(t, f) {
			total++
			if prev, dup := seen[sku]; dup {
				t.Errorf("sku %q appears in both %q and %q (cross-group leak)", sku, prev, f.Group)
			}
			seen[sku] = f.Group
		}
	}
	if total != len(rows) {
		t.Errorf("total SKUs across families = %d, want %d (no SKU dropped on fold)", total, len(rows))
	}

	// Premium DS/ES and non-premium D/E land in different groups.
	if got, _ := MatchSKUToFamily("Standard_DS1_v2", families); got != "DSv2 Series" {
		t.Errorf("Standard_DS1_v2 -> %q, want DSv2 Series", got)
	}
	if got, _ := MatchSKUToFamily("Standard_D1_v2", families); got != "Dv2 Series" {
		t.Errorf("Standard_D1_v2 -> %q, want Dv2 Series", got)
	}
	if got, _ := MatchSKUToFamily("Standard_E2s_v4", families); got != "Esv4 Series" {
		t.Errorf("Standard_E2s_v4 -> %q, want Esv4 Series", got)
	}
	if got, _ := MatchSKUToFamily("Standard_E2_v4", families); got != "Ev4 Series" {
		t.Errorf("Standard_E2_v4 -> %q, want Ev4 Series", got)
	}
}

// TestMatchSKUToFamily pins that the SKU->family match returns the group + true for a known SKU; ("",false) and
// NO error for an unknown SKU.
func TestMatchSKUToFamily(t *testing.T) {
	t.Parallel()

	families, err := DeriveISFFamilies(fourGroupRows())
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}

	tests := []struct {
		name      string
		sku       string
		wantGroup string
		wantOK    bool
	}{
		{"known mid-tier sku", "Standard_DS3_v2", "DSv2 Series", true},
		{"known base sku", "Standard_D1_v2", "Dv2 Series", true},
		{"unknown sku", "Standard_F4s_v2", "", false},
		{"empty sku", "", "", false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			group, ok := MatchSKUToFamily(tt.sku, families)
			if group != tt.wantGroup || ok != tt.wantOK {
				t.Errorf("MatchSKUToFamily(%q) = (%q,%v), want (%q,%v)", tt.sku, group, ok, tt.wantGroup, tt.wantOK)
			}
		})
	}
}

// Deterministic RatiosJSON: the same rows in different orders yield byte-identical
// JSON (encoding/json sorts string map keys).
func TestDeriveISFFamilies_DeterministicJSON(t *testing.T) {
	t.Parallel()

	a, err := DeriveISFFamilies(dsv2Rows())
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	shuffled := []CatalogSKURow{
		{ArmSKUName: "Standard_DS5_v2", Group: "DSv2 Series", Ratio: 16},
		{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1},
		{ArmSKUName: "Standard_DS3_v2", Group: "DSv2 Series", Ratio: 4},
		{ArmSKUName: "Standard_DS2_v2", Group: "DSv2 Series", Ratio: 2},
		{ArmSKUName: "Standard_DS4_v2", Group: "DSv2 Series", Ratio: 8},
	}
	b, err := DeriveISFFamilies(shuffled)
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	if a[0].RatiosJSON != b[0].RatiosJSON {
		t.Errorf("ratios_json not deterministic:\n a=%s\n b=%s", a[0].RatiosJSON, b[0].RatiosJSON)
	}
}

// Fallback: a group with no ratio-1 SKU normalizes to the minimum-ratio SKU.
func TestDeriveISFFamilies_NormalizedUnitFallback(t *testing.T) {
	t.Parallel()

	rows := []CatalogSKURow{
		{ArmSKUName: "Standard_X8", Group: "X Series", Ratio: 8},
		{ArmSKUName: "Standard_X2", Group: "X Series", Ratio: 2},
		{ArmSKUName: "Standard_X4", Group: "X Series", Ratio: 4},
	}
	families, err := DeriveISFFamilies(rows)
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	x := familyByGroup(t, families, "X Series")
	if x.NormalizedUnit != "Standard_X2" {
		t.Errorf("NormalizedUnit = %q, want Standard_X2 (min-ratio fallback)", x.NormalizedUnit)
	}
}

// Ratio-conflict guard: a SKU repeated in its group with the same ratio (across
// regions) folds idempotently; with a divergent ratio it returns ErrISFRatioConflict.
func TestDeriveISFFamilies_RatioConflictGuard(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		rows        []CatalogSKURow
		wantErr     bool
		wantRatio   float64
		wantNoFamil bool
	}{
		{
			name: "idempotent duplicate across regions",
			rows: []CatalogSKURow{
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1, Region: "polandcentral"},
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1, Region: "westeurope"},
			},
			wantErr:   false,
			wantRatio: 1,
		},
		{
			name: "divergent ratio across regions",
			rows: []CatalogSKURow{
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 1, Region: "polandcentral"},
				{ArmSKUName: "Standard_DS1_v2", Group: "DSv2 Series", Ratio: 2, Region: "westeurope"},
			},
			wantErr:     true,
			wantNoFamil: true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			families, err := DeriveISFFamilies(tt.rows)
			if tt.wantErr {
				if !errors.Is(err, ErrISFRatioConflict) {
					t.Fatalf("error %v does not wrap ErrISFRatioConflict", err)
				}
				if tt.wantNoFamil && families != nil {
					t.Errorf("families = %v, want nil on conflict", families)
				}
				return
			}
			if err != nil {
				t.Fatalf("DeriveISFFamilies: %v", err)
			}
			if len(families) != 1 {
				t.Fatalf("got %d families, want exactly 1 (idempotent fold)", len(families))
			}
			ratios := decodeRatios(t, familyByGroup(t, families, "DSv2 Series"))
			if ratios["Standard_DS1_v2"] != tt.wantRatio {
				t.Errorf("Standard_DS1_v2 ratio = %v, want %v", ratios["Standard_DS1_v2"], tt.wantRatio)
			}
		})
	}
}

// Empty-group rows are skipped (not ISF-eligible), never an error.
func TestDeriveISFFamilies_SkipsEmptyGroup(t *testing.T) {
	t.Parallel()

	rows := append(dsv2Rows(), CatalogSKURow{ArmSKUName: "Standard_NoGroup", Group: "", Ratio: 3})
	families, err := DeriveISFFamilies(rows)
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	if len(families) != 1 {
		t.Fatalf("got %d families, want 1 (empty-group row skipped)", len(families))
	}
	if _, ok := MatchSKUToFamily("Standard_NoGroup", families); ok {
		t.Error("empty-group sku must not match any family")
	}
}
