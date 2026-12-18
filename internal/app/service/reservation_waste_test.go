package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// testRun is a fixed SyncRun for the reservation-waste tests.
func testRun() model.SyncRun {
	return model.SyncRun{ID: "run1", Timestamp: time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)}
}

func TestReservationWasteService_Build(t *testing.T) {
	t.Parallel()

	t.Run("mixed-waste orders emit one finding per wasteful order", func(t *testing.T) {
		t.Parallel()
		svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
		perOrder := []model.OrderConservation{
			{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 100, Used: 60, Waste: 40, Util: 0.6},
			{OrderID: "ordB", SubscriptionID: "s1", SKU: "skuB", Purchase: 50, Used: 50, Waste: 0, Util: 1.0},
			{OrderID: "ordC", SubscriptionID: "s2", SKU: "skuC", Purchase: 80, Used: 0, Waste: 80, Util: 0.0},
		}

		recs, _, err := svc.Build(context.Background(), testRun(), "2026-05", perOrder)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		// ordB has zero waste ⇒ no finding. ordA and ordC each emit one.
		if len(recs) != 2 {
			t.Fatalf("got %d recs, want 2 (ordB has zero waste)", len(recs))
		}
		// Sorted by order id: ordA then ordC.
		if recs[0].Savings != 40 || recs[1].Savings != 80 {
			t.Errorf("savings = %v / %v, want 40 / 80", recs[0].Savings, recs[1].Savings)
		}
		for _, r := range recs {
			if r.Kind != model.KindReservationWaste {
				t.Errorf("kind = %q, want %q", r.Kind, model.KindReservationWaste)
			}
			if r.Source != model.SourceGraph {
				t.Errorf("source = %q, want %q", r.Source, model.SourceGraph)
			}
			if r.Currency != "EUR" {
				t.Errorf("currency = %q, want EUR", r.Currency)
			}
			if r.AsOfRun != "run1" {
				t.Errorf("as_of_run = %q, want run1", r.AsOfRun)
			}
		}
	})

	t.Run("fully-utilized order emits nothing", func(t *testing.T) {
		t.Parallel()
		svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
		perOrder := []model.OrderConservation{
			{OrderID: "ordFull", SubscriptionID: "s1", SKU: "skuFull", Purchase: 100, Used: 100, Waste: 0, Util: 1.0},
		}

		recs, _, err := svc.Build(context.Background(), testRun(), "2026-05", perOrder)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if len(recs) != 0 {
			t.Fatalf("got %d recs, want 0 (no waste)", len(recs))
		}
	})

	t.Run("positive-waste order with empty home subscription fails loud", func(t *testing.T) {
		t.Parallel()
		svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
		perOrder := []model.OrderConservation{
			{OrderID: "ordOrphan", SubscriptionID: "", SKU: "skuX", Purchase: 100, Waste: 40, Util: 0.6},
		}

		_, _, err := svc.Build(context.Background(), testRun(), "2026-05", perOrder)
		if err == nil {
			t.Fatal("expected an error for a positive-waste order with no home subscription, got nil")
		}
	})

	// Conservation/collision regression: two
	// orders sharing every composed field EXCEPT the unique order-id discriminator
	// must produce TWO DISTINCT keys, and Σ savings must be preserved (no
	// last-write-wins collapse on the sha1(kind|target) MERGE key).
	t.Run("two same-sub distinct-order findings keep distinct keys and conserve Σ", func(t *testing.T) {
		t.Parallel()
		svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
		perOrder := []model.OrderConservation{
			{OrderID: "1111aaaa-0000-0000-0000-000000000000", SubscriptionID: "subshared", SKU: "skuSame", Purchase: 100, Waste: 40, Util: 0.6},
			{OrderID: "2222bbbb-0000-0000-0000-000000000000", SubscriptionID: "subshared", SKU: "skuSame", Purchase: 100, Waste: 25, Util: 0.75},
		}

		recs, _, err := svc.Build(context.Background(), testRun(), "2026-05", perOrder)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if len(recs) != 2 {
			t.Fatalf("got %d recs, want 2", len(recs))
		}
		if recs[0].Key == recs[1].Key {
			t.Fatalf("two distinct orders collided on the same key %q — amount would last-write-wins", recs[0].Key)
		}
		if recs[0].TargetResourceID == recs[1].TargetResourceID {
			t.Fatalf("two distinct orders produced the same target %q", recs[0].TargetResourceID)
		}
		gotSum := recs[0].Savings + recs[1].Savings
		if gotSum != 65 {
			t.Errorf("Σ savings = %v, want 65 (40 + 25 preserved)", gotSum)
		}
	})

	// Design decision 10: lookback is stored on the finding but is not identity, so the
	// same order priced over two different months MERGEs onto one node.
	t.Run("lookback is stored and does not change the key", func(t *testing.T) {
		t.Parallel()
		svc := NewReservationWasteService("EUR", 95, zerolog.Nop())
		perOrder := []model.OrderConservation{
			{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 100, Waste: 40, Util: 0.6},
		}

		oct, _, err := svc.Build(context.Background(), testRun(), "2026-10", perOrder)
		if err != nil {
			t.Fatalf("Build 2026-10: %v", err)
		}
		nov, _, err := svc.Build(context.Background(), testRun(), "2026-11", perOrder)
		if err != nil {
			t.Fatalf("Build 2026-11: %v", err)
		}
		if len(oct) != 1 || len(nov) != 1 {
			t.Fatalf("got %d / %d recs, want 1 / 1", len(oct), len(nov))
		}
		if oct[0].Lookback != "2026-10" || nov[0].Lookback != "2026-11" {
			t.Errorf("lookback = %q / %q, want 2026-10 / 2026-11", oct[0].Lookback, nov[0].Lookback)
		}
		// Hand-computed: sha1("reservation-waste|/subscriptions/s1/providers/AzureCostMap.Derived/reservationWaste/orda").
		const wantKey = "7194e8b7d44957cc91da985d7b3078abfbbb51d9"
		if oct[0].Key != wantKey || nov[0].Key != wantKey {
			t.Errorf("keys = %q / %q, want %q for both (lookback is not identity)", oct[0].Key, nov[0].Key, wantKey)
		}
	})
}

