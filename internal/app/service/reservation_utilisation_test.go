package service

import (
	"bytes"
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestWriteReservationUtilisation_SkippedOrdersLoggedAndPeriodStillReplaced: an
// order with no positive net purchase is logged by id, and a month whose orders are
// all skipped still calls the writer with no rows so stale nodes for it are swept.
func TestWriteReservationUtilisation_SkippedOrdersLoggedAndPeriodStillReplaced(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	st := &fakeStore{}
	svc := &SyncService{utilisation: st}
	run := model.SyncRun{ID: "r", Timestamp: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	perOrder := []model.OrderConservation{{OrderID: "ORD-ZERO", Purchase: 0}}

	if err := svc.writeReservationUtilisation(context.Background(), run, "2026-11", perOrder, nil, "EUR", zerolog.New(&buf)); err != nil {
		t.Fatalf("writeReservationUtilisation: %v", err)
	}
	if len(st.utilisationPeriods) != 1 || st.utilisationPeriods[0] != "2026-11" || len(st.utilisationRows) != 0 {
		t.Fatalf("writer periods = %v rows = %d, want one empty replace of 2026-11", st.utilisationPeriods, len(st.utilisationRows))
	}
	if logged := buf.String(); !strings.Contains(logged, "ord-zero") || !strings.Contains(logged, `"skipped":1`) {
		t.Fatalf("skip log missing order id or count; log = %s", logged)
	}
}

func TestMonthComplete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		month string
		now   time.Time
		want  bool
	}{
		{"first instant of next month", "2026-11", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), true},
		{"last second of the month", "2026-11", time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), false},
		{"earlier month", "2026-10", time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), true},
		{"future month", "2026-12", time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), false},
		{"local midnight is still the old UTC month", "2026-11", time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("CET", 3600)), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := monthComplete(tt.month, tt.now)
			if err != nil {
				t.Fatalf("monthComplete(%s, %v): %v", tt.month, tt.now, err)
			}
			if got != tt.want {
				t.Errorf("monthComplete(%s, %v) = %v, want %v", tt.month, tt.now, got, tt.want)
			}
		})
	}

	if _, err := monthComplete("2026-13", time.Now()); err == nil {
		t.Error("monthComplete(2026-13): want error, got nil")
	}
}

// TestWriteReservationUtilisation_CompleteMonthOnly runs the amortization chain on a
// refund-netted order and checks the write happens for a complete month (pinned clock)
// and not one second earlier.
func TestWriteReservationUtilisation_CompleteMonthOnly(t *testing.T) {
	t.Parallel()

	const order = "00000000-0000-0000-0000-0000000000a1"
	purchaseID := "/providers/Microsoft.Capacity/reservationOrders/" + order
	rows := []model.CostRow{
		{ResourceID: purchaseID, SubscriptionID: "home", ChargeType: "Purchase", Amount: 260.70},
		{ResourceID: purchaseID, SubscriptionID: "home", ChargeType: "Refund", Amount: -64.85},
	}
	usages := []model.ReservationUsage{{OrderID: order, SKU: "Standard_B2ats_v2", AvgUtilizationPercentage: 68.2,
		Weights: map[string]float64{"vm": 1}, ProvisioningState: "Succeeded", ExpiryDate: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}}
	pOrder, subByOrder := purchaseByOrder(rows)
	perOrder := model.Amortize(buildReservationOrders(usages, pOrder, subByOrder, zerolog.Nop()), "2026-11", map[string]struct{}{}, "EUR", 2).PerOrder

	tests := []struct {
		name     string
		now      time.Time
		wantRows int
	}{
		{"complete month writes", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 1},
		{"in-progress month writes nothing", time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{}
			svc := &SyncService{utilisation: st}
			run := model.SyncRun{ID: "r", Timestamp: tt.now}
			if err := svc.writeReservationUtilisation(context.Background(), run, "2026-11", perOrder, usages, "EUR", zerolog.Nop()); err != nil {
				t.Fatalf("writeReservationUtilisation: %v", err)
			}
			if len(st.utilisationRows) != tt.wantRows {
				t.Fatalf("rows written = %d, want %d", len(st.utilisationRows), tt.wantRows)
			}
			if tt.wantRows == 0 {
				if len(st.utilisationPeriods) != 0 {
					t.Fatalf("writer called for %v on an in-progress month", st.utilisationPeriods)
				}
				return
			}
			if len(st.utilisationPeriods) != 1 || st.utilisationPeriods[0] != "2026-11" {
				t.Fatalf("writer periods = %v, want [2026-11]", st.utilisationPeriods)
			}
			// Hand-computed: net 260.70 − 64.85 = 195.85; used 195.85 × 0.682 = 133.5697.
			r := st.utilisationRows[0]
			if r.Key != order+"|2026-11" || r.ProvisioningState != "Succeeded" || r.ExpiryDate.Format(time.DateOnly) != "2027-03-01" {
				t.Errorf("row identity = %+v", r)
			}
			if math.Abs(r.Purchase-195.85) > 1e-9 || math.Abs(r.Used-133.5697) > 1e-6 ||
				math.Abs(r.Waste-62.2803) > 1e-6 || math.Abs(r.UtilPct-68.2) > 1e-9 {
				t.Errorf("row money = purchase %v used %v waste %v util %v, want 195.85 133.5697 62.2803 68.2",
					r.Purchase, r.Used, r.Waste, r.UtilPct)
			}
		})
	}
}
