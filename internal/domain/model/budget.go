package model

import (
	"maps"
	"math"
	"slices"
)

// BudgetMinMonths is the fewest complete months a budget forecast is fitted on. The
// out-of-sample back-test starts at the month after them (the 5th complete month).
const BudgetMinMonths = 4

// SESFit is a simple exponential smoothing fit of one monthly series.
//
// Conventions: the level starts at the first observation (level₀ = y₀); for t ≥ 1 the
// one-step-ahead prediction of yₜ is levelₜ₋₁ and levelₜ = α·yₜ + (1−α)·levelₜ₋₁. Alpha
// is chosen from the grid 0.1, 0.2, …, 0.9 by the smallest sum of squared one-step
// errors (n−1 of them); a tie goes to the lower α. Forecast is the level after the last
// observation (the next month). RMSE is √(SSE/(n−1)). Predictions[t−1] is the
// one-step prediction of series[t], so it has n−1 entries.
type SESFit struct {
	Alpha       float64
	Forecast    float64
	RMSE        float64
	Predictions []float64
}

// FitSES fits series as described on SESFit. A series shorter than two points has no
// one-step error to fit on: it returns its only value (or 0) as the forecast, α 0 and
// RMSE 0.
func FitSES(series []float64) SESFit {
	switch len(series) {
	case 0:
		return SESFit{}
	case 1:
		return SESFit{Forecast: series[0]}
	}
	var best SESFit
	bestSSE := math.Inf(1)
	for i := 1; i <= 9; i++ {
		alpha := float64(i) / 10
		preds, level, sse := sesRun(series, alpha)
		if sse < bestSSE {
			bestSSE = sse
			best = SESFit{Alpha: alpha, Forecast: level, Predictions: preds}
		}
	}
	best.RMSE = math.Sqrt(bestSSE / float64(len(series)-1))
	return best
}

// sesRun smooths series with alpha and returns the one-step predictions, the final
// level and the sum of squared one-step errors.
func sesRun(series []float64, alpha float64) (preds []float64, level, sse float64) {
	preds = make([]float64, 0, len(series)-1)
	level = series[0]
	for _, y := range series[1:] {
		preds = append(preds, level)
		e := y - level
		sse += e * e
		level += alpha * e
	}
	return preds, level, sse
}

// SumForecast is one SES fit per series plus the forecast of their sum.
// TotalForecast is Σ of the per-series forecasts, so a table of the parts adds up to
// its total row. TotalRMSE is the RMSE of the summed model's one-step errors: per
// month, Σ actuals − Σ per-series predictions. It is not Σ of the per-series RMSEs,
// which would ignore errors that cancel across series.
type SumForecast struct {
	ByKey         map[string]SESFit
	TotalForecast float64
	TotalRMSE     float64
}

// ForecastSum fits each series in byKey with FitSES. Every series must have the same
// length (the same months, 0 where a key had no cost).
func ForecastSum(byKey map[string][]float64) SumForecast {
	out := SumForecast{ByKey: make(map[string]SESFit, len(byKey))}
	var actual, predicted []float64
	// Sorted keys: float addition order decides the last digits, so a fixed order keeps
	// repeated calls identical.
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		series := byKey[key]
		fit := FitSES(series)
		out.ByKey[key] = fit
		out.TotalForecast += fit.Forecast
		if actual == nil {
			actual = make([]float64, len(fit.Predictions))
			predicted = make([]float64, len(fit.Predictions))
		}
		for i, p := range fit.Predictions {
			actual[i] += series[i+1]
			predicted[i] += p
		}
	}
	if len(actual) > 0 {
		var sse float64
		for i := range actual {
			e := actual[i] - predicted[i]
			sse += e * e
		}
		out.TotalRMSE = math.Sqrt(sse / float64(len(actual)))
	}
	return out
}

// BacktestPoint is one out-of-sample check: the summed forecast of month Index made
// from months 0…Index−1 only, against what that month actually cost.
type BacktestPoint struct {
	Index    int
	Forecast float64
	Actual   float64
}

// BacktestSum refits ForecastSum on months before M and forecasts M, for every month M
// from index BudgetMinMonths on. Series follow ForecastSum's same-length rule. The
// result is ordered by month and empty when there are BudgetMinMonths months or fewer.
func BacktestSum(byKey map[string][]float64) []BacktestPoint {
	n := 0
	for _, s := range byKey {
		n = len(s)
		break
	}
	out := []BacktestPoint{}
	for m := BudgetMinMonths; m < n; m++ {
		prefix := make(map[string][]float64, len(byKey))
		var actual float64
		for _, key := range slices.Sorted(maps.Keys(byKey)) {
			prefix[key] = byKey[key][:m]
			actual += byKey[key][m]
		}
		out = append(out, BacktestPoint{Index: m, Forecast: ForecastSum(prefix).TotalForecast, Actual: actual})
	}
	return out
}
