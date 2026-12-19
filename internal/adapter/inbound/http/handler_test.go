package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// fakeReader satisfies the outbound read port the real service depends on.
var _ port.RecommendationReader = (*fakeReader)(nil)

// fakeTree implements TreeProvider and HierarchyProvider with canned results so the
// handler is tested in isolation from the service and Neo4j.
type fakeTree struct {
	node     model.TreeNode
	groups   []model.GroupTotal
	treeErr  error
	groupErr error
	// keys is what HierarchyKeys returns ([solution component] when nil); keysErr its
	// error. gotLevel is the level Groups received.
	keys     []string
	keysErr  error
	gotLevel string
	trend    service.CostTrend
	trendErr error
	gotMonth string
	// newest/newestOK/newestErr are what NewestCompleteMonth returns.
	newest    string
	newestOK  bool
	newestErr error
	// currency is the stored billing currency (EUR when empty); noCurrency means none
	// is recorded yet.
	currency   model.Currency
	noCurrency bool
	gotCcy     model.Currency
}

func (f *fakeTree) NewestCompleteMonth(_ context.Context) (month string, ok bool, err error) {
	return f.newest, f.newestOK, f.newestErr
}

func (f *fakeTree) BillingCurrency(_ context.Context) (model.Currency, bool, error) {
	switch {
	case f.noCurrency:
		return "", false, nil
	case f.currency == "":
		return "EUR", true, nil
	default:
		return f.currency, true, nil
	}
}

func (f *fakeTree) Tree(_ context.Context, month string, ccy model.Currency) (model.TreeNode, error) {
	f.gotMonth, f.gotCcy = month, ccy
	return f.node, f.treeErr
}

func (f *fakeTree) Groups(_ context.Context, month, level string) (string, []model.GroupTotal, error) {
	f.gotMonth, f.gotLevel = month, level
	if level == "" {
		level = "component"
	}
	return level, f.groups, f.groupErr
}

func (f *fakeTree) HierarchyKeys(_ context.Context) ([]string, error) {
	if f.keys == nil {
		return []string{"solution", "component"}, f.keysErr
	}
	return f.keys, f.keysErr
}

func (f *fakeTree) Trend(_ context.Context) (service.CostTrend, error) {
	return f.trend, f.trendErr
}

func cannedTree() model.TreeNode {
	return model.TreeNode{
		Name: model.TenantName, Level: model.LevelTenant, Amount: 8607.75,
		Children: []model.TreeNode{
			{Name: "prod", Level: model.LevelEnvironment, Amount: 8607.75, PctOfParent: 100,
				Children: []model.TreeNode{
					{Name: "contoso-app", Level: "solution", Amount: 8607.75, PctOfParent: 100,
						Children: []model.TreeNode{
							{Name: "frontend", Level: "component", Amount: 8607.75, PctOfParent: 100,
								Children: []model.TreeNode{
									{Name: "web1", Level: model.LevelResource, Amount: 8607.75, PctOfParent: 100,
										Type: "Microsoft.Compute/virtualMachines", ResourceGroup: "rg-web"},
								}},
						}},
				}},
		},
	}
}

// fakeRecs implements RecommendationLister with canned results so the handler is
// tested in isolation from the service and Neo4j. It captures the filter it
// received so tests can assert query-param parsing.
type fakeRecs struct {
	records   []model.RecommendationRecord
	evaluated bool
	err       error
	gotFilter model.RecommendationFilter

	coverage    []model.Coverage
	coverageErr error
	gotCovKind  string

	// changes / changesOK / changesErr are what Changes returns.
	changes    model.RunChanges
	changesOK  bool
	changesErr error
}

// Changes returns the canned change summary.
func (f *fakeRecs) Changes(_ context.Context) (model.RunChanges, bool, error) {
	return f.changes, f.changesOK, f.changesErr
}

func (f *fakeRecs) List(
	_ context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationRecord, bool, error) {
	f.gotFilter = filter
	return f.records, f.evaluated, f.err
}

// Coverage returns the canned records ([] when unset) and captures the kind asked for.
func (f *fakeRecs) Coverage(_ context.Context, kind string) ([]model.Coverage, error) {
	f.gotCovKind = kind
	if f.coverage == nil {
		return []model.Coverage{}, f.coverageErr
	}
	return f.coverage, f.coverageErr
}

// Unified is an unused stub so fakeRecs satisfies RecommendationLister; the
// unified tests drive the real service via a fakeReader.
func (f *fakeRecs) Unified(
	_ context.Context,
	_ model.RecommendationFilter,
	_ model.Currency,
) (service.UnifiedResult, error) {
	return service.UnifiedResult{}, nil
}

// fakeReader implements port.RecommendationReader so the unified tests exercise the
// REAL service.RecommendationService.Unified (resolution + currency segregation +
// rollup) over canned containment rows. It captures the filter the service passed.
type fakeReader struct {
	rollupRows       []model.RecommendationContainmentRow
	evaluatedKinds   []string
	rollupErr        error
	gotUnifiedFilter model.RecommendationFilter
	coverage         []model.Coverage
	changes          model.RunChanges
	changesOK        bool
}

// LatestChanges implements port.SyncRunReader with the canned summary.
func (f *fakeReader) LatestChanges(_ context.Context) (model.RunChanges, bool, error) {
	return f.changes, f.changesOK, nil
}

// LatestCoverage implements port.SyncRunReader with the canned records ([] when unset).
func (f *fakeReader) LatestCoverage(_ context.Context) ([]model.Coverage, error) {
	if f.coverage == nil {
		return []model.Coverage{}, nil
	}
	return f.coverage, nil
}

// ListRecommendations is never called by the unified endpoint.
func (f *fakeReader) ListRecommendations(
	_ context.Context,
	_ model.RecommendationFilter,
) ([]model.RecommendationRecord, bool, error) {
	return nil, false, nil
}

func (f *fakeReader) UnifiedSavingsRollup(
	_ context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationContainmentRow, []string, error) {
	f.gotUnifiedFilter = filter
	return f.rollupRows, f.evaluatedKinds, f.rollupErr
}

// fakeBudget implements BudgetProvider with a canned result.
type fakeBudget struct {
	b   service.Budget
	err error
}

func (f *fakeBudget) Budget(_ context.Context, _ model.Currency) (service.Budget, error) {
	return f.b, f.err
}

// TestHandleBudget serves the service's Budget verbatim under the field names the UI
// renders, and hides an internal error behind a 500 with a client-safe message.
func TestHandleBudget(t *testing.T) {
	const secret = "bolt://neo4j:7687 credentials rejected"
	ok := &fakeBudget{b: service.Budget{
		MonthsUsed: 5, Month: "2026-12", BasisMonth: "2026-11", HeadroomPct: 10,
		Environments: []service.BudgetEnvironment{{Environment: "prod", BudgetFigures: service.BudgetFigures{
			ReservationAmount: 200, OndemandForecast: 13.5, Forecast: 213.5, Band: 2.5, Suggested: 234.85}}},
		Total:           &service.BudgetFigures{ReservationAmount: 200, OndemandForecast: 13.5, Forecast: 213.5, Band: 2.5, Suggested: 234.85},
		Estimate:        &service.BudgetEstimate{Month: "2026-12", Total: 210, ByEnvironment: map[string]float64{"prod": 210}, DataThroughDay: 6, DaysInMonth: 31},
		ReservationNote: "note",
		MonthNote:       "month",
		Backtest:        []service.BudgetBacktest{{Month: "2026-11", Forecast: 19, Actual: 20, ErrorAmount: 1}},
	}}
	want := `{"billing_currency":"EUR","insufficient_history":false,"months_used":5,"month":"2026-12","basis_month":"2026-11",` +
		`"environments":[{"environment":"prod","reservation_amount":200,"ondemand_forecast_amount":13.5,"forecast_amount":213.5,"band_amount":2.5,"suggested_amount":234.85}],` +
		`"total":{"reservation_amount":200,"ondemand_forecast_amount":13.5,"forecast_amount":213.5,"band_amount":2.5,"suggested_amount":234.85},"headroom_pct":10,` +
		`"estimate":{"month":"2026-12","total_amount":210,"by_environment":{"prod":210},"data_through_day":6,"days_in_month":31},` +
		`"reservation_note":"note","month_note":"month","backtest":[{"month":"2026-11","forecast_amount":19,"actual_amount":20,"error_amount":1}]}`

	tests := []struct {
		name     string
		budget   *fakeBudget
		status   int
		wantBody string
	}{
		{"ok", ok, http.StatusOK, want},
		{"service error hides cause", &fakeBudget{err: errors.New(secret)}, http.StatusInternalServerError, "computing budget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewHandler(&fakeTree{}, &fakeTree{}, &fakeRecs{}, &fakeGraph{}, tt.budget, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/budget", http.NoBody))
			body := strings.TrimSpace(rec.Body.String())
			if rec.Code != tt.status || !strings.Contains(body, tt.wantBody) {
				t.Fatalf("status %d body %s; want %d containing %s", rec.Code, body, tt.status, tt.wantBody)
			}
			if tt.status == http.StatusOK && body != tt.wantBody {
				t.Fatalf("body = %s\nwant   %s", body, tt.wantBody)
			}
			if strings.Contains(body, secret) {
				t.Fatalf("body leaks the internal cause: %s", body)
			}
		})
	}
}

