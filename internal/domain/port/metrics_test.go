package port_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port/porttest"
)

// fakePlatformMetrics is a test double for the PlatformMetrics port. It returns AT MOST
// one model.DiskMetric per target (honoring the contract: identity preserved, window
// label set, IOPSP99 >= IOPSP95, measurement fields only — Key/AsOfRun left zero),
// optionally DROPPING the targets in dropDiskIDs (the no-data case: fewer results than
// targets, never an error), or returning a configured transport error. It is the
// stand-in the right-sizing service tests can mirror.
type fakePlatformMetrics struct {
	err         error
	dropDiskIDs map[string]bool // targets whose DiskResourceID is here yield no data → dropped
}

func (f *fakePlatformMetrics) DiskMetrics(_ context.Context, targets []port.DiskMetricTarget, window port.MetricWindow) ([]model.DiskMetric, error) {
	if f.err != nil {
		return nil, f.err // transport error path: nil slice AND the error.
	}
	out := make([]model.DiskMetric, 0, len(targets))
	for i, tg := range targets {
		if f.dropDiskIDs[tg.DiskResourceID] {
			continue // no-data target: dropped, not fabricated as P95=0 and not an error.
		}
		// Synthesize plausible reduced metrics; P99 strictly >= P95 by construction.
		p95 := float64(100 + i)
		out = append(out, model.DiskMetric{
			ResourceID: tg.DiskResourceID,
			LUN:        tg.LUN,
			Window:     window.Label,
			IOPSP95:    p95,
			IOPSP99:    p95 + 10,
			BWP95:      40,
			TargetIOPS: 5000,
			// Key and AsOfRun deliberately left zero — the persistence layer owns them.
		})
	}
	return out, nil
}

func sampleTargetsAndWindow() ([]port.DiskMetricTarget, port.MetricWindow) {
	targets := []port.DiskMetricTarget{
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"},
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 1, DiskResourceID: "/subscriptions/s1/.../diskB"},
	}
	window := port.MetricWindow{From: time.Unix(0, 0), To: time.Unix(1_209_600, 0), Label: "P14D"}
	return targets, window
}

// TestPlatformMetricsContract_Fake runs the shared success-path contract against the
// fake. The Azure Monitor adapter must pass these SAME assertions (driven by recorded fixtures).
func TestPlatformMetricsContract_Fake(t *testing.T) {
	targets, window := sampleTargetsAndWindow()
	porttest.AssertPlatformMetricsContract(t, &fakePlatformMetrics{}, targets, window)
}

// TestPlatformMetrics_ErrorPath pins the error-path contract: on source error,
// DiskMetrics returns a nil/empty slice AND the error (never partial-but-nil-error).
func TestPlatformMetrics_ErrorPath(t *testing.T) {
	sentinel := errors.New("monitor unavailable")
	targets, window := sampleTargetsAndWindow()

	got, err := (&fakePlatformMetrics{err: sentinel}).DiskMetrics(context.Background(), targets, window)
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sentinel", err)
	}
	if len(got) != 0 {
		t.Fatalf("on error returned %d metrics, want 0 (no partial-but-nil-error)", len(got))
	}
}

// TestPlatformMetrics_DropsNoDataTarget pins the split contract: a no-data target is
// DROPPED (shorter result set), not turned into an error and not fabricated as P95=0 —
// and the shared contract still holds for the surviving results.
func TestPlatformMetrics_DropsNoDataTarget(t *testing.T) {
	targets, window := sampleTargetsAndWindow()
	impl := &fakePlatformMetrics{dropDiskIDs: map[string]bool{targets[0].DiskResourceID: true}}

	got, err := impl.DiskMetrics(context.Background(), targets, window)
	if err != nil {
		t.Fatalf("no-data drop must not error: %v", err)
	}
	if len(got) != len(targets)-1 {
		t.Fatalf("got %d metrics, want %d (one target dropped for no data)", len(got), len(targets)-1)
	}
	for _, m := range got {
		if m.ResourceID == targets[0].DiskResourceID {
			t.Fatalf("dropped target %q must not appear in results", targets[0].DiskResourceID)
		}
	}
	// The relaxed contract must still pass (fewer results than targets is allowed).
	porttest.AssertPlatformMetricsContract(t, impl, targets, window)
}

// fakePlatformMetrics must satisfy the port interface.
var _ port.PlatformMetrics = (*fakePlatformMetrics)(nil)
