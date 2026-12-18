package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fetchDailyCosts fetches billingPeriod's daily cost rows, the forecast's input, and
// checks their currency. It writes nothing, so ingestCost calls it before its first
// write. forecastable is false when there is nothing to forecast from: the period is
// not in progress at run.Timestamp (no query is made), or the daily query failed,
// which is NOT fatal (it warns). A currency problem is fatal: a daily row with no
// valid currency (model.ErrNoCurrency) or in a currency other than ccy, the estate's,
// aborts the sync rather than being swallowed.
func (s *SyncService) fetchDailyCosts(ctx context.Context, run model.SyncRun, billingPeriod string, subscriptionIDs []string, ccy model.Currency, logger zerolog.Logger) (daily []model.DailyCost, forecastable bool, err error) {
	from, to, err := monthWindow(billingPeriod)
	if err != nil {
		return nil, false, fmt.Errorf("computing forecast window for %q: %w", billingPeriod, err)
	}
	now := run.Timestamp.UTC()
	if now.Before(from) || !now.Before(from.AddDate(0, 1, 0)) {
		logger.Info().Str("billing_period", billingPeriod).Msg("month not in progress at sync time; no current-month estimate")
		return nil, false, nil
	}

	daily, err = s.cost.FetchDailyCosts(ctx, subscriptionIDs, from, to)
	if errors.Is(err, model.ErrNoCurrency) {
		return nil, false, fmt.Errorf("daily cost query for %s: %w", billingPeriod, err)
	}
	if err != nil {
		logger.Warn().Err(err).Str("billing_period", billingPeriod).
			Msg("daily cost query failed; no current-month estimate this sync")
		return nil, false, nil
	}
	for _, d := range daily {
		c, err := model.ParseCurrency(string(d.Currency))
		if err != nil {
			return nil, false, fmt.Errorf("daily cost for %s on %s: %w", billingPeriod, d.Date.Format(time.DateOnly), err)
		}
		if c != ccy {
			return nil, false, fmt.Errorf("daily cost for %s on %s is in %s but the estate bills in %s: %w",
				billingPeriod, d.Date.Format(time.DateOnly), d.Currency, ccy, model.ErrCurrencyMismatch)
		}
	}
	return daily, true, nil
}

// ingestForecast refreshes the period's :MonthForecast — the sync-time inputs of the
// Trends tab's current-month estimate — from daily, the rows fetchDailyCosts returned.
// When forecastable is false (period not in progress, or the daily query failed) any
// stale forecast is deleted so the period renders as plain actuals. rows are this
// sync's monthly cost rows (Usage cross-check and current Purchase set); orders are
// this sync's reservation orders (lifecycle facts for the pending-reservation check).
func (s *SyncService) ingestForecast(ctx context.Context, run model.SyncRun, billingPeriod string, daily []model.DailyCost, forecastable bool, rows []model.CostRow, orders []model.ReservationUsage, ccy model.Currency, logger zerolog.Logger) error {
	if !forecastable {
		return s.deleteForecast(ctx, billingPeriod)
	}
	from, to, err := monthWindow(billingPeriod)
	if err != nil {
		return fmt.Errorf("computing forecast window for %q: %w", billingPeriod, err)
	}
	now := run.Timestamp.UTC()

	n, throughN, mtd := model.LastCompleteUsageDay(daily, from, now)
	warnOnUsageMismatch(rows, mtd, billingPeriod, ccy, logger)
	if n == 0 || mtd == 0 {
		logger.Info().Str("billing_period", billingPeriod).Int("data_through_day", n).
			Msg("no complete usage day yet; no current-month estimate")
		return s.deleteForecast(ctx, billingPeriod)
	}

	f := model.MonthForecast{
		BillingPeriod:   billingPeriod,
		DataThroughDay:  n,
		DaysInMonth:     to.Day(),
		UsageThroughDay: throughN,
		UsageMTD:        mtd,
		PendingStatus:   model.PendingStatusOK,
	}

	prevPeriod := from.AddDate(0, -1, 0).Format("2006-01")
	prev, found, err := s.store.ReservationPurchases(ctx, prevPeriod)
	if err != nil {
		return fmt.Errorf("reading reservation purchases for %s: %w", prevPeriod, err)
	}
	if found {
		f.PendingOrders = pendingReservations(orders, prev, purchaseOnlyByOrder(rows), now)
		weights, err := s.store.ReservationAmortizedByEnvironment(ctx, prevPeriod)
		if err != nil {
			return fmt.Errorf("reading %s amortized reservations by environment: %w", prevPeriod, err)
		}
		f.PendingByEnvironment = splitPendingByEnvironment(f.PendingOrders, weights)
	} else {
		f.PendingStatus = model.PendingStatusPrevMonthNotSynced
		logger.Warn().Str("billing_period", billingPeriod).Str("previous_period", prevPeriod).
			Msg("previous month has no reservation purchase record (sync it); estimate omits reservations still to bill")
	}

	var pendingAmount float64
	for _, p := range f.PendingOrders {
		pendingAmount += p.Amount
	}
	logger.Info().
		Str("billing_period", billingPeriod).
		Int("data_through_day", n).
		Int("days_in_month", f.DaysInMonth).
		Float64("usage_through_day_amount", round2(throughN)).
		Float64("usage_mtd_amount", round2(mtd)).
		Int("pending_orders", len(f.PendingOrders)).
		Float64("pending_reservation_amount", round2(pendingAmount)).
		Str("pending_status", f.PendingStatus).
		Msg("current-month forecast inputs")

	if err := s.store.ReplaceMonthForecast(ctx, f); err != nil {
		return fmt.Errorf("writing month forecast for %s: %w", billingPeriod, err)
	}
	return nil
}