func newTestHandler(f *fakeTree) http.Handler {
	return NewHandler(f, f, &fakeRecs{}, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
}

func newTestHandlerWith(f *fakeTree, r *fakeRecs) http.Handler {
	return NewHandler(f, f, r, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
}

// newUnifiedTestHandler wires the REAL service.RecommendationService.Unified over a
// fakeReader so the unified endpoint is exercised against production assembly. It
// returns the assembled handler and the fakeReader (for filter-passthrough asserts).
func newUnifiedTestHandler(
	rows []model.RecommendationContainmentRow,
	evaluatedKinds []string,
	rollupErr error,
) (http.Handler, *fakeReader) {
	reader := &fakeReader{rollupRows: rows, evaluatedKinds: evaluatedKinds, rollupErr: rollupErr}
	realSvc := service.NewRecommendationService(reader, reader, zerolog.Nop())
	return NewHandler(&fakeTree{}, &fakeTree{}, realSvc, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler(), reader
}

func TestHandleTree_ShapeAndDefaults(t *testing.T) {
	f := &fakeTree{node: cannedTree(), newest: "2026-10", newestOK: true}
	h := newTestHandler(f)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	// A month-less call is answered for the newest complete month.
	if f.gotMonth != "2026-10" {
		t.Fatalf("default month = %q, want the newest complete month 2026-10", f.gotMonth)
	}

	var body treeJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Name != model.TenantName {
		t.Fatalf("root name = %q", body.Name)
	}
	if body.Amount < 8607.74 || body.Amount > 8607.76 {
		t.Fatalf("root amount = %v, want ~8607.75", body.Amount)
	}
	// Root pct is 0 and omitempty → must be absent from the raw JSON.
	if strings.Contains(rec.Body.String(), `"pct":0`) {
		t.Fatalf("root should omit zero pct, body: %s", rec.Body.String())
	}
	leaf := body.Children[0].Children[0].Children[0].Children[0]
	if leaf.Name != "web1" || leaf.Type != "Microsoft.Compute/virtualMachines" {
		t.Fatalf("leaf = %+v", leaf)
	}
	// The resource node carries its resource group on the wire.
	if leaf.ResourceGroup != "rg-web" {
		t.Fatalf("leaf resource_group = %q, want rg-web", leaf.ResourceGroup)
	}
	if len(leaf.Children) != 0 {
		t.Fatalf("leaf must omit children")
	}
	// resource_group is emitted on the resource node…
	if !strings.Contains(rec.Body.String(), `"resource_group":"rg-web"`) {
		t.Fatalf("resource node should carry resource_group, body: %s", rec.Body.String())
	}
	// …and omitted (omitempty) on every aggregate node. There is exactly one
	// resource node in the canned tree, so the field must appear exactly once.
	if got := strings.Count(rec.Body.String(), `"resource_group"`); got != 1 {
		t.Fatalf("resource_group appeared %d times, want 1 (omitempty on aggregate nodes), body: %s", got, rec.Body.String())
	}
}

// TestHandler_MonthlessDefault covers the month-less default on both routes that use
// it: the newest complete month, a 404 when none exists (never a silent fallback),
// a 500 when it cannot be decided, and an explicit month bypassing the default.
func TestHandler_MonthlessDefault(t *testing.T) {
	cases := []struct {
		name       string
		query      string
		fake       fakeTree
		wantStatus int
		wantMonth  string
		wantError  string
	}{
		{"newest complete month", "", fakeTree{newest: "2026-10", newestOK: true}, http.StatusOK, "2026-10", ""},
		{"no complete month", "", fakeTree{}, http.StatusNotFound, "", "no complete month synced"},
		{"lookup fails", "", fakeTree{newestErr: errors.New("neo4j down")}, http.StatusInternalServerError, "", "resolving default month"},
		{"explicit month skips the lookup", "?month=2026-05", fakeTree{newestErr: errors.New("must not be called")}, http.StatusOK, "2026-05", ""},
	}
	for _, path := range []string{"/api/tree", "/api/groups"} {
		for _, tc := range cases {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				f := tc.fake
				f.node = cannedTree()
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path+tc.query, http.NoBody)
				rec := httptest.NewRecorder()
				newTestHandler(&f).ServeHTTP(rec, req)

				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				if f.gotMonth != tc.wantMonth {
					t.Fatalf("provider got month %q, want %q", f.gotMonth, tc.wantMonth)
				}
				if tc.wantError != "" && errorBody(t, rec) != tc.wantError {
					t.Fatalf("error = %q, want %q", errorBody(t, rec), tc.wantError)
				}
			})
		}
	}
}

func TestHandler_TreeJSONIncludesIDAndSKU(t *testing.T) {
	tree := cannedTree()
	res := &tree.Children[0].Children[0].Children[0].Children[0]
	res.ID = "/subscriptions/s1/resourcegroups/rg-web/providers/microsoft.compute/virtualmachines/web1"
	res.SKU = "Standard_D4s_v5"
	res.Children = []model.TreeNode{{Name: model.CategoryCompute, Level: model.LevelCategory, Amount: res.Amount, PctOfParent: 100}}

	rec := httptest.NewRecorder()
	newTestHandler(&fakeTree{node: tree}).ServeHTTP(rec,
		httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-05", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"id":"`+res.ID+`"`) || !strings.Contains(body, `"sku":"Standard_D4s_v5"`) {
		t.Fatalf("resource node must carry id and sku, body: %s", body)
	}
	// omitempty: only the one resource node carries id/sku; aggregate and category nodes omit them.
	if strings.Count(body, `"id"`) != 1 || strings.Count(body, `"sku"`) != 1 {
		t.Fatalf("id/sku must appear exactly once (resource node only), body: %s", body)
	}
}

// TestHandler_TreeJSONUntracked pins the untracked-spend wire: an untracked resource node
// carries untracked and original_type; every other node omits both.
func TestHandler_TreeJSONUntracked(t *testing.T) {
	tree := cannedTree()
	res := &tree.Children[0].Children[0].Children[0].Children[0]
	res.Untracked = model.UntrackedDeleted
	res.OriginalType = "microsoft.compute/disks"
	res.Children = []model.TreeNode{{Name: model.CategoryStorage, Level: model.LevelCategory, Amount: res.Amount, PctOfParent: 100}}

	rec := httptest.NewRecorder()
	newTestHandler(&fakeTree{node: tree}).ServeHTTP(rec,
		httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-11", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"untracked":"deleted","original_type":"microsoft.compute/disks"`) {
		t.Fatalf("resource node must carry untracked and original_type, body: %s", body)
	}
	if strings.Count(body, `"untracked"`) != 1 || strings.Count(body, `"original_type"`) != 1 {
		t.Fatalf("untracked/original_type must appear on the one untracked node only, body: %s", body)
	}
}

// TestHandler_TreeJSONMeterLevel pins the meter-level wire: meter nodes under a category
// carry level "meter", kind and sub_category; the root carries meter_detail; an
// untrusted meter name survives as data (compared decoded: encoding/json escapes < >).
func TestHandler_TreeJSONMeterLevel(t *testing.T) {
	const evil = `<img src=x onerror=alert(1)> & "q"`
	tree := cannedTree()
	tree.MeterDetail = model.MeterDetailSynced
	res := &tree.Children[0].Children[0].Children[0].Children[0]
	res.Children = []model.TreeNode{{Name: model.CategoryNetwork, Level: model.LevelCategory, Amount: res.Amount, PctOfParent: 100,
		Children: []model.TreeNode{
			{Name: "Standard · " + evil, Level: model.LevelMeter, Kind: model.MeterKindMeter, SubCategory: "Standard", Meter: evil, Amount: res.Amount, PctOfParent: 100},
			{Name: "Reservation · Standard_D4s_v5", Level: model.LevelMeter, Kind: model.MeterKindReservation, Amount: 0},
		}}}

	rec := httptest.NewRecorder()
	newTestHandler(&fakeTree{node: tree}).ServeHTTP(rec,
		httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-11", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body treeJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.MeterDetail != model.MeterDetailSynced {
		t.Errorf("root meter_detail = %q, want synced", body.MeterDetail)
	}
	cat := body.Children[0].Children[0].Children[0].Children[0].Children[0]
	if len(cat.Children) != 2 {
		t.Fatalf("category children = %+v, want 2 meters", cat.Children)
	}
	m := cat.Children[0]
	if m.Name != "Standard · "+evil || m.Meter != evil || m.Level != model.LevelMeter || m.Kind != model.MeterKindMeter || m.SubCategory != "Standard" {
		t.Errorf("meter node = %+v", m)
	}
	if r := cat.Children[1]; r.Kind != model.MeterKindReservation || r.SubCategory != "" || r.Meter != "" {
		t.Errorf("reservation node = %+v", r)
	}
	// omitempty: only the one Azure meter node carries "meter".
	if strings.Count(rec.Body.String(), `"meter":`) != 1 {
		t.Errorf(`"meter" must appear on the Azure meter node only, body: %s`, rec.Body.String())
	}
	if strings.Count(rec.Body.String(), `"meter_detail"`) != 1 {
		t.Errorf("meter_detail must appear on the root only, body: %s", rec.Body.String())
	}
}

