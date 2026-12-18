package porttest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// brokenMetrics violates the contract: it returns IOPSP99 < IOPSP95, a negative
// BWP95, the wrong window label, and an extra unrequested result. It exists only to
// prove CheckPlatformMetricsContract actually fires on a non-conforming impl — a
// contract testkit that never sees a violator has no teeth.
type brokenMetrics struct{}

func (brokenMetrics) DiskMetrics(_ context.Context, targets []port.DiskMetricTarget, _ port.MetricWindow) ([]model.DiskMetric, error) {
	out := make([]model.DiskMetric, 0, len(targets)+1)
	for _, tg := range targets {
		out = append(out, model.DiskMetric{
			ResourceID: tg.DiskResourceID,
			LUN:        tg.LUN,
			Window:     "WRONG", // not the requested label
			IOPSP95:    200,
			IOPSP99:    100, // < P95: ordering violation
			BWP95:      -1,  // negative measurement
			TargetIOPS: 5000,
		})
	}
	// An extra result matching no target.
	out = append(out, model.DiskMetric{ResourceID: "/ghost", LUN: 9, Window: "WRONG", IOPSP95: 1, IOPSP99: 2})
	return out, nil
}

func TestCheckPlatformMetricsContract_CatchesViolations(t *testing.T) {
	targets := []port.DiskMetricTarget{
		{VMResourceID: "vm1", LUN: 0, DiskResourceID: "diskA"},
	}
	window := port.MetricWindow{From: time.Unix(0, 0), To: time.Unix(1_209_600, 0), Label: "P14D"}

	violations := CheckPlatformMetricsContract(brokenMetrics{}, targets, window)
	if len(violations) == 0 {
		t.Fatal("CheckPlatformMetricsContract returned no violations for a clearly broken impl — the testkit has no teeth")
	}
	// Spot-check that the ordering and window violations are among those caught.
	var sawOrdering, sawWindow bool
	for _, v := range violations {
		msg := v.Error()
		if strings.Contains(msg, "percentile ordering violated") {
			sawOrdering = true
		}
		if strings.Contains(msg, `window = "WRONG"`) {
			sawWindow = true
		}
	}
	if !sawOrdering || !sawWindow {
		t.Fatalf("expected ordering+window violations to be reported; got %v", violations)
	}
}
