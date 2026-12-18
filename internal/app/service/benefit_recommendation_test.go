package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const benefitTestSub = "00000000-0000-0000-0000-000000000055"

// fakeBenefitRecs implements port.BenefitRecommendationSource with canned rows and
// an optional error.
type fakeBenefitRecs struct {
	rows  []model.BenefitRecommendationRow
	err   error
	calls int
}

func (f *fakeBenefitRecs) FetchBenefitRecommendations(_ context.Context, _ []string, _ string) ([]model.BenefitRecommendationRow, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

// cannedBenefitRows mirrors the synthetic benefitRecommendations fixture's single
// SP rec (USD) in internal/adapter/outbound/azure/testdata.
func cannedBenefitRows() []model.BenefitRecommendationRow {
	return []model.BenefitRecommendationRow{
		{
			QueriedSubscriptionID: benefitTestSub,
			ArmSkuName:            "Compute_Savings_Plan",
			Term:                  "P3Y",
			LookBackPeriod:        "Last60Days",
			Scope:                 "Shared",
			CurrencyCode:          "USD",
			CostWithoutBenefit:    3750.5,
			TotalHours:            1440,
			SavingsAmount:         1650.25,
			WastageCost:           79.2,
		},
	}
}

func TestBenefitRecommend_TranscribesGoldenUSD(t *testing.T) {
	t.Parallel()

	src := &fakeBenefitRecs{rows: cannedBenefitRows()}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-xyz", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, []string{benefitTestSub}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1", len(recs))
	}
	rec := recs[0]

	// savings == savingsAmount (1650.25 USD) to the Money 6-decimal contract.
	const microTol = 5e-7
	if math.Abs(rec.Savings-1650.25) > microTol {
		t.Errorf("Savings = %v, want 1650.25 (within micro-scale)", rec.Savings)
	}
	// currency is USD and the figure is the raw USD amount (NOT converted).
	if rec.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", rec.Currency)
	}
	if rec.Kind != model.KindSavingsPlanContext {
		t.Errorf("Kind = %q, want %q", rec.Kind, model.KindSavingsPlanContext)
	}
	if rec.Source != model.SourceBenefitAPI {
		t.Errorf("Source = %q, want %q", rec.Source, model.SourceBenefitAPI)
	}
	if rec.Lookback != "Last60Days" {
		t.Errorf("Lookback = %q, want Last60Days", rec.Lookback)
	}
	if rec.AsOfRun != run.ID {
		t.Errorf("AsOfRun = %q, want %q", rec.AsOfRun, run.ID)
	}
	if rec.Status != "" {
		t.Errorf("Status = %q, want empty (writer owns lifecycle)", rec.Status)
	}

	// Identity is the subscription-FREE tenant-level benefit context target (scope, sku-slug,
	// term) so the Shared-scope dedup collapses every per-sub copy onto one node.
	wantTarget := model.BenefitContextTargetID("", "Shared", model.SlugifyFlexGroup("Compute_Savings_Plan"), "P3Y")
	if rec.TargetResourceID != wantTarget {
		t.Errorf("TargetResourceID = %q, want %q", rec.TargetResourceID, wantTarget)
	}
	if rec.Key != model.RecommendationKey(model.KindSavingsPlanContext, wantTarget+"|USD") {
		t.Errorf("Key not derived from kind|target|currency")
	}

	// detail_json must carry term/lookback/sku and the nested savings figure.
	var detail struct {
		ArmSkuName     string  `json:"arm_sku_name"`
		Term           string  `json:"term"`
		LookBackPeriod string  `json:"look_back_period"`
		Scope          string  `json:"scope"`
		CurrencyCode   string  `json:"currency_code"`
		SavingsAmount  float64 `json:"savings_amount"`
		WastageCost    float64 `json:"wastage_cost"`
	}
	if err := json.Unmarshal([]byte(rec.DetailJSON), &detail); err != nil {
		t.Fatalf("unmarshaling detail_json: %v", err)
	}
	if detail.ArmSkuName != "Compute_Savings_Plan" || detail.Term != "P3Y" || detail.LookBackPeriod != "Last60Days" || detail.Scope != "Shared" {
		t.Errorf("detail_json sku/term/lookback/scope = %q/%q/%q/%q", detail.ArmSkuName, detail.Term, detail.LookBackPeriod, detail.Scope)
	}
	if detail.CurrencyCode != "USD" {
		t.Errorf("detail_json currency_code = %q, want USD", detail.CurrencyCode)
	}
	if detail.SavingsAmount != 1650.25 || detail.WastageCost != 79.2 {
		t.Errorf("detail_json savings/wastage = %v/%v, want 1650.25/79.2", detail.SavingsAmount, detail.WastageCost)
	}
}

