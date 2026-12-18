package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// Budget is the suggested budget served by GET /api/budget and the MCP tool
// budget_suggestion. Every field is always sent.
//
// Month is the month the budget is for: the month after BasisMonth, the newest month of
// the trailing run of consecutive complete months the forecast is fitted on
// (MonthsUsed is that run's length). When InsufficientHistory is true (the run is
// shorter than model.BudgetMinMonths), Month and BasisMonth are "", Environments and
// Backtest are empty, Total and Estimate are null and both notes are "".
//
// MonthNote is "" unless Month is before the current UTC month (the months after
// BasisMonth are not complete in the graph); it then says so, because expiry is judged
// against Month's start and there is no estimate.
type Budget struct {
	InsufficientHistory bool                `json:"insufficient_history"`
	MonthsUsed          int                 `json:"months_used"`
	Month               string              `json:"month"`
	BasisMonth          string              `json:"basis_month"`
	Environments        []BudgetEnvironment `json:"environments"`
	Total               *BudgetFigures      `json:"total"`
	HeadroomPct         float64             `json:"headroom_pct"`
	Estimate            *BudgetEstimate     `json:"estimate"`
	ReservationNote     string              `json:"reservation_note"`
	MonthNote           string              `json:"month_note"`
	Backtest            []BudgetBacktest    `json:"backtest"`
}

// BudgetFigures is one row of the budget, in the estate's billing currency (amortized,
// like /api/trend). ReservationAmount is the newest complete month's net reservation
// cost of orders still active at Month's start. OndemandForecast is the smoothed
// forecast of everything else (trend total − reservation), floored at 0. Forecast =
// ReservationAmount + OndemandForecast. Band is the RMSE of the on-demand forecast's
// one-step errors; the reservation part is known, so the band applies to Forecast as
// well. Suggested = Forecast × (1 + headroom_pct/100), never below 0.
type BudgetFigures struct {
	ReservationAmount float64 `json:"reservation_amount"`
	OndemandForecast  float64 `json:"ondemand_forecast_amount"`
	Forecast          float64 `json:"forecast_amount"`
	Band              float64 `json:"band_amount"`
	Suggested         float64 `json:"suggested_amount"`
}

// BudgetEnvironment is one environment's budget row.
type BudgetEnvironment struct {
	Environment string `json:"environment"`
	BudgetFigures
}

// BudgetEstimate is the projected full-month cost of the budget month while it is in
// progress (the /api/trend estimate of that month), so the UI can say "on track" or
// "over by".
//
// Contract: Budget.Estimate is null when Month is not the current UTC month or that
// month has no estimate. ByEnvironment holds only the environments the estimate covers:
// a missing key means "no estimate for that environment", not 0.
type BudgetEstimate struct {
	Month          string             `json:"month"`
	Total          float64            `json:"total_amount"`
	ByEnvironment  map[string]float64 `json:"by_environment"`
	DataThroughDay int                `json:"data_through_day"`
	DaysInMonth    int                `json:"days_in_month"`
}

// BudgetBacktest is one out-of-sample check of the on-demand forecast (all
// environments summed): the forecast of Month made from earlier months only.
// Error = Actual − Forecast.
type BudgetBacktest struct {
	Month       string  `json:"month"`
	Forecast    float64 `json:"forecast_amount"`
	Actual      float64 `json:"actual_amount"`
	ErrorAmount float64 `json:"error_amount"`
}

// BudgetService suggests next month's budget per environment from the amortized cost
// trend and the newest complete month's reservations.
type BudgetService struct {
	tree        *TreeService
	reader      port.BudgetReader
	headroomPct float64
	now         func() time.Time // tests replace it; tree reads the same clock
}

// NewBudgetService builds a BudgetService. headroomPct is budget.headroom_pct.
func NewBudgetService(trees port.TreeReader, reader port.BudgetReader, headroomPct float64, logger zerolog.Logger) *BudgetService {
	s := &BudgetService{tree: NewTreeService(trees, logger), reader: reader, headroomPct: headroomPct, now: time.Now}
	s.tree.now = func() time.Time { return s.now() }
	return s
}

