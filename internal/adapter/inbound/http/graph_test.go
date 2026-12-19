package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeGraph implements GraphProvider; it records the call so tests assert parsing.
type fakeGraph struct {
	g        model.Graph
	err      error
	called   bool
	gotMonth string
	gotRef   model.GraphRef
	gotLimit int
}

func (f *fakeGraph) Graph(_ context.Context, month string, ref model.GraphRef, limit int, _ model.Currency) (model.Graph, error) {
	f.called, f.gotMonth, f.gotRef, f.gotLimit = true, month, ref, limit
	return f.g, f.err
}

func graphGet(t *testing.T, f *fakeGraph, query string) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHandler(&fakeTree{}, &fakeTree{}, &fakeRecs{}, f, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/graph"+query, http.NoBody))
	return rec
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e errorJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decoding error body %q: %v", rec.Body.String(), err)
	}
	return e.Error
}

func TestParseNodeParam_SplitsOnFirstColon(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw      string
		wantKind string
		wantKey  string
	}{
		{"resource:synthetic://m365", model.GraphKindResource, "synthetic://m365"},
		{"resource-group:/subscriptions/S1/resourceGroups/RG:x", model.GraphKindResourceGroup, "/subscriptions/s1/resourcegroups/rg:x"},
		{"", model.GraphKindTenant, ""},
		{"tenant:t1", model.GraphKindTenant, "t1"},
	}
	for _, tt := range tests {
		ref, err := parseNodeParam(tt.raw)
		if err != nil || ref.Kind != tt.wantKind || ref.Key != tt.wantKey {
			t.Errorf("parseNodeParam(%q) = %+v, %v; want %s / %s", tt.raw, ref, err, tt.wantKind, tt.wantKey)
		}
	}
	for _, bad := range []string{"nocolon", "AzureResource:x", "Resource:x", ":x"} {
		if _, err := parseNodeParam(bad); err == nil {
			t.Errorf("parseNodeParam(%q) accepted, want error", bad)
		}
	}
}

func TestParseNodeParam_RejectsOver1024Bytes(t *testing.T) {
	t.Parallel()
	ok := "resource:" + strings.Repeat("a", 1024-len("resource:"))
	if _, err := parseNodeParam(ok); err != nil {
		t.Fatalf("1024 bytes rejected: %v", err)
	}
	if _, err := parseNodeParam(ok + "a"); err == nil {
		t.Fatal("1025 bytes accepted, want error")
	}
	f := &fakeGraph{}
	if rec := graphGet(t, f, "?month=2026-11&node="+ok+"a"); rec.Code != http.StatusBadRequest || f.called {
		t.Fatalf("status %d called=%v, want 400 without reaching the provider", rec.Code, f.called)
	}
}

func TestHandler_GraphDefaultsToTenant(t *testing.T) {
	t.Parallel()
	f := &fakeGraph{g: model.Graph{Month: "2026-11", Focus: model.GraphNode{ID: "tenant:t1", Kind: "tenant"}}}
	rec := graphGet(t, f, "?month=2026-11")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if f.gotRef != (model.GraphRef{Kind: model.GraphKindTenant}) || f.gotLimit != 50 || f.gotMonth != "2026-11" {
		t.Fatalf("provider got %+v limit %d month %s, want tenant / 50 / 2026-11", f.gotRef, f.gotLimit, f.gotMonth)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"month", "focus", "ancestors", "nodes", "edges", "rest"} {
		if _, ok := body[k]; !ok {
			t.Errorf("response lacks %q", k)
		}
	}
	for _, k := range []string{"ancestors", "nodes", "edges"} {
		if string(body[k]) != "[]" {
			t.Errorf("%s = %s, want []", k, body[k])
		}
	}
	if string(body["rest"]) != "null" {
		t.Errorf("rest = %s, want null", body["rest"])
	}
}

