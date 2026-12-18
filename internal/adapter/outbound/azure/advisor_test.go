package azure

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// advisorServer serves a flat-projected advisor corpus VERBATIM (it does not run
// KQL), and captures the query string the client sent so the test can assert the
// KQL filters are present. This mirrors makeCorpus serving already-projected rows.
type advisorServer struct {
	corpus    []map[string]any
	lastQuery string
}

func (a *advisorServer) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("reading body: %v", err)
		}
		var req queryRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decoding request: %v", err)
		}
		a.lastQuery = req.Query
		encode(t, w, queryResponse{
			TotalRecords:    int64(len(a.corpus)),
			Count:           int64(len(a.corpus)),
			ResultTruncated: "false",
			Data:            a.corpus,
		})
	}
}

func TestFetchAdvisorRecommendations_ClassifiesAndSkips(t *testing.T) {
	t.Parallel()

	const sub = "/subscriptions/sub-abc"
	// Flat-projected rows (the shape the decoder reads): a reservation rec, a
	// savings-plan rec, and a rightsizing rec that classifies to neither and must
	// be SKIPPED.
	corpus := []map[string]any{
		{
			"id":                   "/subscriptions/sub-abc/providers/microsoft.advisor/recommendations/ri-1",
			"resourceId":           sub,
			"savingsAmount":        "123.45",
			"savingsCurrency":      "USD",
			"problem":              "On-demand usage detected",
			"solution":             "Consider purchasing a reserved instance",
			"impact":               "Medium",
			"recommendationStatus": "New",
		},
		{
			"id":                   "/subscriptions/sub-abc/providers/microsoft.advisor/recommendations/sp-1",
			"resourceId":           sub,
			"savingsAmount":        "67.89",
			"savingsCurrency":      "USD",
			"problem":              "Steady compute usage",
			"solution":             "Consider a Compute savings plan",
			"impact":               "High",
			"recommendationStatus": "InProgress",
		},
		{
			"id":                   "/subscriptions/sub-abc/providers/microsoft.advisor/recommendations/rs-1",
			"resourceId":           sub,
			"savingsAmount":        "10.00",
			"savingsCurrency":      "USD",
			"problem":              "Underutilized virtual machine",
			"solution":             "Resize your virtual machine",
			"impact":               "Low",
			"recommendationStatus": "New",
		},
	}

	as := &advisorServer{corpus: corpus}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	rows, err := client.FetchAdvisorRecommendations(context.Background(), "mg")
	if err != nil {
		t.Fatalf("FetchAdvisorRecommendations: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (the rightsizing rec must be skipped)", len(rows))
	}

	byCategory := map[string]model.AdvisorRecommendationRow{}
	for _, row := range rows {
		byCategory[row.Category] = row
	}
	ri, ok := byCategory[model.CoverageCategoryReservation]
	if !ok {
		t.Fatalf("missing reservation-category row")
	}
	if ri.SavingsAmount != 123.45 || ri.SavingsCurrency != "USD" {
		t.Errorf("reservation row savings = %v %q, want 123.45 USD", ri.SavingsAmount, ri.SavingsCurrency)
	}
	if _, ok := byCategory[model.CoverageCategorySavingsPlan]; !ok {
		t.Fatalf("missing savings-plan-category row")
	}

	// Assert the KQL filters are present in the query the client sent (the fake
	// server does not enforce them; the query string does).
	if !strings.Contains(as.lastQuery, "recommendationStatus in ('New','InProgress')") {
		t.Errorf("query missing the active-status filter; got %q", as.lastQuery)
	}
	if !strings.Contains(as.lastQuery, "microsoft.subscriptions/subscriptions") {
		t.Errorf("query missing the subscription-scope resourceType filter; got %q", as.lastQuery)
	}
}

// TestFetchAdvisorRecommendations_UnparseableSavingsFailsLoud pins that a non-numeric
// savingsAmount aborts the decode (fail loud) rather than silently zeroing a saving.
func TestFetchAdvisorRecommendations_UnparseableSavingsFailsLoud(t *testing.T) {
	t.Parallel()

	corpus := []map[string]any{
		{
			"id":                   "/subscriptions/sub-abc/providers/microsoft.advisor/recommendations/bad-1",
			"resourceId":           "/subscriptions/sub-abc",
			"savingsAmount":        "abc", // not a number
			"savingsCurrency":      "USD",
			"problem":              "On-demand usage detected",
			"solution":             "Consider purchasing a reserved instance",
			"impact":               "Medium",
			"recommendationStatus": "New",
		},
	}

	as := &advisorServer{corpus: corpus}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	rows, err := client.FetchAdvisorRecommendations(context.Background(), "mg")
	if err == nil {
		t.Fatal("expected a fail-loud error on an unparseable savingsAmount, got nil")
	}
	if rows != nil {
		t.Fatalf("got %d rows, want nil on a parse failure", len(rows))
	}
}

// TestFetchAdvisorRecommendations_MissingIDFailsLoud pins that a row without an
// `id` aborts the decode (fail loud): the id is the only guaranteed-unique
// discriminator, and emitting a rec without it collapses distinct recs onto one node.
func TestFetchAdvisorRecommendations_MissingIDFailsLoud(t *testing.T) {
	t.Parallel()

	corpus := []map[string]any{
		{
			// "id" omitted on purpose.
			"resourceId":           "/subscriptions/sub-abc",
			"savingsAmount":        "123.45",
			"savingsCurrency":      "USD",
			"problem":              "On-demand usage detected",
			"solution":             "Consider purchasing a reserved instance",
			"impact":               "Medium",
			"recommendationStatus": "New",
		},
	}

	as := &advisorServer{corpus: corpus}
	srv := httptest.NewServer(as.handler(t))
	defer srv.Close()

	client := newTestClient(t, srv, 1000)
	rows, err := client.FetchAdvisorRecommendations(context.Background(), "mg")
	if err == nil {
		t.Fatal("expected a fail-loud error on a missing id, got nil")
	}
	if rows != nil {
		t.Fatalf("got %d rows, want nil on a missing id", len(rows))
	}
}
