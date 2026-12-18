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

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// loadCostFixture reads the captured Query API response fixture.
func loadCostFixture(t *testing.T) costQueryResponse {
	t.Helper()
	raw, err := os.ReadFile("testdata/cost_query_response.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var resp costQueryResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decoding fixture: %v", err)
	}
	return resp
}

func TestParseCostRows_MapsColumnsByName(t *testing.T) {
	t.Parallel()

	resp := loadCostFixture(t)
	rows, err := parseCostRows(&resp, "SUB-UPPER")
	if err != nil {
		t.Fatalf("parseCostRows: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(rows))
	}

	tests := []struct {
		name        string
		idx         int
		wantAmount  float64
		wantCharge  string
		wantMeter   string
		wantPricing string
		wantResIDIn string // substring expected in the (lowercased) resource id
		wantEmptyID bool
	}{
		{name: "usage row maps Cost to EUR and lowercases id", idx: 0, wantAmount: 6420.35, wantCharge: "Usage", wantMeter: "Azure Database for PostgreSQL", wantPricing: "OnDemand", wantResIDIn: "/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-data/"},
		{name: "reservation purchase row", idx: 1, wantAmount: 2187.40, wantCharge: "Purchase", wantMeter: "", wantPricing: "", wantResIDIn: "/providers/microsoft.capacity/reservationorders/"},
		{name: "empty resource id row", idx: 2, wantAmount: 12.34, wantCharge: "Usage", wantMeter: "Bandwidth", wantPricing: "OnDemand", wantEmptyID: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := rows[tt.idx]
			if row.Amount != tt.wantAmount {
				t.Errorf("Amount = %v, want %v", row.Amount, tt.wantAmount)
			}
			if row.ChargeType != tt.wantCharge {
				t.Errorf("ChargeType = %q, want %q", row.ChargeType, tt.wantCharge)
			}
			if row.MeterCategory != tt.wantMeter {
				t.Errorf("MeterCategory = %q, want %q", row.MeterCategory, tt.wantMeter)
			}
			if row.PricingModel != tt.wantPricing {
				t.Errorf("PricingModel = %q, want %q", row.PricingModel, tt.wantPricing)
			}
			if row.Currency != "EUR" {
				t.Errorf("Currency = %q, want EUR", row.Currency)
			}
			if row.SubscriptionID != "sub-upper" {
				t.Errorf("SubscriptionID = %q, want lowercased sub-upper", row.SubscriptionID)
			}
			if tt.wantEmptyID {
				if row.ResourceID != "" {
					t.Errorf("ResourceID = %q, want empty", row.ResourceID)
				}
				return
			}
			if row.ResourceID != strings.ToLower(row.ResourceID) {
				t.Errorf("ResourceID not lowercased: %q", row.ResourceID)
			}
			if !strings.Contains(row.ResourceID, tt.wantResIDIn) {
				t.Errorf("ResourceID = %q, want to contain %q", row.ResourceID, tt.wantResIDIn)
			}
		})
	}
}

