package http

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// azurecostmap=keep on the served contract. All expected figures are
// hand-computed on the fixture.

const (
	keptOrphanID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept"
	plainOrphan  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/plain"
	keptRetierID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/kept-retier"
	keptUSDID    = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.network/publicipaddresses/kept-usd"
	spContextID  = "synthetic://savings-plan/s1/Single/dsv5/P1Y"
)

// keptFixture: a plain orphan 10 (counts), a kept orphan 25 (set aside), a kept
// disk's re-tier 40 on its own target (counts: keep removes delete-type advice only),
// a kept USD orphan 7 (set aside, never summed) and a counted USD savings plan 99.
//
// Headline: 10 + 40 = 50. With the tag removed it would be 10 + 25 + 40 = 75
// = Σ kept_items (EUR) 25 + total_amount 50. The identity holds because no kept
// orphan shares its target with another finding here.
func keptFixture() []model.RecommendationContainmentRow {
	kept := unifiedRow(model.KindOrphan, keptOrphanID, "EUR", "s1", "rg1", 25)
	kept.KeptByTag = true
	keptUSD := unifiedRow(model.KindOrphan, keptUSDID, "USD", "s1", "rg1", 7)
	keptUSD.KeptByTag = true
	retier := unifiedRow(model.KindDiskRetier, keptRetierID, "EUR", "s1", "rg1", 40)
	retier.KeptByTag = true
	return []model.RecommendationContainmentRow{
		kept,
		keptUSD,
		unifiedRow(model.KindOrphan, plainOrphan, "EUR", "s1", "rg1", 10),
		retier,
		unifiedRow(model.KindSavingsPlanContext, spContextID, "USD", "s1", "", 99),
	}
}

func countedSum(items []recommendationJSON) float64 {
	var s float64
	for _, it := range items {
		if it.Currency != "USD" {
			s += it.Savings
		}
	}
	return s
}

func targets(items []recommendationJSON) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.TargetResourceID)
	}
	return out
}

