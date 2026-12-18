package azure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// newTestCostClient returns a CostClient against baseURL whose pacing and backoff
// waits return immediately.
func newTestCostClient(baseURL string) *CostClient {
	c := NewCostClient(CostConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

// recordWaits replaces wait with an instant fake that appends every duration to the
// returned slice.
func recordWaits(wait *func(context.Context, time.Duration) error) *[]time.Duration {
	var got []time.Duration
	*wait = func(_ context.Context, d time.Duration) error {
		got = append(got, d)
		return nil
	}
	return &got
}

func TestRetryHint_Precedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		headers    map[string]string
		wantWait   time.Duration
		wantHeader string
	}{
		{"none", nil, 0, ""},
		{"retry-after only", map[string]string{"Retry-After": "3"}, 3 * time.Second, "Retry-After"},
		{"qpu beats retry-after", map[string]string{qpuRetryAfterHeader: "1", "Retry-After": "3"}, time.Second, qpuRetryAfterHeader},
		{"consumption beats retry-after", map[string]string{consumptionRetryAfterHeader: "2", "Retry-After": "3"}, 2 * time.Second, consumptionRetryAfterHeader},
		{"largest service header wins", map[string]string{qpuRetryAfterHeader: "4", consumptionRetryAfterHeader: "2"}, 4 * time.Second, qpuRetryAfterHeader},
		{
			"live 429: entity beats clienttype",
			map[string]string{
				"x-ms-ratelimit-microsoft.costmanagement-clienttype-retry-after": "10",
				"x-ms-ratelimit-microsoft.costmanagement-entity-retry-after":     "41",
			},
			41 * time.Second, entityRetryAfterHeader,
		},
		{
			"live 429: clienttype only",
			map[string]string{"x-ms-ratelimit-microsoft.costmanagement-clienttype-retry-after": "29"},
			29 * time.Second, clientTypeRetryAfterHeader,
		},
		{"unparseable service header falls back", map[string]string{qpuRetryAfterHeader: "none", "Retry-After": "3"}, 3 * time.Second, "Retry-After"},
		{"fraction rounds up", map[string]string{qpuRetryAfterHeader: "1.2"}, 2 * time.Second, qpuRetryAfterHeader},
		{"zero is absent", map[string]string{qpuRetryAfterHeader: "0"}, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			for k, v := range tt.headers {
				h.Set(k, v)
			}
			wait, header := retryHint(h)
			if wait != tt.wantWait || header != tt.wantHeader {
				t.Errorf("retryHint = (%v, %q), want (%v, %q)", wait, header, tt.wantWait, tt.wantHeader)
			}
		})
	}
}

func TestBackoff_HonoursHintAboveExponentialCapUpToBound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		attempt int
		hint    time.Duration
		want    time.Duration
	}{
		{"no hint: exponential", 0, 0, time.Second},
		{"hint above exponential step honoured", 0, 7 * time.Second, 7 * time.Second},
		{"hint above 30 s honoured", 0, 90 * time.Second, 90 * time.Second},
		{"hint above bound capped", 0, 2 * time.Hour, 5 * time.Minute},
		{"short hint never shortens the exponential step", 5, 2 * time.Second, 30 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := backoff(tt.attempt, tt.hint); got != tt.want {
				t.Errorf("backoff(%d, %v) = %v, want %v", tt.attempt, tt.hint, got, tt.want)
			}
		})
	}
}

// costOKResponse writes a one-row Query API page.
func costOKResponse(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{{Name: "Cost"}, {Name: "ResourceId"}, {Name: "ChargeType"}, {Name: "Currency"}}
	resp.Properties.Rows = [][]any{{1.0, "/subscriptions/s/x", "Usage", "EUR"}}
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		t.Errorf("encode: %v", err)
	}
}

// A 429 carrying the QPU retry-after header is retried after exactly the header's
// wait (not the exponential backoff, not Retry-After), then succeeds.
func TestFetchCostLines_HonoursQPURetryAfterOn429(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set(qpuRetryAfterHeader, "7")
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		costOKResponse(t, w)
	}))
	defer srv.Close()

	c := newTestCostClient(srv.URL)
	waits := recordWaits(&c.wait)

	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	rows, err := c.FetchCostLines(context.Background(), []string{"s"}, from, to)
	if err != nil {
		t.Fatalf("FetchCostLines: %v", err)
	}
	if len(rows) != 1 || calls.Load() != 2 {
		t.Fatalf("rows = %d, calls = %d; want 1 row after 2 calls", len(rows), calls.Load())
	}
	// One pacing wait before the page, then the QPU hint before the retry.
	want := []time.Duration{costRequestInterval, 7 * time.Second}
	if len(*waits) != len(want) || (*waits)[0] != want[0] || (*waits)[1] != want[1] {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// Every Query API POST (each subscription, each nextLink page) is preceded by the
// pacing wait, so back-to-back queries never burst the per-tenant QPU quota.
func TestFetchCostLines_PacesEveryQuery(t *testing.T) {
	t.Parallel()

	srv := newCostTestServer(t) // "good" pages twice
	defer srv.Close()

	c := newTestCostClient(srv.URL)
	waits := recordWaits(&c.wait)

	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	if _, err := c.FetchCostLines(context.Background(), []string{"good", "good"}, from, to); err != nil {
		t.Fatalf("FetchCostLines: %v", err)
	}
	if len(*waits) != 4 {
		t.Fatalf("got %d waits, want 4 (2 subscriptions x 2 pages): %v", len(*waits), *waits)
	}
	for i, d := range *waits {
		if d != costRequestInterval {
			t.Errorf("wait %d = %v, want %v", i, d, costRequestInterval)
		}
	}
}

// A Consumption 429 carrying x-ms-ratelimit-microsoft.consumption-retry-after is
// retried after exactly that wait, then succeeds.
func TestReservationGet_HonoursConsumptionRetryAfterOn429(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set(consumptionRetryAfterHeader, "7")
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if _, err := w.Write([]byte(`{}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	waits := recordWaits(&c.wait)

	if _, err := c.get(context.Background(), srv.URL+"/x"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if calls.Load() != 2 || len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Fatalf("calls = %d, waits = %v; want 2 calls and one 7s wait", calls.Load(), *waits)
	}
}
