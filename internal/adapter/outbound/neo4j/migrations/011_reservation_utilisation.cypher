// AzureCostMap reservation utilisation schema.
//
// :ReservationUtilisation {key: "<order_id>|<billing_period>"} holds one reservation
// order's purchase, use and waste (in its currency, net of refunds) for one complete billing month,
// plus the order's expiry date and provisioning state at sync time.

CREATE CONSTRAINT reservation_utilisation_key IF NOT EXISTS
  FOR (u:ReservationUtilisation) REQUIRE u.key IS UNIQUE;
