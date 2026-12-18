package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// upsertDiskMetricsQuery MERGEs each :DiskMetric by its content-addressed key and
// stamps it as the current run's measurement, then links it to its disk. ON CREATE
// seeds created_at; the unconditional SET overwrites the percentiles + as_of_run on
// every upsert, so re-measuring the same (disk, lun, window) lands on the SAME node
// (as_of_run is not part of the key). The metric node is created for every row
// regardless of whether its disk is present; the trailing MATCH links it via
// HAS_METRIC only when the :AzureResource exists (it always does in practice — the
// inventory crawl runs before metrics — so an unlinked metric is a degenerate case,
// not the norm, and is swept next run anyway).
const upsertDiskMetricsQuery = `
UNWIND $metrics AS row
MERGE (m:DiskMetric {key: row.key})
ON CREATE SET m.created_at = datetime()
SET m.resource_id = row.resource_id,
    m.lun         = row.lun,
    m.window      = row.window,
    m.iops_p95    = row.iops_p95,
    m.iops_p99    = row.iops_p99,
    m.bw_p95      = row.bw_p95,
    m.target_iops = row.target_iops,
    m.io_start    = row.io_start,
    m.io_hours    = row.io_hours,
    m.io_ops      = row.io_ops,
    m.io_bytes    = row.io_bytes,
    m.as_of_run   = $run,
    m.updated_at  = datetime()
WITH m, row
MATCH (d:AzureResource {resource_id: row.resource_id})
MERGE (d)-[:HAS_METRIC]->(m)
`

// supersedeDiskMetricsQuery DETACH DELETEs every :DiskMetric not written by the
// current run. Unlike the :Recommendation stale-sweep (which retains history via a
// status flip), a :DiskMetric is a measurement with no lifecycle: a percentile from
// an earlier run is stale data that right-sizing must never read, and retaining it
// has no value. DETACH removes the HAS_METRIC edge with the node.
//
// The sweep is GLOBAL (every :DiskMetric, not scoped to a subscription) — unlike
// ArchiveStale, which is subscription-scoped precisely so a partial-visibility run
// can't mass-delete. See the UpsertDiskMetrics contract: that GLOBAL sweep is safe
// ONLY under the single-terminal-upsert invariant.
const supersedeDiskMetricsQuery = `
MATCH (m:DiskMetric)
WHERE m.as_of_run <> $run
DETACH DELETE m
RETURN count(m) AS deleted
`

// UpsertDiskMetrics MERGEs the run's disk metrics then supersedes the prior run's
// metrics by deleting them. It mirrors UpsertRecommendations, with the same hard
// empty-batch guard: an empty metrics slice is a complete no-op — neither the upsert
// nor the supersede sweep runs — so an errored or empty Azure Monitor pull never
// wipes the existing good metrics (data would vanish while every check stays
// green). The sweep runs only after a successful upsert.
//
// CONTRACT — single terminal upsert per run. The supersede sweep is GLOBAL: it
// DELETEs every :DiskMetric whose as_of_run differs from this run's. That is safe
// ONLY if a sync calls UpsertDiskMetrics exactly ONCE per run, with the COMPLETE
// batch of that run's metrics. Calling it per-subscription or per-page within a
// single run would make each call's sweep delete the prior calls' freshly-written
// metrics, leaving only the last batch — a "data-vanishes-while-green" failure. This
// mirrors the :Recommendation invariant, which is safe only because sync.go performs
// one terminal UpsertRecommendations after every producer succeeds. The caller
// MUST accumulate the full metric set and write it in one call.
func (s *Store) UpsertDiskMetrics(ctx context.Context, metrics []model.DiskMetric, run model.SyncRun) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	// No-mass-wipe guard: an empty batch must NOT upsert AND must NOT sweep, so a
	// run that produced no metrics never deletes the entire existing set.
	if len(metrics) == 0 {
		return nil
	}

	if err := s.runWriteBatches(ctx, upsertDiskMetricsQuery, "metrics",
		diskMetricBatch(metrics), map[string]any{"run": run.ID}); err != nil {
		return fmt.Errorf("upserting disk metrics: %w", err)
	}

	if _, err := s.supersedeDiskMetrics(ctx, run); err != nil {
		return fmt.Errorf("superseding disk metrics: %w", err)
	}
	return nil
}

// diskMetricBatch renders :DiskMetric nodes as the UNWIND parameter rows expected by
// upsertDiskMetricsQuery. A metric with no observed I/O hour gets an untyped nil for all
// four io_* keys: Cypher's SET to null REMOVES the property, so such a disk carries none
// of them — never an empty list or a year-0001 io_start — and a disk that loses its
// series on re-measure does not keep the previous run's.
func diskMetricBatch(metrics []model.DiskMetric) []map[string]any {
	batch := make([]map[string]any, 0, len(metrics))
	for _, m := range metrics {
		row := map[string]any{
			"key":         m.Key,
			"resource_id": m.ResourceID,
			"lun":         m.LUN,
			"window":      m.Window,
			"iops_p95":    m.IOPSP95,
			"iops_p99":    m.IOPSP99,
			"bw_p95":      m.BWP95,
			"target_iops": m.TargetIOPS,
			"io_start":    nil,
			"io_hours":    nil,
			"io_ops":      nil,
			"io_bytes":    nil,
		}
		if len(m.IOHours) > 0 {
			row["io_start"] = m.IOStart.UTC()
			row["io_hours"] = m.IOHours
			row["io_ops"] = m.IOOps
			row["io_bytes"] = m.IOBytes
		}
		batch = append(batch, row)
	}
	return batch
}

// supersedeDiskMetrics runs the supersede-by-run sweep and returns how many metrics
// were deleted. It runs in its own session, after a successful upsert.
func (s *Store) supersedeDiskMetrics(ctx context.Context, run model.SyncRun) (int, error) {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "supersede disk metrics")

	result, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, supersedeDiskMetricsQuery, map[string]any{"run": run.ID})
		if err != nil {
			return nil, fmt.Errorf("running supersede: %w", err)
		}
		rec, err := rows.Single(qctx)
		if err != nil {
			return nil, fmt.Errorf("reading deleted count: %w", err)
		}
		v, _ := rec.Get("deleted")
		return v, nil
	})
	if err != nil {
		return 0, err
	}
	return asInt(result), nil
}
