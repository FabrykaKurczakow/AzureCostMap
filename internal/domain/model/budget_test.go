package model

import "testing"

const sesEps = 1e-4

// TestFitSES_KnownSeries checks FitSES against hand-computed values.
//
// Constant [5 5 5 5]: every α has SSE 0, the tie goes to α 0.1, forecast 5, band 0.
//
// [10 12 11 15]: level₀ = 10.
//
//	t1: pred 10, err 2, level₁ = 10 + 2α
//	t2: pred 10 + 2α, err 1 − 2α, level₂ = 10 + 3α − 2α²
//	t3: pred level₂, err 5 − 3α + 2α²
//	SSE(α) = 4 + (1−2α)² + (5−3α+2α²)²
//	SSE(0.6) = 4 + 0.04 + 3.92² = 19.4064
//	SSE(0.7) = 4 + 0.16 + 3.88² = 19.2144  ← minimum
//	SSE(0.8) = 4 + 0.36 + 3.88² = 19.4144
//	(SSE(0.1) = 26.9184, SSE(0.5) = 20, SSE(0.9) = 20.0064)
//	α 0.7: level₁ 11.4, level₂ 11.12, err₃ 3.88, forecast 11.12 + 0.7·3.88 = 13.836
//	band = √(19.2144/3) = √6.4048 = 2.53077
func TestFitSES_KnownSeries(t *testing.T) {
	tests := []struct {
		name      string
		series    []float64
		alpha     float64
		forecast  float64
		rmse      float64
		wantPreds []float64
	}{
		{"constant series", []float64{5, 5, 5, 5}, 0.1, 5, 0, []float64{5, 5, 5}},
		{"hand-computed series", []float64{10, 12, 11, 15}, 0.7, 13.836, 2.53077, []float64{10, 11.4, 11.12}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FitSES(tt.series)
			if !approx(got.Alpha, tt.alpha, 1e-9) || !approx(got.Forecast, tt.forecast, sesEps) || !approx(got.RMSE, tt.rmse, sesEps) {
				t.Fatalf("FitSES = α %.2f forecast %.5f rmse %.5f, want α %.2f forecast %.5f rmse %.5f",
					got.Alpha, got.Forecast, got.RMSE, tt.alpha, tt.forecast, tt.rmse)
			}
			if len(got.Predictions) != len(tt.wantPreds) {
				t.Fatalf("predictions = %v, want %v", got.Predictions, tt.wantPreds)
			}
			for i, p := range tt.wantPreds {
				if !approx(got.Predictions[i], p, sesEps) {
					t.Fatalf("predictions = %v, want %v", got.Predictions, tt.wantPreds)
				}
			}
		})
	}
}

func TestFitSES_ShortSeries(t *testing.T) {
	if got := FitSES(nil); got.Forecast != 0 || got.RMSE != 0 {
		t.Fatalf("FitSES(nil) = %+v, want zero", got)
	}
	if got := FitSES([]float64{7}); got.Forecast != 7 || got.RMSE != 0 {
		t.Fatalf("FitSES([7]) = %+v, want forecast 7, rmse 0", got)
	}
}

// TestForecastSum_TotalBandIsSummedModelError uses two series.
//
// a = [10 12 11 15]: α 0.7, forecast 13.836, errors (2, −0.4, 3.88) (TestFitSES_KnownSeries).
// b = [4 4 6 6]: level₀ 4; errors 0, 2, 2−2α; SSE = 4 + (2−2α)², smallest at α 0.9
// (4.04; α 0.8 gives 4.16). Predictions 4, 4, 5.8; forecast 5.8 + 0.9·0.2 = 5.98.
// Total forecast = 13.836 + 5.98 = 19.816.
// Summed errors: (2+0, −0.4+2, 3.88+0.2) = (2, 1.6, 4.08); SSE = 4 + 2.56 + 16.6464 =
// 23.2064; band = √(23.2064/3) = 2.78127. (Σ of the two bands would be 2.53077 +
// √(4.04/3) = 3.69123.)
func TestForecastSum_TotalBandIsSummedModelError(t *testing.T) {
	got := ForecastSum(map[string][]float64{"a": {10, 12, 11, 15}, "b": {4, 4, 6, 6}})
	if !approx(got.TotalForecast, 19.816, sesEps) || !approx(got.TotalRMSE, 2.78127, sesEps) {
		t.Fatalf("total = %.5f ± %.5f, want 19.81600 ± 2.78127", got.TotalForecast, got.TotalRMSE)
	}
	if b := got.ByKey["b"]; !approx(b.Alpha, 0.9, 1e-9) || !approx(b.Forecast, 5.98, sesEps) {
		t.Fatalf("b = α %.2f forecast %.5f, want α 0.9 forecast 5.98", b.Alpha, b.Forecast)
	}
}

// TestBacktestSum_OutOfSample: with 5 months, only month index 4 is back-tested, from a
// fit on months 0-3 only: the forecast is 19.816 (TestForecastSum) whatever month 4
// holds; actual = 14 + 6 = 20.
func TestBacktestSum_OutOfSample(t *testing.T) {
	got := BacktestSum(map[string][]float64{"a": {10, 12, 11, 15, 14}, "b": {4, 4, 6, 6, 6}})
	if len(got) != 1 || got[0].Index != 4 || !approx(got[0].Forecast, 19.816, sesEps) || got[0].Actual != 20 {
		t.Fatalf("backtest = %+v, want one point {Index 4, Forecast 19.816, Actual 20}", got)
	}
	if got := BacktestSum(map[string][]float64{"a": {1, 2, 3, 4}}); got == nil || len(got) != 0 {
		t.Fatalf("backtest of 4 months = %#v, want empty non-nil", got)
	}
}
