package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

const (
	shutdownTimeout   = 10 * time.Second
	httpReadTimeout   = 10 * time.Second
	httpWriteTimeout  = 30 * time.Second
	httpIdleTimeout   = 120 * time.Second
	httpHeaderTimeout = 5 * time.Second
	readinessTimeout  = 2 * time.Second
)

// ReadinessChecker reports whether a backing dependency is reachable. The neo4j
// store satisfies it via VerifyConnectivity; the serve readiness probe calls it
// under a short timeout.
type ReadinessChecker interface {
	VerifyConnectivity(ctx context.Context) error
}

// RunSync drives the inbound Syncer port and prints the run's change summary
// to out; a sync whose checks did not run prints nothing (the service logs the
// census line itself).
func RunSync(ctx context.Context, syncer port.Syncer, out io.Writer) error {
	res, err := syncer.Sync(ctx)
	if err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	if res.Summary == nil {
		return nil
	}
	// The sentence builder lives in model so the webhook posts the same text.
	if _, err := fmt.Fprintln(out, model.SummaryLine(*res.Summary)); err != nil {
		return fmt.Errorf("printing sync summary: %w", err)
	}
	return nil
}

// RunReconcile drives the reconcile pass. The composition root builds the
// service + parsed oracle and hands in a closure that runs the comparison, so this
// adapter stays ignorant of the service and excel packages. A reconciliation
// mismatch surfaces as the returned error (non-zero exit).
func RunReconcile(ctx context.Context, reconcile func(context.Context) error) error {
	if err := reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	return nil
}

// RunExport drives the export of one month. The composition root builds the
// export service and the writer and hands in a closure that runs them, as for
// reconcile. A refused month, a failed self-check or a write failure surfaces as
// the returned error (non-zero exit).
func RunExport(ctx context.Context, export func(context.Context) error) error {
	if err := export(ctx); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	return nil
}

// RunServe runs the read-only HTTP server over a graph whose store has already
// opened (and migrations applied) in the composition root. api carries the tree
// JSON API and the embedded web UI; this function adds the orchestrator-facing
// liveness/readiness probes and graceful shutdown around it.
//
// Liveness (GET /healthz) reports only that the process is up. Readiness (GET
// /readyz) pings Neo4j under a short timeout and returns 503 when it is
// unreachable, so an orchestrator does not route traffic to an instance that
// cannot serve the graph. Every other route is delegated to api.
func RunServe(ctx context.Context, addr string, store ReadinessChecker, api http.Handler, logger zerolog.Logger) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           newServeMux(store, api, logger),
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
		ReadHeaderTimeout: httpHeaderTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info().Str("addr", addr).Msg("http server listening (tree api + web ui + healthz/readyz)")
		if lerr := srv.ListenAndServe(); lerr != nil && !errors.Is(lerr, http.ErrServerClosed) {
			errCh <- lerr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		logger.Info().Msg("shutdown signal received")
	case serveErr := <-errCh:
		if serveErr != nil {
			return fmt.Errorf("http server: %w", serveErr)
		}
		return nil
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if sErr := srv.Shutdown(shutdownCtx); sErr != nil {
		return fmt.Errorf("graceful shutdown: %w", sErr)
	}
	if serveErr := <-errCh; serveErr != nil {
		return fmt.Errorf("http server: %w", serveErr)
	}
	return nil
}

// newServeMux builds the serve router: orchestrator-facing liveness (GET /healthz)
// is unconditional; readiness (GET /readyz) pings the store under readinessTimeout
// and reports 503 when Neo4j is unreachable; every other path is delegated to api
// (the tree JSON API plus the embedded web UI).
func newServeMux(store ReadinessChecker, api http.Handler, logger zerolog.Logger) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"status":"ok"}`, logger)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		readyCtx, cancel := context.WithTimeout(r.Context(), readinessTimeout)
		defer cancel()
		if err := store.VerifyConnectivity(readyCtx); err != nil {
			logger.Warn().Err(err).Msg("readiness check failed")
			writeJSON(w, http.StatusServiceUnavailable, `{"status":"unavailable"}`, logger)
			return
		}
		writeJSON(w, http.StatusOK, `{"status":"ok"}`, logger)
	})
	mux.Handle("/", api)
	return mux
}

// writeJSON writes a fixed JSON body with the given status, logging a write
// failure at debug (the response is already committed by then).
func writeJSON(w http.ResponseWriter, status int, body string, logger zerolog.Logger) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		logger.Debug().Err(err).Msg("writing health response")
	}
}
