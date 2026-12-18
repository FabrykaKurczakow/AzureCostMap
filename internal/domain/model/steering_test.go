package model

import (
	"errors"
	"math"
	"slices"
	"testing"
)

func TestSteeringFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		tags        map[string]any
		wantKeep    bool
		wantUnknown []string
	}{
		{"no tags", nil, false, nil},
		{"no azurecostmap tag", map[string]any{"env": "keep"}, false, nil},
		{"keep", map[string]any{"azurecostmap": "keep"}, true, nil},
		{"key and value case-insensitive", map[string]any{"AzureCostMap": "KEEP"}, true, nil},
		{"spaces trimmed", map[string]any{"azurecostmap": "  keep  "}, true, nil},
		{"empty items skipped", map[string]any{"azurecostmap": ",, keep ,"}, true, nil},
		{"empty value", map[string]any{"azurecostmap": ""}, false, nil},
		{"only commas and spaces", map[string]any{"azurecostmap": " , ,"}, false, nil},
		{"unknown flag reported, keep still read", map[string]any{"azurecostmap": "keep, Mute"}, true, []string{"mute"}},
		{"unknown flag without keep", map[string]any{"azurecostmap": "kepp"}, false, []string{"kepp"}},
		{"duplicate flags once", map[string]any{"azurecostmap": "keep,KEEP, mute,Mute ,mute"}, true, []string{"mute"}},
		{"unknown flags in first-seen order", map[string]any{"azurecostmap": "zeta,alpha"}, false, []string{"zeta", "alpha"}},
		{"non-string value carries no flags", map[string]any{"azurecostmap": true}, false, nil},
		{"two keys differing in case both read", map[string]any{"azurecostmap": "mute", "AZURECOSTMAP": "keep"}, true, []string{"mute"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			keep, unknown := SteeringFlags(tt.tags)
			if keep != tt.wantKeep || !slices.Equal(unknown, tt.wantUnknown) {
				t.Fatalf("SteeringFlags(%v) = (%v, %q), want (%v, %q)", tt.tags, keep, unknown, tt.wantKeep, tt.wantUnknown)
			}
		})
	}
}

