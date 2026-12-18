package http

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const exportPath = "/api/recommendations/export.csv"

// wantFindingsHeader is the pinned CSV header.
const wantFindingsHeader = "kind,action,target_resource_id,subscription_id,resource_group,resource_type," +
	"savings,currency,source,lookback,as_of_run,stale,guidance,kept_by_tag"

// readCSV checks the body starts with the UTF-8 BOM, then parses the rest and returns
// the header and the data rows.
func readCSV(t *testing.T, rec *httptest.ResponseRecorder) (header []string, rows [][]string) {
	t.Helper()
	body, hasBOM := strings.CutPrefix(rec.Body.String(), "\xEF\xBB\xBF")
	if !hasBOM {
		t.Fatalf("body does not start with the UTF-8 BOM: %q", rec.Body.String())
	}
	all, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parsing csv: %v\n%s", err, rec.Body.String())
	}
	if len(all) == 0 {
		t.Fatal("csv has no header")
	}
	return all[0], all[1:]
}

// col returns the named column of row.
func col(t *testing.T, header, row []string, name string) string {
	t.Helper()
	i := slices.Index(header, name)
	if i < 0 {
		t.Fatalf("column %q missing from header %v", name, header)
	}
	return row[i]
}

// exportFixture is a mixed estate: three EUR findings (one worth 0, one with
// Advisor free text in its detail) and one USD savings plan.
func exportFixture() []model.RecommendationContainmentRow {
	orphan := unifiedRow(model.KindOrphan,
		"/subscriptions/S1/resourceGroups/RG1/providers/Microsoft.Compute/disks/d1", "EUR", "s1", "rg1", 30.35)
	orphan.Source = model.SourceGraph
	orphan.AsOfRun = "run-1"
	orphan.DetailJSON = `{"guidance":"advisory only: snapshot the disk, then delete","sku":"P10"}`

	zero := unifiedRow(model.KindDiskRetier,
		"/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d2", "EUR", "s1", "rg1", 0)

	advisor := unifiedRow(model.KindUnderReserved,
		"/subscriptions/s1/providers/Microsoft.Advisor/recommendations/a1", "EUR", "s1", "", 10.15)
	advisor.DetailJSON = `{"problem":"=HYPERLINK(\"x\")","solution":"buy things"}`

	usd := unifiedRow(model.KindSavingsPlanContext,
		"synthetic://savings-plan/s1/Single/dsv5/P1Y", "USD", "s1", "", 999.5)

	return []model.RecommendationContainmentRow{orphan, zero, advisor, usd}
}