func TestHandleTree_PassesMonth(t *testing.T) {
	f := &fakeTree{node: cannedTree()}
	h := newTestHandler(f)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-03", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if f.gotMonth != "2026-03" {
		t.Fatalf("month = %q, want 2026-03", f.gotMonth)
	}
}

func TestHandleTree_BadMonth(t *testing.T) {
	f := &fakeTree{node: cannedTree()}
	h := newTestHandler(f)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=not-a-month", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error == "" {
		t.Fatalf("expected error message")
	}
}

func TestHandleTree_ServiceError(t *testing.T) {
	f := &fakeTree{treeErr: errors.New("conservation failed")}
	h := newTestHandler(f)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-05", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	// Internal error detail must not leak to the client.
	if strings.Contains(rec.Body.String(), "conservation failed") {
		t.Fatalf("internal detail leaked: %s", rec.Body.String())
	}
}

func TestHandleGroups_Ordering(t *testing.T) {
	f := &fakeTree{groups: []model.GroupTotal{
		{Name: "reservations", Amount: 2187.40, Pct: 25.4},
		{Name: "aks-shared", Amount: 2000, Pct: 23.2},
		{Name: "unknown", Amount: 1.5, Pct: 0.01},
	}}
	h := newTestHandler(f)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/groups?month=2026-05&level=component", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if f.gotLevel != "component" {
		t.Fatalf("provider got level %q, want component", f.gotLevel)
	}
	if want := `{"billing_currency":"EUR","level":"component","groups":[{"name":"reservations","amount":2187.4,"pct":25.4},` +
		`{"name":"aks-shared","amount":2000,"pct":23.2},{"name":"unknown","amount":1.5,"pct":0.01}]}`; strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("body = %s, want %s", rec.Body.String(), want)
	}
}

// TestHandleGroupsAndTree_HierarchyErrors: a bad level request is a 400 with the
// service's message; a graph without (or with mismatched) recorded keys a 409 with a
// generic message, the detail (resource id) only in the error-level log; any other
// failure a generic 500.
func TestHandleGroupsAndTree_HierarchyErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantError  string
		wantLog    string // a substring of the error-level log line; "" = not checked
	}{
		{"unknown level", service.UnknownLevelError("team", []string{"solution"}), http.StatusBadRequest,
			`unknown hierarchy level "team" (want one of solution)`, ""},
		{"no levels", service.ErrNoLevels, http.StatusBadRequest, "no hierarchy levels configured", ""},
		{"no keys", service.ErrNoHierarchy, http.StatusConflict, "no hierarchy recorded; re-sync", service.ErrNoHierarchy.Error()},
		{"mismatch", fmt.Errorf("%w: resource /r/x", service.ErrHierarchyMismatch), http.StatusConflict,
			"hierarchy mismatch: the graph holds data from a different hierarchy; wipe and re-sync", "resource /r/x"},
		{"other", errors.New("neo4j down"), http.StatusInternalServerError, "", "neo4j down"},
	}
	for _, path := range []string{"/api/groups", "/api/tree"} {
		for _, tc := range cases {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				f := &fakeTree{groupErr: tc.err, treeErr: tc.err}
				var logs bytes.Buffer
				h := NewHandler(f, f, &fakeRecs{}, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.New(&logs)).Handler()
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path+"?month=2026-05", http.NoBody))
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				if tc.wantError != "" && errorBody(t, rec) != tc.wantError {
					t.Fatalf("error = %q, want %q", errorBody(t, rec), tc.wantError)
				}
				if strings.Contains(rec.Body.String(), "/r/x") || strings.Contains(rec.Body.String(), "neo4j down") {
					t.Fatalf("internal detail leaked: %s", rec.Body.String())
				}
				if tc.wantLog != "" && (!strings.Contains(logs.String(), `"level":"error"`) || !strings.Contains(logs.String(), tc.wantLog)) {
					t.Fatalf("log = %q, want an error-level line containing %q", logs.String(), tc.wantLog)
				}
			})
		}
	}
}

