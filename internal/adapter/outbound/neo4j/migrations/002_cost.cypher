// AzureCostMap cost schema.
//
// :CostLine is one month's charge against a resource for a charge type. It hangs
// off the EXISTING :AzureResource label via (:AzureResource)-[:INCURS]->(:CostLine),
// so cost joins onto the same nodes the inventory pass keys on — no separate
// :Resource label. Synthetic owners (reservations per-sub, m365 tenant-level) are
// :AzureResource nodes with type='synthetic'.
//
// Property convention: snake_case, mirroring the inventory schema.

CREATE CONSTRAINT cost_line_key IF NOT EXISTS
  FOR (c:CostLine) REQUIRE c.key IS UNIQUE;

CREATE INDEX cost_line_billing_period IF NOT EXISTS
  FOR (c:CostLine) ON (c.billing_period);
