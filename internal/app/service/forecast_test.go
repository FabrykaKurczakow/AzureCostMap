package service

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

func purchaseRow(order string, amount float64) model.CostRow {
	return model.CostRow{ResourceID: "/providers/microsoft.capacity/reservationorders/" + order, SubscriptionID: "home", ChargeType: "Purchase", Amount: amount, Currency: "EUR"}
}

func refundRow(order string, amount float64) model.CostRow {
	r := purchaseRow(order, amount)
	r.ChargeType = "Refund"
	return r
}

func activeOrder(id string) model.ReservationUsage {
	return model.ReservationUsage{OrderID: id, ProvisioningState: "Succeeded", ExpiryDate: time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)}
}

// decAcceptance builds the 2026-12 acceptance scenario's sources: daily usage through
// Dec 4 (day 5 partial), the Nov purchase record (twelve orders still to bill in Dec,
// 2,417.05 EUR, plus four that already billed in Dec and two inactive ones), and orders
// with no Nov purchase that must NOT be pending.
func decAcceptance() (*fakeCost, *fakeStore, []model.ReservationUsage) {
	pendingNov := map[string]float64{
		"ord-p01": 520.40, "ord-p02": 64.10, "ord-p03": 172.35, "ord-p04": 233.90,
		"ord-p05": 12.75, "ord-p06": 488.20, "ord-p07": 70.05, "ord-p08": 190.60,
		"ord-p09": 41.30, "ord-p10": 455.15, "ord-p11": 38.80, "ord-p12": 129.45,
	}
	nov := map[string]float64{"ord-b01": 110.20, "ord-b02": 260.70, "ord-b03": 98.60, "ord-b04": 384.10,
		"cancelled1": 50, "expiring1": 40}
	for id, amount := range pendingNov {
		nov[id] = amount
	}

	var orders []model.ReservationUsage
	for id := range nov {
		orders = append(orders, activeOrder(id))
	}
	for _, id := range []string{"ord-n01", "ord-n02", "ord-n03"} { // no Nov purchase
		orders = append(orders, activeOrder(id))
	}
	for i := range orders {
		switch orders[i].OrderID {
		case "cancelled1":
			orders[i].ProvisioningState = "Cancelled"
		case "expiring1":
			orders[i].ExpiryDate = time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) // expires on the sync date
		}
	}
	dec := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	daily := []model.DailyCost{
		{Date: dec(1), ChargeType: model.ChargeTypeUsage, Amount: 187.40, Currency: "EUR"},
		{Date: dec(2), ChargeType: model.ChargeTypeUsage, Amount: 187.40, Currency: "EUR"},
		{Date: dec(3), ChargeType: model.ChargeTypeUsage, Amount: 187.40, Currency: "EUR"},
		{Date: dec(4), ChargeType: model.ChargeTypeUsage, Amount: 187.40, Currency: "EUR"},
		{Date: dec(5), ChargeType: model.ChargeTypeUsage, Amount: 52.15, Currency: "EUR"},
		{Date: dec(2), ChargeType: "Purchase", Amount: 612.30, Currency: "EUR"},
	}

	st := &fakeStore{
		purchasesByPeriod: map[string]map[string]float64{"2026-11": nov},
		amortizedByEnv:    map[string]map[string]float64{"ord-p01": {"prod": 300, model.EnvironmentUnknown: 100}},
	}
	return &fakeCost{daily: daily}, st, append(orders, model.ReservationUsage{}) // a blank order must be harmless
}

var decSync = model.SyncRun{Timestamp: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)}

// runForecast drives the 2026-12 forecast as ingestCost does: fetch and check the
// daily rows, then build the forecast from them.
func runForecast(svc *SyncService, run model.SyncRun, rows []model.CostRow, orders []model.ReservationUsage) error {
	ctx := context.Background()
	daily, forecastable, err := svc.fetchDailyCosts(ctx, run, "2026-12", []string{"s1"}, "EUR", zerolog.Nop())
	if err != nil {
		return err
	}
	return svc.ingestForecast(ctx, run, "2026-12", daily, forecastable, rows, orders, "EUR", zerolog.Nop())
}

