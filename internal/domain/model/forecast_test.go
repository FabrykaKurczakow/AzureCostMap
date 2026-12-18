package model

import (
	"math"
	"testing"
	"time"
)

func TestLastCompleteUsageDay(t *testing.T) {
	t.Parallel()

	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return dec.AddDate(0, 0, d-1) }
	usage := func(d int, amount float64) DailyCost {
		return DailyCost{Date: day(d), ChargeType: ChargeTypeUsage, Amount: amount}
	}

	tests := []struct {
		name         string
		daily        []DailyCost
		now          time.Time
		wantN        int
		wantThroughN float64
		wantMTD      float64
	}{
		{
			name: "latest usage day is partial; summed across subscriptions; purchases ignored",
			daily: []DailyCost{
				usage(1, 150), usage(1, 37.40), usage(2, 187.40), usage(3, 187.40), usage(4, 187.40),
				usage(5, 52.15), // partial day 5
				{Date: day(2), ChargeType: "Purchase", Amount: 612.30},
			},
			now:          time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
			wantN:        4,
			wantThroughN: 749.60,
			wantMTD:      801.75,
		},
		{
			name:         "N is capped below the sync day even if the API shows later days",
			daily:        []DailyCost{usage(1, 10), usage(2, 10), usage(3, 10)},
			now:          time.Date(2026, 12, 2, 0, 30, 0, 0, time.UTC),
			wantN:        1,
			wantThroughN: 10,
			wantMTD:      30,
		},
		{
			name:    "sync on day 1: no complete day",
			daily:   []DailyCost{usage(1, 10)},
			now:     time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
			wantN:   0,
			wantMTD: 10,
		},
		{
			name:  "no usage at all",
			daily: []DailyCost{{Date: day(1), ChargeType: "Purchase", Amount: 5}},
			now:   time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
			wantN: 0,
		},
		{
			name:         "rows outside the month are ignored",
			daily:        []DailyCost{usage(1, 10), usage(2, 10), {Date: dec.AddDate(0, 0, -1), ChargeType: ChargeTypeUsage, Amount: 99}},
			now:          time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
			wantN:        1,
			wantThroughN: 10,
			wantMTD:      20,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n, throughN, mtd := LastCompleteUsageDay(tt.daily, dec, tt.now)
			if n != tt.wantN || math.Abs(throughN-tt.wantThroughN) > 0.005 || math.Abs(mtd-tt.wantMTD) > 0.005 {
				t.Fatalf("got (n=%d, throughN=%.2f, mtd=%.2f), want (%d, %.2f, %.2f)", n, throughN, mtd, tt.wantN, tt.wantThroughN, tt.wantMTD)
			}
		})
	}
}
