package model

import (
	"errors"
	"math"
	"testing"
)

func TestKindViolations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		recs []Recommendation
		want []string
	}{
		{
			name: "only orphan across distinct resources is clean",
			recs: []Recommendation{
				{TargetResourceID: "res-a", Kind: KindOrphan},
				{TargetResourceID: "res-b", Kind: KindOrphan},
				{TargetResourceID: "res-c", Kind: KindOrphan},
			},
			want: []string{},
		},
		{
			name: "empty input is clean",
			recs: nil,
			want: []string{},
		},
		{
			name: "same kind twice on one resource is not a violation",
			recs: []Recommendation{
				{TargetResourceID: "res-a", Kind: KindOrphan},
				{TargetResourceID: "res-a", Kind: KindOrphan},
			},
			want: []string{},
		},
		{
			name: "two distinct kinds on one resource amid clean resources",
			recs: []Recommendation{
				{TargetResourceID: "res-clean", Kind: KindOrphan},
				{TargetResourceID: "res-bad", Kind: KindOrphan},
				{TargetResourceID: "res-bad", Kind: KindDiskRetier},
				{TargetResourceID: "res-other", Kind: KindUnderReserved},
			},
			want: []string{"res-bad"},
		},
		{
			name: "two offending resources returned sorted ascending",
			recs: []Recommendation{
				{TargetResourceID: "res-z", Kind: KindOrphan},
				{TargetResourceID: "res-z", Kind: KindDiskRetier},
				{TargetResourceID: "res-a", Kind: KindOrphan},
				{TargetResourceID: "res-a", Kind: KindReservationWaste},
			},
			want: []string{"res-a", "res-z"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := KindViolations(tt.recs)
			if got == nil {
				t.Fatalf("KindViolations returned nil, want non-nil slice")
			}
			if len(got) != len(tt.want) {
				t.Fatalf("KindViolations = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("KindViolations = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestResolveMutualExclusion(t *testing.T) {
	t.Parallel()

	const target = "/subscriptions/s/rg/x"

	t.Run("orphan beats disk-retier and under-reserved", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: target, Kind: KindDiskRetier, Savings: 100},
			{TargetResourceID: target, Kind: KindUnderReserved, Savings: 200},
			{TargetResourceID: target, Kind: KindOrphan, Savings: 5},
		})
		if len(got) != 1 {
			t.Fatalf("got %d survivors, want 1", len(got))
		}
		if got[0].Kind != KindOrphan {
			t.Fatalf("survivor kind = %q, want %q", got[0].Kind, KindOrphan)
		}
	})

	// A managed disk can attract BOTH an orphan/disk-retier finding and a
	// disk under-reserved-resource finding; mutual exclusion must keep exactly one survivor by
	// kindRank (orphan rank 0 > disk-retier rank 1 > under-reserved-resource rank 2).
	const diskTarget = "/subscriptions/s/rg/providers/microsoft.compute/disks/d1"

	t.Run("disk orphan beats disk under-reserved-resource despite lower savings", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: diskTarget, Kind: KindUnderReservedResource, Savings: 200},
			{TargetResourceID: diskTarget, Kind: KindOrphan, Savings: 5},
		})
		if len(got) != 1 {
			t.Fatalf("got %d survivors, want 1", len(got))
		}
		if got[0].Kind != KindOrphan {
			t.Fatalf("survivor kind = %q, want %q (orphan dominates under-reserved-resource)", got[0].Kind, KindOrphan)
		}
		if v := KindViolations(got); len(v) != 0 {
			t.Fatalf("KindViolations(survivors) = %v, want empty", v)
		}
	})

	t.Run("disk-retier beats disk under-reserved-resource despite lower savings", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: diskTarget, Kind: KindUnderReservedResource, Savings: 200},
			{TargetResourceID: diskTarget, Kind: KindDiskRetier, Savings: 1},
		})
		if len(got) != 1 || got[0].Kind != KindDiskRetier {
			t.Fatalf("survivor = %+v, want disk-retier (rank 1 beats under-reserved-resource rank 2)", got)
		}
		if v := KindViolations(got); len(v) != 0 {
			t.Fatalf("KindViolations(survivors) = %v, want empty", v)
		}
	})

	t.Run("disk-retier beats reservation kind", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: target, Kind: KindReservationWaste, Savings: 500},
			{TargetResourceID: target, Kind: KindDiskRetier, Savings: 1},
		})
		if len(got) != 1 || got[0].Kind != KindDiskRetier {
			t.Fatalf("survivor = %+v, want disk-retier", got)
		}
	})

	t.Run("disk-retier beats reservation kinds", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: target, Kind: KindUnderReserved, Savings: 999},
			{TargetResourceID: target, Kind: KindReservationWaste, Savings: 999},
			{TargetResourceID: target, Kind: KindDiskRetier, Savings: 2},
		})
		if len(got) != 1 || got[0].Kind != KindDiskRetier {
			t.Fatalf("survivor = %+v, want disk-retier", got)
		}
	})

	t.Run("no kind violations in output", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: "res-a", Kind: KindOrphan, Savings: 5},
			{TargetResourceID: "res-a", Kind: KindDiskRetier, Savings: 50},
			{TargetResourceID: "res-b", Kind: KindUnderReserved, Savings: 30},
			{TargetResourceID: "res-b", Kind: KindReservationWaste, Savings: 40},
		})
		if v := KindViolations(got); len(v) != 0 {
			t.Fatalf("KindViolations(survivors) = %v, want empty", v)
		}
	})

	t.Run("distinct resources keep their own winner", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: "res-a", Kind: KindOrphan, Savings: 5},
			{TargetResourceID: "res-a", Kind: KindDiskRetier, Savings: 50},
			{TargetResourceID: "res-b", Kind: KindDiskRetier, Savings: 70},
		})
		if len(got) != 2 {
			t.Fatalf("got %d survivors, want 2", len(got))
		}
		byTarget := map[string]string{}
		for _, r := range got {
			byTarget[r.TargetResourceID] = r.Kind
		}
		if byTarget["res-a"] != KindOrphan {
			t.Fatalf("res-a survivor = %q, want orphan", byTarget["res-a"])
		}
		if byTarget["res-b"] != KindDiskRetier {
			t.Fatalf("res-b survivor = %q, want disk-retier", byTarget["res-b"])
		}
	})

	t.Run("deterministic order: savings desc then target asc", func(t *testing.T) {
		t.Parallel()
		in := []Recommendation{
			{TargetResourceID: "res-z", Kind: KindOrphan, Savings: 10},
			{TargetResourceID: "res-a", Kind: KindOrphan, Savings: 10},
			{TargetResourceID: "res-m", Kind: KindOrphan, Savings: 99},
		}
		first := ResolveMutualExclusion(in)
		second := ResolveMutualExclusion(in)
		if len(first) != 3 {
			t.Fatalf("got %d survivors, want 3", len(first))
		}
		for i := range first {
			if first[i] != second[i] {
				t.Fatalf("non-deterministic at %d: %+v vs %+v", i, first[i], second[i])
			}
		}
		// res-m (99) first; then res-a and res-z tie at 10 → target asc.
		if first[0].TargetResourceID != "res-m" {
			t.Fatalf("first = %q, want res-m (largest savings)", first[0].TargetResourceID)
		}
		if first[1].TargetResourceID != "res-a" || first[2].TargetResourceID != "res-z" {
			t.Fatalf("tie order = %q,%q, want res-a,res-z", first[1].TargetResourceID, first[2].TargetResourceID)
		}
	})

	t.Run("unknown kind never outranks orphan; unknown-only survives", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: "res-a", Kind: "totally-unknown", Savings: 9999},
			{TargetResourceID: "res-a", Kind: KindOrphan, Savings: 1},
			{TargetResourceID: "res-b", Kind: "another-unknown", Savings: 3},
		})
		byTarget := map[string]string{}
		for _, r := range got {
			byTarget[r.TargetResourceID] = r.Kind
		}
		if byTarget["res-a"] != KindOrphan {
			t.Fatalf("res-a survivor = %q, want orphan (unknown must not outrank)", byTarget["res-a"])
		}
		if byTarget["res-b"] != "another-unknown" {
			t.Fatalf("res-b survivor = %q, want the unknown (kept, not dropped)", byTarget["res-b"])
		}
	})

	t.Run("same winning kind anomaly keeps larger, no sum", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion([]Recommendation{
			{TargetResourceID: target, Kind: KindOrphan, Savings: 5},
			{TargetResourceID: target, Kind: KindOrphan, Savings: 9},
		})
		if len(got) != 1 {
			t.Fatalf("got %d survivors, want 1", len(got))
		}
		if got[0].Savings != 9 {
			t.Fatalf("survivor savings = %v, want 9 (keep larger, NOT 14 sum)", got[0].Savings)
		}
	})

	t.Run("empty input returns non-nil empty", func(t *testing.T) {
		t.Parallel()
		got := ResolveMutualExclusion(nil)
		if got == nil {
			t.Fatalf("got nil, want non-nil empty slice")
		}
		if len(got) != 0 {
			t.Fatalf("got %d survivors, want 0", len(got))
		}
	})
}