func TestHandleTrend_Shape(t *testing.T) {
	f := &fakeTree{trend: service.CostTrend{
		Environments: []string{"prod"},
		Series: []service.MonthTrend{
			{Month: "2026-05", Total: 12.5, ReservationAmount: 4.25,
				ByEnvironment:            map[string]float64{"prod": 12.5},
				ByEnvironmentReservation: map[string]float64{"prod": 4.25},
				Untracked: service.UntrackedSpend{Count: 2, Amount: 1.5,
					ByType: []service.UntrackedType{{Type: "microsoft.compute/disks", Count: 2, Amount: 1.5}}},
				Purchases: 0.75},
			{Month: "2026-06", Total: 3, ReservationAmount: 1,
				ByEnvironment:            map[string]float64{"prod": 3},
				ByEnvironmentReservation: map[string]float64{"prod": 1},
				Untracked:                service.UntrackedSpend{ByType: []service.UntrackedType{}},
				Estimate: &service.MonthEstimate{Total: 20, ReservationAmount: 5,
					ByEnvironment:            map[string]float64{"prod": 20},
					ByEnvironmentReservation: map[string]float64{"prod": 5},
					DataThroughDay:           4, DaysInMonth: 30, UsageRatePerDay: 0.5,
					PendingReservation: 4, PendingReservationStatus: "ok"}},
		},
	}}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/trend", http.NoBody)
	rec := httptest.NewRecorder()
	newTestHandler(f).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	// A month without an estimate omits the key entirely; one with it carries the block.
	const want = `{"billing_currency":"EUR","environments":["prod"],"series":[` +
		`{"month":"2026-05","total_amount":12.5,"reservation_amount":4.25,"by_environment":{"prod":12.5},"by_environment_reservation_amount":{"prod":4.25},` +
		`"untracked":{"count":2,"amount":1.5,"by_type":[{"type":"microsoft.compute/disks","count":2,"amount":1.5}]},"purchases_amount":0.75},` +
		`{"month":"2026-06","total_amount":3,"reservation_amount":1,"by_environment":{"prod":3},"by_environment_reservation_amount":{"prod":1},` +
		`"estimate":{"total_amount":20,"reservation_amount":5,"by_environment":{"prod":20},"by_environment_reservation_amount":{"prod":5},` +
		`"data_through_day":4,"days_in_month":30,"usage_rate_per_day":0.5,"pending_reservation_amount":4,"pending_reservation_status":"ok"},` +
		`"untracked":{"count":0,"amount":0,"by_type":[]},"purchases_amount":0}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestHandleTrend_ServiceError(t *testing.T) {
	f := &fakeTree{trendErr: errors.New("neo4j down")}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/trend", http.NoBody)
	rec := httptest.NewRecorder()
	newTestHandler(f).ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "neo4j down") {
		t.Fatalf("internal detail leaked: %s", rec.Body.String())
	}
}

func TestHandleHealthz(t *testing.T) {
	h := newTestHandler(&fakeTree{node: cannedTree()})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/healthz", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// builtUI is a fake built SPA: index.html, one hashed asset, and a nested
// assets/ subdirectory (to prove directories are never listed).
func builtUI() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte("<!doctype html><title>shell</title>")},
		"assets/app-abc.js": {Data: []byte("console.log(1)")},
		"assets/sub/x.js":   {Data: []byte("x")},
	}
}

func newUIHandler(assets fstest.MapFS) http.Handler {
	return NewHandler(&fakeTree{node: cannedTree()}, &fakeTree{}, &fakeRecs{}, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, assets, zerolog.Nop()).Handler()
}

func serve(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandler_IndexNoCache(t *testing.T) {
	rec := serve(t, newUIHandler(builtUI()), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	if !strings.Contains(rec.Body.String(), "<title>shell</title>") {
		t.Fatalf("index.html not served, body = %q", rec.Body.String())
	}
}

func TestHandler_IndexHTMLRedirectsToRoot(t *testing.T) {
	rec := serve(t, newUIHandler(builtUI()), "/index.html")
	if rec.Code < 300 || rec.Code > 399 {
		t.Fatalf("status = %d, want a redirect", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/" {
		t.Fatalf("Location = %q, want /", got)
	}
}

func TestHandler_AssetsImmutableOn200Only(t *testing.T) {
	h := newUIHandler(builtUI())

	hit := serve(t, h, "/assets/app-abc.js")
	if hit.Code != http.StatusOK {
		t.Fatalf("hit status = %d, want 200", hit.Code)
	}
	if got := hit.Header().Get("Cache-Control"); got != immutableCache {
		t.Fatalf("hit Cache-Control = %q, want %q", got, immutableCache)
	}

	miss := serve(t, h, "/assets/missing.js")
	if miss.Code != http.StatusNotFound {
		t.Fatalf("miss status = %d, want 404", miss.Code)
	}
	if got := miss.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("miss Cache-Control = %q, want none", got)
	}

	// A range request answers 206, which must not be marked immutable.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/assets/app-abc.js", http.NoBody)
	req.Header.Set("Range", "bytes=0-1")
	partial := httptest.NewRecorder()
	h.ServeHTTP(partial, req)
	if partial.Code != http.StatusPartialContent {
		t.Fatalf("range status = %d, want 206", partial.Code)
	}
	if got := partial.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("206 Cache-Control = %q, want none", got)
	}
}

func TestHandler_AssetsDirNoListing(t *testing.T) {
	h := newUIHandler(builtUI())
	for _, path := range []string{"/assets/", "/assets/sub", "/assets/sub/"} {
		rec := serve(t, h, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "x.js") {
			t.Errorf("%s: body lists directory contents: %q", path, rec.Body.String())
		}
	}
}

func TestHandler_SecurityHeaders(t *testing.T) {
	h := newUIHandler(builtUI())

	index := serve(t, h, "/")
	if got := index.Header().Get("Content-Security-Policy"); got != htmlCSP {
		t.Fatalf("index CSP = %q, want %q", got, htmlCSP)
	}
	for _, path := range []string{"/", "/api/healthz", "/assets/app-abc.js", "/api/x"} {
		rec := serve(t, h, path)
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", path, got)
		}
	}
}

func TestHandler_UINotBuilt503(t *testing.T) {
	rec := serve(t, newUIHandler(fstest.MapFS{}), "/")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), uiNotBuiltMsg) {
		t.Fatalf("body = %q, want %q", rec.Body.String(), uiNotBuiltMsg)
	}
}

func TestHandler_UnknownAPIPathIs404NotIndex(t *testing.T) {
	for name, assets := range map[string]fstest.MapFS{"built": builtUI(), "empty": {}} {
		t.Run(name, func(t *testing.T) {
			h := newUIHandler(assets)
			for _, path := range []string{"/api/x", "/app.js", "/some/route"} {
				rec := serve(t, h, path)
				if rec.Code != http.StatusNotFound {
					t.Errorf("%s: status = %d, want 404", path, rec.Code)
				}
				if strings.Contains(rec.Body.String(), "<title>shell</title>") {
					t.Errorf("%s: served index.html (SPA fallback)", path)
				}
			}
		})
	}
}

func recRecord(
	kind, target, status, source, currency string,
	savings float64,
	asOf time.Time,
) model.RecommendationRecord {
	return model.RecommendationRecord{
		Recommendation: model.Recommendation{
			Kind:             kind,
			TargetResourceID: target,
			Savings:          savings,
			Currency:         currency,
			Source:           source,
			Lookback:         "30d",
			Status:           status,
			AsOfRun:          "run-123",
		},
		AsOfTS: asOf,
	}
}

func getRecommendations(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandleRecommendations_ListShape(t *testing.T) {
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindOrphan, "/subscriptions/s/resourceGroups/rg/x", model.StatusOpen,
				model.SourceGraph, "EUR", 12.5, time.Now().Add(-time.Hour)),
			recRecord(model.KindDiskRetier, "/subscriptions/s/resourceGroups/rg/y", model.StatusStale,
				model.SourceGraph, "EUR", 3.0, time.Time{}),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}

	var body recommendationsEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Unevaluated {
		t.Fatalf("evaluated=true must yield unevaluated=false")
	}
	if len(body.Items) != 2 {
		t.Fatalf("got %d items, want 2", len(body.Items))
	}

	open := body.Items[0]
	if open.Kind != model.KindOrphan {
		t.Fatalf("kind = %q, want %q", open.Kind, model.KindOrphan)
	}
	if open.TargetResourceID != "/subscriptions/s/resourceGroups/rg/x" {
		t.Fatalf("target = %q", open.TargetResourceID)
	}
	if open.Savings != 12.5 {
		t.Fatalf("savings = %v, want 12.5", open.Savings)
	}
	if open.Source != model.SourceGraph || open.Lookback != "30d" || open.AsOfRun != "run-123" {
		t.Fatalf("provenance echoed wrong: %+v", open)
	}
	if open.AgeSeconds <= 0 {
		t.Fatalf("hour-old record age = %v, want > 0", open.AgeSeconds)
	}
	if open.Stale {
		t.Fatalf("open record must not be stale")
	}

	stale := body.Items[1]
	if !stale.Stale {
		t.Fatalf("stale record must have stale=true")
	}
	if stale.AgeSeconds < 0 {
		t.Fatalf("age = %v, want >= 0", stale.AgeSeconds)
	}
}

func TestHandleRecommendations_KindFilter(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations?kind=orphan")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if r.gotFilter.Kind != "orphan" {
		t.Fatalf("filter kind = %q, want orphan", r.gotFilter.Kind)
	}
}

func TestHandleRecommendations_SubscriptionFilter(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations?subscription=SUBGUID")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if r.gotFilter.Subscription != "SUBGUID" {
		t.Fatalf("filter subscription = %q, want SUBGUID", r.gotFilter.Subscription)
	}
}

func TestHandleRecommendations_StaleExcludedByDefault(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if r.gotFilter.IncludeStale {
		t.Fatalf("include_stale = true, want false by default")
	}
}

func TestHandleRecommendations_StaleIncludedWithParam(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations?include_stale=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !r.gotFilter.IncludeStale {
		t.Fatalf("include_stale = false, want true")
	}
}

func TestHandleRecommendations_EmptyVsUnevaluated_Distinct(t *testing.T) {
	var evaluatedBody, unevaluatedBody string

	t.Run("evaluated empty", func(t *testing.T) {
		r := &fakeRecs{evaluated: true, records: nil}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h, "/api/recommendations")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		evaluatedBody = rec.Body.String()
		if !strings.Contains(evaluatedBody, `"items":[]`) {
			t.Fatalf("empty items must marshal as [], body: %s", evaluatedBody)
		}
		var body recommendationsEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if body.Unevaluated {
			t.Fatalf("evaluated empty must yield unevaluated=false")
		}
	})

	t.Run("unevaluated empty", func(t *testing.T) {
		r := &fakeRecs{evaluated: false, records: nil}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h, "/api/recommendations")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		unevaluatedBody = rec.Body.String()
		var body recommendationsEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !body.Unevaluated {
			t.Fatalf("not-evaluated must yield unevaluated=true")
		}
	})

	if strings.TrimSpace(evaluatedBody) == strings.TrimSpace(unevaluatedBody) {
		t.Fatalf("evaluated-empty and unevaluated bodies must differ: %q == %q",
			evaluatedBody, unevaluatedBody)
	}
}

func TestHandleRecommendations_ServiceError(t *testing.T) {
	r := &fakeRecs{err: errors.New("neo4j connection refused")}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "neo4j connection refused") {
		t.Fatalf("internal detail leaked: %s", rec.Body.String())
	}
}

func TestHandleRecommendations_BadIncludeStale(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations?include_stale=notabool")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error == "" {
		t.Fatalf("expected error message")
	}
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) recommendationsEnvelope {
	t.Helper()
	var body recommendationsEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return body
}

// TestHandleRecommendations_CurrencyTag: on an EUR estate a USD finding is
// served tagged USD in foreign_items and an EUR finding tagged EUR in items, so a USD
// savings is never shown or summed as if it were EUR.
func TestHandleRecommendations_CurrencyTag(t *testing.T) {
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindUnderReserved, "/subscriptions/s/usd", model.StatusOpen,
				model.SourceBenefitAPI, "USD", 99.0, time.Now().Add(-time.Hour)),
			recRecord(model.KindUnderReserved, "/subscriptions/s/eur", model.StatusOpen,
				model.SourceReservationAPI, "EUR", 42.0, time.Now().Add(-time.Hour)),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeEnvelope(t, rec)
	if body.BillingCurrency != "EUR" || len(body.Items) != 1 || len(body.ForeignItems) != 1 {
		t.Fatalf("envelope = %+v, want EUR with one item and one foreign item", body)
	}
	if body.ForeignItems[0].Currency != "USD" {
		t.Fatalf("foreign currency = %q, want USD", body.ForeignItems[0].Currency)
	}
	if body.Items[0].Currency != "EUR" {
		t.Fatalf("counted currency = %q, want EUR", body.Items[0].Currency)
	}
}

// TestRecommendations_PerKindSplit: a same-currency savings-plan context row goes to
// context_items (never items, so a per-kind subtotal never sums it), a foreign one to
// foreign_items; every list is [] when empty, never null.
func TestRecommendations_PerKindSplit(t *testing.T) {
	asOf := time.Now().Add(-time.Hour)
	r := &fakeRecs{evaluated: true, records: []model.RecommendationRecord{
		recRecord(model.KindOrphan, "/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/disks/d1",
			model.StatusOpen, model.SourceGraph, "USD", 10, asOf),
		recRecord(model.KindSavingsPlanContext, "synthetic://savings-plan/Shared/x/P1Y",
			model.StatusOpen, model.SourceBenefitAPI, "USD", 500, asOf),
		recRecord(model.KindUnderReserved, "/subscriptions/s/eur", model.StatusOpen, model.SourceAdvisor, "EUR", 7, asOf),
	}}
	rec := getRecommendations(t, newTestHandlerWith(&fakeTree{currency: "USD"}, r), "/api/recommendations")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeEnvelope(t, rec)
	if body.BillingCurrency != "USD" || len(body.Items) != 1 || body.Items[0].Savings != 10 ||
		len(body.ContextItems) != 1 || body.ContextItems[0].Savings != 500 ||
		len(body.ForeignItems) != 1 || body.ForeignItems[0].Currency != "EUR" {
		t.Fatalf("envelope = %+v, want the orphan in items, the context row in context_items, the EUR row foreign", body)
	}

	empty := getRecommendations(t, newTestHandlerWith(&fakeTree{}, &fakeRecs{evaluated: true}), "/api/recommendations")
	for _, key := range []string{`"items":[]`, `"foreign_items":[]`, `"context_items":[]`, `"kept_items":[]`} {
		if !strings.Contains(empty.Body.String(), key) {
			t.Errorf("empty body %s lacks %s", empty.Body.String(), key)
		}
	}
}

// TestMoneyRoutes_NoCurrency404: before the first cost sync every money route answers
// 404 with the run-sync message and code no_cost_data; health stays 200.
func TestMoneyRoutes_NoCurrency404(t *testing.T) {
	f := &fakeTree{noCurrency: true, newest: "2026-05", newestOK: true}
	h := NewHandler(f, f, &fakeRecs{evaluated: true}, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
	for _, path := range []string{
		"/api/tree", "/api/groups", "/api/trend", "/api/budget", "/api/graph?month=2026-05",
		"/api/recommendations", "/api/recommendations/reservation-gaps", "/api/recommendations/reservation-waste",
		"/api/recommendations/disk-retier", "/api/recommendations/reservation-resource", "/api/recommendations/unified",
		"/api/recommendations/export.csv", "/api/changes", "/api/reservations/utilisation",
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody))
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body %s is not JSON: %v", rec.Body.String(), err)
			}
			want := map[string]any{"error": "no billing currency recorded: run sync --month YYYY-MM", "code": "no_cost_data"}
			if rec.Code != http.StatusNotFound || !maps.Equal(body, want) {
				t.Fatalf("status %d body %s, want 404 %v", rec.Code, rec.Body.String(), want)
			}
		})
	}
	// Any other 404 carries no code.
	other := httptest.NewRecorder()
	NewHandler(&fakeTree{}, &fakeTree{}, &fakeRecs{evaluated: true}, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler().
		ServeHTTP(other, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree", http.NoBody))
	if other.Code != http.StatusNotFound || strings.Contains(other.Body.String(), `"code"`) {
		t.Fatalf("no-month 404 = %d %s, want 404 without a code", other.Code, other.Body.String())
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/healthz", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", rec.Code)
	}
}

// TestTree_BillingCurrency: the tree root carries billing_currency beside its fields and
// the handler passes the currency to the service.
func TestTree_BillingCurrency(t *testing.T) {
	f := &fakeTree{node: cannedTree(), currency: "JPY"}
	rec := httptest.NewRecorder()
	newTestHandler(f).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/tree?month=2026-05", http.NoBody))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), `{"billing_currency":"JPY","name":`) || f.gotCcy != "JPY" {
		t.Fatalf("status %d body %.80s gotCcy %q, want 200 with billing_currency JPY first", rec.Code, rec.Body.String(), f.gotCcy)
	}
}

// TestHandleRecommendations_Action: every list item carries an
// action from model.ActionFor, and the field is present (as "") even when the
// finding has no single action (the retained family target).
func TestHandleRecommendations_Action(t *testing.T) {
	asOf := time.Now().Add(-time.Hour)
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindOrphan, "/subscriptions/s/resourcegroups/rg/providers/microsoft.compute/disks/d1",
				model.StatusOpen, model.SourceGraph, "EUR", 10, asOf),
			recRecord(model.KindUnderReserved, "/subscriptions/s/providers/Microsoft.Consumption/reservationRecommendations/x",
				model.StatusOpen, model.SourceReservationAPI, "EUR", 20, asOf),
			recRecord(model.KindUnderReserved, model.AdvisorRecommendationTargetID("s", model.CoverageCategoryReservation, "a"),
				model.StatusOpen, model.SourceAdvisor, "EUR", 30, asOf),
			recRecord(model.KindUnderReserved, model.AdvisorRecommendationTargetID("s", model.CoverageCategorySavingsPlan, "b"),
				model.StatusOpen, model.SourceAdvisor, "EUR", 40, asOf),
			recRecord(model.KindUnderReserved, model.UnderReservedTargetID("s", "basv2-series"),
				model.StatusStale, model.SourceReservationAPI, "EUR", 50, asOf),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := []string{model.ActionDelete, model.ActionBuyReservation, model.ActionBuyReservation, model.ActionBuySavingsPlan, ""}
	if len(raw.Items) != len(want) {
		t.Fatalf("got %d items, want %d", len(raw.Items), len(want))
	}
	for i, w := range want {
		got, ok := raw.Items[i]["action"]
		if !ok {
			t.Fatalf("item %d has no action field: %v", i, raw.Items[i])
		}
		if got != w {
			t.Errorf("item %d action = %v, want %q", i, got, w)
		}
	}
}

// TestHandleReservationGaps_Shape: the gaps endpoint returns
// under-reserved findings with full facets (including currency) and pre-sets the
// filter kind to under-reserved.
func TestHandleReservationGaps_Shape(t *testing.T) {
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindUnderReserved, "/subscriptions/s/gap", model.StatusOpen,
				model.SourceReservationAPI, "EUR", 55.0, time.Now().Add(-time.Hour)),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/reservation-gaps")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindUnderReserved {
		t.Fatalf("filter kind = %q, want %q", r.gotFilter.Kind, model.KindUnderReserved)
	}
	body := decodeEnvelope(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(body.Items))
	}
	item := body.Items[0]
	if item.Kind != model.KindUnderReserved {
		t.Fatalf("kind = %q, want %q", item.Kind, model.KindUnderReserved)
	}
	if item.Source != model.SourceReservationAPI || item.AsOfRun != "run-123" || item.Lookback != "30d" {
		t.Fatalf("facets echoed wrong: %+v", item)
	}
	if item.Currency != "EUR" {
		t.Fatalf("currency = %q, want EUR", item.Currency)
	}
	if item.AgeSeconds <= 0 {
		t.Fatalf("hour-old record age = %v, want > 0", item.AgeSeconds)
	}
	if item.Stale {
		t.Fatalf("open record must not be stale")
	}
}

// TestHandleReservationWaste_Shape: the waste endpoint returns
// reservation-waste findings and pre-sets the filter kind to reservation-waste.
func TestHandleReservationWaste_Shape(t *testing.T) {
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindReservationWaste, "/subscriptions/s/waste", model.StatusOpen,
				model.SourceReservationAPI, "EUR", 17.0, time.Now().Add(-time.Hour)),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/reservation-waste")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindReservationWaste {
		t.Fatalf("filter kind = %q, want %q", r.gotFilter.Kind, model.KindReservationWaste)
	}
	body := decodeEnvelope(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(body.Items))
	}
	if body.Items[0].Kind != model.KindReservationWaste {
		t.Fatalf("kind = %q, want %q", body.Items[0].Kind, model.KindReservationWaste)
	}
}

// TestHandleReservationGaps_HonorsSubscriptionAndStale: the reservation
// endpoint passes ?subscription= and ?include_stale= through to the filter, and
// excludes stale by default when include_stale is absent.
func TestHandleReservationGaps_HonorsSubscriptionAndStale(t *testing.T) {
	t.Run("subscription and include_stale", func(t *testing.T) {
		r := &fakeRecs{evaluated: true}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h,
			"/api/recommendations/reservation-gaps?subscription=SUBGUID&include_stale=true")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if r.gotFilter.Subscription != "SUBGUID" {
			t.Fatalf("subscription = %q, want SUBGUID", r.gotFilter.Subscription)
		}
		if !r.gotFilter.IncludeStale {
			t.Fatalf("include_stale = false, want true")
		}
		if r.gotFilter.Kind != model.KindUnderReserved {
			t.Fatalf("kind = %q, want %q", r.gotFilter.Kind, model.KindUnderReserved)
		}
	})

	t.Run("stale excluded by default", func(t *testing.T) {
		r := &fakeRecs{evaluated: true}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h, "/api/recommendations/reservation-gaps")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if r.gotFilter.IncludeStale {
			t.Fatalf("include_stale = true, want false by default")
		}
	})
}

// TestHandleReservationGaps_IgnoresKindOverride: a client ?kind= override
// is ignored — the endpoint's fixed kind wins.
func TestHandleReservationGaps_IgnoresKindOverride(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/reservation-gaps?kind=orphan")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindUnderReserved {
		t.Fatalf("kind override leaked: filter kind = %q, want %q",
			r.gotFilter.Kind, model.KindUnderReserved)
	}
}

// TestHandleReservationWaste_EmptyVsUnevaluated, on a reservation endpoint:
// evaluated-but-zero yields unevaluated:false + []; never-evaluated yields
// unevaluated:true; the two bodies differ.
func TestHandleReservationWaste_EmptyVsUnevaluated(t *testing.T) {
	var evaluatedBody, unevaluatedBody string

	t.Run("evaluated empty", func(t *testing.T) {
		r := &fakeRecs{evaluated: true, records: nil}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h, "/api/recommendations/reservation-waste")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		evaluatedBody = rec.Body.String()
		if !strings.Contains(evaluatedBody, `"items":[]`) {
			t.Fatalf("empty items must marshal as [], body: %s", evaluatedBody)
		}
		if decodeEnvelope(t, rec).Unevaluated {
			t.Fatalf("evaluated empty must yield unevaluated=false")
		}
	})

	t.Run("unevaluated empty", func(t *testing.T) {
		r := &fakeRecs{evaluated: false, records: nil}
		h := newTestHandlerWith(&fakeTree{}, r)

		rec := getRecommendations(t, h, "/api/recommendations/reservation-waste")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		unevaluatedBody = rec.Body.String()
		if !decodeEnvelope(t, rec).Unevaluated {
			t.Fatalf("not-evaluated must yield unevaluated=true")
		}
	})

	if strings.TrimSpace(evaluatedBody) == strings.TrimSpace(unevaluatedBody) {
		t.Fatalf("evaluated-empty and unevaluated bodies must differ: %q == %q",
			evaluatedBody, unevaluatedBody)
	}
}

// TestHandleReservationEndpoints_ReadOnlyEmpty: both reservation endpoints
// return 200 with an empty list when there are no findings (read-only, no mutation).
func TestHandleReservationEndpoints_ReadOnlyEmpty(t *testing.T) {
	for _, target := range []string{
		"/api/recommendations/reservation-gaps",
		"/api/recommendations/reservation-waste",
	} {
		t.Run(target, func(t *testing.T) {
			r := &fakeRecs{evaluated: true, records: nil}
			h := newTestHandlerWith(&fakeTree{}, r)

			rec := getRecommendations(t, h, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), `"items":[]`) {
				t.Fatalf("empty items must marshal as [], body: %s", rec.Body.String())
			}
		})
	}
}

// TestHandleReservationGaps_BadIncludeStale covers the shared parse helper: a
// malformed include_stale is a 400 on the reservation endpoint too.
func TestHandleReservationGaps_BadIncludeStale(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/reservation-gaps?include_stale=notabool")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var body errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error == "" {
		t.Fatalf("expected error message")
	}
}

// TestHandleDiskRetier_Shape: the disk-retier endpoint returns disk-retier
// findings with full trust facets and pre-sets the filter kind to disk-retier.
func TestHandleDiskRetier_Shape(t *testing.T) {
	r := &fakeRecs{
		evaluated: true,
		records: []model.RecommendationRecord{
			recRecord(model.KindDiskRetier, "/subscriptions/s/disks/d0", model.StatusOpen,
				model.SourceAzureMonitor, "EUR", 42.0, time.Now().Add(-time.Hour)),
		},
	}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/disk-retier")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindDiskRetier {
		t.Fatalf("filter kind = %q, want %q", r.gotFilter.Kind, model.KindDiskRetier)
	}
	body := decodeEnvelope(t, rec)
	if len(body.Items) != 1 || body.Items[0].Kind != model.KindDiskRetier {
		t.Fatalf("items = %+v, want one disk-retier", body.Items)
	}
	if body.Items[0].Currency != "EUR" || body.Items[0].Savings != 42.0 || body.Items[0].AgeSeconds <= 0 {
		t.Fatalf("facets echoed wrong: %+v", body.Items[0])
	}
}

// TestHandleDiskRetier_IgnoresKindOverride: a client ?kind= override is ignored — the
// endpoint's kind is fixed.
func TestHandleDiskRetier_IgnoresKindOverride(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/disk-retier?kind=orphan")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindDiskRetier {
		t.Fatalf("client ?kind=orphan must be ignored; kind = %q, want %q", r.gotFilter.Kind, model.KindDiskRetier)
	}
}

// TestHandleDiskRetier_HonorsSubscriptionAndStale: the endpoint honors ?subscription=
// and ?include_stale=.
func TestHandleDiskRetier_HonorsSubscriptionAndStale(t *testing.T) {
	r := &fakeRecs{evaluated: true}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/disk-retier?subscription=SUBGUID&include_stale=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if r.gotFilter.Kind != model.KindDiskRetier || r.gotFilter.Subscription != "SUBGUID" || !r.gotFilter.IncludeStale {
		t.Fatalf("filter = %+v, want kind disk-retier / sub SUBGUID / include_stale true", r.gotFilter)
	}
}

// TestHandleDiskRetier_EmptyIsOK: an empty (but evaluated) result is 200.
func TestHandleDiskRetier_EmptyIsOK(t *testing.T) {
	r := &fakeRecs{evaluated: true, records: nil}
	h := newTestHandlerWith(&fakeTree{}, r)

	rec := getRecommendations(t, h, "/api/recommendations/disk-retier")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body := decodeEnvelope(t, rec); len(body.Items) != 0 {
		t.Fatalf("items = %+v, want empty", body.Items)
	}
}

// TestHandleRetiredDiskRoutesAreGone: the disk-rightsize and disk-v1-to-v2 routes no
// longer exist (no alias routes), so neither reaches the recommendations reader.
func TestHandleRetiredDiskRoutesAreGone(t *testing.T) {
	for _, path := range []string{"/api/recommendations/disk-rightsize", "/api/recommendations/disk-v1-to-v2"} {
		t.Run(path, func(t *testing.T) {
			r := &fakeRecs{evaluated: true}
			h := newTestHandlerWith(&fakeTree{}, r)
			rec := getRecommendations(t, h, path)
			if rec.Code != http.StatusNotFound || r.gotFilter.Kind != "" {
				t.Fatalf("status = %d, filter kind = %q; want 404 and no reader call", rec.Code, r.gotFilter.Kind)
			}
		})
	}
}

// TestHandleRecommendations_Detail: the stored
// detail_json arrives as a JSON object under "detail"; an empty detail omits the field,
// and an invalid one is omitted while the rest of the response stays well-formed.
func TestHandleRecommendations_Detail(t *testing.T) {
	retier := recRecord(model.KindDiskRetier, "/subscriptions/s/disks/d0", model.StatusOpen,
		model.SourceAzureMonitor, "EUR", 42.0, time.Now().Add(-time.Hour))
	retier.DetailJSON = `{"target_type":"standard-hdd","target_tier":"S20","candidates":[{"type":"standard-hdd","tier":"S20","monthly_usd":21.76}]}`
	empty := recRecord(model.KindOrphan, "/subscriptions/s/disks/d1", model.StatusOpen, model.SourceGraph, "EUR", 1, time.Now())
	broken := recRecord(model.KindOrphan, "/subscriptions/s/disks/d2", model.StatusOpen, model.SourceGraph, "EUR", 2, time.Now())
	broken.DetailJSON = `{"truncated":`
	h := newTestHandlerWith(&fakeTree{}, &fakeRecs{evaluated: true, records: []model.RecommendationRecord{retier, empty, broken}})

	rec := getRecommendations(t, h, "/api/recommendations/disk-retier")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v: %s", err, rec.Body.String())
	}
	if len(body.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(body.Items))
	}
	var detail struct {
		TargetType string `json:"target_type"`
		TargetTier string `json:"target_tier"`
		Candidates []struct {
			Type string `json:"type"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body.Items[0]["detail"], &detail); err != nil {
		t.Fatalf("detail is not a JSON object: %v: %s", err, body.Items[0]["detail"])
	}
	if detail.TargetType != "standard-hdd" || detail.TargetTier != "S20" || len(detail.Candidates) != 1 {
		t.Errorf("detail = %+v, want the stored disk-retier detail", detail)
	}
	for i, why := range map[int]string{1: "empty", 2: "invalid"} {
		if _, ok := body.Items[i]["detail"]; ok {
			t.Errorf("item %d has a detail although its stored detail is %s", i, why)
		}
	}
}

func unifiedRow(
	kind, target, currency, subID, rg string,
	savings float64,
) model.RecommendationContainmentRow {
	return model.RecommendationContainmentRow{
		RecommendationRecord: model.RecommendationRecord{
			Recommendation: model.Recommendation{
				Kind:             kind,
				TargetResourceID: target,
				Savings:          savings,
				Currency:         currency,
				Status:           model.StatusOpen,
			},
			AsOfTS: time.Now().Add(-time.Hour),
		},
		SubscriptionID: subID,
		ResourceGroup:  rg,
	}
}

func decodeUnified(t *testing.T, rec *httptest.ResponseRecorder) unifiedEnvelope {
	t.Helper()
	var body unifiedEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return body
}

// TestHandleUnified_ResolutionEndToEnd covers the mutual-exclusion resolution surfacing
// only the orphan for a resource present under both orphan and disk-retier, and
// asserts model.KindViolations over the items is empty.
func TestHandleUnified_ResolutionEndToEnd(t *testing.T) {
	const target = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/x"
	h, _ := newUnifiedTestHandler(
		[]model.RecommendationContainmentRow{
			unifiedRow(model.KindOrphan, target, "EUR", "s1", "rg1", 5),
			unifiedRow(model.KindDiskRetier, target, "EUR", "s1", "rg1", 50),
		},
		[]string{model.KindOrphan, model.KindDiskRetier},
		nil,
	)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeUnified(t, rec)
	if len(body.Items) != 1 || body.Items[0].Kind != model.KindOrphan {
		t.Fatalf("items = %+v, want one orphan", body.Items)
	}

	recs := make([]model.Recommendation, 0, len(body.Items))
	for _, it := range body.Items {
		recs = append(recs, model.Recommendation{Kind: it.Kind, TargetResourceID: it.TargetResourceID})
	}
	if v := model.KindViolations(recs); len(v) != 0 {
		t.Fatalf("KindViolations(items) = %v, want empty", v)
	}
}

// TestHandleUnified_CountedAggregationAndForeignExcluded covers EUR descending aggregation,
// total_amount equalling the EUR sum, and a USD survivor in foreign_items but NOT total_amount.
func TestHandleUnified_CountedAggregationAndForeignExcluded(t *testing.T) {
	h, _ := newUnifiedTestHandler(
		[]model.RecommendationContainmentRow{
			unifiedRow(model.KindOrphan, "/subscriptions/s1/rg/a", "EUR", "s1", "rg1", 10),
			unifiedRow(model.KindOrphan, "/subscriptions/s1/rg/b", "EUR", "s1", "rg1", 30),
			unifiedRow(model.KindUnderReserved, "/subscriptions/s1/rg/usd", "USD", "s1", "rg1", 999),
		},
		[]string{model.KindOrphan, model.KindUnderReserved},
		nil,
	)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeUnified(t, rec)
	if len(body.Items) != 2 {
		t.Fatalf("eur items = %d, want 2", len(body.Items))
	}
	// EUR ranked descending: 30 then 10.
	if body.Items[0].Savings != 30.0 || body.Items[1].Savings != 10.0 {
		t.Fatalf("eur order = %v/%v, want 30 then 10", body.Items[0].Savings, body.Items[1].Savings)
	}
	if body.TotalAmount != 40.0 {
		t.Fatalf("total_amount = %v, want 40.0 (USD excluded)", body.TotalAmount)
	}
	if len(body.ForeignItems) != 1 || body.ForeignItems[0].Currency != "USD" {
		t.Fatalf("foreign_items = %+v, want one USD", body.ForeignItems)
	}
}

// TestHandleUnified_DiskWinsOverUnderReservedAndContextSetAside covers the unified
// view end to end: (a) on one real resource target a disk-retier (rank 1) and a
// per-resource under-reserved-resource (rank 2) overlap, and disk-retier wins
// resolution so the EUR total is just the disk savings; (b) a USD savings-plan-context
// rec is surfaced in foreign_items but never in the EUR items/total (no-FX).
func TestHandleUnified_DiskWinsOverUnderReservedAndContextSetAside(t *testing.T) {
	const overlapTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
	h, _ := newUnifiedTestHandler(
		[]model.RecommendationContainmentRow{
			unifiedRow(model.KindDiskRetier, overlapTarget, "EUR", "s1", "rg1", 60),
			unifiedRow(model.KindUnderReservedResource, overlapTarget, "EUR", "s1", "rg1", 25),
			unifiedRow(model.KindSavingsPlanContext, "synthetic://savings-plan/s1/Single/dsv5/P1Y", "USD", "s1", "rg1", 999),
		},
		[]string{model.KindDiskRetier, model.KindUnderReservedResource, model.KindSavingsPlanContext},
		nil,
	)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeUnified(t, rec)

	// (a) disk-retier wins the overlap; under-reserved-resource is suppressed.
	if len(body.Items) != 1 || body.Items[0].Kind != model.KindDiskRetier {
		t.Fatalf("eur items = %+v, want exactly one disk-retier", body.Items)
	}
	for _, it := range body.Items {
		if it.Kind == model.KindUnderReservedResource {
			t.Fatalf("eur items must not contain under-reserved-resource: %+v", body.Items)
		}
	}
	if math.Abs(body.TotalAmount-60.0) > 1e-6 {
		t.Fatalf("total_amount = %v, want 60.0 (disk wins, under-reserved-resource suppressed)", body.TotalAmount)
	}

	// (b) the savings-plan-context rec is set aside in context_items by kind, never in
	// items, and is not a foreign item either.
	if len(body.ContextItems) != 1 || body.ContextItems[0].Currency != "USD" || len(body.ForeignItems) != 0 {
		t.Fatalf("context_items = %+v foreign_items = %+v, want the one savings-plan-context in context_items", body.ContextItems, body.ForeignItems)
	}
	for _, it := range body.Items {
		if it.Kind == model.KindSavingsPlanContext {
			t.Fatalf("savings-plan-context must NOT appear in items: %+v", body.Items)
		}
	}

	// (c) counted and context items carry their action.
	if body.Items[0].Action != model.ActionRetier {
		t.Errorf("item action = %q, want %q", body.Items[0].Action, model.ActionRetier)
	}
	if body.ContextItems[0].Action != model.ActionBuySavingsPlan {
		t.Errorf("context item action = %q, want %q", body.ContextItems[0].Action, model.ActionBuySavingsPlan)
	}
}

// TestUnified_ForeignAndContextItems: a USD estate keeps its USD context row out of
// total_amount and items, lists a PLN finding as foreign, and serves billing_currency.
func TestUnified_ForeignAndContextItems(t *testing.T) {
	reader := &fakeReader{rollupRows: []model.RecommendationContainmentRow{
		unifiedRow(model.KindOrphan, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a", "USD", "s1", "rg1", 40),
		unifiedRow(model.KindUnderReserved, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/b", "PLN", "s1", "rg1", 70),
		unifiedRow(model.KindSavingsPlanContext, "synthetic://savings-plan/s1/Single/dsv5/P1Y", "USD", "s1", "rg1", 999),
	}, evaluatedKinds: []string{model.KindOrphan}}
	h := NewHandler(&fakeTree{currency: "USD"}, &fakeTree{}, service.NewRecommendationService(reader, reader, zerolog.Nop()),
		&fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
	rec := getRecommendations(t, h, "/api/recommendations/unified")
	body := decodeUnified(t, rec)
	if body.BillingCurrency != "USD" || body.TotalAmount != 40 || len(body.Items) != 1 ||
		len(body.ForeignItems) != 1 || body.ForeignItems[0].Currency != "PLN" ||
		len(body.ContextItems) != 1 || body.ContextItems[0].Savings != 999 {
		t.Fatalf("unified = %+v, want USD total 40, one PLN foreign item, the context row apart", body)
	}
}

// TestHandleUnified_HonorsSubscriptionAndStale covers ?subscription= and
// ?include_stale= passing through with Kind left empty (cross-kind).
func TestHandleUnified_HonorsSubscriptionAndStale(t *testing.T) {
	h, reader := newUnifiedTestHandler(nil, []string{model.KindOrphan}, nil)

	rec := getRecommendations(t, h, "/api/recommendations/unified?subscription=SUBGUID&include_stale=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if reader.gotUnifiedFilter.Subscription != "SUBGUID" {
		t.Fatalf("subscription = %q, want SUBGUID", reader.gotUnifiedFilter.Subscription)
	}
	if !reader.gotUnifiedFilter.IncludeStale {
		t.Fatalf("include_stale = false, want true")
	}
	if reader.gotUnifiedFilter.Kind != "" {
		t.Fatalf("kind = %q, want empty (unified is cross-kind)", reader.gotUnifiedFilter.Kind)
	}
}

// TestHandleUnified_DegradedPartial covers a subset of kinds evaluated: 200, the
// present kinds rendered, degraded listing exactly the absent expected kinds.
func TestHandleUnified_DegradedPartial(t *testing.T) {
	h, _ := newUnifiedTestHandler(
		[]model.RecommendationContainmentRow{
			unifiedRow(model.KindOrphan, "/subscriptions/s1/rg/a", "EUR", "s1", "rg1", 10),
		},
		[]string{model.KindOrphan, model.KindUnderReserved},
		nil,
	)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeUnified(t, rec)
	want := []string{
		model.KindDiskRetier,
		model.KindReservationWaste, model.KindUnderReservedResource,
	}
	if len(body.Degraded) != len(want) {
		t.Fatalf("degraded = %v, want %v", body.Degraded, want)
	}
	for i := range want {
		if body.Degraded[i] != want[i] {
			t.Fatalf("degraded = %v, want %v", body.Degraded, want)
		}
	}
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want 1 present finding", len(body.Items))
	}
}

// TestHandleUnified_FullEstateDegradedEmptyArray covers AC: a fully-populated estate
// yields RAW JSON containing "degraded":[], NOT "degraded":null.
func TestHandleUnified_FullEstateDegradedEmptyArray(t *testing.T) {
	h, _ := newUnifiedTestHandler(nil, []string{
		model.KindOrphan, model.KindDiskRetier,
		model.KindUnderReserved, model.KindUnderReservedResource,
		model.KindReservationWaste,
	}, nil)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"degraded":[]`) {
		t.Fatalf("body must contain \"degraded\":[], got: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"degraded":null`) {
		t.Fatalf("body must NOT contain \"degraded\":null, got: %s", rec.Body.String())
	}
}

// TestHandleUnified_EmptyUnevaluatedIs200 covers an empty/unevaluated estate still 200.
func TestHandleUnified_EmptyUnevaluatedIs200(t *testing.T) {
	h, _ := newUnifiedTestHandler(nil, nil, nil)

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := decodeUnified(t, rec)
	if !body.Unevaluated {
		t.Fatalf("unevaluated = false, want true")
	}
	if body.Items == nil || body.ForeignItems == nil || body.Degraded == nil {
		t.Fatalf("items/foreign_items/degraded must be non-nil: %+v", body)
	}
}

// TestHandleUnified_BadIncludeStale covers a malformed include_stale → 400.
func TestHandleUnified_BadIncludeStale(t *testing.T) {
	h, _ := newUnifiedTestHandler(nil, nil, nil)

	rec := getRecommendations(t, h, "/api/recommendations/unified?include_stale=notabool")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// TestHandleUnified_ServiceError covers a service error → 500 without leaking detail.
func TestHandleUnified_ServiceError(t *testing.T) {
	h, _ := newUnifiedTestHandler(nil, nil, errors.New("neo4j connection refused"))

	rec := getRecommendations(t, h, "/api/recommendations/unified")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "neo4j connection refused") {
		t.Fatalf("internal detail leaked: %s", rec.Body.String())
	}
}

// TestHandleRecommendations_Coverage: each per-kind route asks for its
// own kind's coverage and serves it with ui_kind and coverage_scope "tenant", also under
// a subscription filter; no run gives coverage [] (never null); an error is a 500.
func TestHandleRecommendations_Coverage(t *testing.T) {
	retier := model.Coverage{Check: model.CheckDiskRetier, Examined: 23, Flagged: 10, NotFlagged: 6,
		Skipped: []model.CoverageSkip{{Reason: model.SkipNoMetric, Count: 2}, {Reason: model.SkipOSDisk, Count: 5}}}
	routes := []struct{ path, kind string }{
		{"/api/recommendations?kind=orphan&subscription=s1", model.KindOrphan},
		{"/api/recommendations", ""},
		{"/api/recommendations/reservation-gaps", model.KindUnderReserved},
		{"/api/recommendations/reservation-waste", model.KindReservationWaste},
		{"/api/recommendations/disk-retier?subscription=s1", model.KindDiskRetier},
		{"/api/recommendations/reservation-resource", model.KindUnderReservedResource},
	}
	for _, rt := range routes {
		t.Run(rt.path, func(t *testing.T) {
			f := &fakeRecs{evaluated: true, coverage: []model.Coverage{retier}}
			rec := getRecommendations(t, newTestHandlerWith(&fakeTree{}, f), rt.path)
			if rec.Code != http.StatusOK || f.gotCovKind != rt.kind {
				t.Fatalf("status %d, coverage kind %q; want 200 and %q", rec.Code, f.gotCovKind, rt.kind)
			}
			want := `"coverage":[{"check":"disk-retier","ui_kind":"disk-retier","examined":23,"flagged":10,"not_flagged":6,` +
				`"skipped":[{"reason":"no-metric","count":2},{"reason":"os-disk","count":5}]}],"coverage_scope":"tenant"`
			if !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("body %s\nwant it to contain %s", rec.Body.String(), want)
			}
		})
	}

	t.Run("no run", func(t *testing.T) {
		rec := getRecommendations(t, newTestHandlerWith(&fakeTree{}, &fakeRecs{}), "/api/recommendations/disk-retier")
		if !strings.Contains(rec.Body.String(), `"coverage":[],"coverage_scope":"tenant"`) {
			t.Fatalf("body %s, want coverage [] and scope tenant", rec.Body.String())
		}
	})
	t.Run("coverage error", func(t *testing.T) {
		rec := getRecommendations(t, newTestHandlerWith(&fakeTree{}, &fakeRecs{coverageErr: errors.New("bolt refused")}), "/api/recommendations/disk-retier")
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "bolt refused") {
			t.Fatalf("status %d body %s, want 500 without the cause", rec.Code, rec.Body.String())
		}
	})
}

