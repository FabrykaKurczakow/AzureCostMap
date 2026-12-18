package model

import (
	"testing"
	"time"
)

func TestSettleHorizon_Settled(t *testing.T) {
	t.Parallel()

	// Fixed deterministic clock so the guard never reads the wall clock.
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	const horizonDays = 3
	horizon := SettleHorizon(horizonDays)

	// cutoff = now - 3*24h = 2026-06-12 12:00:00 UTC.
	cutoff := now.Add(-time.Duration(horizonDays * float64(24*time.Hour)))

	tests := []struct {
		name string
		to   time.Time
		want bool
	}{
		{
			name: "window ending well before the cutoff is settled",
			to:   cutoff.Add(-48 * time.Hour),
			want: true,
		},
		{
			name: "window ending exactly at the cutoff is settled (boundary inclusive)",
			to:   cutoff,
			want: true,
		},
		{
			name: "window ending one second inside the lag is unsettled",
			to:   cutoff.Add(1 * time.Second),
			want: false,
		},
		{
			// A same-day window (to ~= now) would otherwise yield a
			// false 0% finding; the guard rejects it as unsettled.
			name: "same-day window is unsettled so the false 0% finding is suppressed",
			to:   now,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := horizon.Settled(now, tt.to); got != tt.want {
				t.Errorf("Settled(now, %v) = %v, want %v", tt.to, got, tt.want)
			}
		})
	}
}

// TestSettleHorizon_Settled_FractionalHorizon locks the fractional-day behaviour
// the SettleHorizon doc advertises (2.5 days == 60 hours) and that
// RecommendationsConfig.SettleHorizonDays (a float64 validated only > 0) allows.
func TestSettleHorizon_Settled_FractionalHorizon(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	horizon := SettleHorizon(2.5) // 2.5 days == 60 hours

	// cutoff = now - 60h = 2026-06-13 00:00:00 UTC.
	cutoff := now.Add(-60 * time.Hour)

	tests := []struct {
		name string
		to   time.Time
		want bool
	}{
		{
			name: "window ending exactly 60h before now is settled (boundary inclusive)",
			to:   cutoff,
			want: true,
		},
		{
			name: "window one second inside the 60h lag is unsettled",
			to:   cutoff.Add(1 * time.Second),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := horizon.Settled(now, tt.to); got != tt.want {
				t.Errorf("Settled(now, %v) = %v, want %v", tt.to, got, tt.want)
			}
		})
	}
}