func TestClassifyFinding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		rec     Recommendation
		estate  Currency
		want    Bucket
		wantErr bool
	}{
		{"counted kind in estate currency", Recommendation{Kind: KindOrphan, Currency: "PLN"}, "PLN", BucketCounted, false},
		{"counted kind in another currency", Recommendation{Kind: KindUnderReserved, Currency: "USD"}, "PLN", BucketForeign, false},
		{"context in estate currency", Recommendation{Kind: KindSavingsPlanContext, Currency: "USD"}, "USD", BucketContext, false},
		{"context in another currency", Recommendation{Kind: KindSavingsPlanContext, Currency: "USD"}, "EUR", BucketContext, false},
		{"blank currency fails", Recommendation{Kind: KindOrphan, Currency: ""}, "EUR", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ClassifyFinding(tt.rec, tt.estate)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ClassifyFinding error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Errorf("ClassifyFinding = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTotalSavings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		recs    []Recommendation
		want    float64
		wantErr error
	}{
		{
			name: "several amount recs sum",
			recs: []Recommendation{
				{Savings: 10.50, Currency: "EUR"},
				{Savings: 20.25, Currency: "EUR"},
				{Savings: 30.00, Currency: "EUR"},
			},
			want: 60.75,
		},
		{
			name: "empty is zero",
			recs: nil,
			want: 0.0,
		},
		{
			name: "blank currency fails, never defaulted",
			recs: []Recommendation{
				{Savings: 10.50, Currency: ""},
				{Savings: 30.00, Currency: "EUR"},
			},
			wantErr: ErrNoCurrency,
		},
		{
			name: "a currency other than the estate's fails",
			recs: []Recommendation{
				{Savings: 10.50, Currency: "EUR"},
				{Savings: 20.25, Currency: "USD"},
			},
			wantErr: ErrCurrencyMismatch,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := TotalSavings(tt.recs, "EUR")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("TotalSavings error = %v, want wrapped %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("TotalSavings unexpected error: %v", err)
			}
			if math.Abs(got-tt.want) > 1e-6 {
				t.Fatalf("TotalSavings = %v, want %v", got, tt.want)
			}
		})
	}
}