func TestHandleExportCSV_HeaderHeadersAndRows(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(exportFixture(),
		[]string{model.KindOrphan, model.KindDiskRetier, model.KindUnderReserved, model.KindSavingsPlanContext}, nil)

	rec := getRecommendations(t, h, exportPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("content-type = %q", ct)
	}
	cd := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="azurecostmap-findings-`) || !strings.HasSuffix(cd, `.csv"`) ||
		len(cd) != len(`attachment; filename="azurecostmap-findings-YYYY-MM-DD.csv"`) {
		t.Fatalf("content-disposition = %q", cd)
	}

	header, rows := readCSV(t, rec)
	if got := strings.Join(header, ","); got != wantFindingsHeader {
		t.Fatalf("header = %q, want %q", got, wantFindingsHeader)
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4 (3 EUR incl. the 0 EUR one, 1 USD)", len(rows))
	}

	// EUR rows first, USD last.
	for i, row := range rows {
		want := "EUR"
		if i == len(rows)-1 {
			want = "USD"
		}
		if c := col(t, header, row, "currency"); c != want {
			t.Fatalf("row %d currency = %q, want %q", i, c, want)
		}
	}

	orphan := rows[0]
	for name, want := range map[string]string{
		"kind":            model.KindOrphan,
		"action":          model.ActionDelete,
		"subscription_id": "s1",
		"resource_group":  "rg1",
		"resource_type":   "microsoft.compute/disks",
		"savings":         "30.35",
		"source":          model.SourceGraph,
		"as_of_run":       "run-1",
		"stale":           "false",
		"guidance":        "advisory only: snapshot the disk, then delete",
	} {
		if got := col(t, header, orphan, name); got != want {
			t.Errorf("orphan %s = %q, want %q", name, got, want)
		}
	}

	if strings.Contains(rec.Body.String(), "HYPERLINK") || strings.Contains(rec.Body.String(), "buy things") {
		t.Fatalf("Advisor problem/solution text leaked into the export:\n%s", rec.Body.String())
	}
}

// TestAKSOrphan_JSONAndCSVAgree: an orphan with AKSCluster set is
// review-aks with aks_cluster in the unified JSON and review-aks in the CSV; a plain
// orphan stays delete and its JSON has no aks_cluster key.
func TestAKSOrphan_JSONAndCSVAgree(t *testing.T) {
	t.Parallel()
	aks := unifiedRow(model.KindOrphan,
		"/subscriptions/s1/resourcegroups/mc_nodes/providers/microsoft.compute/disks/pvc-1", "EUR", "s1", "mc_nodes", 20)
	aks.AKSCluster = "aks-prod"
	aks.DetailJSON = `{"guidance":"advisory only: managed by AKS cluster aks-prod; check the PersistentVolumeClaim"}`
	plain := unifiedRow(model.KindOrphan,
		"/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1", "EUR", "s1", "rg1", 10)
	h, _ := newUnifiedTestHandler([]model.RecommendationContainmentRow{aks, plain}, []string{model.KindOrphan}, nil)

	var raw struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(getRecommendations(t, h, "/api/recommendations/unified").Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(raw.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(raw.Items))
	}
	if raw.Items[0]["action"] != "review-aks" || raw.Items[0]["aks_cluster"] != "aks-prod" {
		t.Errorf("AKS item = %v, want action review-aks and aks_cluster aks-prod", raw.Items[0])
	}
	if _, has := raw.Items[1]["aks_cluster"]; raw.Items[1]["action"] != "delete" || has {
		t.Errorf("plain item = %v, want action delete and no aks_cluster", raw.Items[1])
	}
	// The AKS orphan's 20 stays in the headline beside the plain 10.
	if got := decodeUnified(t, getRecommendations(t, h, "/api/recommendations/unified")).TotalAmount; got != 30 {
		t.Errorf("total_amount = %v, want 30 (AKS 20 EUR + plain 10 EUR)", got)
	}

	header, rows := readCSV(t, getRecommendations(t, h, exportPath))
	if len(rows) != 2 {
		t.Fatalf("csv rows = %d, want 2", len(rows))
	}
	if got := col(t, header, rows[0], "action"); got != "review-aks" {
		t.Errorf("AKS csv action = %q, want review-aks", got)
	}
	if got := col(t, header, rows[0], "guidance"); !strings.Contains(got, "PersistentVolumeClaim") {
		t.Errorf("AKS csv guidance = %q, want the Kubernetes guidance", got)
	}
	if got := col(t, header, rows[1], "action"); got != "delete" {
		t.Errorf("plain csv action = %q, want delete", got)
	}
}

// TestHandleExportCSV_CountedSumMatchesUnifiedTotal parses the CSV back and checks the
// billing-currency rows add up to the unified view's total_amount, with the USD
// savings-plan context row left out.
func TestHandleExportCSV_CountedSumMatchesUnifiedTotal(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(exportFixture(),
		[]string{model.KindOrphan, model.KindDiskRetier, model.KindUnderReserved, model.KindSavingsPlanContext}, nil)

	unified := decodeUnified(t, getRecommendations(t, h, "/api/recommendations/unified"))
	header, rows := readCSV(t, getRecommendations(t, h, exportPath))

	var amount []model.Money
	otherRows := 0
	for _, row := range rows {
		v, err := strconv.ParseFloat(col(t, header, row, "savings"), 64)
		if err != nil {
			t.Fatalf("savings %q: %v", col(t, header, row, "savings"), err)
		}
		switch c := col(t, header, row, "currency"); c {
		case "EUR":
			amount = append(amount, model.NewMoney(v, "EUR"))
		case "USD":
			otherRows++
		default:
			t.Fatalf("unexpected currency %q", c)
		}
	}
	sum, err := model.Sum(amount...)
	if err != nil {
		t.Fatalf("summing EUR rows: %v", err)
	}
	if want := model.NewMoney(unified.TotalAmount, "EUR"); sum.Micros() != want.Micros() {
		t.Fatalf("sum of EUR rows = %v, want total_amount %v", sum.Amount(), unified.TotalAmount)
	}
	if otherRows != len(unified.ContextItems) || otherRows != 1 {
		t.Fatalf("usd rows = %d, want %d (and 1)", otherRows, len(unified.ContextItems))
	}
}

// TestExportCSV_ContextRowsOrder: rows come counted, foreign, context, kept; a row with
// no currency is a 500, never written as any currency.
func TestExportCSV_ContextRowsOrder(t *testing.T) {
	t.Parallel()
	kept := unifiedRow(model.KindOrphan, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/kept", "EUR", "s1", "rg1", 5)
	kept.KeptByTag = true
	h, _ := newUnifiedTestHandler([]model.RecommendationContainmentRow{
		kept,
		unifiedRow(model.KindSavingsPlanContext, "synthetic://savings-plan/s1/Single/dsv5/P1Y", "EUR", "s1", "", 50),
		unifiedRow(model.KindUnderReserved, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/f", "USD", "s1", "rg1", 9),
		unifiedRow(model.KindOrphan, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/c", "EUR", "s1", "rg1", 1),
	}, []string{model.KindOrphan}, nil)
	header, rows := readCSV(t, getRecommendations(t, h, exportPath))
	want := []string{model.KindOrphan, model.KindUnderReserved, model.KindSavingsPlanContext, model.KindOrphan}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for i, w := range want {
		if got := col(t, header, rows[i], "kind"); got != w {
			t.Errorf("row %d kind = %q, want %q", i, got, w)
		}
	}

	blank, _ := newUnifiedTestHandler([]model.RecommendationContainmentRow{
		unifiedRow(model.KindSavingsPlanContext, "synthetic://savings-plan/s1/Single/dsv5/P1Y", "", "s1", "", 50),
	}, []string{model.KindOrphan}, nil)
	if rec := getRecommendations(t, blank, exportPath); rec.Code != http.StatusInternalServerError {
		t.Fatalf("blank currency status = %d, want 500", rec.Code)
	}
}

func TestHandleExportCSV_EmptyOrUnevaluatedIsHeaderOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		evaluatedKinds []string
	}{
		{"evaluated, no findings", []string{model.KindOrphan}},
		{"unevaluated", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _ := newUnifiedTestHandler(nil, tt.evaluatedKinds, nil)
			rec := getRecommendations(t, h, exportPath)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			header, rows := readCSV(t, rec)
			if strings.Join(header, ",") != wantFindingsHeader || len(rows) != 0 {
				t.Fatalf("body = %q, want header only", rec.Body.String())
			}
		})
	}
}

func TestHandleExportCSV_QueryParams(t *testing.T) {
	t.Parallel()
	t.Run("malformed include_stale is 400", func(t *testing.T) {
		t.Parallel()
		h, _ := newUnifiedTestHandler(nil, nil, nil)
		if rec := getRecommendations(t, h, exportPath+"?include_stale=maybe"); rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})
	t.Run("subscription and include_stale reach the service", func(t *testing.T) {
		t.Parallel()
		h, reader := newUnifiedTestHandler(nil, nil, nil)
		if rec := getRecommendations(t, h, exportPath+"?subscription=s9&include_stale=true"); rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := reader.gotUnifiedFilter; got.Subscription != "s9" || !got.IncludeStale {
			t.Fatalf("filter = %+v, want subscription s9 + include_stale", got)
		}
	})
}

// TestHandleExportCSV_ServiceError checks a service failure is the JSON 500, not a
// CSV download, and does not leak the cause.
func TestHandleExportCSV_ServiceError(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(nil, nil, errors.New("neo4j connection refused"))

	rec := getRecommendations(t, h, exportPath)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("content-type = %q, want not text/csv", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != "" {
		t.Fatalf("content-disposition = %q, want empty", cd)
	}
	if strings.Contains(rec.Body.String(), "neo4j connection refused") {
		t.Fatalf("internal detail leaked: %s", rec.Body.String())
	}
}

// TestFindingCSVRecord_TargetIDs pins what ParseARMID fills for each target shape:
// non-ARM targets keep only what the id itself carries, nothing is invented.
func TestFindingCSVRecord_TargetIDs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name               string
		target             string
		wantSub, wantRG    string
		wantType, wantCurr string
		currency           string
	}{
		{"arm resource, mixed case", "/subscriptions/S1/resourceGroups/RG/providers/Microsoft.Compute/disks/D",
			"s1", "rg", "microsoft.compute/disks", "EUR", "EUR"},
		{"synthetic savings plan", "synthetic://savings-plan/s1/Single/dsv5/P1Y", "", "", "", "USD", "USD"},
		{"derived reservation waste", "/subscriptions/s1/providers/AzureCostMap.Derived/reservationWaste/o1",
			"s1", "", "azurecostmap.derived/reservationwaste", "EUR", "EUR"},
		{"derived under-reserved scope marker", "/subscriptions/s1/providers/AzureCostMap.Derived/underReserved/_scope",
			"s1", "", "azurecostmap.derived/underreserved", "EUR", "EUR"},
		{"zloty finding keeps its currency", "/subscriptions/s1/resourcegroups/rg/providers/p/t/n",
			"s1", "rg", "p/t", "PLN", "PLN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := model.RecommendationRecord{Recommendation: model.Recommendation{
				Kind: model.KindOrphan, TargetResourceID: tt.target, Currency: tt.currency,
			}}
			row := findingCSVRecord(rec)
			header := findingsCSVColumns
			if got := col(t, header, row, "subscription_id"); got != tt.wantSub {
				t.Errorf("subscription_id = %q, want %q", got, tt.wantSub)
			}
			if got := col(t, header, row, "resource_group"); got != tt.wantRG {
				t.Errorf("resource_group = %q, want %q", got, tt.wantRG)
			}
			if got := col(t, header, row, "resource_type"); got != tt.wantType {
				t.Errorf("resource_type = %q, want %q", got, tt.wantType)
			}
			if got := col(t, header, row, "currency"); got != tt.wantCurr {
				t.Errorf("currency = %q, want %q", got, tt.wantCurr)
			}
		})
	}
}
