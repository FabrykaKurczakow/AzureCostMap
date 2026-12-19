package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeUtilisation implements UtilisationProvider with canned results.
type fakeUtilisation struct {
	report service.UtilisationReport
	err    error
}

func (f *fakeUtilisation) Utilisation(_ context.Context) (service.UtilisationReport, error) {
	return f.report, f.err
}

func getUtilisation(t *testing.T, f *fakeUtilisation) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHandler(&fakeTree{}, &fakeTree{}, &fakeRecs{}, &fakeGraph{}, &fakeBudget{}, f, fstest.MapFS{}, zerolog.Nop()).Handler()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/reservations/utilisation", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandleReservationUtilisation_Shape(t *testing.T) {
	t.Parallel()
	f := &fakeUtilisation{report: service.UtilisationReport{Orders: []model.OrderUtilisation{{
		OrderID: "0a1b2c3d-aaaa-bbbb-cccc-000000000001", ShortID: "0a1b2c3d", SKU: "Standard_B2ats_v2", Currency: "EUR",
		Months: []model.ReservationUtilisation{
			{Key: "k1", OrderID: "0a1b2c3d-aaaa-bbbb-cccc-000000000001", BillingPeriod: "2026-09",
				Purchase: 10, Used: 10, UtilPct: 100, Currency: "EUR", ProvisioningState: "Succeeded"},
			{Key: "k2", OrderID: "0a1b2c3d-aaaa-bbbb-cccc-000000000001", BillingPeriod: "2026-11",
				Purchase: 12.5, Used: 9.3875, Waste: 3.1125, UtilPct: 75.1, Currency: "EUR"},
		},
	}}}}
	rec := getUtilisation(t, f)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	// Exact wire bytes: every served field, nothing else (no key, no per-month
	// currency, no provisioning state), months only where held; no summary → no field.
	want := `{"billing_currency":"EUR","orders":[{"order_id":"0a1b2c3d-aaaa-bbbb-cccc-000000000001","short_id":"0a1b2c3d",` +
		`"sku":"Standard_B2ats_v2","currency":"EUR","months":[` +
		`{"billing_period":"2026-09","purchase_amount":10,"used_amount":10,"waste_amount":0,"util_pct":100},` +
		`{"billing_period":"2026-11","purchase_amount":12.5,"used_amount":9.3875,"waste_amount":3.1125,"util_pct":75.1}]}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

// TestHandleReservationUtilisation_Summary: the summary field's exact
// wire bytes, one entry per currency, shown even with no orders' months listed.
func TestHandleReservationUtilisation_Summary(t *testing.T) {
	t.Parallel()
	f := &fakeUtilisation{report: service.UtilisationReport{Summary: &model.UtilisationSummary{
		BillingPeriod: "2026-11",
		ByCurrency: []model.CurrencyUtilisation{
			{Currency: "EUR", Orders: 2, Purchase: 12, Used: 9, Waste: 3, UtilPct: 75},
			{Currency: "USD", Orders: 1, Purchase: 8, Used: 8, Waste: 0, UtilPct: 100},
		},
	}}}
	rec := getUtilisation(t, f)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	want := `{"billing_currency":"EUR","orders":[],"summary":{"billing_period":"2026-11","by_currency":[` +
		`{"currency":"EUR","orders":2,"purchase_amount":12,"used_amount":9,"waste_amount":3,"util_pct":75},` +
		`{"currency":"USD","orders":1,"purchase_amount":8,"used_amount":8,"waste_amount":0,"util_pct":100}]}}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestHandleReservationUtilisation_EmptyIsArray(t *testing.T) {
	t.Parallel()
	for _, orders := range [][]model.OrderUtilisation{nil, {}} {
		rec := getUtilisation(t, &fakeUtilisation{report: service.UtilisationReport{Orders: orders}})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"billing_currency":"EUR","orders":[]}` {
			t.Fatalf("body = %s, want {\"orders\":[]}", got)
		}
	}
}

func TestHandleReservationUtilisation_ErrorIs500WithoutCause(t *testing.T) {
	t.Parallel()
	rec := getUtilisation(t, &fakeUtilisation{err: errors.New("neo4j: secret detail")})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	var body errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error != "reading reservation utilisation" {
		t.Fatalf("error = %q, want the client-safe message", body.Error)
	}
}
