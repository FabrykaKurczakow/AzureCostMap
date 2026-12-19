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

// findOrder returns the built order with the given id, or fails the test.
func findOrder(t *testing.T, orders []model.ReservationOrder, id string) model.ReservationOrder {
	t.Helper()
	for _, o := range orders {
		if o.OrderID == id {
			return o
		}
	}
	t.Fatalf("order %q not built; got %d orders", id, len(orders))
	return model.ReservationOrder{}
}

func TestBuildReservationOrders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		usages     []model.ReservationUsage
		pOrder     map[string]float64
		subByOrder map[string]string
		wantOrder  string
		wantSub    string
		wantWarn   bool
	}{
		{
			// (a) Core regression lock: usage row's sub is empty (billing-account
			// scoped order), but the Purchase-row map supplies the home sub. The
			// built order must take the map's sub, never the blank usage sub.
			name:       "empty usage sub, map supplies home sub",
			usages:     []model.ReservationUsage{{OrderID: "ord1", SubscriptionID: "", SKU: "Standard_D2s_v3"}},
			pOrder:     map[string]float64{"ord1": 100},
			subByOrder: map[string]string{"ord1": "contoso-prod"},
			wantOrder:  "ord1",
			wantSub:    "contoso-prod",
			wantWarn:   false,
		},
		{
			// (b) Purchase-only order (no usage row): sub comes from the map.
			name:       "purchase-only order takes sub from map",
			usages:     nil,
			pOrder:     map[string]float64{"ord2": 50},
			subByOrder: map[string]string{"ord2": "ops"},
			wantOrder:  "ord2",
			wantSub:    "ops",
			wantWarn:   false,
		},
		{
			// (c) Purchase-row sub WINS over a different, non-empty usage sub.
			name:       "purchase-row sub wins over usage sub",
			usages:     []model.ReservationUsage{{OrderID: "ord3", SubscriptionID: "usagesub", SKU: "x"}},
			pOrder:     map[string]float64{"ord3": 10},
			subByOrder: map[string]string{"ord3": "dev"},
			wantOrder:  "ord3",
			wantSub:    "dev",
			wantWarn:   false,
		},
		{
			// (d) No purchase amount (order absent from pOrder) and no sub anywhere:
			// legit no-owner case. Sub stays empty and NO warning is emitted.
			name:       "zero purchase, no sub, no warning",
			usages:     []model.ReservationUsage{{OrderID: "ord4", SubscriptionID: "", SKU: "x"}},
			pOrder:     map[string]float64{},
			subByOrder: map[string]string{},
			wantOrder:  "ord4",
			wantSub:    "",
			wantWarn:   false,
		},
		{
			// Fail-loud: purchase amount present but no sub resolvable anywhere. The
			// owner WOULD link directly under the :Tenant, so a Warn is emitted; sub stays empty.
			name:       "purchase but no resolvable sub warns",
			usages:     []model.ReservationUsage{{OrderID: "ord5", SubscriptionID: "", SKU: "x"}},
			pOrder:     map[string]float64{"ord5": 42},
			subByOrder: map[string]string{},
			wantOrder:  "ord5",
			wantSub:    "",
			wantWarn:   true,
		},
	}

	const misplaceMsg = "no resolvable home subscription"

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			logger := zerolog.New(&buf)

			orders := buildReservationOrders(tt.usages, tt.pOrder, tt.subByOrder, logger)

			got := findOrder(t, orders, tt.wantOrder)
			if got.SubscriptionID != tt.wantSub {
				t.Errorf("subscription = %q, want %q", got.SubscriptionID, tt.wantSub)
			}

			warned := strings.Contains(buf.String(), misplaceMsg)
			if warned != tt.wantWarn {
				t.Errorf("mis-place warn emitted = %v, want %v; log: %s", warned, tt.wantWarn, buf.String())
			}
		})
	}
}

