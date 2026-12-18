package model

import (
	"time"
)

// SettleHorizon is the T-N settle window expressed in days. It guards FinOps
// recommendation passes against acting on cost/usage data that is too recent to
// have settled: Azure cost figures keep moving for a few days after a period
// ends, so a window that has not aged past the horizon would yield false
// findings (most visibly a spurious 0% utilization on a just-opened window).
//
// The horizon is the only knob the guard needs; the gate itself is a plain
// boolean — a window is either settled or it is not. A recommendation pass must
// refuse to emit a recommendation for an unsettled window.
//
// The day count is measured in HOURS (days x 24h), NOT in calendar days, so the
// horizon is unaffected by DST transitions or month-length: three days is always
// exactly 72 hours regardless of where the window falls. The field is float64
// to match the RecommendationsConfig.SettleHorizonDays config field; fractional
// days are honoured (e.g. 2.5 days == 60 hours).
type SettleHorizon float64

// Settled reports whether a window ending at to is settled relative to the clock
// now. now is injected so the guard is fully deterministic — it never reads the
// wall clock — which lets callers (and tests) pin the reference instant.
//
// The window's start is irrelevant to the gate: only how recently the window
// ENDED matters for settlement, so Settled takes to (the window's end) and
// ignores from. The cutoff is now minus the horizon duration; a window is
// settled iff its end is at or before that cutoff. The cutoff boundary is
// INCLUSIVE — a window ending exactly at the cutoff counts as settled — which is
// why the test is !to.After(cutoff) rather than to.Before(cutoff).
//
// Caller contract: to is compared as an absolute instant, so callers MUST pass
// the window end in UTC (e.g. the to produced by monthWindow, which is 23:59:59
// UTC of the window's last day). Passing a non-UTC or differently-granular to
// shifts the comparison against now and can yield an off-by-up-to-24h answer.
func (h SettleHorizon) Settled(now, to time.Time) bool {
	horizon := time.Duration(float64(h) * float64(24*time.Hour))
	cutoff := now.Add(-horizon)
	return !to.After(cutoff)
}