// TestBenefitRecommend_SharedScopeDedupesToOneNode pins the Shared-scope dedup: a
// Shared-scope savings-plan recommendation is tenant-wide, so the per-subscription
// fan-out returns the SAME row from every subscription. Feeding 9 IDENTICAL Shared rows
// (same scope/sku/term/savings, distinct QueriedSubscriptionID) must collapse to EXACTLY
// ONE node — the same dollar copied N times, never summed — keyed on the subscription-free
// BenefitContextTargetID, stamped USD, with Savings == the single USD amount.
func TestBenefitRecommend_SharedScopeDedupesToOneNode(t *testing.T) {
	t.Parallel()

	const sku = "Compute_Savings_Plan"
	const term = "P3Y"
	const savings = 1650.25
	rows := make([]model.BenefitRecommendationRow, 0, 9)
	for i := 0; i < 9; i++ {
		rows = append(rows, model.BenefitRecommendationRow{
			QueriedSubscriptionID: fmt.Sprintf("sub-%d", i),
			ArmSkuName:            sku,
			Term:                  term,
			LookBackPeriod:        "Last60Days",
			Scope:                 "Shared",
			CurrencyCode:          "USD",
			SavingsAmount:         savings,
		})
	}

	src := &fakeBenefitRecs{rows: rows}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-dedup", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, []string{"sub-0"}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want EXACTLY 1 (9 identical Shared rows must dedup)", len(recs))
	}
	rec := recs[0]
	if rec.Kind != model.KindSavingsPlanContext {
		t.Errorf("Kind = %q, want %q", rec.Kind, model.KindSavingsPlanContext)
	}
	if rec.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", rec.Currency)
	}
	wantTarget := model.BenefitContextTargetID("", "Shared", model.SlugifyFlexGroup(sku), term)
	if rec.TargetResourceID != wantTarget {
		t.Errorf("TargetResourceID = %q, want %q", rec.TargetResourceID, wantTarget)
	}
	const microTol = 5e-7
	if math.Abs(rec.Savings-savings) > microTol {
		t.Errorf("Savings = %v, want the single USD amount %v (NOT summed across 9 copies)", rec.Savings, savings)
	}
}

