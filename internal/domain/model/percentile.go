package model

import (
	"math"
	"sort"
)

// PercentileNearestRank returns the p-th percentile (p in [0,100]) of values using
// the NEAREST-RANK method: the value at rank ceil(p/100 · N) in the ascending sort,
// 1-indexed. This is the pinned percentile method for disk metrics — computed
// client-side because Azure Monitor's server-side Percentile aggregation is
// unsupported for these metrics. Nearest-rank (no interpolation) is chosen
// because the input is a per-minute Maximum series and we want an actual observed
// datapoint, not a synthesized between-points value.
//
// An EMPTY series returns 0: a disk with no datapoints in the window has no measured
// utilization. Callers that must distinguish "measured 0%" from "no data" should
// check the datapoint count themselves before reducing. The input slice is NOT
// mutated (it is copied before sorting). p is clamped to [0,100].
func PercentileNearestRank(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)

	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}
