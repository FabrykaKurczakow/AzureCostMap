// AzureCostMap cost amortization schema.
//
// :CostLine gains four first-class, nullable properties that make the amortized
// FinOps view queryable without re-deriving it:
//
//   - metric         : 'actual' (billed) or 'amortized' (reservation spread onto a
//                      consumer, a per-order waste node, or a per-order unmatched
//                      bucket).
//   - category       : coarse cost category (compute|storage|network|other), or
//                      'reservation' for reservation artifacts.
//   - reservation_id : the source reservationOrder id, when a line traces to
//                      exactly one order (else empty).
//   - sku            : the reservation SKU (e.g. Standard_B4ms), when known.
//
// Neo4j is schema-less, so the properties need no DDL — they appear on write. The
// indexes below back the amortization pass's period+metric reads (delete-by-metric
// on re-run, and the amortized-view reconciliation sum).

CREATE INDEX cost_line_metric IF NOT EXISTS
  FOR (c:CostLine) ON (c.metric);

CREATE INDEX cost_line_period_metric IF NOT EXISTS
  FOR (c:CostLine) ON (c.billing_period, c.metric);
