// AzureCostMap recommendations schema.
//
// :Recommendation is one finding about one resource: an orphan, an
// under-reservation, a reservation-waste, or a disk rightsize/migration
// opportunity. Its identity is sha1(kind | target_resource_id) so re-emitting
// the SAME finding in a later run MERGEs onto the SAME node — the as_of_run is a
// mutable property, not part of the key, which is what lets the supersede-by-run
// sweep flip a vanished finding to status='stale' and a re-emitted one back to
// 'open' (mirroring the inventory last_seen_run pattern).
//
// Property convention: snake_case, mirroring the inventory and cost schemas.

CREATE CONSTRAINT recommendation_key IF NOT EXISTS
  FOR (r:Recommendation) REQUIRE r.key IS UNIQUE;

CREATE INDEX recommendation_status IF NOT EXISTS
  FOR (r:Recommendation) ON (r.status);

CREATE INDEX recommendation_kind IF NOT EXISTS
  FOR (r:Recommendation) ON (r.kind);

// The supersede sweep filters `as_of_run <> $run AND status = 'open'` — an
// inequality on as_of_run can't drive an index seek, so the sweep drives off the
// status index (equality on 'open') and post-filters. No as_of_run index: it would
// add write amplification on every upsert for zero read benefit.
