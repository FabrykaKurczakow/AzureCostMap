package porttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// AssertGuestMetricsContract fails t for any violation of the GuestMetrics contract
// the NoGuestMetrics null object AND any real impl must honor.
func AssertGuestMetricsContract(t *testing.T, impl port.GuestMetrics, targets []port.GuestCapacityTarget) {
	t.Helper()
	for _, v := range CheckGuestMetricsContract(impl, targets) {
		t.Error(v)
	}
}

// CheckGuestMetricsContract runs the contract checks and RETURNS the violations (empty
// when the impl honors the contract) so porttest's own tests can prove the checks fire.
// Universal invariants (true for the null object and a real Prometheus impl alike):
//   - a normal call returns nil error (no fetch failure is injected here);
//   - empty targets → empty caps;
//   - available=false → caps MUST be empty (no data without availability);
//   - available=true → every cap's DiskResourceID matches a target (identity preserved).
func CheckGuestMetricsContract(impl port.GuestMetrics, targets []port.GuestCapacityTarget) []error {
	ctx := context.Background()
	var violations []error

	emptyCaps, available, err := impl.GuestCapacity(ctx, nil)
	if err != nil {
		violations = append(violations, fmt.Errorf("GuestCapacity(nil) error = %v, want nil", err))
	}
	if len(emptyCaps) != 0 {
		violations = append(violations, fmt.Errorf("GuestCapacity(nil) returned %d caps, want 0", len(emptyCaps)))
	}
	if available && len(emptyCaps) != 0 {
		// (defensive; emptyCaps is already asserted empty above)
		violations = append(violations, fmt.Errorf("GuestCapacity(nil) available with non-empty caps"))
	}

	caps, available, err := impl.GuestCapacity(ctx, targets)
	if err != nil {
		return append(violations, fmt.Errorf("GuestCapacity(%d targets) error = %v, want nil", len(targets), err))
	}
	if !available && len(caps) != 0 {
		violations = append(violations, fmt.Errorf("available=false but returned %d caps — no data without availability", len(caps)))
	}
	if available {
		want := make(map[string]bool, len(targets))
		for _, tg := range targets {
			want[tg.DiskResourceID] = true
		}
		for _, c := range caps {
			if !want[c.DiskResourceID] {
				violations = append(violations, fmt.Errorf("cap for disk %q matches no target", c.DiskResourceID))
			}
		}
	}
	return violations
}
