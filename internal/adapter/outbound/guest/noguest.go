// Package guest holds guest-OS metrics adapters. It currently contains ONLY the
// NoGuestMetrics null object — there is deliberately NO Prometheus client code: the
// seam is built, the wiring deferred. A Prometheus (node_exporter/windows_exporter)
// adapter can land here later behind the same GuestMetrics port.
package guest

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// NoGuestMetrics is the current GuestMetrics implementation: it reports guest metrics
// as UNAVAILABLE — "no data, NOT error". It has zero external dependencies (no
// Prometheus client). Capacity/VM right-sizing therefore degrades to disk-performance
// only; a real adapter can be swapped in with no change to consumers.
type NoGuestMetrics struct{}

// GuestCapacity always returns (nil, false, nil): no data, available=false, no error.
func (NoGuestMetrics) GuestCapacity(_ context.Context, _ []port.GuestCapacityTarget) ([]model.GuestCapacity, bool, error) {
	return nil, false, nil
}

// NoGuestMetrics satisfies the GuestMetrics port.
var _ port.GuestMetrics = NoGuestMetrics{}
