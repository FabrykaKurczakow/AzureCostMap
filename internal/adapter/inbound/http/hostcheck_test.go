package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllowHosts(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := AllowHosts(ok, []string{"costmap.example", "[fd00::1]"})

	tests := []struct {
		host string
		want int
	}{
		{"localhost", http.StatusOK},
		{"localhost:8080", http.StatusOK},
		{"LocalHost:8080", http.StatusOK},
		{"127.0.0.1", http.StatusOK},
		{"127.0.0.1:8080", http.StatusOK},
		{"[::1]", http.StatusOK},
		{"[::1]:8080", http.StatusOK},
		{"costmap.example", http.StatusOK},
		{"costmap.example:443", http.StatusOK},
		{"[fd00::1]:8080", http.StatusOK},
		{"evil.example", http.StatusForbidden},
		{"evil.example:8080", http.StatusForbidden},
		{"localhost.evil.example", http.StatusForbidden},
		{"127.0.0.1.nip.io:8080", http.StatusForbidden},
		{"192.168.1.10:8080", http.StatusForbidden},
		{"", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree", nil)
			req.Host = tt.host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("Host %q: status %d, want %d", tt.host, rec.Code, tt.want)
			}
		})
	}
}

// TestAllowHosts_WholeHandler drives the real handler over a loopback listener, so
// the API and /mcp are both behind the check.
func TestAllowHosts_WholeHandler(t *testing.T) {
	t.Parallel()
	h, _, _, _ := mcpFixtureHandler()
	srv := httptest.NewServer(AllowHosts(h.Handler(), []string{"costmap.example"}))
	t.Cleanup(srv.Close)

	get := func(host string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/healthz", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer closeBody(t, resp)
		return resp.StatusCode
	}
	if got := get("localhost:8080"); got != http.StatusOK {
		t.Errorf("api, Host localhost:8080: status %d, want 200", got)
	}
	if got := get("costmap.example"); got != http.StatusOK {
		t.Errorf("api, configured Host: status %d, want 200", got)
	}
	if got := get("evil.example"); got != http.StatusForbidden {
		t.Errorf("api, foreign Host: status %d, want 403", got)
	}
	if got := postMCP(t, srv.URL, func(r *http.Request) { r.Host = "evil.example:8080" }); got != http.StatusForbidden {
		t.Errorf("mcp, foreign Host: status %d, want 403", got)
	}
	if got := postMCP(t, srv.URL, func(r *http.Request) { r.Host = "localhost:8080" }); got != http.StatusOK {
		t.Errorf("mcp, Host localhost:8080: status %d, want 200", got)
	}
	// A same-machine reverse proxy: configured name on a loopback connection.
	if got := postMCP(t, srv.URL, func(r *http.Request) { r.Host = "costmap.example" }); got != http.StatusOK {
		t.Errorf("mcp, configured Host over loopback: status %d, want 200", got)
	}
}
