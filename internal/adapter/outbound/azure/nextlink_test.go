package azure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestCheckNextLink(t *testing.T) {
	t.Parallel()
	// Every client that follows a nextLink: its production base is what the link is
	// held to, so each must be the https Azure host.
	arm := NewCostClient(CostConfig{Logger: zerolog.Nop()}).baseURL
	prices := NewRetailClient(RetailConfig{Logger: zerolog.Nop()}).baseURL
	bases := map[string]struct{ got, want string }{
		"cost":          {arm, "https://management.azure.com"},
		"reservation":   {NewReservationClient(ReservationConfig{Logger: zerolog.Nop()}).baseURL, "https://management.azure.com"},
		"subscriptions": {NewSubscriptionsClient(SubscriptionsConfig{}).baseURL, "https://management.azure.com"},
		"retail":        {prices, "https://prices.azure.com"},
	}
	for name, b := range bases {
		if b.got != b.want {
			t.Fatalf("%s production base = %q, want %q", name, b.got, b.want)
		}
	}

	tests := []struct {
		name, base, next string
		wantErr          bool
	}{
		{"empty ends paging", arm, "", false},
		{"same host", arm, "https://management.azure.com/subscriptions/x?page=2", false},
		{"host case-insensitive", arm, "https://Management.Azure.com/x", false},
		{"explicit default port", prices, "https://prices.azure.com:443/api/retail/prices?$skip=1000", false},
		{"plain http", arm, "http://management.azure.com/x", true},
		{"suffix host", arm, "https://management.azure.com.evil.example/x", true},
		{"userinfo trick", arm, "https://management.azure.com@evil.example/x", true},
		{"foreign host", arm, "https://evil.example/x", true},
		{"other azure host", arm, "https://prices.azure.com/x", true},
		{"other port", arm, "https://management.azure.com:8443/x", true},
		{"relative link", arm, "/subscriptions/x?page=2", true},
		{"retail to arm", prices, "https://management.azure.com/x", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := checkNextLink(tt.next, tt.base)
			if (err != nil) != tt.wantErr {
				t.Fatalf("checkNextLink(%q, %q) error = %v, wantErr %v", tt.next, tt.base, err, tt.wantErr)
			}
			if err == nil && got != tt.next {
				t.Errorf("checkNextLink returned %q, want %q", got, tt.next)
			}
		})
	}
}

// TestFetchCostLines_RefusesForeignNextLink checks a call site: a nextLink to
// another endpoint fails the fetch and is never requested.
func TestFetchCostLines_RefusesForeignNextLink(t *testing.T) {
	t.Parallel()

	var foreignHits atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreignHits.Add(1) }))
	defer foreign.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := costQueryResponse{}
		resp.Properties.Columns = []costColumn{{Name: "Cost"}, {Name: "ResourceId"}, {Name: "ChargeType"}, {Name: "Currency"}}
		resp.Properties.Rows = [][]any{{1.0, "/subscriptions/good/x/a", "Usage", "EUR"}}
		resp.Properties.NextLink = foreign.URL + "/subscriptions/good/providers/Microsoft.CostManagement/query?page=2"
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newTestCostClient(srv.URL)

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	rows, err := c.FetchCostLines(context.Background(), []string{"good"}, from, to)
	if err == nil || !strings.Contains(err.Error(), "refusing nextLink") {
		t.Fatalf("err = %v, want a refused nextLink", err)
	}
	if len(rows) != 0 {
		t.Errorf("got %d rows, want none from a refused fetch", len(rows))
	}
	if n := foreignHits.Load(); n != 0 {
		t.Errorf("foreign endpoint got %d requests, want 0", n)
	}
}