// TestHandleUnified_Coverage: the unified envelope serves every check's
// record with its ui_kind (advisor and savings-plan-context map to "all") and scope
// "tenant" under a subscription filter; no run gives [].
func TestHandleUnified_Coverage(t *testing.T) {
	h, reader := newUnifiedTestHandler(nil, nil, nil)
	reader.coverage = []model.Coverage{
		{Check: model.CheckAdvisor, Examined: 3, Flagged: 3},
		{Check: model.CheckReservationEstimate, Examined: 158, Flagged: 1, NotFlagged: 2,
			Skipped: []model.CoverageSkip{{Reason: model.SkipReservationCovered, Count: 155}}},
	}
	rec := getRecommendations(t, h, "/api/recommendations/unified?subscription=s1")
	want := `"coverage":[{"check":"advisor","ui_kind":"all","examined":3,"flagged":3,"not_flagged":0,"skipped":[]},` +
		`{"check":"reservation-estimate","ui_kind":"reservation-resource","examined":158,"flagged":1,"not_flagged":2,` +
		`"skipped":[{"reason":"reservation-covered","count":155}]}],"coverage_scope":"tenant"`
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("status %d body %s\nwant it to contain %s", rec.Code, rec.Body.String(), want)
	}

	h, _ = newUnifiedTestHandler(nil, nil, nil)
	if body := getRecommendations(t, h, "/api/recommendations/unified").Body.String(); !strings.Contains(body, `"coverage":[],"coverage_scope":"tenant"`) {
		t.Fatalf("body %s, want coverage [] with no run", body)
	}
}
