package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

func newCatalogClient(t *testing.T, baseURL string) *ReservationClient {
	t.Helper()
	c := NewReservationClient(ReservationConfig{TokenProvider: fakeToken{}, Timeout: 10 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	return c
}

// The derivation reads the RECORDED fixture under testdata/catalogs/ — not a
// CSV or a hardcode. The fixture is served via httptest, FetchReservationCatalog
// decodes it, and model.DeriveISFFamilies derives the :ISFFamily set from it.
func TestFetchReservationCatalog_DerivesFromRecordedFixture(t *testing.T) {
	t.Parallel()

	fixture, err := os.ReadFile("testdata/catalogs/reservation_catalog.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/providers/Microsoft.Capacity/catalogs") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("reservedResourceType"); got != "VirtualMachines" {
			t.Errorf("reservedResourceType = %q, want VirtualMachines", got)
		}
		if got := r.URL.Query().Get("location"); got != "polandcentral" {
			t.Errorf("location = %q, want polandcentral", got)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(fixture); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	c := newCatalogClient(t, srv.URL)
	rows, err := c.FetchReservationCatalog(context.Background(), "sub-1", "polandcentral", "VirtualMachines")
	if err != nil {
		t.Fatalf("FetchReservationCatalog: %v", err)
	}
	if len(rows) != 14 {
		t.Fatalf("got %d rows, want 14 (all ISF-eligible fixture SKUs)", len(rows))
	}
	// Rows are stamped with the lowercased region + reservedResourceType.
	for _, row := range rows {
		if row.Region != "polandcentral" {
			t.Errorf("row %q region = %q, want polandcentral", row.ArmSKUName, row.Region)
		}
		if row.ReservedResourceType != "virtualmachines" {
			t.Errorf("row %q reservedResourceType = %q, want virtualmachines", row.ArmSKUName, row.ReservedResourceType)
		}
	}

	families, err := model.DeriveISFFamilies(rows)
	if err != nil {
		t.Fatalf("DeriveISFFamilies: %v", err)
	}
	if len(families) != 4 {
		t.Fatalf("got %d families, want 4 (DSv2, Dv2, Esv4, Ev4)", len(families))
	}
	// DSv2 Series derived from the fixture has DS4_v2 ratio 8.
	if group, ok := model.MatchSKUToFamily("Standard_DS4_v2", families); !ok || group != "DSv2 Series" {
		t.Errorf("Standard_DS4_v2 -> (%q,%v), want (DSv2 Series,true)", group, ok)
	}
}

// Paging — a nextLink on page 1 lands all pages.
func TestFetchReservationCatalog_FollowsNextLink(t *testing.T) {
	t.Parallel()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var resp catalogResponse
		if r.URL.Query().Get("page") == "2" {
			resp.Value = []catalogItem{{
				ResourceType: "VirtualMachines", Name: "Standard_DS2_v2",
				SKUProperties: []catalogSKUPropKV{
					{Name: skuPropAutofitGroup, Value: "DSv2 Series"},
					{Name: skuPropAutofitRatio, Value: "2"},
				},
			}}
		} else {
			resp.Value = []catalogItem{{
				ResourceType: "VirtualMachines", Name: "Standard_DS1_v2",
				SKUProperties: []catalogSKUPropKV{
					{Name: skuPropAutofitGroup, Value: "DSv2 Series"},
					{Name: skuPropAutofitRatio, Value: "1"},
				},
			}}
			resp.NextLink = srv.URL + "/subscriptions/x/providers/Microsoft.Capacity/catalogs?api-version=2022-11-01&page=2"
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newCatalogClient(t, srv.URL)
	rows, err := c.FetchReservationCatalog(context.Background(), "x", "polandcentral", "VirtualMachines")
	if err != nil {
		t.Fatalf("FetchReservationCatalog: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (paged twice via nextLink)", len(rows))
	}
}

// A 429 retries via the shared wait seam (no real sleep) and the second
// request succeeds.
func TestFetchReservationCatalog_RetriesOn429(t *testing.T) {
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
		resp := catalogResponse{Value: []catalogItem{{
			ResourceType: "VirtualMachines", Name: "Standard_DS1_v2",
			SKUProperties: []catalogSKUPropKV{
				{Name: skuPropAutofitGroup, Value: "DSv2 Series"},
				{Name: skuPropAutofitRatio, Value: "1"},
			},
		}}}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newCatalogClient(t, srv.URL)
	var waitCalls int
	c.wait = func(_ context.Context, _ time.Duration) error {
		waitCalls++
		return nil
	}

	rows, err := c.FetchReservationCatalog(context.Background(), "x", "polandcentral", "VirtualMachines")
	if err != nil {
		t.Fatalf("FetchReservationCatalog: %v", err)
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

// A catalog item with a group but a missing/empty/unparseable/non-positive
// ratio FAILS LOUD — never an emitted 0/None ratio.
func TestFetchReservationCatalog_HalfPopulatedFailsLoud(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ratioKV  []catalogSKUPropKV
		hasRatio bool
		ratioVal string
	}{
		{name: "missing ratio property", hasRatio: false},
		{name: "empty ratio", hasRatio: true, ratioVal: ""},
		{name: "unparseable ratio", hasRatio: true, ratioVal: "abc"},
		{name: "zero ratio", hasRatio: true, ratioVal: "0"},
		{name: "negative ratio", hasRatio: true, ratioVal: "-2"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			props := []catalogSKUPropKV{{Name: skuPropAutofitGroup, Value: "DSv2 Series"}}
			if tt.hasRatio {
				props = append(props, catalogSKUPropKV{Name: skuPropAutofitRatio, Value: tt.ratioVal})
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				resp := catalogResponse{Value: []catalogItem{{
					ResourceType: "VirtualMachines", Name: "Standard_DS1_v2", SKUProperties: props,
				}}}
				if err := json.NewEncoder(w).Encode(resp); err != nil {
					t.Errorf("encode: %v", err)
				}
			}))
			defer srv.Close()

			c := newCatalogClient(t, srv.URL)
			rows, err := c.FetchReservationCatalog(context.Background(), "x", "polandcentral", "VirtualMachines")
			if err == nil {
				t.Fatalf("expected a fail-loud error, got nil (rows=%v)", rows)
			}
			if !errors.Is(err, errIncompleteISFEntry) {
				t.Fatalf("error %q does not wrap errIncompleteISFEntry", err)
			}
			if !strings.Contains(err.Error(), "Standard_DS1_v2") {
				t.Errorf("error %q does not name the offending sku", err)
			}
			if rows != nil {
				t.Errorf("expected no rows on fail-loud, got %v", rows)
			}
		})
	}
}

// An item with NO group at all is skipped (not every catalog SKU is ISF-eligible) —
// not an error.
func TestFetchReservationCatalog_SkipsNonISFItems(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := catalogResponse{Value: []catalogItem{
			{ResourceType: "VirtualMachines", Name: "Standard_F1", SKUProperties: []catalogSKUPropKV{
				{Name: "SomeOtherProperty", Value: "x"},
			}},
			{ResourceType: "VirtualMachines", Name: "Standard_DS1_v2", SKUProperties: []catalogSKUPropKV{
				{Name: skuPropAutofitGroup, Value: "DSv2 Series"},
				{Name: skuPropAutofitRatio, Value: "1"},
			}},
		}}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newCatalogClient(t, srv.URL)
	rows, err := c.FetchReservationCatalog(context.Background(), "x", "polandcentral", "VirtualMachines")
	if err != nil {
		t.Fatalf("FetchReservationCatalog: %v", err)
	}
	if len(rows) != 1 || rows[0].ArmSKUName != "Standard_DS1_v2" {
		t.Fatalf("got %+v, want exactly the ISF-eligible Standard_DS1_v2 row", rows)
	}
}