func TestUnified_KeptItems(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(keptFixture(),
		[]string{model.KindOrphan, model.KindDiskRetier, model.KindSavingsPlanContext}, nil)
	rec := getRecommendations(t, h, "/api/recommendations/unified")
	body := decodeUnified(t, rec)

	if body.TotalAmount != 50 {
		t.Fatalf("total_amount = %v, want 50 (plain orphan 10 + kept disk's re-tier 40)", body.TotalAmount)
	}
	if got := countedSum(body.Items); got != body.TotalAmount {
		t.Fatalf("Σ items = %v, want total_amount %v", got, body.TotalAmount)
	}
	if got := strings.Join(targets(body.Items), ","); got != keptRetierID+","+plainOrphan {
		t.Fatalf("items = %s, want the re-tier then the plain orphan", got)
	}
	if got := strings.Join(targets(body.KeptItems), ","); got != keptOrphanID+","+keptUSDID {
		t.Fatalf("kept_items = %s, want the kept orphan then the kept USD orphan", got)
	}
	if got := countedSum(body.KeptItems) + body.TotalAmount; got != 75 {
		t.Fatalf("Σ kept_items (EUR) + total_amount = %v, want 75 (the headline with the tag removed)", got)
	}
	if len(body.ContextItems) != 1 || body.ContextItems[0].TargetResourceID != spContextID || len(body.ForeignItems) != 0 {
		t.Fatalf("context_items = %+v foreign_items = %+v, want only the savings plan in context (the kept USD orphan is set aside)", body.ContextItems, body.ForeignItems)
	}
	if len(body.Rollup) != 1 || body.Rollup[0].Amount != 50 {
		t.Fatalf("rollup = %+v, want one subscription at 50 (kept findings not rolled up)", body.Rollup)
	}

	// kept_by_tag is always sent: true on the counted re-tier of a kept disk, false on the plain orphan.
	var raw struct {
		Items     []map[string]any `json:"items"`
		KeptItems []map[string]any `json:"kept_items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Items[0]["kept_by_tag"] != true || raw.Items[1]["kept_by_tag"] != false {
		t.Fatalf("items kept_by_tag = %v / %v, want true / false", raw.Items[0]["kept_by_tag"], raw.Items[1]["kept_by_tag"])
	}
	if raw.KeptItems[0]["kept_by_tag"] != true || raw.KeptItems[0]["action"] != model.ActionDelete {
		t.Fatalf("kept item = %v, want kept_by_tag true and action delete", raw.KeptItems[0])
	}
}

func TestUnified_KeptItemsEmptyArray(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(nil, nil, nil)
	if body := getRecommendations(t, h, "/api/recommendations/unified").Body.String(); !strings.Contains(body, `"kept_items":[]`) {
		t.Fatalf("body = %s, want \"kept_items\":[]", body)
	}
}

func TestList_KeptItems(t *testing.T) {
	t.Parallel()
	record := func(kind, target string, savings float64, kept bool) model.RecommendationRecord {
		r := recRecord(kind, target, model.StatusOpen, model.SourceGraph, "EUR", savings, time.Time{})
		r.KeptByTag = kept
		return r
	}
	r := &fakeRecs{evaluated: true, records: []model.RecommendationRecord{
		record(model.KindOrphan, keptOrphanID, 40, true), // a kept orphan: set aside
		record(model.KindOrphan, plainOrphan, 25, false),
		record(model.KindDiskRetier, keptRetierID, 10, true), // a kept disk's re-tier: counts
	}}
	h := newTestHandlerWith(&fakeTree{}, r)

	var body recommendationsEnvelope
	if err := json.Unmarshal(getRecommendations(t, h, "/api/recommendations").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(targets(body.Items), ","); got != plainOrphan+","+keptRetierID {
		t.Fatalf("items = %s, want the unkept orphan then the re-tier, in reader order", got)
	}
	if countedSum(body.Items) != 35 {
		t.Fatalf("Σ items = %v, want 35 (25 + 10; the kept orphan's 40 left out)", countedSum(body.Items))
	}
	if len(body.KeptItems) != 1 || body.KeptItems[0].TargetResourceID != keptOrphanID || !body.KeptItems[0].KeptByTag {
		t.Fatalf("kept_items = %+v, want the kept orphan", body.KeptItems)
	}

	empty := newTestHandlerWith(&fakeTree{}, &fakeRecs{evaluated: true})
	if got := getRecommendations(t, empty, "/api/recommendations/disk-retier").Body.String(); !strings.Contains(got, `"kept_items":[]`) {
		t.Fatalf("per-kind body = %s, want \"kept_items\":[]", got)
	}
}

func TestExportCSV_KeptRowsLast(t *testing.T) {
	t.Parallel()
	h, _ := newUnifiedTestHandler(keptFixture(),
		[]string{model.KindOrphan, model.KindDiskRetier, model.KindSavingsPlanContext}, nil)
	header, rows := readCSV(t, getRecommendations(t, h, exportPath))
	if header[len(header)-1] != "kept_by_tag" {
		t.Fatalf("last column = %q, want kept_by_tag", header[len(header)-1])
	}
	want := []struct{ target, kept string }{
		{keptRetierID, "true"}, {plainOrphan, "false"}, // counted
		{spContextID, "false"},                      // context
		{keptOrphanID, "true"}, {keptUSDID, "true"}, // kept
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for i, w := range want {
		if got := col(t, header, rows[i], "target_resource_id"); got != w.target {
			t.Errorf("row %d target = %q, want %q", i, got, w.target)
		}
		if got := col(t, header, rows[i], "kept_by_tag"); got != w.kept {
			t.Errorf("row %d kept_by_tag = %q, want %q", i, got, w.kept)
		}
	}
}

func TestMCP_FindingsKeptItems(t *testing.T) {
	t.Parallel()
	h, _, reader, _ := mcpFixtureHandler()
	reader.rollupRows[0].KeptByTag = true // the fixture's 12.5 EUR orphan
	_, cs := mcpServer(t, h)

	text, isErr := callTool(t, cs, "findings", nil)
	if isErr {
		t.Fatalf("tool error %q", text)
	}
	var env unifiedEnvelope
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Items) != 0 || env.TotalAmount != 0 || len(env.KeptItems) != 1 || env.KeptItems[0].Savings != 12.5 {
		t.Fatalf("findings = items %+v total %v kept %+v, want no items, total 0, the 12.5 EUR orphan kept", env.Items, env.TotalAmount, env.KeptItems)
	}
}
