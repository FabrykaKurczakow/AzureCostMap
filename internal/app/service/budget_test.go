package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

type fakeBudgetReader struct {
	rows    map[string][]model.ReservationUtilisation
	weights map[string]map[string]map[string]float64
	err     error
}

func (f *fakeBudgetReader) ReservationUtilisation(_ context.Context, bp string) ([]model.ReservationUtilisation, error) {
	return f.rows[bp], f.err
}

func (f *fakeBudgetReader) ReservationAmortizedByEnvironment(_ context.Context, bp string) (map[string]map[string]float64, error) {
	return f.weights[bp], f.err
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func near4(a, b float64) bool { return math.Abs(a-b) <= 1e-4 }

// TestReservationBudget_PerEnvironment, budget month starting 2026-12-01:
//
//	ord-a 300 EUR, expires 2027-03-01, weights prod 100 / dev 50 → prod 200, dev 100
//	ord-b 90 EUR, expires 2026-12-01 (= the month start)            → left out
//	ord-c 40 EUR, no known expiry, weights prod 10                  → prod 40 (kept)
//	ord-d 25 EUR, expires 2027-01-15, no weighted lines             → unknown 25
//	ord-e 50 EUR, expires 2027-06-01 but provisioning Cancelled     → left out
//
// prod 240 + dev 100 + unknown 25 = 365 = 300 + 40 + 25, the non-expiring orders.
// Ending: ord-b + ord-e = 140 EUR. Recorded = 365 + 140 = 505 EUR.
func TestReservationBudget_PerEnvironment(t *testing.T) {
	rows := []model.ReservationUtilisation{
		{OrderID: "ord-a", Purchase: 300, ExpiryDate: day(2027, 3, 1)},
		{OrderID: "ord-b", Purchase: 90, ExpiryDate: day(2026, 12, 1)},
		{OrderID: "ord-c", Purchase: 40},
		{OrderID: "ord-d", Purchase: 25, ExpiryDate: day(2027, 1, 15)},
		{OrderID: "ord-e", Purchase: 50, ExpiryDate: day(2027, 6, 1), ProvisioningState: "Cancelled"},
	}
	weights := map[string]map[string]float64{
		"ord-a": {"prod": 100, "dev": 50},
		"ord-b": {"prod": 90},
		"ord-c": {"prod": 10},
		"ord-e": {"prod": 50},
	}
	got := reservationBudget(rows, day(2026, 12, 1), weights)

	want := map[string]float64{"prod": 240, "dev": 100, model.EnvironmentUnknown: 25}
	if len(got.byEnv) != len(want) {
		t.Fatalf("byEnv = %v, want %v", got.byEnv, want)
	}
	var sum float64
	for env, amount := range want {
		if !near4(got.byEnv[env], amount) {
			t.Fatalf("byEnv[%s] = %.4f, want %.2f (all: %v)", env, got.byEnv[env], amount, got.byEnv)
		}
		sum += got.byEnv[env]
	}
	if !near4(sum, 365) || got.keptCount != 3 || !near4(got.keptAmount, 365) {
		t.Fatalf("Σ parts %.2f, kept %d / %.2f; want 365, 3 / 365 EUR", sum, got.keptCount, got.keptAmount)
	}
	if got.endingCount != 2 || got.endingAmount != 140 || got.unknownCount != 1 || got.unknownAmount != 40 {
		t.Fatalf("ending %d / %.2f, unknown %d / %.2f; want 2 / 140 EUR, 1 / 40 EUR",
			got.endingCount, got.endingAmount, got.unknownCount, got.unknownAmount)
	}
	note := got.note(MonthTrend{Month: "2026-11", ReservationAmount: 505}, "2026-12", "EUR")
	for _, s := range []string{"3 orders", "365.00 EUR", "2 orders ending, cancelled or expired by then (140.00 EUR)",
		"1 orders with no known expiry (40.00 EUR)", "cannot be predicted"} {
		if !strings.Contains(note, s) {
			t.Errorf("note %q lacks %q", note, s)
		}
	}
	if strings.Contains(note, "differs") {
		t.Errorf("note %q reports a mismatch; recorded 505 EUR equals the trend's 505 EUR", note)
	}
}

// TestReservationNote_Reconcile: the note compares Σ purchase_amount of every recorded
// order (kept + ending) with the basis month's trend reservation cost; a gap over 1 EUR
// is reported with both figures.
func TestReservationNote_Reconcile(t *testing.T) {
	part := reservationPart{keptCount: 1, keptAmount: 250}
	cases := []struct {
		name        string
		trendAmount float64
		wantDiffs   bool
	}{
		{"within 1 EUR", 250.99, false},
		{"over 1 EUR", 251.01, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			note := part.note(MonthTrend{Month: "2026-11", ReservationAmount: tc.trendAmount}, "2026-12", "EUR")
			if got := strings.Contains(note, "recorded for 2026-11 (250.00 EUR) differs from its reservation cost in the trend"); got != tc.wantDiffs {
				t.Fatalf("note %q: mismatch reported = %v, want %v", note, got, tc.wantDiffs)
			}
		})
	}
}

