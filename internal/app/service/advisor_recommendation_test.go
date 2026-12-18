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

const advisorTestSub = "33333333-3333-3333-3333-333333333333"

// fakeAdvisorRecs implements port.AdvisorRecommendationSource with canned rows and
// an optional error. It is defined ONCE here and reused by sync_test.go (same
// package), mirroring how fakeBenefitRecs is shared.
type fakeAdvisorRecs struct {
	rows  []model.AdvisorRecommendationRow
	err   error
	calls int
}

func (f *fakeAdvisorRecs) FetchAdvisorRecommendations(_ context.Context, _ string) ([]model.AdvisorRecommendationRow, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func cannedAdvisorRows() []model.AdvisorRecommendationRow {
	return []model.AdvisorRecommendationRow{
		{
			ResourceID:           "/subscriptions/" + advisorTestSub,
			RecommendationID:     "/subscriptions/" + advisorTestSub + "/providers/microsoft.advisor/recommendations/ri-guid-1",
			SavingsAmount:        123.45,
			SavingsCurrency:      "USD",
			Problem:              "You have on-demand usage that would be cheaper reserved",
			Solution:             "Consider purchasing a reserved instance",
			Impact:               "Medium",
			RecommendationStatus: "New",
			Category:             model.CoverageCategoryReservation,
		},
		{
			ResourceID:           "/subscriptions/" + advisorTestSub,
			RecommendationID:     "/subscriptions/" + advisorTestSub + "/providers/microsoft.advisor/recommendations/sp-guid-1",
			SavingsAmount:        99.0,
			SavingsCurrency:      "EUR",
			Problem:              "Steady compute usage",
			Solution:             "Consider a Compute savings plan",
			Impact:               "High",
			RecommendationStatus: "InProgress",
			Category:             model.CoverageCategorySavingsPlan,
		},
	}
}

func TestAdvisorRecommend_MapsReservationAndSavingsPlan(t *testing.T) {
	t.Parallel()

	src := &fakeAdvisorRecs{rows: cannedAdvisorRows()}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-adv", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, "mg", "2026-05")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d recs, want 2", len(recs))
	}

	byCategory := map[string]model.Recommendation{}
	for _, r := range recs {
		if r.Kind != model.KindUnderReserved {
			t.Errorf("Kind = %q, want %q", r.Kind, model.KindUnderReserved)
		}
		if r.Source != model.SourceAdvisor {
			t.Errorf("Source = %q, want %q", r.Source, model.SourceAdvisor)
		}
		if r.Status != "" {
			t.Errorf("Status = %q, want empty (writer owns lifecycle)", r.Status)
		}
		var detail advisorRecommendationDetail
		if err := json.Unmarshal([]byte(r.DetailJSON), &detail); err != nil {
			t.Fatalf("unmarshaling detail_json: %v", err)
		}
		byCategory[detail.CoverageCategory] = r
	}

	ri, ok := byCategory[model.CoverageCategoryReservation]
	if !ok {
		t.Fatalf("missing reservation-category advisor rec")
	}
	wantRITarget := model.AdvisorRecommendationTargetID(advisorTestSub, model.CoverageCategoryReservation, model.SlugifyFlexGroup("ri-guid-1"))
	if ri.TargetResourceID != wantRITarget {
		t.Errorf("RI target = %q, want %q", ri.TargetResourceID, wantRITarget)
	}
	if ri.Key != model.RecommendationKey(model.KindUnderReserved, wantRITarget) {
		t.Errorf("RI key not derived from kind|target")
	}

	sp, ok := byCategory[model.CoverageCategorySavingsPlan]
	if !ok {
		t.Fatalf("missing savings-plan-category advisor rec")
	}
	wantSPTarget := model.AdvisorRecommendationTargetID(advisorTestSub, model.CoverageCategorySavingsPlan, model.SlugifyFlexGroup("sp-guid-1"))
	if sp.TargetResourceID != wantSPTarget {
		t.Errorf("SP target = %q, want %q", sp.TargetResourceID, wantSPTarget)
	}
}

