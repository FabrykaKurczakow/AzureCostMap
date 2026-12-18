package model

import (
	"crypto/sha1" // #nosec G505 -- not a security primitive: sha1 content-addresses a stable :DiskMetric MERGE key, never for crypto.
	"encoding/hex"
	"strconv"
	"time"
)

// DiskMetric is one window of utilization percentiles for one managed-disk LUN,
// ready to persist as a :DiskMetric node linked to its disk via HAS_METRIC. It is
// a run-scoped MEASUREMENT, not a historized finding: the Azure Monitor adapter
// writes it and disk right-sizing reads the latest run's values. Because it carries no status lifecycle, the supersede-by-run sweep
// DELETEs the prior run's metrics rather than flipping them stale — a percentile
// from an earlier run is stale data that right-sizing must never read.
//
// The snake_case names in the trailing comments are the Cypher node property names
// this struct maps to. Percentile fields are the consumed-percentage / IOPS values
// the adapter reduces client-side (server-side Percentile is unsupported); this
// model just gives them a typed, run-scoped home and does no computation.
type DiskMetric struct {
	Key        string  // node prop: key
	ResourceID string  // node prop: resource_id (the parent disk's ARM id)
	LUN        int     // node prop: lun
	Window     string  // node prop: window (e.g. the settled lookback window label)
	IOPSP95    float64 // node prop: iops_p95
	IOPSP99    float64 // node prop: iops_p99
	BWP95      float64 // node prop: bw_p95
	TargetIOPS float64 // node prop: target_iops
	AsOfRun    string  // node prop: as_of_run

	// Hourly I/O series: parallel lists over OBSERVED hours only.
	// IOHours[i] is the hour offset from IOStart; IOOps[i] / IOBytes[i] are that hour's
	// total (read + write) operations and bytes. An hour is listed only when all four
	// source metrics returned a datapoint for it, so a gap is an absent offset, never a
	// zero. A disk with no observed hour has empty lists and a zero IOStart, and the
	// store then writes none of the four properties ("no data" is never "idle").
	IOStart time.Time // node prop: io_start (the metric window's first hour)
	IOHours []int     // node prop: io_hours
	IOOps   []float64 // node prop: io_ops
	IOBytes []float64 // node prop: io_bytes
}

// DiskMetricKey computes the stable :DiskMetric key as sha1(resource_id | lun |
// window), hex-encoded. The 3-tuple is the natural identity of a measurement:
// "this disk, this LUN, this window". as_of_run is DELIBERATELY EXCLUDED from the
// key — it is a mutable PROPERTY set on every upsert, not part of identity. That
// exclusion is what makes re-measuring the same disk in a later run MERGE onto the
// SAME node (overwriting the percentiles and refreshing as_of_run in place),
// mirroring RecommendationKey / CostLineKey.
func DiskMetricKey(resourceID string, lun int, window string) string {
	h := sha1.New() // #nosec G401 -- content-addressing hash for the :DiskMetric key, not a cryptographic use; collision resistance is not relied upon.
	h.Write([]byte(resourceID))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.Itoa(lun)))
	h.Write([]byte("|"))
	h.Write([]byte(window))
	return hex.EncodeToString(h.Sum(nil))
}