// TestAmortization_RefundNetting runs the pure amortization chain (P_order → orders →
// Amortize → conservation gates) on a refund-in-month shape: order A carries a
// Purchase 260.70 EUR and a Refund −64.85 EUR in the same month, 68.2% utilized, with
// several weighted consumers. The refund must be spread like the purchase.
func TestAmortization_RefundNetting(t *testing.T) {
	t.Parallel()

	const (
		orderA = "00000000-0000-0000-0000-0000000000a1"
		orderB = "orderb"
		vmX    = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/x"
		vmY    = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/y"
		vmZ    = "/subscriptions/s2/resourcegroups/rg/providers/microsoft.compute/virtualmachines/z"
	)
	// Mixed-case id, as Cost Management can return it.
	idA := "/providers/Microsoft.Capacity/reservationOrders/" + orderA
	idB := "/providers/microsoft.capacity/reservationorders/" + orderB
	usages := []model.ReservationUsage{
		{OrderID: orderA, SKU: "Standard_B2ats_v2", AvgUtilizationPercentage: 68.2, Weights: map[string]float64{vmX: 3, vmY: 1}},
		{OrderID: orderB, SKU: "Standard_D2s_v5", AvgUtilizationPercentage: 100, Weights: map[string]float64{vmZ: 1}},
	}
	inventory := map[string]struct{}{vmX: {}, vmY: {}, vmZ: {}}

	tests := []struct {
		name     string
		rows     []model.CostRow
		wantNetA float64
	}{
		{
			name: "refund netted into order with consumers",
			rows: []model.CostRow{
				{ResourceID: idA, SubscriptionID: "home", ChargeType: "Purchase", Amount: 260.70},
				{ResourceID: idA, SubscriptionID: "home", ChargeType: "Refund", Amount: -64.85},
				{ResourceID: idB, SubscriptionID: "home", ChargeType: "Purchase", Amount: 100},
				{ResourceID: vmX, SubscriptionID: "s1", ChargeType: "Usage", Amount: 7},
			},
			wantNetA: 195.85,
		},
		{
			name: "no refund leaves purchase unchanged",
			rows: []model.CostRow{
				{ResourceID: idA, SubscriptionID: "home", ChargeType: "Purchase", Amount: 260.70},
				{ResourceID: idB, SubscriptionID: "home", ChargeType: "Purchase", Amount: 100},
				{ResourceID: vmX, SubscriptionID: "s1", ChargeType: "Usage", Amount: 7},
			},
			wantNetA: 260.70,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger := zerolog.Nop()

			pOrder, subByOrder := purchaseByOrder(tt.rows)
			if math.Abs(pOrder[orderA]-tt.wantNetA) > 1e-9 || pOrder[orderB] != 100 || len(pOrder) != 2 {
				t.Fatalf("pOrder = %v, want %s=%.2f %s=100", pOrder, orderA, tt.wantNetA, orderB)
			}

			result := model.Amortize(buildReservationOrders(usages, pOrder, subByOrder, logger), "2026-11", inventory, "EUR", 2)
			if err := reconcilePerOrder(result.PerOrder, "EUR", logger); err != nil {
				t.Fatalf("per-order conservation: %v", err)
			}
			if err := reconcileAmortizationSplit(result, pOrder, "EUR", logger); err != nil {
				t.Fatalf("split conservation: %v", err)
			}

			used := tt.wantNetA * 0.682
			want := map[string]float64{vmX: used * 3 / 4, vmY: used / 4, vmZ: 100}
			for _, l := range result.Lines {
				if math.Abs(l.Amount-want[l.ResourceID]) > 1e-9 {
					t.Errorf("consumer %s = %.6f, want %.6f", l.ResourceID, l.Amount, want[l.ResourceID])
				}
			}
			if len(result.Lines) != len(want) {
				t.Errorf("consumer lines = %d, want %d", len(result.Lines), len(want))
			}
			if len(result.WasteLines) != 1 || math.Abs(result.WasteLines[0].Amount-tt.wantNetA*(1-0.682)) > 1e-9 {
				t.Errorf("waste lines = %+v, want one of %.6f", result.WasteLines, tt.wantNetA*(1-0.682))
			}
		})
	}
}

// TestIngestAmortization_NetNegativeOrderFailsLoud locks the guard: a refund with
// no offsetting purchase in the period has no decided allocation rule, so the pass
// must abort before fetching usage or writing (zero SyncService proves no I/O ran).
func TestIngestAmortization_NetNegativeOrderFailsLoud(t *testing.T) {
	t.Parallel()

	rows := []model.CostRow{
		{ResourceID: "/providers/microsoft.capacity/reservationorders/old", SubscriptionID: "home", ChargeType: "Refund", Amount: -64.85},
	}
	_, _, err := (&SyncService{}).ingestAmortization(context.Background(), model.SyncRun{}, rows, time.Time{}, time.Time{}, "2026-11", "EUR", zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "net-negative") {
		t.Fatalf("err = %v, want net-negative order error", err)
	}
}