// Budget computes the suggested budget for the month after the newest complete month.
// Complete months follow IsCompleteMonth's rule on the injected clock; only the
// trailing run of consecutive complete months is used, so a gap is never smoothed over.
// estate is the estate's billing currency, used for the reservation note's text.
func (s *BudgetService) Budget(ctx context.Context, estate model.Currency) (Budget, error) {
	trend, err := s.tree.Trend(ctx)
	if err != nil {
		return Budget{}, fmt.Errorf("reading cost trend: %w", err)
	}
	synced := make([]string, 0, len(trend.Series))
	for _, mt := range trend.Series {
		synced = append(synced, mt.Month)
	}
	var complete []MonthTrend
	for _, mt := range trend.Series {
		reason, err := s.tree.whyIncomplete(ctx, mt.Month, synced)
		if err != nil {
			return Budget{}, err
		}
		if reason == "" {
			complete = append(complete, mt)
		}
	}
	run, err := trailingConsecutive(complete)
	if err != nil {
		return Budget{}, err
	}

	out := Budget{
		MonthsUsed:   len(run),
		Environments: []BudgetEnvironment{},
		HeadroomPct:  s.headroomPct,
		Backtest:     []BudgetBacktest{},
	}
	if len(run) < model.BudgetMinMonths {
		out.InsufficientHistory = true
		return out, nil
	}

	basis := run[len(run)-1]
	basisStart, err := time.Parse("2006-01", basis.Month)
	if err != nil {
		return Budget{}, fmt.Errorf("parsing basis month %q: %w", basis.Month, err)
	}
	targetStart := basisStart.AddDate(0, 1, 0)
	out.BasisMonth, out.Month = basis.Month, targetStart.Format("2006-01")
	if current := s.now().UTC().Format("2006-01"); out.Month < current {
		out.MonthNote = fmt.Sprintf("This budget is for %s, before the current month %s: the months after %s are not "+
			"complete in the graph (sync them). Reservation expiry is judged against %s-01 and there is no estimate.",
			out.Month, current, basis.Month, out.Month)
	}

	ondemand := ondemandSeries(run)
	fc := model.ForecastSum(ondemand)
	for _, p := range model.BacktestSum(ondemand) {
		out.Backtest = append(out.Backtest, BudgetBacktest{
			Month: run[p.Index].Month, Forecast: p.Forecast, Actual: p.Actual, ErrorAmount: p.Actual - p.Forecast,
		})
	}

	rows, err := s.reader.ReservationUtilisation(ctx, basis.Month)
	if err != nil {
		return Budget{}, fmt.Errorf("reading %s reservation utilisation: %w", basis.Month, err)
	}
	weights, err := s.reader.ReservationAmortizedByEnvironment(ctx, basis.Month)
	if err != nil {
		return Budget{}, fmt.Errorf("reading %s amortized reservations by environment: %w", basis.Month, err)
	}
	res := reservationBudget(rows, targetStart, weights)
	out.ReservationNote = res.note(basis, out.Month, estate)

	envs := make(map[string]bool)
	for env := range fc.ByKey {
		envs[env] = true
	}
	for env := range res.byEnv {
		envs[env] = true
	}
	for env := range envs {
		f := BudgetFigures{
			ReservationAmount: res.byEnv[env],
			OndemandForecast:  math.Max(0, fc.ByKey[env].Forecast),
			Band:              fc.ByKey[env].RMSE,
		}
		out.Environments = append(out.Environments, BudgetEnvironment{Environment: env, BudgetFigures: s.finish(f)})
	}
	sort.Slice(out.Environments, func(i, j int) bool {
		a, b := out.Environments[i], out.Environments[j]
		if a.Suggested != b.Suggested {
			return a.Suggested > b.Suggested
		}
		return a.Environment < b.Environment
	})
	// The total row adds up the (floored) environment rows; its band is the summed
	// model's own error, not Σ of the environment bands.
	total := BudgetFigures{Band: fc.TotalRMSE}
	for _, e := range out.Environments {
		total.ReservationAmount += e.ReservationAmount
		total.OndemandForecast += e.OndemandForecast
	}
	total = s.finish(total)
	out.Total = &total

	out.Estimate = s.estimateFor(trend, out.Month)
	return out, nil
}

// finish fills Forecast and Suggested from the reservation and on-demand parts.
func (s *BudgetService) finish(f BudgetFigures) BudgetFigures {
	f.Forecast = f.ReservationAmount + f.OndemandForecast
	f.Suggested = math.Max(0, f.Forecast*(1+s.headroomPct/100))
	return f
}

// trailingConsecutive returns the newest run of calendar-consecutive months in months
// (ascending).
func trailingConsecutive(months []MonthTrend) ([]MonthTrend, error) {
	start := len(months) - 1
	for i := len(months) - 1; i > 0; i-- {
		prev, err := time.Parse("2006-01", months[i-1].Month)
		if err != nil {
			return nil, fmt.Errorf("parsing month %q: %w", months[i-1].Month, err)
		}
		if prev.AddDate(0, 1, 0).Format("2006-01") != months[i].Month {
			break
		}
		start = i - 1
	}
	if start < 0 {
		return nil, nil
	}
	return months[start:], nil
}