func TestIngestForecast_AcceptanceShape(t *testing.T) {
	t.Parallel()
	fc, st, orders := decAcceptance()
	svc := &SyncService{cost: fc, store: st}
	rows := []model.CostRow{purchaseRow("ord-b01", 110.20), purchaseRow("ord-b02", 19.40),
		purchaseRow("ord-b03", 98.60), purchaseRow("ord-b04", 384.10),
		{ChargeType: model.ChargeTypeUsage, Amount: 801.75}}

	if err := runForecast(svc, decSync, rows, orders); err != nil {
		t.Fatalf("ingestForecast: %v", err)
	}
	f := st.forecast
	if f == nil {
		t.Fatal("no forecast written")
	}
	if f.DataThroughDay != 4 || f.DaysInMonth != 31 || !approx(f.UsageThroughDay, 749.60) || !approx(f.UsageMTD, 801.75) {
		t.Fatalf("forecast inputs = %+v, want N=4 days=31 through=749.60 mtd=801.75", *f)
	}
	if f.PendingStatus != model.PendingStatusOK {
		t.Fatalf("pending status = %q", f.PendingStatus)
	}
	want := []string{"ord-p01", "ord-p02", "ord-p03", "ord-p04", "ord-p05", "ord-p06",
		"ord-p07", "ord-p08", "ord-p09", "ord-p10", "ord-p11", "ord-p12"}
	if len(f.PendingOrders) != len(want) {
		t.Fatalf("pending = %+v, want %v", f.PendingOrders, want)
	}
	var pending, byEnv float64
	for i, p := range f.PendingOrders {
		if p.OrderID != want[i] {
			t.Fatalf("pending[%d] = %s, want %s", i, p.OrderID, want[i])
		}
		pending += p.Amount
	}
	for _, v := range f.PendingByEnvironment {
		byEnv += v
	}
	if !approx(pending, 2417.05) || !approx(byEnv, pending) {
		t.Fatalf("pending = %.2f (by env %.2f), want 2417.05 for both", pending, byEnv)
	}
	// ord-p01 (520.40) split 3:1 by Nov amortized weights; the rest has none → unknown.
	if !approx(f.PendingByEnvironment["prod"], 390.30) {
		t.Fatalf("prod pending = %.2f, want 390.30", f.PendingByEnvironment["prod"])
	}

	// Serve-time: the Dec MTD view (usage 801.75 non-reservation, 612.30 amortized
	// reservation) projects to 749.60/4×31 + 612.30 + 2417.05 = 8,838.75.
	row := func(env, cat string, amount float64) model.CostRollupRow {
		return model.CostRollupRow{Environment: env, Solution: "s", Component: "c", ResourceID: env + cat, ResourceName: env, Category: cat, Amount: amount}
	}
	reader := &fakeTreeReader{
		periods: []string{"2026-11", "2026-12"},
		byMonth: map[string][]model.CostRollupRow{
			"2026-11": {row("prod", model.CategoryCompute, 9000)},
			"2026-12": {
				row("prod", model.CategoryCompute, 500), row("dev", model.CategoryCompute, 301.75),
				row("prod", model.CategoryReservation, 450), row(model.EnvironmentUnknown, model.CategoryReservation, 162.30),
			},
		},
		forecasts: map[string]*model.MonthForecast{"2026-12": f},
	}
	trend, err := NewTreeService(reader, zerolog.Nop()).Trend(context.Background())
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}
	if trend.Series[0].Estimate != nil {
		t.Fatal("a month without a forecast must carry no estimate")
	}
	m := trend.Series[1]
	if !approx(m.Total, 1414.05) {
		t.Fatalf("MTD total = %.2f, must stay the actual 1414.05", m.Total)
	}
	e := m.Estimate
	if e == nil {
		t.Fatal("in-progress month has no estimate")
	}
	if math.Abs(e.Total-8838.75) > 0.01 {
		t.Fatalf("estimate total = %.2f, want 8838.75", e.Total)
	}
	if !approx(e.UsageRatePerDay, 187.40) || e.DataThroughDay != 4 || e.DaysInMonth != 31 || !approx(e.PendingReservation, 2417.05) {
		t.Fatalf("estimate meta = %+v", *e)
	}
	if !approx(e.ReservationAmount, 3029.35) {
		t.Fatalf("estimate reservation = %.2f, want 3029.35 (612.30 billed + 2417.05 pending)", e.ReservationAmount)
	}
	var envSum, envRes float64
	for env, v := range e.ByEnvironment {
		envSum += v
		envRes += e.ByEnvironmentReservation[env]
		if e.ByEnvironmentReservation[env] > v+0.01 {
			t.Fatalf("%s reservation %.2f > total %.2f", env, e.ByEnvironmentReservation[env], v)
		}
	}
	if !approx(envSum, e.Total) || !approx(envRes, e.ReservationAmount) {
		t.Fatalf("Σ env %.2f / Σ env reservation %.2f must equal total %.2f / reservation %.2f", envSum, envRes, e.Total, e.ReservationAmount)
	}
}

