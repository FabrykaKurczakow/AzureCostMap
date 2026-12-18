package azure

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// writeFixture writes a captured JSON fixture to the response.
func writeFixture(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}
	w.Header().Set("Content-Type", "application/json")
	if _, werr := w.Write(raw); werr != nil {
		t.Fatalf("writing fixture %s: %v", name, werr)
	}
}

func TestFetchReservations(t *testing.T) {
	t.Parallel()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		// Orders list — page 1 carries a nextLink to page 2 (pagination exercised).
		case strings.HasSuffix(path, "/providers/Microsoft.Capacity/reservationOrders"):
			if r.URL.Query().Get("page") == "2" {
				writeFixture(t, w, "reservation_orders_page2.json")
				return
			}
			raw, err := os.ReadFile("testdata/reservation_orders.json")
			if err != nil {
				t.Fatalf("read orders: %v", err)
			}
			// Inject a nextLink to page 2 of the same endpoint.
			body := strings.TrimRight(strings.TrimSpace(string(raw)), "}")
			next := srv.URL + "/providers/Microsoft.Capacity/reservationOrders?api-version=2022-11-01&page=2"
			body += `, "nextLink": "` + next + `"}`
			w.Header().Set("Content-Type", "application/json")
			if _, werr := w.Write([]byte(body)); werr != nil {
				t.Fatalf("write orders: %v", werr)
			}
		case strings.Contains(path, "reservationSummaries"):
			writeFixture(t, w, "reservation_summaries.json")
		case strings.Contains(path, "reservationDetails"):
			writeFixture(t, w, "reservation_details.json")
		default:
			t.Fatalf("unexpected path: %s", path)
		}
	}))
	defer srv.Close()

	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = srv.URL

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	usages, err := c.FetchReservations(context.Background(), from, to)
	if err != nil {
		t.Fatalf("FetchReservations: %v", err)
	}

	// Selection is by validity window, not provisioningState: the Cancelled order
	// live during May is fetched, the one expired before May and the one created
	// after May are skipped; pagination followed.
	byOrder := make(map[string]int)
	for i, u := range usages {
		byOrder[u.OrderID] = i
	}
	for _, id := range []string{"ord-aaaa1111", "ord-cancelled", "ord-dddd2222"} {
		if _, ok := byOrder[id]; !ok {
			t.Errorf("order %s not fetched; got %v", id, byOrder)
		}
	}
	for _, id := range []string{"ord-expired", "ord-future"} {
		if _, ok := byOrder[id]; ok {
			t.Errorf("order %s outside the window was fetched", id)
		}
	}
	if len(usages) != 3 {
		t.Fatalf("got %d orders, want 3", len(usages))
	}
	first, ok := byOrder["ord-aaaa1111"]
	if !ok {
		t.Fatalf("order id not lowercased; got %v", byOrder)
	}
	u := usages[first]

	// Subscription parsed (lowercased) from billingScopeId.
	if u.SubscriptionID != "00000000-0000-0000-0000-0000000000aa" {
		t.Errorf("subscription = %q, want lowercased from billingScopeId", u.SubscriptionID)
	}
	// Utilization is the reserved-hours-weighted mean of the per-day
	// avgUtilizationPercentage values: (100*24 + 50*24) / (24+24) = 75.
	if u.AvgUtilizationPercentage != 75 {
		t.Errorf("avg utilization = %v, want 75 (reserved-hours-weighted mean of 100/50)", u.AvgUtilizationPercentage)
	}
	if u.SKU != "Standard_B4ms" {
		t.Errorf("sku = %q, want Standard_B4ms", u.SKU)
	}
	// Lifecycle facts carried for the current-month estimate's pending check.
	if u.ProvisioningState != "Succeeded" || !u.ExpiryDate.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("state/expiry = %q/%v, want Succeeded/2026-10-01", u.ProvisioningState, u.ExpiryDate)
	}
	if c := usages[byOrder["ord-cancelled"]]; c.ProvisioningState != "Cancelled" {
		t.Errorf("ord-cancelled state = %q, want Cancelled", c.ProvisioningState)
	}
	// Weights from detail usedHours, instanceId lowercased and the two VM-App-01/vm-app-01
	// rows merged (18 + 6 = 24); vm-app-02 = 12.
	if got := u.Weights["/subscriptions/aa/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm-app-01"]; got != 24 {
		t.Errorf("vm-app-01 weight = %v, want 24 (case-folded merge of usedHours)", got)
	}
	if got := u.Weights["/subscriptions/aa/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm-app-02"]; got != 12 {
		t.Errorf("vm-app-02 weight = %v, want 12", got)
	}
	if len(u.Weights) != 2 {
		t.Errorf("got %d distinct consumers, want 2", len(u.Weights))
	}
}

