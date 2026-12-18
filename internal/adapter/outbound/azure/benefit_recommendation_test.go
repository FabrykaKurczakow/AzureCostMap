package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

const testBenefitSub = "00000000-0000-0000-0000-000000000055"

// loadBenefitRecsGolden reads a synthetic fixture with the exact shape of a
// real benefitRecommendations response, so the transcription test pins Azure's
// payload structure. Its numbers are made up but internally consistent:
// benefitCost = commitmentAmount × totalHours (1.375 × 1440 = 1980),
// totalCost = benefitCost + overageCost (1980 + 120.25 = 2100.25),
// savingsAmount = costWithoutBenefit − totalCost (3750.5 − 2100.25 = 1650.25),
// wastageCost = benefitCost × (100 − averageUtilizationPercentage)% (1980 × 4% = 79.2).
func loadBenefitRecsGolden(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "benefit_recommendations.json"))
	if err != nil {
		t.Fatalf("reading golden fixture: %v", err)
	}
	return raw
}

func newBenefitRecsClient(t *testing.T, baseURL string) *ReservationClient {
	t.Helper()
	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	return c
}

func TestFetchBenefitRecommendations_TranscribesGolden(t *testing.T) {
	t.Parallel()

	golden := loadBenefitRecsGolden(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/providers/Microsoft.CostManagement/benefitRecommendations") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(golden); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	c := newBenefitRecsClient(t, srv.URL)
	rows, err := c.FetchBenefitRecommendations(context.Background(), []string{testBenefitSub}, "Last60Days")
	if err != nil {
		t.Fatalf("FetchBenefitRecommendations: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1 (the single golden SP rec)", len(rows))
	}

	row := rows[0]
	if row.SavingsAmount != 1650.25 {
		t.Errorf("SavingsAmount = %v, want 1650.25", row.SavingsAmount)
	}
	if row.CurrencyCode != "USD" {
		t.Errorf("CurrencyCode = %q, want USD", row.CurrencyCode)
	}
	if row.ArmSkuName != "Compute_Savings_Plan" {
		t.Errorf("ArmSkuName = %q, want Compute_Savings_Plan", row.ArmSkuName)
	}
	if row.Term != "P3Y" {
		t.Errorf("Term = %q, want P3Y", row.Term)
	}
	if row.LookBackPeriod != "Last60Days" {
		t.Errorf("LookBackPeriod = %q, want Last60Days", row.LookBackPeriod)
	}
	if row.Scope != "Shared" {
		t.Errorf("Scope = %q, want Shared", row.Scope)
	}
	if row.QueriedSubscriptionID != strings.ToLower(testBenefitSub) {
		t.Errorf("QueriedSubscriptionID = %q, want lowercased %q", row.QueriedSubscriptionID, testBenefitSub)
	}
	// A nested recommendationDetails field beyond savingsAmount must transcribe too.
	if row.WastageCost != 79.2 {
		t.Errorf("WastageCost = %v, want 79.2", row.WastageCost)
	}
	if row.AverageUtilizationPercentage != 96.0 {
		t.Errorf("AverageUtilizationPercentage = %v, want 96.0", row.AverageUtilizationPercentage)
	}
}

func TestFetchBenefitRecommendations_FollowsNextLink(t *testing.T) {
	t.Parallel()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var resp benefitRecommendationsResponse
		if r.URL.Query().Get("page") == "2" {
			resp.Value = []benefitRecommendationItem{
				{Kind: "SavingsPlan", Properties: benefitRecommendationProps{ArmSkuName: "Compute_Savings_Plan", Scope: "Shared", Term: "P3Y", LookBackPeriod: "Last60Days", CurrencyCode: "USD", RecommendationDetails: benefitRecommendationDetails{SavingsAmount: 99.0}}},
			}
		} else {
			resp.Value = []benefitRecommendationItem{
				{Kind: "SavingsPlan", Properties: benefitRecommendationProps{ArmSkuName: "Compute_Savings_Plan", Scope: "Single", Term: "P1Y", LookBackPeriod: "Last60Days", CurrencyCode: "USD", RecommendationDetails: benefitRecommendationDetails{SavingsAmount: 1.0}}},
			}
			resp.NextLink = srv.URL + "/subscriptions/x/providers/Microsoft.CostManagement/benefitRecommendations?api-version=2024-08-01&page=2"
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newBenefitRecsClient(t, srv.URL)
	rows, err := c.FetchBenefitRecommendations(context.Background(), []string{"x"}, "Last60Days")
	if err != nil {
		t.Fatalf("FetchBenefitRecommendations: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (paged twice via nextLink)", len(rows))
	}
	// The page-2 record must have landed.
	var sawPage2 bool
	for _, r := range rows {
		if r.SavingsAmount == 99.0 {
			sawPage2 = true
		}
	}
	if !sawPage2 {
		t.Fatal("page-2 record (savings 99.0) did not land")
	}
}

func TestFetchBenefitRecommendations_RetriesOn429(t *testing.T) {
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
		resp := benefitRecommendationsResponse{
			Value: []benefitRecommendationItem{
				{Kind: "SavingsPlan", Properties: benefitRecommendationProps{ArmSkuName: "Compute_Savings_Plan", Scope: "Shared", Term: "P3Y", LookBackPeriod: "Last60Days", CurrencyCode: "USD", RecommendationDetails: benefitRecommendationDetails{SavingsAmount: 1.0}}},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newBenefitRecsClient(t, srv.URL)
	var waitCalls int
	// Inject an instant wait so the retry loop does not actually sleep.
	c.wait = func(_ context.Context, _ time.Duration) error {
		waitCalls++
		return nil
	}

	rows, err := c.FetchBenefitRecommendations(context.Background(), []string{"x"}, "Last60Days")
	if err != nil {
		t.Fatalf("FetchBenefitRecommendations: %v", err)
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

func TestFetchBenefitRecommendations_AbortsOnPartialFetch(t *testing.T) {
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
		resp := benefitRecommendationsResponse{
			Value: []benefitRecommendationItem{
				{Kind: "SavingsPlan", Properties: benefitRecommendationProps{ArmSkuName: "Compute_Savings_Plan", Scope: "Shared", Term: "P3Y", LookBackPeriod: "Last60Days", CurrencyCode: "USD", RecommendationDetails: benefitRecommendationDetails{SavingsAmount: 1.0}}},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newBenefitRecsClient(t, srv.URL)
	rows, err := c.FetchBenefitRecommendations(context.Background(), []string{"good", "bad"}, "Last60Days")

	if err == nil {
		t.Fatal("expected a non-nil error when a subscription fails")
	}
	if !errors.Is(err, errIncompleteBenefitRecsFetch) {
		t.Fatalf("error %q does not wrap errIncompleteBenefitRecsFetch", err)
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
