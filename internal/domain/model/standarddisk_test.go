package model

import (
	"errors"
	"testing"
)

func TestStandardDiskPriceSheet_TierMonthlyCostUSD(t *testing.T) {
	t.Parallel()
	sheet := StandardDiskPriceSheet{
		Region:     "westeurope",
		MonthlyUSD: map[string]float64{"E10 LRS": 9.6, "E10 ZRS": 14.4, "S4 LRS": 0},
	}
	tests := []struct {
		name     string
		tier     string
		want     float64
		wantErr  bool
		sentinel error
	}{
		{name: "present tier", tier: "E10 LRS", want: 9.6},
		{name: "present ZRS tier", tier: "E10 ZRS", want: 14.4},
		{name: "missing tier", tier: "E20 LRS", wantErr: true, sentinel: ErrStandardTierNotFound},
		{name: "missing ZRS tier", tier: "S4 ZRS", wantErr: true, sentinel: ErrStandardTierNotFound},
		{name: "non-positive price", tier: "S4 LRS", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := sheet.TierMonthlyCostUSD(tt.tier)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("got %v, want error", got)
				}
				if tt.sentinel != nil && !errors.Is(err, tt.sentinel) {
					t.Fatalf("err = %v, want %v", err, tt.sentinel)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Amount() != tt.want || got.Currency() != USD {
				t.Errorf("got %v %v, want %v USD", got.Amount(), got.Currency(), tt.want)
			}
		})
	}
}

func TestStandardDiskTierTables_CompleteAscendingAndSizeMatched(t *testing.T) {
	t.Parallel()
	if len(StandardSSDTiers) != 14 || len(StandardHDDTiers) != 11 {
		t.Fatalf("tiers = %d SSD / %d HDD, want 14 / 11", len(StandardSSDTiers), len(StandardHDDTiers))
	}
	ssdSize := map[string]int{}
	for i, tier := range StandardSSDTiers {
		ssdSize[tier.Name[1:]] = tier.SizeGiB
		if i > 0 && tier.SizeGiB <= StandardSSDTiers[i-1].SizeGiB {
			t.Errorf("%s not larger than %s", tier.Name, StandardSSDTiers[i-1].Name)
		}
	}
	// S tiers match their E namesakes in size.
	for _, tier := range StandardHDDTiers {
		if want := ssdSize[tier.Name[1:]]; tier.SizeGiB != want {
			t.Errorf("%s = %d GiB, want %d (E namesake)", tier.Name, tier.SizeGiB, want)
		}
		if tier.ZRSHourlyTxCap != 0 {
			t.Errorf("%s has a ZRS cap; Standard HDD has no ZRS disk", tier.Name)
		}
	}
	// Every SSD tier has a ZRS cap above its LRS cap.
	for _, tier := range StandardSSDTiers {
		if tier.ZRSHourlyTxCap <= tier.HourlyTxCap {
			t.Errorf("%s ZRS cap %v not above the LRS cap %v", tier.Name, tier.ZRSHourlyTxCap, tier.HourlyTxCap)
		}
	}
}
