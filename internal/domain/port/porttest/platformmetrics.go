// Package porttest holds reusable contract assertions for the domain ports — the
// behaviours every implementation MUST honor. A port's fake (in unit tests) and its
// real adapter (e.g. the azuremonitor adapter, driven by recorded fixtures) both run
// the SAME assertions, so "the fake passes but the real one diverges" cannot hide.
package porttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// AssertPlatformMetricsContract drives impl with the given targets/window and fails t
// for any violation of the PlatformMetrics success-path contract:
//   - empty targets → empty result, nil error;
//   - AT MOST one DiskMetric per target, each matchable back by (DiskResourceID, LUN)
//     — a no-data target may be DROPPED (fewer results than targets is allowed), but no
//     result may match an unrequested target and none may be duplicated;
//   - the window Label is preserved on each result;
//   - IOPSP99 >= IOPSP95 for every result (a correct reducer's invariant);
//   - all measurement fields are non-negative (negative IOPS/throughput is nonsense).
//
// The error-path behaviour (nil/empty slice + error, never partial-but-nil-error) is
// asserted per-implementation, since a generic driver can't force an arbitrary impl
// to error on demand. Call this with targets the impl can actually answer: a fake
// returns canned data; the Azure Monitor adapter is backed by recorded fixtures whose targets
// match.
func AssertPlatformMetricsContract(t *testing.T, impl port.PlatformMetrics, targets []port.DiskMetricTarget, window port.MetricWindow) {
	t.Helper()
	for _, v := range CheckPlatformMetricsContract(impl, targets, window) {
		t.Error(v)
	}
}

// CheckPlatformMetricsContract runs the success-path contract checks and RETURNS the
// violations (empty when the impl honors the contract) instead of failing a *testing.T.
// AssertPlatformMetricsContract wraps it for the common case; returning the slice lets
// porttest's own tests prove the checks actually fire against a violating impl (a
// contract testkit with no negative test has no teeth).
func CheckPlatformMetricsContract(impl port.PlatformMetrics, targets []port.DiskMetricTarget, window port.MetricWindow) []error {
	ctx := context.Background()
	var violations []error

	// Empty targets → empty result, nil error.
	empty, err := impl.DiskMetrics(ctx, nil, window)
	if err != nil {
		violations = append(violations, fmt.Errorf("DiskMetrics(nil targets) error = %v, want nil", err))
	}
	if len(empty) != 0 {
		violations = append(violations, fmt.Errorf("DiskMetrics(nil targets) returned %d metrics, want 0", len(empty)))
	}

	got, err := impl.DiskMetrics(ctx, targets, window)
	if err != nil {
		return append(violations, fmt.Errorf("DiskMetrics(%d targets) error = %v, want nil", len(targets), err))
	}
	// At most one result per target: a no-data target may be dropped, so fewer is fine;
	// MORE results than targets means fabricated/duplicate metrics.
	if len(got) > len(targets) {
		violations = append(violations, fmt.Errorf("DiskMetrics returned %d metrics, want at most %d (one per target)", len(got), len(targets)))
	}

	// Every result must match a distinct requested target, identified by (DiskResourceID,
	// LUN). A target absent from the results is NOT a violation (it was legitimately
	// dropped for no-data); a result matching no target, or a duplicate, IS.
	type key struct {
		rid string
		lun int
	}
	want := make(map[key]bool, len(targets))
	for _, tg := range targets {
		want[key{tg.DiskResourceID, tg.LUN}] = true
	}
	for _, m := range got {
		k := key{m.ResourceID, m.LUN}
		if !want[k] {
			violations = append(violations, fmt.Errorf("result (resource_id=%q, lun=%d) does not match any target (or is a duplicate)", m.ResourceID, m.LUN))
		}
		delete(want, k) // consume the target so a second result on the same key is flagged
		if m.Window != window.Label {
			violations = append(violations, fmt.Errorf("result %q window = %q, want %q", m.ResourceID, m.Window, window.Label))
		}
		if m.IOPSP99 < m.IOPSP95 {
			violations = append(violations, fmt.Errorf("result %q has IOPSP99 %v < IOPSP95 %v (percentile ordering violated)", m.ResourceID, m.IOPSP99, m.IOPSP95))
		}
		if m.IOPSP95 < 0 || m.IOPSP99 < 0 || m.BWP95 < 0 || m.TargetIOPS < 0 {
			violations = append(violations, fmt.Errorf("result %q has a negative measurement (iops_p95=%v iops_p99=%v bw_p95=%v target_iops=%v)",
				m.ResourceID, m.IOPSP95, m.IOPSP99, m.BWP95, m.TargetIOPS))
		}
	}
	return violations
}