// TestAdvisorRecommend_DistinctRecsSameSubCategoryDoNotCollapse pins the money-loss
// fix: two reservation recs for the SAME subscription, SAME category, SAME impact
// but DIFFERENT recommendation ids must yield two distinct keys (not one
// MERGE-collapsed node) and preserve the full summed saving.
func TestAdvisorRecommend_DistinctRecsSameSubCategoryDoNotCollapse(t *testing.T) {
	t.Parallel()

	rows := []model.AdvisorRecommendationRow{
		{
			ResourceID:           "/subscriptions/" + advisorTestSub,
			RecommendationID:     "/subscriptions/" + advisorTestSub + "/providers/microsoft.advisor/recommendations/vm-ri-1",
			SavingsAmount:        100.0,
			SavingsCurrency:      "USD",
			Problem:              "On-demand VM usage detected",
			Solution:             "Consider VM reserved instance",
			Impact:               "High",
			RecommendationStatus: "New",
			Category:             model.CoverageCategoryReservation,
		},
		{
			ResourceID:           "/subscriptions/" + advisorTestSub,
			RecommendationID:     "/subscriptions/" + advisorTestSub + "/providers/microsoft.advisor/recommendations/cosmos-ri-1",
			SavingsAmount:        250.0,
			SavingsCurrency:      "USD",
			Problem:              "On-demand Cosmos DB usage detected",
			Solution:             "Consider Cosmos DB reserved instance",
			Impact:               "High",
			RecommendationStatus: "New",
			Category:             model.CoverageCategoryReservation,
		},
	}

	src := &fakeAdvisorRecs{rows: rows}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-collapse", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, "mg", "2026-05")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d recs, want 2 (distinct recs must not collapse)", len(recs))
	}
	if recs[0].Key == recs[1].Key {
		t.Fatalf("recs collapsed onto one key %q — distinct same-(sub, category) recs must have distinct keys", recs[0].Key)
	}

	const microTol = 5e-7
	sum := recs[0].Savings + recs[1].Savings
	if math.Abs(sum-350.0) > microTol {
		t.Errorf("summed savings = %v, want 350.0 (no saving may vanish)", sum)
	}
}

// TestAdvisorRecommend_CurrencyStaysNative pins that a USD row stays USD and an
// EUR row stays EUR, with Savings holding the raw native amount (no FX).
func TestAdvisorRecommend_CurrencyStaysNative(t *testing.T) {
	t.Parallel()

	src := &fakeAdvisorRecs{rows: cannedAdvisorRows()}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-ccy", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, "mg", "2026-05")
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}

	const microTol = 5e-7
	var sawUSD, sawEUR bool
	for _, r := range recs {
		switch r.Currency {
		case string(model.USD):
			sawUSD = true
			if math.Abs(r.Savings-123.45) > microTol {
				t.Errorf("USD Savings = %v, want raw 123.45", r.Savings)
			}
		case "EUR":
			sawEUR = true
			if math.Abs(r.Savings-99.0) > microTol {
				t.Errorf("EUR Savings = %v, want raw 99.0", r.Savings)
			}
		default:
			t.Errorf("unexpected currency %q", r.Currency)
		}
	}
	if !sawUSD || !sawEUR {
		t.Fatalf("expected both a USD and an EUR rec (sawUSD=%v sawEUR=%v)", sawUSD, sawEUR)
	}
}

// TestAdvisorRecommend_MissingCurrencyFailsLoud pins the fail-loud invariant: a row
// with an empty SavingsCurrency must abort (non-nil error, zero recs) rather than
// silently stamp a guessed currency.
func TestAdvisorRecommend_MissingCurrencyFailsLoud(t *testing.T) {
	t.Parallel()

	rows := cannedAdvisorRows()
	rows[0].SavingsCurrency = ""
	src := &fakeAdvisorRecs{rows: rows}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-empty-ccy", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, "mg", "2026-05")
	if err == nil {
		t.Fatal("expected a fail-loud error for an empty savings currency, got nil")
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 when a currency is missing", len(recs))
	}
}

func TestAdvisorRecommend_PropagatesFetchError(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("advisor sentinel boom")
	src := &fakeAdvisorRecs{err: fmt.Errorf("boom: %w", sentinel)}
	svc := NewAdvisorRecommendationService(src, zerolog.Nop())
	run := model.SyncRun{ID: "run-err", Timestamp: time.Now().UTC()}

	recs, _, err := svc.Recommend(context.Background(), run, "mg", "2026-05")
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