func TestParseCostRows_ReadsMeterSubCategoryByName(t *testing.T) {
	t.Parallel()

	// MeterSubCategory placed BEFORE MeterCategory and away from a fixed position to
	// prove it is read by NAME, not by index. Two rows of one fused DB resource: a
	// compute (vCore) meter and a storage meter.
	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{
		{Name: "Cost", Type: "Number"},
		{Name: "MeterSubCategory", Type: "String"},
		{Name: "ResourceId", Type: "String"},
		{Name: "ChargeType", Type: "String"},
		{Name: "MeterCategory", Type: "String"},
		{Name: "PricingModel", Type: "String"},
		{Name: "Currency", Type: "String"},
	}
	resp.Properties.Rows = [][]any{
		{213.42, "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute", "/subscriptions/S/db", "Usage", "Azure Database for PostgreSQL", "OnDemand", "EUR"},
		{47.23, "Az DB for PostgreSQL Flexible Server Storage", "/subscriptions/S/db", "Usage", "Azure Database for PostgreSQL", "OnDemand", "EUR"},
	}

	rows, err := parseCostRows(&resp, "sub")
	if err != nil {
		t.Fatalf("parseCostRows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].MeterSubCategory != "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute" {
		t.Errorf("row 0 MeterSubCategory = %q, want the compute submeter", rows[0].MeterSubCategory)
	}
	if rows[1].MeterSubCategory != "Az DB for PostgreSQL Flexible Server Storage" {
		t.Errorf("row 1 MeterSubCategory = %q, want the storage submeter", rows[1].MeterSubCategory)
	}
	// A page without the MeterSubCategory column reads it as empty (fail-safe).
	bare := costQueryResponse{}
	bare.Properties.Columns = []costColumn{
		{Name: "Cost", Type: "Number"},
		{Name: "ResourceId", Type: "String"},
		{Name: "ChargeType", Type: "String"},
		{Name: "Currency", Type: "String"},
	}
	bare.Properties.Rows = [][]any{{1.0, "/subscriptions/S/x", "Usage", "EUR"}}
	bareRows, err := parseCostRows(&bare, "sub")
	if err != nil {
		t.Fatalf("parseCostRows (bare): %v", err)
	}
	if bareRows[0].MeterSubCategory != "" {
		t.Errorf("MeterSubCategory = %q, want empty when column absent", bareRows[0].MeterSubCategory)
	}
}

func TestParseCostRows_ReadsMeterByName(t *testing.T) {
	t.Parallel()

	// Meter (MeterName) is the storage-operations discriminator. Placed away from a
	// fixed position to prove it is read by NAME, not index. A storage row carrying a
	// "Read Operations" Meter must round-trip onto CostRow.Meter so CoarseCategory can
	// split it into the operations leaf.
	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{
		{Name: "Cost", Type: "Number"},
		{Name: "Meter", Type: "String"},
		{Name: "ResourceId", Type: "String"},
		{Name: "ChargeType", Type: "String"},
		{Name: "MeterCategory", Type: "String"},
		{Name: "MeterSubCategory", Type: "String"},
		{Name: "PricingModel", Type: "String"},
		{Name: "Currency", Type: "String"},
	}
	resp.Properties.Rows = [][]any{
		{9.35, "Read Operations", "/subscriptions/S/sa", "Usage", "Storage", "General Block Blob", "OnDemand", "EUR"},
		{142.60, "LRS Data Stored", "/subscriptions/S/sa", "Usage", "Storage", "General Block Blob", "OnDemand", "EUR"},
	}

	rows, err := parseCostRows(&resp, "sub")
	if err != nil {
		t.Fatalf("parseCostRows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].Meter != "Read Operations" {
		t.Errorf("row 0 Meter = %q, want %q", rows[0].Meter, "Read Operations")
	}
	if rows[1].Meter != "LRS Data Stored" {
		t.Errorf("row 1 Meter = %q, want %q", rows[1].Meter, "LRS Data Stored")
	}
	// A page without the Meter column reads it as empty (fail-safe): CoarseCategory
	// then keeps the pre-split storage attribution.
	bare := costQueryResponse{}
	bare.Properties.Columns = []costColumn{
		{Name: "Cost", Type: "Number"},
		{Name: "ResourceId", Type: "String"},
		{Name: "ChargeType", Type: "String"},
		{Name: "Currency", Type: "String"},
	}
	bare.Properties.Rows = [][]any{{1.0, "/subscriptions/S/x", "Usage", "EUR"}}
	bareRows, err := parseCostRows(&bare, "sub")
	if err != nil {
		t.Fatalf("parseCostRows (bare): %v", err)
	}
	if bareRows[0].Meter != "" {
		t.Errorf("Meter = %q, want empty when column absent", bareRows[0].Meter)
	}
}

func TestParseCostRows_MissingCostColumnErrors(t *testing.T) {
	t.Parallel()

	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{{Name: "ResourceId", Type: "String"}, {Name: "ChargeType", Type: "String"}}
	resp.Properties.Rows = [][]any{{"id", "Usage"}}
	if _, err := parseCostRows(&resp, "sub"); err == nil {
		t.Fatal("expected an error when the Cost column is absent")
	}
}

// costPage builds a monthly Query API page with the given columns and rows.
func costPage(columns []string, rows ...[]any) *costQueryResponse {
	resp := &costQueryResponse{}
	for _, c := range columns {
		resp.Properties.Columns = append(resp.Properties.Columns, costColumn{Name: c})
	}
	resp.Properties.Rows = rows
	return resp
}

func TestParseCostRows_AcceptsPLN(t *testing.T) {
	t.Parallel()
	rows, err := parseCostRows(costPage([]string{"Cost", "ResourceId", "ChargeType", "Currency"},
		[]any{42.5, "/subscriptions/S/x", "Usage", "pln"}), "sub")
	if err != nil || len(rows) != 1 || rows[0].Currency != "PLN" {
		t.Fatalf("rows = %+v, err %v; want one PLN row", rows, err)
	}
}

func TestParseCostRows_MissingCurrencyColumnFails(t *testing.T) {
	t.Parallel()
	_, err := parseCostRows(costPage([]string{"Cost", "ResourceId", "ChargeType"},
		[]any{42.5, "/subscriptions/S/x", "Usage"}), "sub")
	if !errors.Is(err, model.ErrNoCurrency) {
		t.Fatalf("err = %v, want ErrNoCurrency", err)
	}
}

func TestParseCostRows_BlankCurrencyCellFails(t *testing.T) {
	t.Parallel()
	_, err := parseCostRows(costPage([]string{"Cost", "ResourceId", "ChargeType", "Currency"},
		[]any{42.5, "/subscriptions/S/x", "Usage", ""}), "sub")
	if !errors.Is(err, model.ErrNoCurrency) || !strings.Contains(err.Error(), "/subscriptions/s/x") {
		t.Fatalf("err = %v, want ErrNoCurrency naming the resource", err)
	}
}

func TestParseCostRows_EmptyPageWithoutColumnsOK(t *testing.T) {
	t.Parallel()
	rows, err := parseCostRows(costPage([]string{"Cost", "ChargeType"}), "sub")
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows = %+v, err %v; want no rows and no error", rows, err)
	}
}

func TestParseDailyRows_AcceptsJPY(t *testing.T) {
	t.Parallel()
	rows, err := parseDailyRows(costPage([]string{"Cost", "UsageDate", "ChargeType", "Currency"},
		[]any{1234.0, 20261201.0, "Usage", "JPY"}))
	if err != nil || len(rows) != 1 || rows[0].Currency != "JPY" || rows[0].Amount != 1234 {
		t.Fatalf("rows = %+v, err %v; want one 1234 JPY row", rows, err)
	}
}

// TestParseDailyRows_CurrencyFailuresAreErrNoCurrency: every daily currency failure is
// wrapped in ErrNoCurrency, so the forecast pass treats it as fatal, not as a soft
// fetch error.
func TestParseDailyRows_CurrencyFailuresAreErrNoCurrency(t *testing.T) {
	t.Parallel()
	for name, page := range map[string]*costQueryResponse{
		"missing column": costPage([]string{"Cost", "UsageDate", "ChargeType"}, []any{1.0, 20261201.0, "Usage"}),
		"blank cell":     costPage([]string{"Cost", "UsageDate", "ChargeType", "Currency"}, []any{1.0, 20261201.0, "Usage", ""}),
		"not a code":     costPage([]string{"Cost", "UsageDate", "ChargeType", "Currency"}, []any{1.0, 20261201.0, "Usage", "EURO"}),
	} {
		if _, err := parseDailyRows(page); !errors.Is(err, model.ErrNoCurrency) {
			t.Errorf("%s: err = %v, want ErrNoCurrency", name, err)
		}
	}
}

func TestParseCostRows_WrongCostCellTypeErrors(t *testing.T) {
	t.Parallel()

	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{
		{Name: "Cost", Type: "Number"},
		{Name: "ResourceId", Type: "String"},
		{Name: "ChargeType", Type: "String"},
		{Name: "Currency", Type: "String"},
	}
	// Cost cell is a string rather than a JSON number — cellFloat must error
	// rather than silently treating it as zero.
	resp.Properties.Rows = [][]any{{"12.34", "/subscriptions/S/x", "Usage", "EUR"}}

	if _, err := parseCostRows(&resp, "sub"); err == nil {
		t.Fatal("expected an error when the Cost cell is a wrong type")
	}
}

func TestParseCostRows_ColumnOrderIndependent(t *testing.T) {
	t.Parallel()

	// Columns in a different order than the fixture: name-based mapping must still
	// read the right cells.
	resp := costQueryResponse{}
	resp.Properties.Columns = []costColumn{
		{Name: "ChargeType", Type: "String"},
		{Name: "Currency", Type: "String"},
		{Name: "ResourceId", Type: "String"},
		{Name: "Cost", Type: "Number"},
	}
	resp.Properties.Rows = [][]any{{"Usage", "EUR", "/subscriptions/S/x", 42.5}}
	rows, err := parseCostRows(&resp, "sub")
	if err != nil {
		t.Fatalf("parseCostRows: %v", err)
	}
	if rows[0].Amount != 42.5 || rows[0].ChargeType != "Usage" || rows[0].ResourceID != "/subscriptions/s/x" {
		t.Fatalf("name-based mapping wrong: %+v", rows[0])
	}
	// PricingModel column is absent here, so it reads as empty.
	if rows[0].PricingModel != "" {
		t.Errorf("PricingModel = %q, want empty (column absent)", rows[0].PricingModel)
	}
}

// newCostTestServer returns a Query API stub: subscription "bad" returns a
// non-retryable 403 (exercising the failure path without driving the slow
// throttling backoff loop), while subscription "good" pages twice — its first
// page carries a nextLink, the second does not.
func newCostTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/subscriptions/bad/") {
			w.WriteHeader(http.StatusForbidden)
			if _, werr := w.Write([]byte(`{"error":"forbidden"}`)); werr != nil {
				t.Fatalf("write: %v", werr)
			}
			return
		}
		resp := costQueryResponse{}
		resp.Properties.Columns = []costColumn{{Name: "Cost"}, {Name: "ResourceId"}, {Name: "ChargeType"}, {Name: "Currency"}}
		if r.URL.Query().Get("page") == "2" {
			resp.Properties.Rows = [][]any{{2.0, "/subscriptions/good/x/b", "Usage", "EUR"}}
		} else {
			resp.Properties.Rows = [][]any{{1.0, "/subscriptions/good/x/a", "Usage", "EUR"}}
			resp.Properties.NextLink = srv.URL + "/subscriptions/good/providers/Microsoft.CostManagement/query?api-version=2023-11-01&page=2"
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}))
	return srv
}

