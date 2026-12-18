// AzureCostMap cost-line pricing enrichment.
//
// Adds a lookup index on :CostLine.pricing_category, the normalized
// on-demand/reservation/spot/savings-plan/unknown classification now carried on
// every cost line and part of its identity. The FOCUS CommitmentDiscount fields
// (commitment_id / commitment_type / commitment_status) are properties only — no
// index — set on the amortized reservation lines.

CREATE INDEX cost_line_pricing_category IF NOT EXISTS
  FOR (c:CostLine) ON (c.pricing_category);