func (s *SyncService) deleteForecast(ctx context.Context, billingPeriod string) error {
	if err := s.store.DeleteMonthForecast(ctx, billingPeriod); err != nil {
		return fmt.Errorf("deleting month forecast for %s: %w", billingPeriod, err)
	}
	return nil
}

// warnOnUsageMismatch cross-checks Σ daily Usage (every day, partial included)
// against the Usage total of the monthly fetch of the same sync. The two queries run
// moments apart, so a mismatch beyond reconcileTolerance(ccy) is logged, never fatal.
func warnOnUsageMismatch(rows []model.CostRow, dailyMTD float64, billingPeriod string, ccy model.Currency, logger zerolog.Logger) {
	var monthly float64
	for _, r := range rows {
		if r.ChargeType == model.ChargeTypeUsage {
			monthly += r.Amount
		}
	}
	if drift, tol := monthly-dailyMTD, reconcileTolerance(ccy); drift > tol || drift < -tol {
		logger.Warn().Str("billing_period", billingPeriod).
			Float64("daily_usage_amount", round2(dailyMTD)).
			Float64("monthly_usage_amount", round2(monthly)).
			Msg("daily Usage total differs from the monthly fetch's Usage total")
	}
}

// purchaseOnlyByOrder sums reservation Purchase amounts per order id — refunds
// EXCLUDED (unlike purchaseByOrder, which nets them for amortization). An order
// present in the map billed a Purchase in the period.
func purchaseOnlyByOrder(rows []model.CostRow) map[string]float64 {
	out := make(map[string]float64)
	for _, row := range rows {
		if row.ChargeType != "Purchase" || !model.IsReservationPurchaseID(row.ResourceID) {
			continue
		}
		if id := orderIDFromPurchaseID(row.ResourceID); id != "" {
			out[id] += row.Amount
		}
	}
	return out
}

// pendingReservations returns the orders expected to bill later this month: still
// active (not Cancelled/Expired, expiry after the sync date), billed a Purchase last
// month, and no Purchase yet this month. The amount is last month's Purchase-only
// charge — a refund is one-off and is not expected to recur.
//
// Known limitation: an order that silently stops billing stays "pending" until month end;
// the month-end sync drops the forecast, so the error is bounded to the open month.
// Orders whose usage fetch failed are absent from orders and so never pending (the
// reservation adapter logs each such failure).
func pendingReservations(orders []model.ReservationUsage, prev, current map[string]float64, now time.Time) []model.PendingReservation {
	today := now.UTC().Truncate(24 * time.Hour)
	var out []model.PendingReservation
	for _, o := range orders {
		amount := prev[o.OrderID]
		if _, billed := current[o.OrderID]; billed || amount <= 0 {
			continue
		}
		if strings.EqualFold(o.ProvisioningState, "Cancelled") || strings.EqualFold(o.ProvisioningState, "Expired") {
			continue
		}
		// Unknown expiry is not evidence the order is still live; leave it out.
		if o.ExpiryDate.IsZero() || !o.ExpiryDate.After(today) {
			continue
		}
		out = append(out, model.PendingReservation{OrderID: o.OrderID, Amount: amount})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OrderID < out[j].OrderID })
	return out
}

// splitPendingByEnvironment spreads each pending order's amount across environments
// in proportion to last month's amortized lines for that order (weights only,
// rescaled to the amount). An order with no weighted lines lands wholly in 'unknown'.
func splitPendingByEnvironment(pending []model.PendingReservation, weights map[string]map[string]float64) map[string]float64 {
	out := make(map[string]float64)
	for _, p := range pending {
		var total float64
		for _, w := range weights[p.OrderID] {
			total += w
		}
		if total <= 0 {
			out[model.EnvironmentUnknown] += p.Amount
			continue
		}
		for env, w := range weights[p.OrderID] {
			out[env] += p.Amount * w / total
		}
	}
	return out
}