func TestHandler_GraphRequiresMonth(t *testing.T) {
	t.Parallel()
	f := &fakeGraph{}
	if rec := graphGet(t, f, ""); rec.Code != http.StatusBadRequest || f.called {
		t.Fatalf("status %d called=%v, want 400 (no 2026-05 default)", rec.Code, f.called)
	}
}

func TestHandler_GraphRejectsBadMonth(t *testing.T) {
	t.Parallel()
	for _, m := range []string{"2026-13", "2026-1", "26-11", "2026-11-01", "x"} {
		f := &fakeGraph{}
		if rec := graphGet(t, f, "?month="+m); rec.Code != http.StatusBadRequest || f.called {
			t.Errorf("month %q: status %d called=%v, want 400", m, rec.Code, f.called)
		}
	}
}

func TestHandler_GraphRejectsUnknownKind(t *testing.T) {
	t.Parallel()
	f := &fakeGraph{}
	if rec := graphGet(t, f, "?month=2026-11&node=AzureResource:x"); rec.Code != http.StatusBadRequest || f.called {
		t.Fatalf("status %d called=%v, want 400", rec.Code, f.called)
	}
}

func TestHandler_GraphRejectsBadLimit(t *testing.T) {
	t.Parallel()
	for _, l := range []string{"0", "201", "x", "-1", "1.5"} {
		f := &fakeGraph{}
		if rec := graphGet(t, f, "?month=2026-11&limit="+l); rec.Code != http.StatusBadRequest || f.called {
			t.Errorf("limit %q: status %d called=%v, want 400", l, rec.Code, f.called)
		}
	}
	for _, l := range []string{"1", "200"} {
		f := &fakeGraph{}
		if rec := graphGet(t, f, "?month=2026-11&limit="+l); rec.Code != http.StatusOK || fmt.Sprint(f.gotLimit) != l {
			t.Errorf("limit %q: status %d got %d, want 200", l, rec.Code, f.gotLimit)
		}
	}
}

func TestHandler_GraphUnknownKey404(t *testing.T) {
	t.Parallel()
	f := &fakeGraph{err: fmt.Errorf("%w: resource:nope", service.ErrGraphNodeNotFound)}
	rec := graphGet(t, f, "?month=2026-11&node=resource:nope")
	if rec.Code != http.StatusNotFound || errorBody(t, rec) != "node not found" {
		t.Fatalf("status %d body %s, want 404 node not found", rec.Code, rec.Body.String())
	}
}

func TestHandler_GraphUnsyncedMonth404(t *testing.T) {
	t.Parallel()
	f := &fakeGraph{err: fmt.Errorf("%w: 2031-01", service.ErrGraphMonthNotSynced)}
	rec := graphGet(t, f, "?month=2031-01")
	if rec.Code != http.StatusNotFound || errorBody(t, rec) != "month not synced: 2031-01" {
		t.Fatalf("status %d body %s, want 404 month not synced: 2031-01", rec.Code, rec.Body.String())
	}
}