// budgetFixture: complete months 2026-08…2026-11 at now = 2026-12-06, 2026-12 in
// progress. On-demand prod [10 12 11 15], dev [4 4 6 6]; each month also has
// reservation lines of 200 EUR (prod) and 100 EUR (dev), 300 EUR in all, which matches ord-a's
// recorded 300 EUR for November. December has a forecast: 5 complete days, 50 EUR usage
// through day 5, 50 EUR usage MTD, 31 days → rate 10/day, k = 10·31/50 = 6.2; December's
// prod rows are 10 EUR non-reservation → estimate prod 62.
func budgetFixture() (*fakeTreeReader, *fakeBudgetReader) {
	month := func(prod, dev float64) []model.CostRollupRow {
		return []model.CostRollupRow{
			{ResourceID: "vm", Environment: "prod", Category: "compute", Amount: prod},
			{ResourceID: "vm", Environment: "prod", Category: model.CategoryReservation, Amount: 200},
			{ResourceID: "db", Environment: "dev", Category: "compute", Amount: dev},
			{ResourceID: "db", Environment: "dev", Category: model.CategoryReservation, Amount: 100},
		}
	}
	trees := &fakeTreeReader{
		periods: []string{"2026-08", "2026-09", "2026-10", "2026-11", "2026-12"},
		byMonth: map[string][]model.CostRollupRow{
			"2026-08": month(10, 4), "2026-09": month(12, 4), "2026-10": month(11, 6), "2026-11": month(15, 6),
			"2026-12": {{ResourceID: "vm", Environment: "prod", Category: "compute", Amount: 10}},
		},
		forecasts: map[string]*model.MonthForecast{
			"2026-12": {BillingPeriod: "2026-12", DataThroughDay: 5, DaysInMonth: 31, UsageThroughDay: 50, UsageMTD: 50},
		},
	}
	res := &fakeBudgetReader{
		rows: map[string][]model.ReservationUtilisation{"2026-11": {
			{OrderID: "ord-a", Purchase: 300, ExpiryDate: day(2027, 3, 1)},
		}},
		weights: map[string]map[string]map[string]float64{"2026-11": {"ord-a": {"prod": 2, "dev": 1}}},
	}
	return trees, res
}

func newBudgetService(trees *fakeTreeReader, res *fakeBudgetReader, now time.Time) *BudgetService {
	svc := NewBudgetService(trees, res, 10, zerolog.Nop())
	svc.now = func() time.Time { return now }
	return svc
}

// TestBudget_Suggestion: forecasts and bands from model/budget_test.go (prod is the
// [10 12 11 15] series, dev the [4 4 6 6] one); reservation ord-a 300 EUR → prod 200,
// dev 100; headroom 10%.
//
//	prod: forecast 200 + 13.836 = 213.836, × 1.1 = 235.2196, band 2.53077
//	dev:  forecast 100 + 5.98   = 105.98,  × 1.1 = 116.578,  band √(4.04/3) = 1.16046
//	total: reservation 300, on-demand 19.816, forecast 319.816 ± 2.78127, suggested 351.7976
func TestBudget_Suggestion(t *testing.T) {
	trees, res := budgetFixture()
	got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	if got.InsufficientHistory || got.MonthsUsed != 4 || got.Month != "2026-12" || got.BasisMonth != "2026-11" ||
		got.HeadroomPct != 10 || got.MonthNote != "" {
		t.Fatalf("header = %+v, want 4 months, 2026-11 → 2026-12, headroom 10, no month note", got)
	}
	if len(got.Environments) != 2 {
		t.Fatalf("environments = %+v, want prod and dev", got.Environments)
	}
	wantEnv := []struct {
		env                                string
		res, fc, forecast, band, suggested float64
	}{
		{"prod", 200, 13.836, 213.836, 2.53077, 235.2196},
		{"dev", 100, 5.98, 105.98, 1.16046, 116.578},
	}
	for i, w := range wantEnv {
		e := got.Environments[i]
		if e.Environment != w.env || !near4(e.ReservationAmount, w.res) || !near4(e.OndemandForecast, w.fc) ||
			!near4(e.Forecast, w.forecast) || !near4(e.Band, w.band) || !near4(e.Suggested, w.suggested) {
			t.Fatalf("environments[%d] = %+v, want %+v", i, e, w)
		}
	}
	tot := got.Total
	if tot == nil || !near4(tot.ReservationAmount, 300) || !near4(tot.OndemandForecast, 19.816) || !near4(tot.Forecast, 319.816) ||
		!near4(tot.Band, 2.78127) || !near4(tot.Suggested, 351.7976) {
		t.Fatalf("total = %+v, want 300 / 19.816 / 319.816 ± 2.78127 / 351.7976", tot)
	}
	if strings.Contains(got.ReservationNote, "differs") {
		t.Fatalf("reservation note %q reports a mismatch; recorded 300 EUR equals the trend's 300 EUR", got.ReservationNote)
	}
	if len(got.Backtest) != 0 {
		t.Fatalf("backtest = %+v, want none with 4 months", got.Backtest)
	}
	est := got.Estimate
	if est == nil || est.Month != "2026-12" || !near4(est.Total, 62) || !near4(est.ByEnvironment["prod"], 62) ||
		est.DataThroughDay != 5 || est.DaysInMonth != 31 {
		t.Fatalf("estimate = %+v, want 2026-12 total 62 (prod 62), day 5 of 31", est)
	}
	if !strings.Contains(got.ReservationNote, "1 orders from 2026-11 still active on 2026-12-01 (300.00 EUR)") {
		t.Fatalf("reservation note = %q", got.ReservationNote)
	}
}