// TestReservationWasteService_LowUseEqualAtEveryWholePercent: Util arrives as Azure's
// percentage / 100 (ReservationOrder.Utilization); a threshold equal to that percentage
// must never flag low use, whatever the float round trip does.
func TestReservationWasteService_LowUseEqualAtEveryWholePercent(t *testing.T) {
	t.Parallel()
	for i := range 101 {
		p := float64(i)
		util := model.ReservationOrder{AvgUtilizationPercentage: p}.Utilization()
		recs, _, err := NewReservationWasteService("EUR", p, zerolog.Nop()).Build(context.Background(), testRun(), "2026-05",
			[]model.OrderConservation{{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 100, Waste: 1, Util: util}})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		var detail struct {
			LowUse bool `json:"low_use"`
		}
		if err := json.Unmarshal([]byte(recs[0].DetailJSON), &detail); err != nil {
			t.Fatalf("unmarshal detail: %v", err)
		}
		if detail.LowUse {
			t.Errorf("utilisation %v%% with threshold %v: low_use = true, want false (equal is not low use)", p, p)
		}
	}
}

// TestReservationWasteService_LowUse: detail low_use is util_pct <
// threshold; equal is not low use. Utilisations and thresholds are binary-exact so the
// boundary tests the comparison, not float rounding.
func TestReservationWasteService_LowUse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		util      float64
		threshold float64
		want      bool
	}{
		{"below", 0.5, 75, true},
		{"equal is not low use", 0.75, 75, false},
		{"above", 0.875, 75, false},
		{"half at 50 is not low use", 0.5, 50, false},
		{"zero threshold flags nothing", 0, 0, false},
		{"100 threshold flags any waste", 0.875, 100, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			svc := NewReservationWasteService("EUR", tt.threshold, zerolog.Nop())
			recs, _, err := svc.Build(context.Background(), testRun(), "2026-05", []model.OrderConservation{
				{OrderID: "ordA", SubscriptionID: "s1", SKU: "skuA", Purchase: 100, Waste: 10, Util: tt.util},
			})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if len(recs) != 1 {
				t.Fatalf("got %d recs, want 1", len(recs))
			}
			var detail struct {
				UtilPct float64 `json:"util_pct"`
				LowUse  *bool   `json:"low_use"`
			}
			if err := json.Unmarshal([]byte(recs[0].DetailJSON), &detail); err != nil {
				t.Fatalf("unmarshal detail: %v", err)
			}
			if detail.LowUse == nil {
				t.Fatalf("detail %s has no low_use", recs[0].DetailJSON)
			}
			if *detail.LowUse != tt.want {
				t.Errorf("low_use = %v at util_pct %v / threshold %v, want %v", *detail.LowUse, detail.UtilPct, tt.threshold, tt.want)
			}
		})
	}
}
