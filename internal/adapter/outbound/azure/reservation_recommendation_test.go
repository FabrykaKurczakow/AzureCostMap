package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

const testReservationSub = "00000000-0000-0000-0000-000000000055"

// loadReservationRecsFixture reads the synthetic reservationRecommendations fixture
// bytes (three Single rows, two of them in one flex group, and one Shared row).
func loadReservationRecsFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/reservation_recommendations.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	return raw
}

func newReservationRecsClient(t *testing.T, baseURL string) *ReservationClient {
	t.Helper()
	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	return c
}

func TestFetchReservationRecommendations_TranscribesFixture(t *testing.T) {
	t.Parallel()

	fixture := loadReservationRecsFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/providers/Microsoft.Consumption/reservationRecommendations") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(fixture); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	c := newReservationRecsClient(t, srv.URL)
	rows, err := c.FetchReservationRecommendations(context.Background(), []string{testReservationSub}, "Last7Days")
	if err != nil {
		t.Fatalf("FetchReservationRecommendations: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4", len(rows))
	}

	wantSavings := []float64{2.1837, 3.5178, 41.3546, 7.5}
	for i, want := range wantSavings {
		if rows[i].NetSavings != want {
			t.Errorf("row %d NetSavings = %v, want %v", i, rows[i].NetSavings, want)
		}
	}

	var single, shared int
	for _, r := range rows {
		switch r.Scope {
		case "Single":
			single++
		case "Shared":
			shared++
		default:
			t.Errorf("unexpected scope %q", r.Scope)
		}
	}
	if single != 3 || shared != 1 {
		t.Errorf("scope counts: Single=%d Shared=%d, want 3/1", single, shared)
	}

	// The two Basv2 rows are the first two rows.
	if rows[0].InstanceFlexibilityGroup != "Basv2 Series" || rows[1].InstanceFlexibilityGroup != "Basv2 Series" {
		t.Errorf("Basv2 flex groups = %q,%q", rows[0].InstanceFlexibilityGroup, rows[1].InstanceFlexibilityGroup)
	}

	// The synthetic Shared row must be present with its flex group.
	var sawShared bool
	for _, r := range rows {
		if r.Scope == "Shared" {
			sawShared = true
			if r.InstanceFlexibilityGroup != "Dadsv5 Series" {
				t.Errorf("Shared row flex group = %q, want Dadsv5 Series", r.InstanceFlexibilityGroup)
			}
		}
	}
	if !sawShared {
		t.Fatal("Shared row not present")
	}
}

func TestFetchReservationRecommendations_FollowsNextLink(t *testing.T) {
	t.Parallel()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var resp reservationRecommendationsResponse
		if r.URL.Query().Get("page") == "2" {
			resp.Value = []reservationRecommendationItem{
				{Kind: "legacy", SKU: "Standard_B8ms", Properties: reservationRecommendationProps{NetSavings: 41.35, Scope: "Single", Term: "P1Y", LookBackPeriod: "Last7Days"}},
			}
		} else {
			resp.Value = []reservationRecommendationItem{
				{Kind: "legacy", SKU: "Standard_B2als_v2", Properties: reservationRecommendationProps{NetSavings: 2.18, Scope: "Single", Term: "P1Y", LookBackPeriod: "Last7Days"}},
			}
			resp.NextLink = srv.URL + "/subscriptions/x/providers/Microsoft.Consumption/reservationRecommendations?api-version=2024-08-01&page=2"
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newReservationRecsClient(t, srv.URL)
	rows, err := c.FetchReservationRecommendations(context.Background(), []string{"x"}, "Last7Days")
	if err != nil {
		t.Fatalf("FetchReservationRecommendations: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (paged twice via nextLink)", len(rows))
	}
}

func TestFetchReservationRecommendations_RetriesOn429(t *testing.T) {
	t.Parallel()

	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			if _, err := w.Write([]byte(`{"error":"throttled"}`)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := reservationRecommendationsResponse{
			Value: []reservationRecommendationItem{
				{Kind: "legacy", SKU: "Standard_B8ms", Properties: reservationRecommendationProps{NetSavings: 1.0, Scope: "Single", Term: "P1Y", LookBackPeriod: "Last7Days"}},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newReservationRecsClient(t, srv.URL)
	var waitCalls int
	c.wait = func(_ context.Context, _ time.Duration) error {
		waitCalls++
		return nil
	}

	rows, err := c.FetchReservationRecommendations(context.Background(), []string{"x"}, "Last7Days")
	if err != nil {
		t.Fatalf("FetchReservationRecommendations: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if waitCalls < 1 {
		t.Fatalf("expected the wait seam to be invoked at least once, got %d", waitCalls)
	}
	if calls != 2 {
		t.Fatalf("expected 2 requests (one 429 retry), got %d", calls)
	}
}

func TestFetchReservationRecommendations_AbortsOnPartialFetch(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/subscriptions/bad/") {
			w.WriteHeader(http.StatusForbidden)
			if _, err := w.Write([]byte(`{"error":"forbidden"}`)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := reservationRecommendationsResponse{
			Value: []reservationRecommendationItem{
				{Kind: "legacy", SKU: "Standard_B8ms", Properties: reservationRecommendationProps{NetSavings: 1.0, Scope: "Single", Term: "P1Y", LookBackPeriod: "Last7Days"}},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newReservationRecsClient(t, srv.URL)
	rows, err := c.FetchReservationRecommendations(context.Background(), []string{"good", "bad"}, "Last7Days")

	if err == nil {
		t.Fatal("expected a non-nil error when a subscription fails")
	}
	if !errors.Is(err, errIncompleteReservationRecsFetch) {
		t.Fatalf("error %q does not wrap errIncompleteReservationRecsFetch", err)
	}
	if !strings.Contains(err.Error(), "bad") {
		t.Errorf("error %q does not name the failed subscription %q", err, "bad")
	}
	if !strings.Contains(err.Error(), "1 of 2") {
		t.Errorf("error %q does not count the failed subscription (want \"1 of 2\")", err)
	}
	if len(rows) != 0 {
		t.Fatalf("got %d rows, want 0 — a partial fetch must return no rows", len(rows))
	}
}