// estimateFor returns the trend's estimate of month when month is the current UTC
// month and has one; otherwise nil (the budget month is not in progress, so there is
// nothing to be on track against).
func (s *BudgetService) estimateFor(trend CostTrend, month string) *BudgetEstimate {
	if month != s.now().UTC().Format("2006-01") {
		return nil
	}
	for _, mt := range trend.Series {
		if mt.Month == month && mt.Estimate != nil {
			return &BudgetEstimate{
				Month: month, Total: mt.Estimate.Total, ByEnvironment: mt.Estimate.ByEnvironment,
				DataThroughDay: mt.Estimate.DataThroughDay, DaysInMonth: mt.Estimate.DaysInMonth,
			}
		}
	}
	return nil
}

// ondemandSeries returns, per environment seen in any of months, its on-demand cost
// (total − reservation) per month, 0 where the environment had no cost that month.
func ondemandSeries(months []MonthTrend) map[string][]float64 {
	out := make(map[string][]float64)
	for _, mt := range months {
		for env := range mt.ByEnvironment {
			if out[env] == nil {
				out[env] = make([]float64, len(months))
			}
		}
	}
	for i, mt := range months {
		for env, total := range mt.ByEnvironment {
			out[env][i] = total - mt.ByEnvironmentReservation[env]
		}
	}
	return out
}

// reservationPart is the reservation side of the budget, with the counts the note
// reports.
type reservationPart struct {
	byEnv                                   map[string]float64
	keptCount, endingCount, unknownCount    int
	keptAmount, endingAmount, unknownAmount float64
}

// reservationBudget keeps the orders whose expiry is after targetStart and spreads
// each one's net purchase across environments by its amortized lines (weights), the
// way pending reservations are split; an order with no weighted lines lands in
// 'unknown'. A Cancelled or Expired order counts as ending whatever its expiry, as in
// pendingReservations. An order with no known expiry is kept and reported in the note.
func reservationBudget(rows []model.ReservationUtilisation, targetStart time.Time, weights map[string]map[string]float64) reservationPart {
	var part reservationPart
	kept := make([]model.PendingReservation, 0, len(rows))
	for _, r := range rows {
		switch {
		case strings.EqualFold(r.ProvisioningState, "Cancelled") || strings.EqualFold(r.ProvisioningState, "Expired"),
			!r.ExpiryDate.IsZero() && !r.ExpiryDate.After(targetStart):
			part.endingCount++
			part.endingAmount += r.Purchase
			continue
		case r.ExpiryDate.IsZero():
			// Unlike pendingReservations (forecast.go:157), which estimates what will bill and
			// drops unknown expiry, a budget keeps the order: it billed in the basis month, and
			// erring high is the safer mistake for a budget.
			part.unknownCount++
			part.unknownAmount += r.Purchase
		}
		part.keptCount++
		part.keptAmount += r.Purchase
		kept = append(kept, model.PendingReservation{OrderID: r.OrderID, Amount: r.Purchase})
	}
	part.byEnv = splitPendingByEnvironment(kept, weights)
	return part
}

// note explains the reservation part: what it holds, that new purchases cannot be
// predicted, anything left out or assumed, and whether the basis month's recorded
// utilisation (Σ purchase_amount of every order) reconciles with its trend reservation
// cost. A mismatch catches a month never or only partly recorded, and orders billed
// less often than monthly (no purchase in the basis month, or a lump in it).
// Amounts are written in ccy, the estate's billing currency; the reconcile tolerance is
// reconcileTolerance(ccy).
func (p reservationPart) note(basis MonthTrend, month string, ccy model.Currency) string {
	var b strings.Builder
	money := func(v float64) string { return model.FormatMoney(v, ccy) }
	fmt.Fprintf(&b, "Reservation part: %d orders from %s still active on %s-01 (%s). ", p.keptCount, basis.Month, month, money(p.keptAmount))
	if p.endingCount > 0 {
		fmt.Fprintf(&b, "%d orders ending, cancelled or expired by then (%s) are left out. ", p.endingCount, money(p.endingAmount))
	}
	if p.unknownCount > 0 {
		fmt.Fprintf(&b, "%d orders with no known expiry (%s) are counted as continuing. ", p.unknownCount, money(p.unknownAmount))
	}
	if recorded := p.keptAmount + p.endingAmount; math.Abs(recorded-basis.ReservationAmount) > reconcileTolerance(ccy) {
		fmt.Fprintf(&b, "The reservation utilisation recorded for %s (%s) differs from its reservation cost in the trend "+
			"(%s), so the reservation part may be off by about the difference: the month may be unrecorded or partly "+
			"recorded (sync it again), or some orders are not billed monthly. ", basis.Month, money(recorded), money(basis.ReservationAmount))
	}
	b.WriteString("New reservation purchases cannot be predicted and are not included.")
	return b.String()
}
