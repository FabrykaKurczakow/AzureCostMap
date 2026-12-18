package port

import (
	"context"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// DiskMetricTarget identifies one managed-disk LUN to measure. Azure Monitor disk
// metrics live on the HOST VM resource with a LUN dimension, so the target carries
// the VM id to query, the LUN to select, and the disk's own ARM id to key the
// resulting :DiskMetric (the metric is about the disk, not the VM).
type DiskMetricTarget struct {
	VMResourceID   string
	LUN            int
	DiskResourceID string
}

// MetricWindow is the settled lookback window the source reduces over, plus the
// label persisted on :DiskMetric (e.g. "P14D"). Right-sizing evaluates on a settled
// window (≥2–4 weeks), not the trailing day, because platform-metric
// latency makes the most recent points unreliable.
type MetricWindow struct {
	From  time.Time
	To    time.Time
	Label string
}

// PlatformMetrics is the outbound port for Azure Monitor platform disk metrics — the
// performance axis of disk right-sizing. The azuremonitor adapter implements it; the
// right-sizing engine drives it; tests substitute a fake. It is one of the two
// MetricsSource ports: platform metrics here, guest-OS metrics behind the separate
// dormant GuestMetrics port. Two narrow ports beat one leaky abstraction.
//
// Dependencies point inward: this port lives in the domain and imports only stdlib +
// model, so a consumer depending on PlatformMetrics CANNOT transitively reach the
// Azure Monitor SDK — the SDK is confined to the adapter behind this seam.
type PlatformMetrics interface {
	// DiskMetrics queries platform disk metrics (Data/OS Disk IOPS & Bandwidth
	// Consumed % by LUN, plus Target IOPS) for each target over the window, reduces
	// each series to P95/P99 CLIENT-SIDE (server-side Percentile is unsupported), and
	// returns one model.DiskMetric per target keyed by the
	// disk's resource id.
	//
	// Contract:
	//   - empty targets → empty result, nil error (no spurious source call);
	//   - AT MOST one returned DiskMetric per target, carrying that target's
	//     DiskResourceID and LUN and the window's Label (a result is matchable back to
	//     its target); a target that yields NO data is DROPPED (no metric emitted),
	//     never fabricated as a looks-idle P95=0 — so the result set may be SHORTER than
	//     targets, but never carries a metric for a target that was not requested;
	//   - IOPSP99 >= IOPSP95 for every returned metric (a correct reducer's invariant);
	//   - on a transport/permission/decode error, returns a nil/empty slice AND the error
	//     (never partial-but-nil-error). A per-target no-data condition is NOT such an
	//     error — it is a drop, so a run against a deallocated VM does not abort.
	//
	// The source populates the MEASUREMENT fields (ResourceID, LUN, Window, IOPSP95,
	// IOPSP99, BWP95, TargetIOPS) and, for a data disk with observed I/O, the hourly
	// series (IOStart, IOHours, IOOps, IOBytes — observed hours only, never zero-filled;
	// empty when no hour has data). It deliberately leaves Key and AsOfRun ZERO: the
	// consuming service owns run-scoping (AsOfRun = run.ID) and key derivation
	// (model.DiskMetricKey) before calling the store's UpsertDiskMetrics — keeping
	// persistence/run concerns out of the metrics port.
	DiskMetrics(ctx context.Context, targets []DiskMetricTarget, window MetricWindow) ([]model.DiskMetric, error)
}