// TestBenefitRecommend_SingleScopeMultiSub_KeepsDistinctNodes is the conservation
// regression for the per-sub Single/ResourceGroup-scope key (the
// "money-vanishes-while-green" pattern: >=2 rows sharing every composed field EXCEPT
// the unique discriminator — here QueriedSubscriptionID — must yield DISTINCT keys with
// Σ preserved). A Single-scope SP recommendation is PER SUBSCRIPTION: sub A and sub B
// each return their OWN row for the same (sku, term) with DIFFERENT dollar figures.
// Dropping the sub from the identity (the bug) collapses them last-write-wins and
// vanishes one figure; carrying the sub keeps both nodes and conserves the total.
func TestBenefitRecommend_SingleScopeMultiSub_KeepsDistinctNodes(t *testing.T) {
	t.Parallel()

	const sku = "Compute_Savings_Plan"
	const term = "P3Y"
	const savingsA = 111.0
	const savingsB = 222.0
	rows := []model.BenefitRecommendationRow{
		{QueriedSubscriptionID: "sub-a", ArmSkuName: sku, Term: term, LookBackPeriod: "Last60Days", Scope: "Single", CurrencyCode: "USD", SavingsAmount: savingsA},
		{QueriedSubscriptionID: "sub-b", ArmSkuName: sku, Term: term, LookBackPeriod: "Last60Days", Scope: "Single", CurrencyCode: "USD", SavingsAmount: savingsB},
	}

	src := &fakeBenefitRecs{rows: rows}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-single-multisub", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, []string{"sub-a", "sub-b"}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d recs, want EXACTLY 2 (distinct subs must NOT collapse)", len(recs))
	}

	// Distinct targets and distinct keys: neither sub's identity may be folded away.
	if recs[0].TargetResourceID == recs[1].TargetResourceID {
		t.Errorf("per-sub targets collapsed: both %q", recs[0].TargetResourceID)
	}
	if recs[0].Key == recs[1].Key {
		t.Errorf("per-sub keys collapsed: both %q", recs[0].Key)
	}

	// Conservation: Σ preserved AND the multiset of individual figures is exactly
	// {111.0, 222.0} — neither dropped, neither summed into the other.
	const microTol = 5e-7
	sum := recs[0].Savings + recs[1].Savings
	if math.Abs(sum-(savingsA+savingsB)) > microTol {
		t.Errorf("Σ Savings = %v, want %v (no figure dropped)", sum, savingsA+savingsB)
	}
	got := map[float64]int{recs[0].Savings: 1}
	got[recs[1].Savings]++
	if got[savingsA] != 1 || got[savingsB] != 1 {
		t.Errorf("individual Savings multiset = %v, want exactly {%v:1, %v:1}", got, savingsA, savingsB)
	}
}

// TestBenefitRecommend_DisagreeingRowsKeepFirst pins that two rows in the SAME
// (scope, sku, term) group reporting DIFFERENT savings still collapse to ONE node and
// keep the FIRST deterministically — the savings are the same dollar copied, never summed.
func TestBenefitRecommend_DisagreeingRowsKeepFirst(t *testing.T) {
	t.Parallel()

	const sku = "Compute_Savings_Plan"
	const term = "P3Y"
	rows := []model.BenefitRecommendationRow{
		{QueriedSubscriptionID: "sub-0", ArmSkuName: sku, Term: term, LookBackPeriod: "Last60Days", Scope: "Shared", CurrencyCode: "USD", SavingsAmount: 100.0},
		{QueriedSubscriptionID: "sub-1", ArmSkuName: sku, Term: term, LookBackPeriod: "Last60Days", Scope: "Shared", CurrencyCode: "USD", SavingsAmount: 200.0},
	}

	src := &fakeBenefitRecs{rows: rows}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-disagree", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, []string{"sub-0"}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want EXACTLY 1 (same group must collapse)", len(recs))
	}
	const microTol = 5e-7
	if math.Abs(recs[0].Savings-100.0) > microTol {
		t.Fatalf("Savings = %v, want 100.0 (first kept, not summed to 300)", recs[0].Savings)
	}
}

// TestBenefitRecommend_AnyCurrencyAccepted: a benefit row in any ISO currency becomes a
// context finding tagged with that currency (no FX).
func TestBenefitRecommend_AnyCurrencyAccepted(t *testing.T) {
	t.Parallel()

	for _, currency := range []string{"EUR", "USD", "PLN"} {
		t.Run(currency, func(t *testing.T) {
			t.Parallel()

			rows := cannedBenefitRows()
			rows[0].CurrencyCode = currency
			svc := NewBenefitRecommendationService(&fakeBenefitRecs{rows: rows}, zerolog.Nop())
			recs, _, err := svc.Recommend(context.Background(), model.SyncRun{ID: "run-ccy"}, []string{benefitTestSub}, "Last60Days")
			if err != nil {
				t.Fatalf("Recommend: %v", err)
			}
			if len(recs) != 1 || recs[0].Currency != currency || recs[0].Kind != model.KindSavingsPlanContext {
				t.Fatalf("recs = %+v, want one %s savings-plan-context finding", recs, currency)
			}
		})
	}
}

