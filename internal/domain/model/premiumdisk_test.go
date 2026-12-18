package model

import (
	"errors"
	"testing"
)

// realV2Rates mirrors the live westeurope Premium SSD v2 USD rates captured in
// testdata/retail/premium_ssd_v2_westeurope_usd.json, so the expected micros below
// are anchored to real prices.
func realV2Rates() PremiumV2Rates {
	return PremiumV2Rates{
		Region:                   "westeurope",
		CapacityUSDPerGiBHour:    0.00013,
		IOPSUSDPerHour:           0.000008,
		ThroughputUSDPerMBpsHour: 0.000065,
		FreeIOPS:                 PremiumV2BaselineIOPS,
		FreeMBps:                 PremiumV2BaselineMBps,
	}
}

func TestPremiumV2MonthlyCostUSD(t *testing.T) {
	r := realV2Rates()

	tests := []struct {
		name       string
		capacity   float64
		iops       float64
		mbps       float64
		wantMicros int64
	}{
		{
			// Baseline disk: 3000 IOPS / 125 MB/s are free, so ONLY capacity is charged.
			// 0.00013 · 1024 · 730 = 97.1776 USD.
			name: "baseline disk charges capacity only", capacity: 1024, iops: 3000, mbps: 125,
			wantMicros: 97_177_600,
		},
		{
			// Below baseline clamps to 0 chargeable IOPS/MBps (still capacity only).
			name: "below baseline clamps to capacity only", capacity: 1024, iops: 100, mbps: 50,
			wantMicros: 97_177_600,
		},
		{
			// Just above baseline: 1 chargeable IOPS + 1 chargeable MB/s.
			// cap 97.1776 + iops(1·0.000008·730=0.00584) + tput(1·0.000065·730=0.04745) = 97.23089.
			name: "one unit above each baseline", capacity: 1024, iops: 3001, mbps: 126,
			wantMicros: 97_230_890,
		},
		{
			// Real over-provisioned shape: 1024 GiB, 5000 IOPS, 200 MB/s.
			// cap 97.1776 + iops(2000·0.000008·730=11.68) + tput(75·0.000065·730=3.55875) = 112.41635.
			name: "over-provisioned 5000 iops 200 mbps", capacity: 1024, iops: 5000, mbps: 200,
			wantMicros: 112_416_350,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.MonthlyCostUSD(tc.capacity, tc.iops, tc.mbps)
			if err != nil {
				t.Fatalf("MonthlyCostUSD: %v", err)
			}
			if got.Currency() != USD {
				t.Fatalf("currency = %q, want USD", got.Currency())
			}
			if got.Micros() != tc.wantMicros {
				t.Fatalf("micros = %d (%.6f USD), want %d", got.Micros(), got.Amount(), tc.wantMicros)
			}
		})
	}
}

// TestPremiumV2MonthlyCostUSD_BaselineEqualsCapacityComponent proves the free
// baseline truly zeroes the IOPS/throughput charge: a baseline disk costs EXACTLY
// its capacity component and nothing more.
func TestPremiumV2MonthlyCostUSD_BaselineEqualsCapacityComponent(t *testing.T) {
	r := realV2Rates()
	const gib = 512.0
	full, err := r.MonthlyCostUSD(gib, PremiumV2BaselineIOPS, PremiumV2BaselineMBps)
	if err != nil {
		t.Fatalf("MonthlyCostUSD: %v", err)
	}
	capacityOnly := NewMoney(r.CapacityUSDPerGiBHour*gib*HoursPerMonth, USD)
	if full.Micros() != capacityOnly.Micros() {
		t.Fatalf("baseline disk = %d micros, want capacity-only %d", full.Micros(), capacityOnly.Micros())
	}
}

func TestPremiumV1PriceSheet_TierMonthlyCostUSD(t *testing.T) {
	sheet := PremiumV1PriceSheet{
		Region: "westeurope",
		MonthlyUSD: map[string]float64{
			"P30 LRS": 148.68, // Consumption price; the Reservation row (1695.0) must never land here.
			"P20 LRS": 80.54,
		},
	}

	t.Run("present tier returns USD monthly price", func(t *testing.T) {
		got, err := sheet.TierMonthlyCostUSD("P30 LRS")
		if err != nil {
			t.Fatalf("TierMonthlyCostUSD: %v", err)
		}
		if got.Currency() != USD || got.Micros() != 148_680_000 {
			t.Fatalf("P30 LRS = %d micros %q, want 148680000 USD", got.Micros(), got.Currency())
		}
	})

	t.Run("missing tier fails loud", func(t *testing.T) {
		_, err := sheet.TierMonthlyCostUSD("P99 LRS")
		if !errors.Is(err, ErrPriceTierNotFound) {
			t.Fatalf("err = %v, want ErrPriceTierNotFound", err)
		}
	})
}