// TestFetchReservations_OutOfRangeUtilizationWarns drives FetchReservations
// end-to-end against an httptest server whose summaries payload carries one row at
// avgUtilizationPercentage=120. It asserts the adapter emits a loud Warn (carrying
// the order id and the offending value) without aborting the sync — the model's
// clamp keeps the money split honest, so a benign Azure rounding quirk must not
// kill an otherwise-good fetch. An inline summaries body is used so the shared
// testdata fixture (asserted == 75 elsewhere) is left untouched.
func TestFetchReservations_OutOfRangeUtilizationWarns(t *testing.T) {
	t.Parallel()

	const orderName = "ORD-AAAA1111"
	ordersBody := `{"value":[{"name":"` + orderName + `","properties":{` +
		`"displayName":"over-utilized order","provisioningState":"Succeeded",` +
		`"billingScopeId":"/subscriptions/00000000-0000-0000-0000-0000000000AA"}}]}`
	summariesBody := `{"value":[{"properties":{"reservedHours":24.0,` +
		`"avgUtilizationPercentage":120.0,"skuName":"Standard_B4ms"}}]}`
	detailsBody := `{"value":[{"properties":{"usedHours":24.0,` +
		`"instanceId":"/subscriptions/aa/rg/vm1"}}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body string
		switch {
		case strings.HasSuffix(r.URL.Path, "/providers/Microsoft.Capacity/reservationOrders"):
			body = ordersBody
		case strings.Contains(r.URL.Path, "reservationSummaries"):
			body = summariesBody
		case strings.Contains(r.URL.Path, "reservationDetails"):
			body = detailsBody
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if _, werr := w.Write([]byte(body)); werr != nil {
			t.Fatalf("write body: %v", werr)
		}
	}))
	defer srv.Close()

	var buf bytes.Buffer
	c := NewReservationClient(ReservationConfig{
		TokenProvider: fakeToken{},
		Timeout:       10 * time.Second,
		Logger:        zerolog.New(&buf),
	})
	c.baseURL = srv.URL

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	usages, err := c.FetchReservations(context.Background(), from, to)
	if err != nil {
		t.Fatalf("FetchReservations must not abort on out-of-range utilization: %v", err)
	}
	if len(usages) != 1 {
		t.Fatalf("got %d usages, want 1 (sync continues despite the warn)", len(usages))
	}

	logged := buf.String()
	if !strings.Contains(logged, "utilization out of range") {
		t.Errorf("warn message missing; log = %q", logged)
	}
	if !strings.Contains(logged, strings.ToLower(orderName)) {
		t.Errorf("warn must include the (lowercased) order id; log = %q", logged)
	}
	if !strings.Contains(logged, "120") {
		t.Errorf("warn must include the offending value 120; log = %q", logged)
	}
}

// TestFetchReservations_OrderUsageFailureFails locks the fail-loud rule: one order's
// usage fetch failing must fail the whole call (naming the order), never return the
// survivors, because a skipped order would be amortized as 0% used.
func TestFetchReservations_OrderUsageFailureFails(t *testing.T) {
	t.Parallel()

	ordersBody := `{"value":[` +
		`{"name":"ord-good","properties":{"provisioningState":"Succeeded","billingScopeId":"/subscriptions/aa"}},` +
		`{"name":"ORD-BAD","properties":{"provisioningState":"Succeeded","billingScopeId":"/subscriptions/aa"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body string
		switch {
		case strings.HasSuffix(r.URL.Path, "/providers/Microsoft.Capacity/reservationOrders"):
			body = ordersBody
		case strings.Contains(r.URL.Path, "ord-bad"):
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden) // non-retryable
			return
		case strings.Contains(r.URL.Path, "reservationSummaries"):
			body = `{"value":[{"properties":{"reservedHours":24.0,"avgUtilizationPercentage":100.0,"skuName":"Standard_B4ms"}}]}`
		case strings.Contains(r.URL.Path, "reservationDetails"):
			body = `{"value":[{"properties":{"usedHours":24.0,"instanceId":"/subscriptions/aa/rg/vm1"}}]}`
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if _, werr := w.Write([]byte(body)); werr != nil {
			t.Fatalf("write body: %v", werr)
		}
	}))
	defer srv.Close()

	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = srv.URL

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	usages, err := c.FetchReservations(context.Background(), from, to)
	if err == nil || !strings.Contains(err.Error(), "ord-bad") {
		t.Fatalf("err = %v, want an error naming ord-bad", err)
	}
	if usages != nil {
		t.Fatalf("usages = %+v, want nil on a partial fetch", usages)
	}
}

func TestOrderMayOverlap(t *testing.T) {
	t.Parallel()

	// August 2026, as monthWindow builds it.
	from := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 31, 23, 59, 59, 0, time.UTC)

	tests := []struct {
		name                          string
		created, benefitStart, expiry string
		want                          bool
	}{
		{"cancelled order valid across the window", "2025-10-01T09:00:00.250000Z", "2025-10-01T08:59:58.1250000Z", "2026-10-01", true},
		{"expired before from", "2025-07-30T10:00:00Z", "2025-07-30T10:00:00Z", "2026-07-31", false},
		{"expires on from's day", "2025-08-01T10:00:00Z", "2025-08-01T10:00:00Z", "2026-08-01", true},
		{"created after to", "2026-09-01T00:00:00.1Z", "2026-09-01T00:00:00.1Z", "2027-09-01", false},
		{"created late on to's day", "2026-08-31T23:59:59.9999999Z", "2026-08-31T23:59:59.9999999Z", "2027-08-31", true},
		{"benefit started before a later createdDateTime", "2026-09-10T12:00:00Z", "2026-08-20T12:00:00Z", "2027-08-20", true},
		{"missing dates are kept", "", "", "", true},
		{"garbled expiry is kept", "2025-10-01T09:00:00Z", "", "01/10/2026", true},
		{"garbled start still honours a valid expiry", "yesterday", "", "2026-07-31", false},
	}
	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Logger: zerolog.Nop()})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := c.orderMayOverlap("ord", tt.created, tt.benefitStart, tt.expiry, from, to); got != tt.want {
				t.Errorf("orderMayOverlap = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSubscriptionFromBillingScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		scope string
		want  string
	}{
		{"/subscriptions/00000000-0000-0000-0000-0000000000AA", "00000000-0000-0000-0000-0000000000aa"},
		{"/subscriptions/ABC/resourceGroups/x", "abc"},
		{"/providers/Microsoft.Billing/x", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := subscriptionFromBillingScope(tt.scope); got != tt.want {
			t.Errorf("subscriptionFromBillingScope(%q) = %q, want %q", tt.scope, got, tt.want)
		}
	}
}