func TestFetchCostLines_AbortsOnPartialFetch(t *testing.T) {
	t.Parallel()

	srv := newCostTestServer(t)
	defer srv.Close()

	c := newTestCostClient(srv.URL)

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	rows, err := c.FetchCostLines(context.Background(), []string{"good", "bad"}, from, to)

	if err == nil {
		t.Fatal("expected a non-nil error when a subscription fails")
	}
	if !errors.Is(err, errIncompleteFetch) {
		t.Fatalf("error %q does not wrap errIncompleteFetch", err)
	}
	if !strings.Contains(err.Error(), "bad") {
		t.Errorf("error %q does not name the failed subscription %q", err, "bad")
	}
	if !strings.Contains(err.Error(), "1 of 2") {
		t.Errorf("error %q does not count the failed subscription (want \"1 of 2\")", err)
	}
	// No partial rows may leak: the good subscription's rows must be withheld so
	// the ingestion-conservation reference is not silently truncated.
	if len(rows) != 0 {
		t.Fatalf("got %d rows, want 0 — a partial fetch must return no rows", len(rows))
	}
}

func TestFetchCostLines_FollowsNextLinkOnSuccess(t *testing.T) {
	t.Parallel()

	srv := newCostTestServer(t)
	defer srv.Close()

	c := newTestCostClient(srv.URL)

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	rows, err := c.FetchCostLines(context.Background(), []string{"good"}, from, to)

	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (good sub paged twice via nextLink)", len(rows))
	}
}