// TestBudget_Backtest adds 2026-07 in front (prod 10, dev 4) and shifts the series so
// complete months are 2026-07…2026-11 with prod [10 12 11 15 14] and dev [4 4 6 6 6].
// The only back-tested month is the 5th, 2026-11, forecast from July–October alone:
// 13.836 + 5.98 = 19.816; actual 14 + 6 = 20; error +0.184.
func TestBudget_Backtest(t *testing.T) {
	trees, res := budgetFixture()
	trees.periods = []string{"2026-07", "2026-08", "2026-09", "2026-10", "2026-11", "2026-12"}
	m := trees.byMonth
	m["2026-07"], m["2026-08"], m["2026-09"], m["2026-10"], m["2026-11"] = m["2026-08"], m["2026-09"], m["2026-10"], m["2026-11"],
		[]model.CostRollupRow{
			{ResourceID: "vm", Environment: "prod", Category: "compute", Amount: 14},
			{ResourceID: "db", Environment: "dev", Category: "compute", Amount: 6},
		}
	got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	if got.MonthsUsed != 5 || len(got.Backtest) != 1 {
		t.Fatalf("months %d, backtest %+v; want 5 months, one point", got.MonthsUsed, got.Backtest)
	}
	if b := got.Backtest[0]; b.Month != "2026-11" || !near4(b.Forecast, 19.816) || b.Actual != 20 || !near4(b.ErrorAmount, 0.184) {
		t.Fatalf("backtest = %+v, want 2026-11 forecast 19.816 actual 20 error 0.184", b)
	}
}

// TestBudget_MonthBoundary: with no December data and no forecasts, the clock alone
// decides whether 2026-11 is complete.
func TestBudget_MonthBoundary(t *testing.T) {
	cases := []struct {
		name         string
		now          time.Time
		insufficient bool
		months       int
		month        string
	}{
		{"1 December 00:30 UTC: November complete", time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC), false, 4, "2026-12"},
		{"30 November 23:30 UTC: November in progress", time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC), true, 3, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trees, res := budgetFixture()
			trees.periods = trees.periods[:4]
			trees.forecasts = nil
			got, err := newBudgetService(trees, res, tc.now).Budget(context.Background(), "EUR")
			if err != nil {
				t.Fatalf("Budget: %v", err)
			}
			if got.InsufficientHistory != tc.insufficient || got.MonthsUsed != tc.months || got.Month != tc.month {
				t.Fatalf("got insufficient %v, months %d, month %q; want %v, %d, %q",
					got.InsufficientHistory, got.MonthsUsed, got.Month, tc.insufficient, tc.months, tc.month)
			}
			if !tc.insufficient && got.Estimate != nil {
				t.Fatalf("estimate = %+v, want nil (December has no data)", got.Estimate)
			}
		})
	}
}

