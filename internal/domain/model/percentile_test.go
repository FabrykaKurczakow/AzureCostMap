package model

import "testing"

func TestPercentileNearestRank(t *testing.T) {
	oneTo100 := make([]float64, 100)
	for i := range oneTo100 {
		oneTo100[i] = float64(i + 1)
	}

	tests := []struct {
		name   string
		values []float64
		p      float64
		want   float64
	}{
		{"1..100 p95", oneTo100, 95, 95},
		{"1..100 p99", oneTo100, 99, 99},
		{"1..100 p100", oneTo100, 100, 100},
		{"constant zero series p95", []float64{0, 0, 0, 0, 0, 0, 0}, 95, 0},
		{"empty series returns 0", nil, 95, 0},
		{"single point", []float64{42}, 95, 42},
		{"single point p99", []float64{42}, 99, 42},
		{"two points p95 picks the higher", []float64{10, 90}, 95, 90},
		{"two points p50 picks the lower (rank 1)", []float64{10, 90}, 50, 10},
		{"unsorted input is sorted", []float64{5, 1, 9, 3, 7}, 99, 9},
		{"p0 clamps to rank 1 (min)", []float64{3, 1, 2}, 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := PercentileNearestRank(tc.values, tc.p); got != tc.want {
				t.Fatalf("PercentileNearestRank(%v, %v) = %v, want %v", tc.values, tc.p, got, tc.want)
			}
		})
	}
}

// TestPercentileNearestRank_DoesNotMutateInput proves the caller's slice is untouched.
func TestPercentileNearestRank_DoesNotMutateInput(t *testing.T) {
	in := []float64{5, 1, 9, 3, 7}
	_ = PercentileNearestRank(in, 95)
	want := []float64{5, 1, 9, 3, 7}
	for i := range in {
		if in[i] != want[i] {
			t.Fatalf("input mutated at %d: got %v, want %v", i, in, want)
		}
	}
}
