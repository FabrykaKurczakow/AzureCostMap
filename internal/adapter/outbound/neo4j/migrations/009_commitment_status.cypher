// Relabel :CostLine.commitment_status to FOCUS 1.4 CommitmentDiscountStatus
// spelling (Used / Unused, §3.1.26.2).
//
// applyMigrations re-runs every file on every start, so each statement only
// touches lines still carrying an old literal, which makes it a no-op once
// healed. Order matters: waste is split out of 'unutilized' before the rest of
// 'unutilized' (unmatched consumption, charge_type 'Reservation') becomes Used.
// Only commitment_status is SET; updated_at is left alone because the settled
// check reads it.

MATCH (c:CostLine)
WHERE c.commitment_status IN ['utilized','unutilized']
  AND c.commitment_status = 'utilized'
SET c.commitment_status = 'Used';

MATCH (c:CostLine)
WHERE c.commitment_status IN ['utilized','unutilized']
  AND c.commitment_status = 'unutilized'
  AND c.charge_type = 'UnusedReservation'
SET c.commitment_status = 'Unused';

MATCH (c:CostLine)
WHERE c.commitment_status IN ['utilized','unutilized']
  AND c.commitment_status = 'unutilized'
SET c.commitment_status = 'Used';
