// AzureCostMap disk-metric schema.
//
// :DiskMetric is one window of utilization percentiles for one managed-disk LUN,
// linked to its disk by (:AzureResource)-[:HAS_METRIC]->(:DiskMetric). Its identity
// is sha1(resource_id | lun | window) so re-measuring the SAME disk/LUN/window in a
// later run MERGEs onto the SAME node — as_of_run is a mutable property, not part of
// the key. Unlike :Recommendation, a :DiskMetric is a run-scoped MEASUREMENT, not a
// historized finding: it has no status, and the supersede-by-run sweep DELETEs the
// prior run's metrics (a percentile from an earlier run is stale data, never read).
//
// Property convention: snake_case, mirroring the inventory / cost / recommendation
// schemas.

CREATE CONSTRAINT diskmetric_key IF NOT EXISTS
  FOR (m:DiskMetric) REQUIRE m.key IS UNIQUE;

// Index for per-disk metric lookups by resource_id. The supersede sweep filters
// `as_of_run <> $run` — an inequality that cannot drive an index seek — so there
// is deliberately NO as_of_run index (write
// amplification on every upsert for zero seek benefit; same reasoning as
// 004_recommendations.cypher).
CREATE INDEX diskmetric_resource IF NOT EXISTS
  FOR (m:DiskMetric) ON (m.resource_id);