// TestBudget_InsufficientHistory: three complete months give no suggestion, and the
// JSON keeps empty lists and null objects rather than dropping fields.
func TestBudget_InsufficientHistory(t *testing.T) {
	trees, res := budgetFixture()
	trees.periods = trees.periods[1:]
	got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"insufficient_history":true,"months_used":3,"month":"","basis_month":"","environments":[],"total":null,` +
		`"headroom_pct":10,"estimate":null,"reservation_note":"","month_note":"","backtest":[]}`
	if string(b) != want {
		t.Fatalf("json = %s\nwant   %s", b, want)
	}
}

// TestBudget_ReservationNotReconciled: November's trend shows 300 EUR of reservation cost;
// no rows (0 EUR recorded) or a partial record (250 EUR) is reported with both figures.
func TestBudget_ReservationNotReconciled(t *testing.T) {
	cases := []struct {
		name         string
		rows         []model.ReservationUtilisation
		wantRes      float64
		wantRecorded string
	}{
		{"no rows", nil, 0, "(0.00 EUR)"},
		{"partial", []model.ReservationUtilisation{{OrderID: "ord-a", Purchase: 250, ExpiryDate: day(2027, 3, 1)}}, 250, "(250.00 EUR)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trees, res := budgetFixture()
			res.rows = map[string][]model.ReservationUtilisation{"2026-11": tc.rows}
			got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
			if err != nil {
				t.Fatalf("Budget: %v", err)
			}
			want := "recorded for 2026-11 " + tc.wantRecorded + " differs from its reservation cost in the trend (300.00 EUR)"
			if !near4(got.Total.ReservationAmount, tc.wantRes) || !strings.Contains(got.ReservationNote, want) {
				t.Fatalf("reservation %.2f, note %q; want %.2f and %q", got.Total.ReservationAmount, got.ReservationNote, tc.wantRes, want)
			}
		})
	}
}

// TestBudget_GapUsesTrailingRun: 2026-07 is synced and complete but 2026-08 is not
// synced, so only 2026-09…2026-11 run consecutively: 3 months, insufficient, although 4
// months are complete.
func TestBudget_GapUsesTrailingRun(t *testing.T) {
	trees, res := budgetFixture()
	trees.byMonth["2026-07"] = trees.byMonth["2026-08"]
	trees.periods = []string{"2026-07", "2026-09", "2026-10", "2026-11", "2026-12"}
	got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	if !got.InsufficientHistory || got.MonthsUsed != 3 {
		t.Fatalf("insufficient %v, months %d; want true, 3", got.InsufficientHistory, got.MonthsUsed)
	}
}

// TestBudget_StaleBasis: at 2027-02-10 December still carries its forecast, so the
// newest complete month is 2026-11 and the budget is for 2026-12, before February: a
// month note says so and there is no estimate.
func TestBudget_StaleBasis(t *testing.T) {
	trees, res := budgetFixture()
	got, err := newBudgetService(trees, res, time.Date(2027, 2, 10, 0, 0, 0, 0, time.UTC)).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	if got.Month != "2026-12" || got.Estimate != nil ||
		!strings.Contains(got.MonthNote, "This budget is for 2026-12, before the current month 2027-02") {
		t.Fatalf("month %q, estimate %+v, note %q", got.Month, got.Estimate, got.MonthNote)
	}
}

// TestBudget_NegativeOndemandFloored: dev's on-demand series is [−4 −4 −6 −6] (credits),
// whose forecast is −5.98 (the mirror of [4 4 6 6]); it is floored at 0, so dev's
// forecast is its 100 EUR reservation and the suggestion 110. The total adds the floored
// rows: on-demand 13.836, forecast 313.836, suggested 345.2196.
func TestBudget_NegativeOndemandFloored(t *testing.T) {
	trees, res := budgetFixture()
	for _, m := range []string{"2026-08", "2026-09", "2026-10", "2026-11"} {
		rows := trees.byMonth[m]
		rows[2].Amount = -rows[2].Amount // dev compute
	}
	got, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR")
	if err != nil {
		t.Fatalf("Budget: %v", err)
	}
	var dev BudgetEnvironment
	for _, e := range got.Environments {
		if e.Environment == "dev" {
			dev = e
		}
	}
	if dev.OndemandForecast != 0 || !near4(dev.Forecast, 100) || !near4(dev.Suggested, 110) {
		t.Fatalf("dev = %+v, want on-demand 0, forecast 100, suggested 110", dev)
	}
	if tot := got.Total; !near4(tot.OndemandForecast, 13.836) || !near4(tot.Forecast, 313.836) || !near4(tot.Suggested, 345.2196) {
		t.Fatalf("total = %+v, want on-demand 13.836, forecast 313.836, suggested 345.2196", tot)
	}
}

func TestBudget_ReaderErrorPropagates(t *testing.T) {
	trees, res := budgetFixture()
	boom := errors.New("neo4j down")
	res.err = boom
	if _, err := newBudgetService(trees, res, fixedNow).Budget(context.Background(), "EUR"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapping %v", err, boom)
	}
}
