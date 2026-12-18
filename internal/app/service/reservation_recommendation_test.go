package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const recTestSub = "00000000-0000-0000-0000-000000000055"

// fakeReservationRecs implements port.ReservationRecommendationSource with canned
// rows and an optional error.
type fakeReservationRecs struct {
	rows  []model.ReservationRecommendationRow
	err   error
	calls int
}

func (f *fakeReservationRecs) FetchReservationRecommendations(_ context.Context, _ []string, _ string) ([]model.ReservationRecommendationRow, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func cannedReservationRows() []model.ReservationRecommendationRow {
	return []model.ReservationRecommendationRow{
		{PropertySubscriptionID: recTestSub, Scope: "Single", InstanceFlexibilityGroup: "Basv2 Series", Term: "P1Y", LookBackPeriod: "Last7Days", NetSavings: 2.1837, RecommendedQuantityNormalized: 1.5, SKU: "Standard_B2als_v2"},
		{PropertySubscriptionID: recTestSub, Scope: "Single", InstanceFlexibilityGroup: "Basv2 Series", Term: "P3Y", LookBackPeriod: "Last7Days", NetSavings: 3.5178, RecommendedQuantityNormalized: 2.0, SKU: "Standard_B2als_v2"},
		{PropertySubscriptionID: recTestSub, Scope: "Single", InstanceFlexibilityGroup: "BS Series High Memory", Term: "P1Y", LookBackPeriod: "Last7Days", NetSavings: 41.3546, SKU: "Standard_B8ms"},
		{PropertySubscriptionID: recTestSub, Scope: "Shared", InstanceFlexibilityGroup: "Dadsv5 Series", Term: "P1Y", LookBackPeriod: "Last7Days", NetSavings: 7.5, SKU: "Standard_D2ads_v5"},
	}
}

// TestReservationFetch_ReturnsRows pins the restructured signal: the reservation
// service no longer EMITS :Recommendation nodes — Fetch returns ONLY the typed rows
// (the corroboration fold matches them to the per-resource estimator findings). The
// rows pass through verbatim, in order, with no rec/key transformation.
func TestReservationFetch_ReturnsRows(t *testing.T) {
	t.Parallel()

	src := &fakeReservationRecs{rows: cannedReservationRows()}
	svc := NewReservationRecommendationService(src, zerolog.Nop())

	rows, err := svc.Fetch(context.Background(), []string{recTestSub}, "Last7Days")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	want := cannedReservationRows()
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d", len(rows), len(want))
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

// TestReservationFetch_PropagatesFetchError pins the fail-loud contract: a source
// fetch error is wrapped and propagated (the recommendation pass must abort before
// the terminal upsert so no stale-sweep runs on a truncated corroboration set).
func TestReservationFetch_PropagatesFetchError(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("sentinel boom")
	src := &fakeReservationRecs{err: fmt.Errorf("boom: %w", sentinel)}
	svc := NewReservationRecommendationService(src, zerolog.Nop())

	rows, err := svc.Fetch(context.Background(), []string{recTestSub}, "Last7Days")
	if err == nil {
		t.Fatal("expected the fetch error to propagate")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error %q does not wrap the sentinel", err)
	}
	if len(rows) != 0 {
		t.Fatalf("got %d rows, want 0 on a propagated error", len(rows))
	}
}
