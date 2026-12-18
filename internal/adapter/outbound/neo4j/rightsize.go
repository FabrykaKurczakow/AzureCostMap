package neo4j

import (
	"context"
	"encoding/json"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// diskRightsizeCandidatesQuery returns the disk-retier check's examined population:
// every LIVE managed disk attached to a VM (a VM-sourced ATTACHES_DISK
// edge; OS disks included, LUN < 0), with its perf specs, the host caching + LUN from
// that edge, whether it has a :DiskMetric from this run and the metric's percentiles and
// hourly I/O series (null when none), its per-line actual cost, and the
// count of those lines with pricing_category 'reservation'. The service records every
// returned disk in the coverage record: a disk without a metric is returned and counted
// as skipped no-metric, never dropped and never flagged idle.
//
// The attachment, metric, and cost joins ALL run in CALL {} subqueries so the result is
// exactly one row per disk (no fan-out): the attachment subquery is a non-OPTIONAL
// MATCH (a disk with no VM edge — unattached, or attached only to VMSS instances, which
// right-sizing never evaluates — is not in the population) returning one
// (caching, lun), the lowest-LUN edge if a disk were somehow shared; the metric subquery
// is OPTIONAL + LIMIT 1 (a disk with several metrics, e.g. multiple windows/LUNs,
// collapses to one deterministically by window,lun; one with none yields nulls and
// has_metric false); the cost subquery collects the disk's :CostLine amounts into a list
// the SERVICE sums through model.Money (currency-checked, drift-free, failing loudly
// on a mismatch). The ATTACHES_DISK edges are kept current by the supersede sweep in
// UpsertDiskAttachments, so the caching/LUN here reflect this run's attachment state.
//
// Only metrics written by the current run ($run = as_of_run) count. A run whose ingest
// wrote nothing skips the :DiskMetric supersede sweep, so an earlier run's metric can
// still exist; it must not produce a finding for this run.
const diskRightsizeCandidatesQuery = `
MATCH (d:AzureResource)
WHERE d.type = 'microsoft.compute/disks' AND coalesce(d.status,'live') = 'live'
CALL {
  WITH d
  MATCH (:AzureResource)-[att:ATTACHES_DISK]->(d)
  WHERE coalesce(att.source,'vm') = 'vm'
  RETURN att.caching AS caching, att.lun AS lun
  ORDER BY coalesce(att.lun, 2147483647)
  LIMIT 1
}
CALL {
  WITH d
  OPTIONAL MATCH (d)-[:HAS_METRIC]->(m:DiskMetric)
  WHERE m.as_of_run = $run
  RETURN m IS NOT NULL AS has_metric,
         m.iops_p99 AS iops_p99, m.bw_p95 AS bw_p95, m.io_ops AS io_ops, m.io_bytes AS io_bytes
  ORDER BY m.window, m.lun
  LIMIT 1
}
CALL {
  WITH d
  OPTIONAL MATCH (d)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
  RETURN collect(c.amount) AS amounts, [x IN collect(c) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies,
         count(CASE WHEN c.pricing_category = 'reservation' THEN 1 END) AS reservation_lines
}
RETURN d.resource_id AS resource_id,
       coalesce(d.location,'') AS region,
       coalesce(d.sku,'') AS sku,
       coalesce(d.disk_tier,'') AS disk_tier,
       coalesce(d.disk_size_gb,0) AS size_gib,
       coalesce(d.disk_iops_read_write,0) AS iops,
       coalesce(d.disk_mbps_read_write,0) AS mbps,
       coalesce(d.bursting_enabled,false) AS bursting,
       coalesce(caching,'') AS caching,
       coalesce(lun,-1) AS lun,
       has_metric,
       coalesce(iops_p99,0.0) AS iops_p99,
       coalesce(bw_p95,0.0) AS bw_p95,
       io_ops, io_bytes,
       amounts, currencies, reservation_lines
`

// DiskRightsizeCandidates returns every live managed disk attached to a VM, with the
// specs, attachment, metric from run runID (HasMetric false when it has none), and
// per-line cost the right-sizing service needs. The service applies the exclusions and
// the over-provisioning threshold, records each disk in the coverage record, and sums
// the cost through model.Money. sku.name is parsed out of the stored sku JSON bag.
func (s *Store) DiskRightsizeCandidates(ctx context.Context, runID, billingPeriod string) ([]model.DiskRightsizeCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "disk rightsize candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, diskRightsizeCandidatesQuery, map[string]any{"run": runID, "bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.DiskRightsizeCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			out = append(out, model.DiskRightsizeCandidate{
				ResourceID:      asString(mustGet(rec, "resource_id")),
				Region:          asString(mustGet(rec, "region")),
				SKUName:         skuName(asString(mustGet(rec, "sku"))),
				DiskTier:        asString(mustGet(rec, "disk_tier")),
				SizeGiB:         asInt64(mustGet(rec, "size_gib")),
				ProvisionedIOPS: asInt64(mustGet(rec, "iops")),
				ProvisionedMBps: asInt64(mustGet(rec, "mbps")),
				BurstingEnabled: asBool(mustGet(rec, "bursting")),
				Caching:         asString(mustGet(rec, "caching")),
				LUN:             int(asInt64(mustGet(rec, "lun"))),
				HasMetric:       asBool(mustGet(rec, "has_metric")),
				IOPSConsumedP99: asFloat(mustGet(rec, "iops_p99")),
				BWConsumedP95:   asFloat(mustGet(rec, "bw_p95")),
				IOOps:           asFloatSlice(mustGet(rec, "io_ops")),   // absent → empty: no I/O data
				IOBytes:         asFloatSlice(mustGet(rec, "io_bytes")), // absent → empty: no I/O data
				CostAmounts:     asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies:  asStringSlice(mustGet(rec, "currencies")),

				ReservationLines: int(asInt64(mustGet(rec, "reservation_lines"))),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("disk rightsize candidates: %w", err)
	}
	cands, _ := result.([]model.DiskRightsizeCandidate)
	return cands, nil
}

// skuName extracts the "name" field from a stored sku JSON bag (e.g. {"name":"Premium_LRS",
// "tier":"Premium"}). Returns "" if the bag is empty or unparseable — the service then
// treats the disk as non-Premium-v1 and skips it (no fabricated SKU).
func skuName(skuJSON string) string {
	if skuJSON == "" {
		return ""
	}
	var bag struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(skuJSON), &bag); err != nil {
		return ""
	}
	return bag.Name
}
