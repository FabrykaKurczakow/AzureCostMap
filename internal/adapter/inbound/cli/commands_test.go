package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
)

// stubChecker is a ReadinessChecker whose VerifyConnectivity returns err.
type stubChecker struct {
	err error
}

func (s stubChecker) VerifyConnectivity(context.Context) error { return s.err }

// stubAPI is the delegated API handler; the health/readiness probes are served by
// the serve mux itself, so these tests never reach it.
var stubAPI = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
})

func TestRunExport_WrapsError(t *testing.T) {
	t.Parallel()
	errRefused := errors.New("month is not complete")
	err := RunExport(context.Background(), func(context.Context) error { return errRefused })
	if !errors.Is(err, errRefused) {
		t.Fatalf("err = %v, want it to wrap %v", err, errRefused)
	}
	if err := RunExport(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

func TestServeMux_LivenessAlwaysOK(t *testing.T) {
	t.Parallel()

	// Liveness must not depend on the store: even an unreachable store returns 200.
	mux := newServeMux(stubChecker{err: errors.New("neo4j down")}, stubAPI, zerolog.Nop())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", http.NoBody)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("liveness status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestServeMux_Readiness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		checkErr   error
		wantStatus int
	}{
		{"db reachable returns 200", nil, http.StatusOK},
		{"db unreachable returns 503", errors.New("neo4j down"), http.StatusServiceUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mux := newServeMux(stubChecker{err: tt.checkErr}, stubAPI, zerolog.Nop())

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/readyz", http.NoBody)
			mux.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("readiness status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}