// A refund is one-off: an order that billed Purchase + Refund last month and nothing
// yet this month is pending at the PURCHASE amount, not the net.
func TestPurchaseRecord_RefundExcludedFromPending(t *testing.T) {
	t.Parallel()
	novRows := []model.CostRow{purchaseRow("ord-b02", 260.70), refundRow("ord-b02", -64.85)}
	prev := purchaseOnlyByOrder(novRows)
	if !approx(prev["ord-b02"], 260.70) {
		t.Fatalf("purchase-only record = %v, want 260.70 (refund excluded)", prev)
	}
	got := pendingReservations([]model.ReservationUsage{activeOrder("ord-b02")}, prev, map[string]float64{}, decSync.Timestamp)
	if len(got) != 1 || !approx(got[0].Amount, 260.70) {
		t.Fatalf("pending = %+v, want ord-b02 at 260.70", got)
	}
	// A refund alone this month does not count as having billed.
	got = pendingReservations([]model.ReservationUsage{activeOrder("ord-b02")}, prev, purchaseOnlyByOrder([]model.CostRow{refundRow("ord-b02", -5)}), decSync.Timestamp)
	if len(got) != 1 {
		t.Fatalf("a current-month refund must not mark the order billed: %+v", got)
	}
}

func TestIngestForecast_NoForecastCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		run           model.SyncRun
		dailyErr      error
		daily         []model.DailyCost
		wantDailyCall bool
	}{
		{name: "month ended at sync time", run: model.SyncRun{Timestamp: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{name: "daily query fails", run: decSync, dailyErr: errors.New("429 forever"), wantDailyCall: true},
		{name: "sync on day 1", run: model.SyncRun{Timestamp: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
			daily: []model.DailyCost{{Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), ChargeType: model.ChargeTypeUsage, Amount: 5, Currency: "EUR"}}, wantDailyCall: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fc := &fakeCost{daily: tt.daily, dailyErr: tt.dailyErr}
			st := &fakeStore{forecast: &model.MonthForecast{BillingPeriod: "2026-12"}} // stale
			svc := &SyncService{cost: fc, store: st}
			if err := runForecast(svc, tt.run, nil, nil); err != nil {
				t.Fatalf("ingestForecast must not fail: %v", err)
			}
			if st.forecast != nil || len(st.forecastDeleted) != 1 || st.forecastDeleted[0] != "2026-12" {
				t.Fatalf("stale forecast not deleted: forecast=%+v deleted=%v", st.forecast, st.forecastDeleted)
			}
			if fc.dailyCalled != tt.wantDailyCall {
				t.Fatalf("daily query called = %v, want %v", fc.dailyCalled, tt.wantDailyCall)
			}
		})
	}
}

func TestIngestForecast_PreviousMonthNotSynced(t *testing.T) {
	t.Parallel()
	fc, st, orders := decAcceptance()
	st.purchasesByPeriod = nil
	svc := &SyncService{cost: fc, store: st}
	if err := runForecast(svc, decSync, nil, orders); err != nil {
		t.Fatalf("ingestForecast: %v", err)
	}
	if st.forecast == nil || st.forecast.PendingStatus != model.PendingStatusPrevMonthNotSynced || len(st.forecast.PendingOrders) != 0 {
		t.Fatalf("forecast = %+v, want status %q and no pending orders", st.forecast, model.PendingStatusPrevMonthNotSynced)
	}
}

// An empty purchase record is still a record: the month was synced with no
// purchases, so nothing is pending and the status is ok, not "not synced".
func TestIngestForecast_EmptyPreviousRecordIsSynced(t *testing.T) {
	t.Parallel()
	fc, st, orders := decAcceptance()
	st.purchasesByPeriod = map[string]map[string]float64{"2026-11": {}}
	svc := &SyncService{cost: fc, store: st}
	if err := runForecast(svc, decSync, nil, orders); err != nil {
		t.Fatalf("ingestForecast: %v", err)
	}
	if st.forecast == nil || st.forecast.PendingStatus != model.PendingStatusOK || len(st.forecast.PendingOrders) != 0 {
		t.Fatalf("forecast = %+v, want status ok and no pending orders", st.forecast)
	}
}
