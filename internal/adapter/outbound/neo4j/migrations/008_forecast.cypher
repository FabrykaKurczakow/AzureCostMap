// AzureCostMap current-month estimate schema.
//
// :ReservationPurchases {billing_period} records each synced month's reservation
// Purchase-only amount per order (parallel order_ids / amounts arrays). The actual
// Purchase :CostLine is an aggregated per-subscription lump with no order id, so this
// is the only per-order record of what each order billed.
//
// :MonthForecast {billing_period} holds the sync-time inputs of an in-progress month's
// estimate. It is kept off :CostLine so the estimate never enters any reconciled total,
// and it is deleted once the month is synced after it ended.

CREATE CONSTRAINT reservation_purchases_period IF NOT EXISTS
  FOR (p:ReservationPurchases) REQUIRE p.billing_period IS UNIQUE;

CREATE CONSTRAINT month_forecast_period IF NOT EXISTS
  FOR (f:MonthForecast) REQUIRE f.billing_period IS UNIQUE;
