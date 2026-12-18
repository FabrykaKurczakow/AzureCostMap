package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeActualCostReader implements ActualCostReader with canned per-subscription
// totals. It mirrors the S2 adapter semantics: the grand total sums only NON-""
// keys (the blank-subscription bucket is excluded from the total but stays in bySub).
// currency is the stored billing currency (EUR when empty); noCurrency means none.
type fakeActualCostReader struct {
	bySub      map[string]float64
	err        error
	currency   model.Currency
	noCurrency bool
}

func (f *fakeActualCostReader) SumActualCostBySubscription(_ context.Context, _ string) (bySub map[string]float64, total float64, err error) {
	if f.err != nil {
		return nil, 0, f.err
	}
	for sub, amount := range f.bySub {
		if sub == "" {
			continue
		}
		total += amount
	}
	return f.bySub, total, nil
}

func (f *fakeActualCostReader) BillingCurrency(_ context.Context) (model.Currency, bool, error) {
	if f.noCurrency {
		return "", false, nil
	}
	if f.currency == "" {
		return "EUR", true, nil
	}
	return f.currency, true, nil
}

// fakeOracle implements OracleData. PerSubTotals and gap come from struct fields;
// Reconcilable sums PerSubTotals; Grand = Reconcilable + gap. currency defaults to EUR.
type fakeOracle struct {
	perSub   map[string]float64
	gap      float64
	currency model.Currency
}

func (o *fakeOracle) Currency() model.Currency {
	if o.currency == "" {
		return "EUR"
	}
	return o.currency
}

func (o *fakeOracle) PerSubTotals() map[string]float64 { return o.perSub }

func (o *fakeOracle) Reconcilable() float64 {
	var sum float64
	for _, amount := range o.perSub {
		sum += amount
	}
	return sum
}

func (o *fakeOracle) Gap() float64 { return o.gap }

func (o *fakeOracle) Grand() float64 { return o.Reconcilable() + o.gap }

func (o *fakeOracle) DisplayName(_ string) string { return "" }

// TestReconcile_PerSubGate exercises the per-subscription gate (S1) and the
// blank-subscription total exclusion (S2). Each subtest asserts only on the
// RETURNED error via strings.Contains.
func TestReconcile_PerSubGate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		graphSub  map[string]float64
		excelSub  map[string]float64
		gap       float64
		wantErr   bool
		wantInErr []string
	}{
		{
			// S1: offsetting per-sub drifts net to zero in the aggregate but each
			// subscription drifts beyond tolerance — the per-sub gate must catch both.
			name:      "OffsettingPerSubDrifts_FailsPerSubGate",
			graphSub:  map[string]float64{"sub-a": 1500, "sub-b": 1000},
			excelSub:  map[string]float64{"sub-a": 1000, "sub-b": 1500},
			gap:       0,
			wantErr:   true,
			wantInErr: []string{"sub-a", "sub-b"},
		},
		{
			// S1/S2: every per-sub line ties exactly — passes both gates.
			name:     "MatchingPerSubTotals_Passes",
			graphSub: map[string]float64{"sub-a": 1000, "sub-b": 1000},
			excelSub: map[string]float64{"sub-a": 1000, "sub-b": 1000},
			gap:      0,
			wantErr:  false,
		},
		{
			// S1: a large M365 gap with all real per-sub lines tied — the gap is never
			// gated, so the reconcile passes.
			name:     "LargeM365Gap_AllRealLinesTie_Passes",
			graphSub: map[string]float64{"sub-a": 1000},
			excelSub: map[string]float64{"sub-a": 1000},
			gap:      5000,
			wantErr:  false,
		},
		{
			// S2/S1: a non-empty graph blank-sub bucket. Real subs match exactly, so the
			// aggregate check ties (the "" bucket is excluded from graphTotal). Only the
			// per-sub gate can fail — the "" line drifts 300 and must surface as its own
			// blank-subscription failing line.
			name:      "NonEmptyBlankSubBucket_FailsAsOwnLine",
			graphSub:  map[string]float64{"sub-a": 1000, "": 300},
			excelSub:  map[string]float64{"sub-a": 1000},
			gap:       0,
			wantErr:   true,
			wantInErr: []string{"blank-subscription"},
		},
		{
			// S1: a single real-sub drift beyond tolerance (aggregate also off) — the
			// gate names the offending subscription.
			name:      "SingleRealSubDrift_FailsNamingSub",
			graphSub:  map[string]float64{"sub-a": 1500},
			excelSub:  map[string]float64{"sub-a": 1000},
			gap:       0,
			wantErr:   true,
			wantInErr: []string{"sub-a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reader := &fakeActualCostReader{bySub: tt.graphSub}
			oracle := &fakeOracle{perSub: tt.excelSub, gap: tt.gap}
			svc := NewReconcileService(reader, zerolog.Nop())

			err := svc.Reconcile(context.Background(), "2026-05", oracle)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Reconcile error = %v, wantErr %v", err, tt.wantErr)
			}
			for _, want := range tt.wantInErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("Reconcile error = %v, want substring %q", err, want)
				}
			}
		})
	}
}

// TestReconcile_ToleranceJPY: the tolerance is 100 minor units of the estate currency,
// so a JPY estate passes at 100 yen of drift and fails at 101.
func TestReconcile_ToleranceJPY(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		graph   float64
		wantErr bool
	}{
		{"100 yen drift passes", 100100, false},
		{"101 yen drift fails", 100101, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reader := &fakeActualCostReader{bySub: map[string]float64{"sub-a": tt.graph}, currency: "JPY"}
			oracle := &fakeOracle{perSub: map[string]float64{"sub-a": 100000}, currency: "JPY"}
			err := NewReconcileService(reader, zerolog.Nop()).Reconcile(context.Background(), "2026-05", oracle)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Reconcile error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestReconcile_CurrencyMismatchFails: an export in another currency than the estate's
// fails naming both, before any amount is compared; no recorded currency fails too.
func TestReconcile_CurrencyMismatchFails(t *testing.T) {
	t.Parallel()
	same := map[string]float64{"sub-a": 1000}

	err := NewReconcileService(&fakeActualCostReader{bySub: same, currency: "PLN"}, zerolog.Nop()).
		Reconcile(context.Background(), "2026-05", &fakeOracle{perSub: same, currency: "EUR"})
	if !errors.Is(err, model.ErrCurrencyMismatch) || !strings.Contains(err.Error(), "EUR") || !strings.Contains(err.Error(), "PLN") {
		t.Fatalf("mismatch err = %v, want ErrCurrencyMismatch naming EUR and PLN", err)
	}

	err = NewReconcileService(&fakeActualCostReader{bySub: same, noCurrency: true}, zerolog.Nop()).
		Reconcile(context.Background(), "2026-05", &fakeOracle{perSub: same})
	if !errors.Is(err, model.ErrNoCurrency) {
		t.Fatalf("no-currency err = %v, want ErrNoCurrency", err)
	}
}
