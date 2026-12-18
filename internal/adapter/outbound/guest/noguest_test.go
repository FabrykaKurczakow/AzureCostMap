package guest_test

import (
	"context"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/guest"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port/porttest"
)

func sampleTargets() []port.GuestCapacityTarget {
	return []port.GuestCapacityTarget{
		{VMResourceID: "/sub/.../vm1", DiskResourceID: "/sub/.../diskA", Mount: "/data"},
	}
}

// TestNoGuestMetrics_Contract runs the shared GuestMetrics contract against the null
// object — the SAME assertions a future Prometheus impl must pass.
func TestNoGuestMetrics_Contract(t *testing.T) {
	porttest.AssertGuestMetricsContract(t, guest.NoGuestMetrics{}, sampleTargets())
}

// TestNoGuestMetrics_NoDataNotError pins the load-bearing contract: unavailable, empty,
// nil error.
func TestNoGuestMetrics_NoDataNotError(t *testing.T) {
	caps, available, err := guest.NoGuestMetrics{}.GuestCapacity(context.Background(), sampleTargets())
	if err != nil {
		t.Fatalf("err = %v, want nil (no data, NOT error)", err)
	}
	if available {
		t.Fatal("available = true, want false (the null object never has guest metrics)")
	}
	if len(caps) != 0 {
		t.Fatalf("caps = %d, want 0", len(caps))
	}
}

// brokenGuest violates the contract (claims data while unavailable, returns a foreign
// disk while available) — proves the contract checks have teeth.
type brokenGuest struct{ available bool }

func (b brokenGuest) GuestCapacity(_ context.Context, targets []port.GuestCapacityTarget) ([]model.GuestCapacity, bool, error) {
	if len(targets) == 0 {
		return nil, b.available, nil // honor empty→empty so the negative test isolates the real violation
	}
	// available=false WITH caps (a contract violation), or available=true with a foreign disk.
	return []model.GuestCapacity{{DiskResourceID: "/ghost", Mount: "/x", UsedBytes: 1, SizeBytes: 2}}, b.available, nil
}

func TestGuestMetricsContract_CatchesViolations(t *testing.T) {
	// available=false but returns caps → violation.
	if v := porttest.CheckGuestMetricsContract(brokenGuest{available: false}, sampleTargets()); len(v) == 0 {
		t.Fatal("expected a violation for available=false with caps; got none (no teeth)")
	}
	// available=true but the cap matches no target → violation.
	if v := porttest.CheckGuestMetricsContract(brokenGuest{available: true}, sampleTargets()); len(v) == 0 {
		t.Fatal("expected a violation for an unmatched cap; got none")
	}
}
