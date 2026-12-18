package model

import "time"

// ChargeTypeUsage is the Cost Management ChargeType of metered consumption — the
// part of a month's spend that accrues day by day and is projected by the
// current-month estimate.
const ChargeTypeUsage = "Usage"

// Pending-reservation status values stored on a MonthForecast.
const (
	// PendingStatusOK means the previous month's per-order reservation purchases were
	// on record, so the pending-reservation component was evaluated (it may still be 0).
	PendingStatusOK = "ok"
	// PendingStatusPrevMonthNotSynced means the previous month has no per-order
	// purchase record, so no pending-reservation component could be computed. The
	// estimate then UNDERSTATES the month by whatever reservations have yet to bill.
	PendingStatusPrevMonthNotSynced = "previous-month-not-synced"
)

// DailyCost is one (day, charge type) actual-cost bucket from the Cost Management
// Daily query, already summed for one subscription. Date is the UTC midnight of the
// usage day; Amount is in Currency, the row's parsed billing currency.
type DailyCost struct {
	Date       time.Time
	ChargeType string
	Amount     float64
	Currency   Currency
}

// PendingReservation is a reservation order expected to bill later in the month:
// it billed a Purchase last month, has not billed yet this month, and is still valid.
// Amount is last month's Purchase-only charge for the order.
type PendingReservation struct {
	OrderID string
	Amount  float64
}

// MonthForecast is the sync-time input to an in-progress month's cost estimate,
// persisted on its own :MonthForecast {billing_period} node — deliberately OUTSIDE
// :CostLine so the estimate never enters the actual/amortized totals or their
// reconciliation gates. The per-environment estimate is derived at serve time.
type MonthForecast struct {
	BillingPeriod string
	// DataThroughDay is N, the last complete usage day: the usage rate is
	// UsageThroughDay / N.
	DataThroughDay int
	DaysInMonth    int
	// UsageThroughDay is Σ Usage over days 1..N (all subscriptions).
	UsageThroughDay float64
	// UsageMTD is Σ Usage over every fetched day including the partial one — the
	// base the serve-time per-environment scaling factor divides by.
	UsageMTD float64
	// PendingStatus is PendingStatusOK or PendingStatusPrevMonthNotSynced.
	PendingStatus string
	PendingOrders []PendingReservation
	// PendingByEnvironment splits Σ PendingOrders across environments by last month's
	// amortized lines of each order (waste lands in 'unknown').
	PendingByEnvironment map[string]float64
}

// LastCompleteUsageDay derives the usage-rate inputs from daily rows (any number of
// subscriptions, any charge types) for the month starting at monthStart, as seen at
// now. Usage is summed per day across ALL rows first; N is the latest day carrying
// Usage minus one (that latest day is still accruing), and additionally N < now's
// day when now falls inside the month. n == 0 means no usable rate (sync on day 1, or
// no Usage yet) — the caller must not divide by it.
func LastCompleteUsageDay(daily []DailyCost, monthStart, now time.Time) (n int, throughN, mtd float64) {
	byDay := make(map[int]float64)
	latest := 0
	for _, d := range daily {
		if d.ChargeType != ChargeTypeUsage || d.Date.Year() != monthStart.Year() || d.Date.Month() != monthStart.Month() {
			continue
		}
		day := d.Date.Day()
		byDay[day] += d.Amount
		latest = max(latest, day)
	}
	n = latest - 1
	if now.Year() == monthStart.Year() && now.Month() == monthStart.Month() {
		n = min(n, now.Day()-1)
	}
	n = max(n, 0)
	for day, amount := range byDay {
		mtd += amount
		if day <= n {
			throughN += amount
		}
	}
	return n, throughN, mtd
}
