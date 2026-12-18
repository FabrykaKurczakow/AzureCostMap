package azure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// Header names below are spelled out as they appeared on live Query API responses.
const (
	liveEntityRemaining     = "x-ms-ratelimit-remaining-microsoft.costmanagement-entity-requests"
	liveClientTypeRemaining = "x-ms-ratelimit-remaining-microsoft.costmanagement-clienttype-requests"
	liveEntityRetryAfter    = "x-ms-ratelimit-microsoft.costmanagement-entity-retry-after"
	liveClientRetryAfter    = "x-ms-ratelimit-microsoft.costmanagement-clienttype-retry-after"
)

func TestRemainingRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in     string
		want   int
		wantOK bool
	}{
		{"DefaultQuota:3", 3, true},
		{"DefaultQuota:0", 0, true},
		{"DefaultQuota:1025", 1025, true},
		{"A:5, B:2", 2, true},
		{"", 0, false},
		{"none", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, ok := remainingRequests(tt.in)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("remainingRequests(%q) = (%d, %v), want (%d, %v)", tt.in, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestQuotaPause(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		headers    map[string]string
		want       time.Duration
		wantHeader string
	}{
		{"no counters", nil, 0, ""},
		{"quota left", map[string]string{liveEntityRemaining: "DefaultQuota:1", liveClientTypeRemaining: "DefaultQuota:1025"}, 0, ""},
		{"entity exhausted, retry-after given", map[string]string{liveEntityRemaining: "DefaultQuota:0", liveEntityRetryAfter: "23"}, 23 * time.Second, liveEntityRetryAfter},
		{"entity exhausted, no retry-after: fallback", map[string]string{liveEntityRemaining: "DefaultQuota:0"}, quotaResetFallback, liveEntityRemaining},
		{"clienttype exhausted, retry-after given", map[string]string{liveClientTypeRemaining: "DefaultQuota:0", liveClientRetryAfter: "29"}, 29 * time.Second, liveClientRetryAfter},
		{
			// Live: entity at 0 with only the clienttype retry-after present. The
			// entity fallback (60 s) wins over clienttype's 19 s.
			"both exhausted, largest wins",
			map[string]string{liveEntityRemaining: "DefaultQuota:0", liveClientTypeRemaining: "DefaultQuota:0", liveClientRetryAfter: "19"},
			quotaResetFallback, liveEntityRemaining,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			for k, v := range tt.headers {
				h.Set(k, v)
			}
			got, from := quotaPause(h)
			if got != tt.want || from != tt.wantHeader {
				t.Errorf("quotaPause = (%v, %q), want (%v, %q)", got, from, tt.want, tt.wantHeader)
			}
		})
	}
}

// A successful response reporting the entity quota at 0 makes the NEXT request
// (here the next subscription) wait for the quota to reset, instead of spending a
// request on a certain 429.
func TestFetchCostLines_PausesWhenEntityQuotaExhausted(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set(liveEntityRemaining, "DefaultQuota:0")
			w.Header().Set(liveEntityRetryAfter, "9")
		} else {
			w.Header().Set(liveEntityRemaining, "DefaultQuota:3")
		}
		costOKResponse(t, w)
	}))
	defer srv.Close()

	c := newTestCostClient(srv.URL)
	waits := recordWaits(&c.wait)

	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	if _, err := c.FetchCostLines(context.Background(), []string{"s1", "s2", "s3"}, from, to); err != nil {
		t.Fatalf("FetchCostLines: %v", err)
	}
	want := []time.Duration{costRequestInterval, 9 * time.Second, costRequestInterval}
	if len(*waits) != len(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
	for i := range want {
		if (*waits)[i] != want[i] {
			t.Fatalf("waits = %v, want %v", *waits, want)
		}
	}
}

// The reservation client's GETs (benefitRecommendations is Cost Management) wait
// out an exhausted quota after a success, and retry a 429 after the quota pause
// when it is longer than the retry-after headers.
func TestReservationGet_QuotaPause(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		status    int
		headers   map[string]string
		wantWaits []time.Duration
		wantCalls int32
	}{
		{"success with quota left: no pause", http.StatusOK, map[string]string{liveEntityRemaining: "DefaultQuota:2"}, nil, 1},
		{"success with entity at 0: pause before returning", http.StatusOK, map[string]string{liveEntityRemaining: "DefaultQuota:0", liveEntityRetryAfter: "9"}, []time.Duration{9 * time.Second}, 1},
		{
			"429 with entity at 0 and only clienttype retry-after: fallback",
			http.StatusTooManyRequests,
			map[string]string{liveClientRetryAfter: "19", liveClientTypeRemaining: "DefaultQuota:0", liveEntityRemaining: "DefaultQuota:0"},
			[]time.Duration{quotaResetFallback}, 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					for k, v := range tt.headers {
						w.Header().Set(k, v)
					}
					w.WriteHeader(tt.status)
					if tt.status != http.StatusOK {
						return
					}
				}
				if _, err := w.Write([]byte(`{}`)); err != nil {
					t.Errorf("write: %v", err)
				}
			}))
			defer srv.Close()

			c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
			waits := recordWaits(&c.wait)

			if _, err := c.get(context.Background(), srv.URL+"/subscriptions/x/providers/Microsoft.CostManagement/benefitRecommendations"); err != nil {
				t.Fatalf("get: %v", err)
			}
			if calls.Load() != tt.wantCalls || len(*waits) != len(tt.wantWaits) {
				t.Fatalf("calls = %d, waits = %v; want %d calls, waits %v", calls.Load(), *waits, tt.wantCalls, tt.wantWaits)
			}
			for i := range tt.wantWaits {
				if (*waits)[i] != tt.wantWaits[i] {
					t.Fatalf("waits = %v, want %v", *waits, tt.wantWaits)
				}
			}
		})
	}
}

// Live-shaped 429s are retried after the quota's own wait, never the 1 s
// exponential step that burned the entity quota further.
func TestFetchCostLines_429WaitsForQuota(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		headers map[string]string
		want    time.Duration
	}{
		{
			// First request of the live run: client-type quota already exhausted.
			"clienttype exhausted at run start",
			map[string]string{liveClientRetryAfter: "29", liveClientTypeRemaining: "DefaultQuota:0", liveEntityRemaining: "DefaultQuota:3"},
			29 * time.Second,
		},
		{
			"entity and clienttype retry-after: largest",
			map[string]string{liveClientRetryAfter: "10", liveEntityRetryAfter: "41", liveClientTypeRemaining: "DefaultQuota:0", liveEntityRemaining: "DefaultQuota:0"},
			41 * time.Second,
		},
		{
			"entity at 0 without its retry-after: fallback beats clienttype",
			map[string]string{liveClientRetryAfter: "19", liveClientTypeRemaining: "DefaultQuota:0", liveEntityRemaining: "DefaultQuota:0"},
			quotaResetFallback,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					for k, v := range tt.headers {
						w.Header().Set(k, v)
					}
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
			if _, err := c.FetchCostLines(context.Background(), []string{"s"}, from, to); err != nil {
				t.Fatalf("FetchCostLines: %v", err)
			}
			if len(*waits) != 2 || (*waits)[0] != costRequestInterval || (*waits)[1] != tt.want {
				t.Fatalf("waits = %v, want [%v %v]", *waits, costRequestInterval, tt.want)
			}
		})
	}
}