func TestKeptDeleteType(t *testing.T) {
	t.Parallel()
	const disk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1"
	tests := []struct {
		name string
		rec  Recommendation
		want bool
	}{
		{"kept orphan (delete)", Recommendation{Kind: KindOrphan, TargetResourceID: disk, KeptByTag: true}, true},
		{"kept AKS orphan (review-aks)", Recommendation{Kind: KindOrphan, TargetResourceID: disk, KeptByTag: true, AKSCluster: "aks-1"}, true},
		{"orphan not kept", Recommendation{Kind: KindOrphan, TargetResourceID: disk}, false},
		{"kept disk-retier still counts", Recommendation{Kind: KindDiskRetier, TargetResourceID: disk, KeptByTag: true}, false},
		{"kept under-reserved-resource still counts", Recommendation{Kind: KindUnderReservedResource, TargetResourceID: disk, KeptByTag: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := KeptDeleteType(tt.rec); got != tt.want {
				t.Fatalf("KeptDeleteType = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestHeadline checks the headline definition against hand-computed totals.
func TestHeadline(t *testing.T) {
	t.Parallel()
	const (
		d1 = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1"
		d2 = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d2"
		d3 = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d3"
		ip = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.network/publicipaddresses/ip1"
	)

	t.Run("set aside before resolution: the kept disk's re-tier counts", func(t *testing.T) {
		t.Parallel()
		// d1 carries a kept orphan (120) and a re-tier (300). Resolving first would keep
		// the orphan and drop the re-tier, then set the orphan aside: total 0. The
		// definition sets the orphan aside first, so the re-tier survives: total 300.
		h, err := Headline([]Recommendation{
			{Kind: KindOrphan, TargetResourceID: d1, Savings: 120, Currency: "EUR", KeptByTag: true},
			{Kind: KindDiskRetier, TargetResourceID: d1, Savings: 300, Currency: "EUR", KeptByTag: true},
		}, testEUR)
		if err != nil {
			t.Fatal(err)
		}
		if h.Total != 300 || len(h.Counted) != 1 || h.Counted[0].Kind != KindDiskRetier {
			t.Fatalf("EUR = %+v total %v, want the re-tier alone, 300", h.Counted, h.Total)
		}
		if len(h.Kept) != 1 || h.Kept[0].Kind != KindOrphan || h.Kept[0].Savings != 120 {
			t.Fatalf("Kept = %+v, want the orphan 120", h.Kept)
		}
	})

	t.Run("mixed estate", func(t *testing.T) {
		t.Parallel()
		h, err := Headline([]Recommendation{
			{Kind: KindOrphan, TargetResourceID: d2, Savings: 10.25, Currency: "EUR"},                                // counts
			{Kind: KindOrphan, TargetResourceID: d3, Savings: 40, Currency: "EUR", KeptByTag: true, AKSCluster: "a"}, // kept (review-aks)
			{Kind: KindOrphan, TargetResourceID: ip, Savings: 7, Currency: "USD", KeptByTag: true},                   // kept USD
			{Kind: KindUnderReserved, TargetResourceID: "synthetic://x", Savings: 99, Currency: "USD"},               // foreign
			{Kind: KindDiskRetier, TargetResourceID: d1, Savings: 4.5, Currency: "EUR"},                              // counts
		}, testEUR)
		if err != nil {
			t.Fatal(err)
		}
		// 10.25 + 4.5 = 14.75; the kept 40 and both USD amounts are out.
		if h.Total != 14.75 {
			t.Fatalf("Total = %v, want 14.75", h.Total)
		}
		if len(h.Counted) != 2 || h.Counted[0].Savings != 10.25 || h.Counted[1].Savings != 4.5 {
			t.Fatalf("EUR = %+v, want 10.25 then 4.5", h.Counted)
		}
		if len(h.Foreign) != 1 || h.Foreign[0].Savings != 99 {
			t.Fatalf("USD = %+v, want the counted 99 only (the kept USD orphan is set aside)", h.Foreign)
		}
		if len(h.Kept) != 2 || h.Kept[0].TargetResourceID != d3 || h.Kept[1].TargetResourceID != ip {
			t.Fatalf("Kept = %+v, want d3 then ip (input order)", h.Kept)
		}
	})

	t.Run("empty input gives non-nil slices", func(t *testing.T) {
		t.Parallel()
		h, err := Headline(nil, testEUR)
		if err != nil {
			t.Fatal(err)
		}
		if h.Counted == nil || h.Foreign == nil || h.Context == nil || h.Kept == nil || h.Total != 0 {
			t.Fatalf("Headline(nil) = %+v, want empty non-nil slices and 0", h)
		}
	})
}

// TestHeadline_Estates: the same synthetic set of findings, stamped in each estate's
// currency, totals the counted findings only, in that currency. A JPY total is whole
// yen; the foreign finding is listed and never summed.
func TestHeadline_Estates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		estate         Currency
		orphan, retier float64
		want           float64
	}{
		{"EUR", 12.5, 7.25, 19.75},
		{"USD", 12.5, 7.25, 19.75},
		{"PLN", 54.1, 31.4, 85.5},
		{"JPY", 2000, 1150, 3150},
	}
	for _, tt := range tests {
		t.Run(string(tt.estate), func(t *testing.T) {
			t.Parallel()
			foreign := Currency("CHF")
			h, err := Headline([]Recommendation{
				{Kind: KindOrphan, TargetResourceID: "/a", Savings: tt.orphan, Currency: string(tt.estate)},
				{Kind: KindDiskRetier, TargetResourceID: "/b", Savings: tt.retier, Currency: string(tt.estate)},
				{Kind: KindUnderReserved, TargetResourceID: "/c", Savings: 99, Currency: string(foreign)},
			}, tt.estate)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(h.Total-tt.want) > 1e-9 || len(h.Counted) != 2 || len(h.Foreign) != 1 {
				t.Fatalf("Headline = total %v counted %d foreign %d, want %v / 2 / 1", h.Total, len(h.Counted), len(h.Foreign), tt.want)
			}
		})
	}
}

// TestHeadline_SavingsPlanContextNotSummed: savings-plan context is excluded by kind, in
// any currency — including the estate's own, where a currency-based split would have
// summed it.
func TestHeadline_SavingsPlanContextNotSummed(t *testing.T) {
	t.Parallel()
	for _, estate := range []Currency{"USD", "PLN"} {
		t.Run(string(estate), func(t *testing.T) {
			t.Parallel()
			h, err := Headline([]Recommendation{
				{Kind: KindOrphan, TargetResourceID: "/a", Savings: 10, Currency: string(estate)},
				{Kind: KindSavingsPlanContext, TargetResourceID: "synthetic://savings-plan/Shared/x/P1Y", Savings: 500, Currency: string(estate)},
			}, estate)
			if err != nil {
				t.Fatal(err)
			}
			if h.Total != 10 || len(h.Counted) != 1 || len(h.Context) != 1 || len(h.Foreign) != 0 {
				t.Fatalf("Headline = %+v, want total 10, the context row in Context only", h)
			}
		})
	}
}

// TestHeadline_ForeignAdvisorFinding: a USD advisor finding on a PLN estate is foreign,
// listed and not summed.
func TestHeadline_ForeignAdvisorFinding(t *testing.T) {
	t.Parallel()
	h, err := Headline([]Recommendation{
		{Kind: KindOrphan, TargetResourceID: "/a", Savings: 40, Currency: "PLN"},
		{Kind: KindUnderReserved, TargetResourceID: "synthetic://advisor/x", Savings: 25, Currency: "USD"},
	}, "PLN")
	if err != nil {
		t.Fatal(err)
	}
	if h.Total != 40 || len(h.Foreign) != 1 || h.Foreign[0].Currency != "USD" {
		t.Fatalf("Headline = %+v, want total 40 and the USD finding foreign", h)
	}
}

// TestHeadline_BlankCurrencyFails: a competing finding with no currency is an error, even
// one that would lose overlap resolution; it is never classified by default.
func TestHeadline_BlankCurrencyFails(t *testing.T) {
	t.Parallel()
	_, err := Headline([]Recommendation{
		{Kind: KindOrphan, TargetResourceID: "/a", Savings: 40, Currency: "EUR"},
		{Kind: KindDiskRetier, TargetResourceID: "/a", Savings: 1, Currency: ""},
	}, testEUR)
	if !errors.Is(err, ErrNoCurrency) {
		t.Fatalf("err = %v, want ErrNoCurrency", err)
	}
}

func TestNewFindingInventory_Steering(t *testing.T) {
	t.Parallel()
	const (
		kept     = "/subscriptions/S1/resourceGroups/RG1/providers/Microsoft.Compute/disks/Kept"
		typo     = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/typo"
		untagged = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/plain"
	)
	inv := NewFindingInventory([]Resource{
		{IDRaw: kept, Tags: map[string]any{"AzureCostMap": "keep, mute, mute"}},
		{IDRaw: typo, Tags: map[string]any{"azurecostmap": "kepp"}},
		{IDRaw: untagged},
	}, nil)

	if !inv.Kept["/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept"] || len(inv.Kept) != 1 {
		t.Fatalf("Kept = %v, want only the kept disk (lowercased id)", inv.Kept)
	}
	want := []SteeringWarning{{ResourceID: kept, Flag: "mute"}, {ResourceID: typo, Flag: "kepp"}}
	if !slices.Equal(inv.SteeringWarnings, want) {
		t.Fatalf("SteeringWarnings = %+v, want %+v", inv.SteeringWarnings, want)
	}
}

// TestEnrichFindings_KeptByTag: every finding whose target is a kept resource gets
// KeptByTag, whatever its kind; a stale true is cleared; a synthetic target is never kept.
func TestEnrichFindings_KeptByTag(t *testing.T) {
	t.Parallel()
	const (
		keptDisk  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept"
		plainDisk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/plain"
		waste     = "/subscriptions/s1/providers/AzureCostMap.Derived/reservationWaste/o1"
	)
	inv := NewFindingInventory([]Resource{
		{IDRaw: "/subscriptions/S1/resourceGroups/RG1/providers/Microsoft.Compute/disks/KEPT", Tags: map[string]any{"azurecostmap": "keep"}},
		{IDRaw: plainDisk},
	}, nil)
	ctx := map[string]FindingContext{keptDisk: {Found: true}, plainDisk: {Found: true}}
	out, err := EnrichFindings([]Recommendation{
		{Kind: KindOrphan, TargetResourceID: keptDisk},
		{Kind: KindDiskRetier, TargetResourceID: keptDisk},
		{Kind: KindOrphan, TargetResourceID: plainDisk, KeptByTag: true},
		{Kind: KindReservationWaste, TargetResourceID: waste, KeptByTag: true},
		{Kind: KindSavingsPlanContext, TargetResourceID: "synthetic://savings-plan/s1/Single/dsv5/P1Y"},
	}, ctx, inv)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, true, false, false, false}
	for i, r := range out {
		if r.KeptByTag != want[i] {
			t.Errorf("%s %s KeptByTag = %v, want %v", r.Kind, r.TargetResourceID, r.KeptByTag, want[i])
		}
	}
}