// TestFetchDailyCosts checks the request shape (Daily, grouped by ChargeType only —
// no ResourceId), the yyyymmdd Number UsageDate parse, the fan-out across
// subscriptions, and that one failed subscription fails the whole call.
func TestFetchDailyCosts(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body costQueryBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.Type != "ActualCost" || body.Dataset.Granularity != "Daily" ||
			len(body.Dataset.Grouping) != 1 || body.Dataset.Grouping[0].Name != "ChargeType" {
			t.Errorf("request body = %+v, want ActualCost/Daily grouped by ChargeType only", body)
		}
		if strings.Contains(r.URL.Path, "/subscriptions/bad/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		resp := costQueryResponse{}
		resp.Properties.Columns = []costColumn{{Name: "Cost"}, {Name: "ChargeType"}, {Name: "UsageDate"}, {Name: "Currency"}}
		resp.Properties.Rows = [][]any{{1.5, "Usage", 20261201.0, "EUR"}, {612.30, "Purchase", 20261202.0, "EUR"}}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()

	c := newTestCostClient(srv.URL)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)

	rows, err := c.FetchDailyCosts(context.Background(), []string{"s1", "s2"}, from, to)
	if err != nil {
		t.Fatalf("FetchDailyCosts: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4 (2 per subscription)", len(rows))
	}
	if !rows[0].Date.Equal(from) || rows[0].ChargeType != "Usage" || rows[0].Amount != 1.5 {
		t.Errorf("row 0 = %+v, want 2026-12-01 Usage 1.5", rows[0])
	}
	if rows[1].Date.Day() != 2 || rows[1].ChargeType != "Purchase" {
		t.Errorf("row 1 = %+v, want 2026-12-02 Purchase", rows[1])
	}

	if _, err := c.FetchDailyCosts(context.Background(), []string{"s1", "bad"}, from, to); err == nil {
		t.Fatal("expected an error when one subscription fails")
	}
}

func TestParseDailyRows_StringUsageDateErrors(t *testing.T) {
	t.Parallel()
	resp := &costQueryResponse{}
	resp.Properties.Columns = []costColumn{{Name: "Cost"}, {Name: "ChargeType"}, {Name: "UsageDate"}}
	resp.Properties.Rows = [][]any{{1.0, "Usage", "2026-12-01"}}
	if _, err := parseDailyRows(resp); err == nil {
		t.Fatal("a non-numeric UsageDate must error, not read as day 0")
	}
}
