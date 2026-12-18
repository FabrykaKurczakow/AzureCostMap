package model

import (
	"testing"
)

// thr builds the two-threshold input with a fixed 5% cache ceiling, so a candidate's
// general over-provisioned threshold varies per test while the ReadOnly cache gate stays
// at the production default.
func thr(iopsPct float64) RightsizeThresholds {
	return RightsizeThresholds{IOPSPct: iopsPct, CacheIOPSPct: 5.0}
}

// v1Sheet mirrors the live westeurope Premium SSD v1 Consumption prices (subset).
func v1Sheet() PremiumV1PriceSheet {
	return PremiumV1PriceSheet{
		Region: "westeurope",
		MonthlyUSD: map[string]float64{
			"P30 LRS": 148.68, "P20 LRS": 80.54, "P15 LRS": 41.811428, "P10 LRS": 21.68,
			"P6 LRS": 11.2272, "P4 LRS": 5.8072,
		},
	}
}

// TestEffectiveDiskTier covers the size→tier derivation and the explicit-tier pass-through.
// Boundaries anchored to the P-tier ladder: P20=512 GiB, P30=1024 GiB, P80=32767 GiB.
func TestEffectiveDiskTier(t *testing.T) {
	tests := []struct {
		name        string
		sizeGiB     int64
		rawTier     string
		wantName    string
		wantDerived bool
		wantOK      bool
	}{
		{"just under P20 derives P20", 511, "", "P20", true, true},
		{"exactly P20 capacity derives P20", 512, "", "P20", true, true},
		{"just over P20 derives P30", 513, "", "P30", true, true},
		{"exactly P80 capacity derives P80", 32767, "", "P80", true, true},
		{"over P80 does not cover", 40000, "", "", false, false},
		{"zero size is unknown", 0, "", "", false, false},
		{"negative size is unknown", -1, "", "", false, false},
		{"explicit tier passes through", 512, "P40", "P40", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, derived, ok := EffectiveDiskTier(tt.sizeGiB, tt.rawTier)
			if name != tt.wantName || derived != tt.wantDerived || ok != tt.wantOK {
				t.Errorf("EffectiveDiskTier(%d, %q) = (%q, %v, %v), want (%q, %v, %v)",
					tt.sizeGiB, tt.rawTier, name, derived, ok, tt.wantName, tt.wantDerived, tt.wantOK)
			}
		})
	}
}
