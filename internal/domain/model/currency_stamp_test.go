package model

import (
	"math"
	"testing"
)

// TestRatioSavings_CurrencyAgnostic: the same USD retail prices give the same fraction
// of the billed amount in any billing currency, and the saving carries that currency.
func TestRatioSavings_CurrencyAgnostic(t *testing.T) {
	t.Parallel()
	const currentUSD, candidateUSD = 148.68, 21.68
	fraction := 1 - candidateUSD/currentUSD
	tests := []struct {
		billed float64
		ccy    Currency
	}{
		{100, "EUR"}, {100, "PLN"}, {10000, "JPY"},
	}
	for _, tt := range tests {
		t.Run(string(tt.ccy), func(t *testing.T) {
			t.Parallel()
			m := ratioSavings(tt.billed, currentUSD, candidateUSD, tt.ccy)
			if m.Currency() != tt.ccy {
				t.Errorf("currency = %q, want %q", m.Currency(), tt.ccy)
			}
			if got := m.Amount() / tt.billed; math.Abs(got-fraction) > 1e-6 {
				t.Errorf("fraction = %v, want %v", got, fraction)
			}
		})
	}
}

// TestReservationEstimate_StampsCostCurrency: every estimator builder stamps the
// candidate's cost-line currency, never a fixed one.
func TestReservationEstimate_StampsCostCurrency(t *testing.T) {
	t.Parallel()
	c := ReservationEstimateCandidate{ResourceID: "/r", Type: "t", ARMSKUName: "sku", MeterSubCategory: "series",
		DiskTier: "P30", DiskStorageType: "LRS", Cost: 10000, CostCurrency: "JPY"}
	builders := map[string]func() (Recommendation, bool, error){
		"vm": func() (Recommendation, bool, error) {
			return ReservationEstimateRecommendation(c, 0.23, 1243, "2026-05", "run")
		},
		"db": func() (Recommendation, bool, error) {
			return ReservationEstimateRecommendationDB(c, 0.23, 1243, "2026-05", "run")
		},
		"disk": func() (Recommendation, bool, error) {
			return ReservationEstimateRecommendationDisk(c, 148.68, 1695, "2026-05", "run")
		},
	}
	for name, build := range builders {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec, ok, err := build()
			if err != nil || !ok {
				t.Fatalf("build: ok %v err %v", ok, err)
			}
			if rec.Currency != "JPY" {
				t.Errorf("currency = %q, want JPY", rec.Currency)
			}
		})
	}
}

// TestRetier_StampsCostCurrency: a re-tier finding on a PLN-billed disk is stamped PLN,
// with the saving the USD ratio of its PLN cost.
func TestRetier_StampsCostCurrency(t *testing.T) {
	ops, bytes := flatSeries(336, 0, 0)
	c := withSeries(retierDisk("", 128, 500, 100, 0, 0), ops, bytes)
	c.Cost, c.CostCurrency = 80, "PLN"
	r, d := runRetier(t, c, v1Sheet(), realV2Rates(), stdSheet())
	if r.Currency != "PLN" {
		t.Fatalf("currency = %q, want PLN", r.Currency)
	}
	if want := ratioSavings(80, d.CurrentMonthlyUSD, d.CandidateMonthlyUSD, "PLN").Amount(); r.Savings != want {
		t.Errorf("savings = %v, want %v", r.Savings, want)
	}
}

// TestAmortize_StampsEstateCurrency: consumer, waste and unmatched lines all carry the
// estate currency passed in.
func TestAmortize_StampsEstateCurrency(t *testing.T) {
	t.Parallel()
	orders := []ReservationOrder{{
		OrderID: "o1", SubscriptionID: "s1", SKU: "sku", Purchase: 1000, AvgUtilizationPercentage: 50,
		Weights: map[string]float64{"/sub/live": 1, "/sub/ghost": 1},
	}}
	res := Amortize(orders, "2026-05", map[string]struct{}{"/sub/live": {}}, "PLN", 2)
	lines := append(append(append([]CostLineNode{}, res.Lines...), res.WasteLines...), res.UnmatchedLines...)
	if len(res.Lines) == 0 || len(res.WasteLines) == 0 || len(res.UnmatchedLines) == 0 {
		t.Fatalf("want consumer, waste and unmatched lines, got %d/%d/%d", len(res.Lines), len(res.WasteLines), len(res.UnmatchedLines))
	}
	for _, l := range lines {
		if l.Currency != "PLN" {
			t.Errorf("line %s currency = %q, want PLN", l.Key, l.Currency)
		}
	}
}

// TestUtilisationRows_Currency: utilisation rows carry the estate currency passed in.
func TestUtilisationRows_Currency(t *testing.T) {
	t.Parallel()
	rows, _ := BuildReservationUtilisation("2026-05", []OrderConservation{{OrderID: "o1", Purchase: 100, Used: 60, Waste: 40}}, nil, "JPY")
	if len(rows) != 1 || rows[0].Currency != "JPY" {
		t.Fatalf("rows = %+v, want one JPY row", rows)
	}
}