func TestHandler_GraphEdgePropsShape(t *testing.T) {
	t.Parallel()
	var edges []model.GraphEdge
	for _, typ := range []string{model.GraphEdgeContains, model.GraphEdgeAttachesDisk, model.GraphEdgeInLBPool,
		model.GraphEdgeHasNIC, model.GraphEdgeUsesPublicIP, model.GraphEdgePrivateLinkTo, model.GraphEdgeHasNodePool,
		model.GraphEdgeManagesRG} {
		// every field set, so a type that leaks a prop it must not carry shows up
		edges = append(edges, model.GraphEdge{Source: "a", Target: "b", Type: typ, LUN: 0, Caching: "None", Pool: "p1"})
	}
	rec := graphGet(t, &fakeGraph{g: model.Graph{Edges: edges}}, "?month=2026-11")
	var body struct {
		Edges []struct {
			Type  string          `json:"type"`
			Props json.RawMessage `json:"props"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		model.GraphEdgeAttachesDisk: `{"lun":0,"caching":"None"}`,
		model.GraphEdgeInLBPool:     `{"pool":"p1"}`,
	}
	for _, e := range body.Edges {
		w, ok := want[e.Type]
		if !ok {
			w = `{}`
		}
		if string(e.Props) != w {
			t.Errorf("%s props = %s, want %s", e.Type, e.Props, w)
		}
	}
	if len(body.Edges) != len(edges) {
		t.Fatalf("edges = %d, want %d", len(body.Edges), len(edges))
	}
}

// TestHandler_GraphMetaUntracked pins the untracked-spend wire: meta.untracked on the focus
// and listed nodes that carry a class; omitted on the others.
func TestHandler_GraphMetaUntracked(t *testing.T) {
	t.Parallel()
	g := model.Graph{
		Focus: model.GraphNode{ID: "resource:d1", Kind: "resource", Meta: model.GraphMeta{Status: "archived", Untracked: model.UntrackedDeleted}},
		Nodes: []model.GraphNode{
			{ID: "resource:ip", Kind: "resource", Meta: model.GraphMeta{Type: "cost-only", Untracked: model.UntrackedBillOnly}},
			{ID: "resource:vm", Kind: "resource", Meta: model.GraphMeta{Type: "microsoft.compute/virtualmachines", Status: "live"}},
		},
	}
	body := graphGet(t, &fakeGraph{g: g}, "?month=2026-11").Body.String()
	for _, s := range []string{`"status":"archived","location":"","untracked":"deleted"`, `"untracked":"bill-only"`} {
		if !strings.Contains(body, s) {
			t.Errorf("body lacks %s:\n%s", s, body)
		}
	}
	if strings.Count(body, `"untracked"`) != 2 {
		t.Errorf("untracked must appear on the two classified nodes only:\n%s", body)
	}
}

func TestHandler_GraphAttachmentsShape(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 12, 1, 9, 30, 0, 0, time.FixedZone("x", 3600))
	with := 113.0
	g := model.Graph{
		Focus: model.GraphNode{ID: "resource:vm1", Kind: "resource", SharedBy: 0,
			Meta: model.GraphMeta{WithAttachmentsAmount: &with, AttachmentsAsOf: &ts}},
		Nodes: []model.GraphNode{{ID: "resource:lb", Kind: "resource", SharedBy: 2}},
		Attachments: &model.Attachments{OwnAmount: 100, WithAttachmentsAmount: 113,
			ByType: map[string]float64{model.GraphEdgeAttachesDisk: 13},
			Shared: []model.ReachNode{{ID: "lb", Amount: 12.34, SharedBy: 2}}, AsOf: &ts},
		AttachmentsRest: &model.GraphRest{Count: 3, Amount: 4.5},
	}
	rec := graphGet(t, &fakeGraph{g: g}, "?month=2026-11")
	body := rec.Body.String()
	for _, s := range []string{
		`"attachments":{"own_amount":100,"with_attachments_amount":113,"by_type":{"attaches_disk":13},` +
			`"shared":[{"id":"resource:lb","amount":12.34,"shared_by":2}],"rest":{"count":3,"amount":4.5},"as_of":"2026-12-01T08:30:00Z"}`,
		`"with_attachments_amount":113,"attachments_as_of":"2026-12-01T08:30:00Z"`,
		`"shared_by":2`,
	} {
		if !strings.Contains(body, s) {
			t.Errorf("body lacks %s:\n%s", s, body)
		}
	}

	// Not a root: attachments and the meta figure are null, never omitted.
	rec = graphGet(t, &fakeGraph{g: model.Graph{Focus: model.GraphNode{ID: "resource:d", Kind: "resource"}}}, "?month=2026-11")
	body = rec.Body.String()
	for _, s := range []string{`"attachments":null`, `"with_attachments_amount":null`, `"attachments_as_of":null`, `"shared_by":0`} {
		if !strings.Contains(body, s) {
			t.Errorf("non-root body lacks %s:\n%s", s, body)
		}
	}
}