// TestBenefitRecommend_CurrencyInGroupKey: the same (scope, sku, term) in two currencies
// stays two nodes; neither figure is dropped.
func TestBenefitRecommend_CurrencyInGroupKey(t *testing.T) {
	t.Parallel()

	rows := []model.BenefitRecommendationRow{
		{QueriedSubscriptionID: "sub-0", ArmSkuName: "Compute_Savings_Plan", Term: "P3Y", Scope: "Shared", CurrencyCode: "USD", SavingsAmount: 100},
		{QueriedSubscriptionID: "sub-1", ArmSkuName: "Compute_Savings_Plan", Term: "P3Y", Scope: "Shared", CurrencyCode: "EUR", SavingsAmount: 90},
	}
	svc := NewBenefitRecommendationService(&fakeBenefitRecs{rows: rows}, zerolog.Nop())
	recs, _, err := svc.Recommend(context.Background(), model.SyncRun{ID: "run-2ccy"}, []string{"sub-0", "sub-1"}, "Last60Days")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 2 || recs[0].Key == recs[1].Key || recs[0].Currency == recs[1].Currency {
		t.Fatalf("recs = %+v, want two nodes with distinct keys and currencies", recs)
	}
}

// TestBenefitRecommend_RejectsEmptySkuSlug pins the colliding-key guard: a row whose
// ArmSkuName slugifies to empty (empty or all-symbol value) would key two such rows
// onto the same group composite, silently dropping the second SavingsAmount and
// emitting a malformed target. Recommend must abort (non-nil error wrapping the
// sentinel, zero recs) rather than mint a colliding group key.
func TestBenefitRecommend_RejectsEmptySkuSlug(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		skuName string
	}{
		{"all symbols", "!!!"},
		{"empty", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rows := cannedBenefitRows()
			rows[0].ArmSkuName = tt.skuName
			src := &fakeBenefitRecs{rows: rows}
			svc := NewBenefitRecommendationService(src, zerolog.Nop())
			run := model.SyncRun{ID: "run-empty-slug", Timestamp: time.Now().UTC()}

			recs, _, err := svc.Recommend(context.Background(), run, []string{benefitTestSub}, "Last60Days")
			if err == nil {
				t.Fatalf("expected a fail-loud error for sku %q, got nil", tt.skuName)
			}
			if !errors.Is(err, errEmptyBenefitSlug) {
				t.Fatalf("error %q does not wrap errEmptyBenefitSlug", err)
			}
			if len(recs) != 0 {
				t.Fatalf("got %d recs, want 0 when the sku slugifies to empty", len(recs))
			}
		})
	}
}

// TestBenefitRecommend_BlankCurrencyFails: a blank currencyCode fails loud; it never
// defaults to any currency.
func TestBenefitRecommend_BlankCurrencyFails(t *testing.T) {
	t.Parallel()

	rows := cannedBenefitRows()
	rows[0].CurrencyCode = ""
	svc := NewBenefitRecommendationService(&fakeBenefitRecs{rows: rows}, zerolog.Nop())
	recs, _, err := svc.Recommend(context.Background(), model.SyncRun{ID: "run-empty"}, []string{benefitTestSub}, "Last60Days")
	if !errors.Is(err, model.ErrNoCurrency) {
		t.Fatalf("err = %v, want ErrNoCurrency", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0", len(recs))
	}
}

func TestBenefitRecommend_PropagatesFetchError(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("sentinel boom")
	src := &fakeBenefitRecs{err: fmt.Errorf("boom: %w", sentinel)}
	svc := NewBenefitRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-xyz", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, []string{benefitTestSub}, "Last60Days")
	if err == nil {
		t.Fatal("expected the fetch error to propagate")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error %q does not wrap the sentinel", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 on a propagated error", len(recs))
	}
}
