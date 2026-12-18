package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// GuestCapacityTarget identifies one guest-OS volume to measure: the host VM, the
// managed disk backing the volume (so the signal links to a :DiskMetric/disk), and
// the guest mount point. Built by capacity right-sizing from inventory (not yet wired).
type GuestCapacityTarget struct {
	VMResourceID   string
	DiskResourceID string
	Mount          string
}

// GuestMetrics is the outbound port for guest-OS metrics — the SECOND MetricsSource
// port, currently DORMANT. It exposes signals the platform metrics cannot see:
// filesystem FREE SPACE (capacity right-sizing) and guest CPU + memory (honest VM
// right-sizing — platform CPU alone is insufficient).
// Only the NoGuestMetrics null object ships; a Prometheus
// (node_exporter/windows_exporter) impl can drop in with no repaint — the right-sizing
// engine depends on this port, not the provider.
//
// The AVAILABILITY bool is the load-bearing part of the contract: a consumer must
// distinguish "guest metrics are off" (degrade to disk-performance right-sizing) from
// "a fetch failed" (a real error). NoGuestMetrics returns available=false and NEVER an
// error. Dependencies point inward: this port imports only stdlib + model, so a
// consumer cannot transitively reach any Prometheus client.
type GuestMetrics interface {
	// GuestCapacity returns guest filesystem usage for the targets and reports whether
	// guest metrics are AVAILABLE. When available is false the result is empty and err
	// is nil ("no data, not error"); a real impl returns (usage, true, nil) or a real
	// error on a genuine fetch failure. (CPU/memory for VM right-sizing join this port
	// with the provider impl — kept off the interface now to avoid speculative surface.)
	GuestCapacity(ctx context.Context, targets []GuestCapacityTarget) (caps []model.GuestCapacity, available bool, err error)
}
