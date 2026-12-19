package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// mcpServer serves h on a loopback httptest server and returns its base URL and an
// MCP client session connected to /mcp.
func mcpServer(t *testing.T, h *Handler) (string, *mcp.ClientSession) {
	t.Helper()
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL + "/mcp",
	}, nil)
	if err != nil {
		t.Fatalf("connecting MCP client: %v", err)
	}
	t.Cleanup(func() {
		if err := cs.Close(); err != nil {
			t.Logf("closing MCP session: %v", err)
		}
	})
	return srv.URL, cs
}

// callTool calls a tool and returns its single text block and the error flag.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): protocol error %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("CallTool(%s): %d content blocks, want 1", name, len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s): content is %T, want text", name, res.Content[0])
	}
	if !res.IsError && res.StructuredContent != nil {
		t.Fatalf("CallTool(%s): structured content present, want text only", name)
	}
	return text.Text, res.IsError
}

func decodeAny(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decoding %q: %v", raw, err)
	}
	return v
}

func httpGetBody(t *testing.T, url string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, resp)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", url, resp.StatusCode, body)
	}
	return body
}

// mcpFixtureHandler wires fakes for every port: a tree, groups and a trend; the
// real unified service over a fakeReader with an action and a detail on the finding
// (AsOfTS zero so age_seconds is stable across calls); and a graph.
func mcpFixtureHandler() (*Handler, *fakeTree, *fakeReader, *fakeGraph) {
	tree := &fakeTree{
		node:   cannedTree(),
		groups: []model.GroupTotal{{Name: "frontend", Amount: 8607.75, Pct: 100}},
		trend:  service.CostTrend{Environments: []string{"prod"}},
		newest: "2026-10", newestOK: true,
	}
	reader := &fakeReader{
		rollupRows: []model.RecommendationContainmentRow{{
			RecommendationRecord: model.RecommendationRecord{
				Recommendation: model.Recommendation{
					Kind: model.KindOrphan, Currency: "EUR", Status: model.StatusOpen, Savings: 12.5,
					TargetResourceID: "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1",
					DetailJSON:       `{"guidance":"delete it"}`,
				},
			},
			SubscriptionID: "s1", ResourceGroup: "rg1",
		}},
		evaluatedKinds: []string{model.KindOrphan},
		coverage:       []model.Coverage{{Check: model.CheckOrphanDisk, Examined: 10, Flagged: 8, NotFlagged: 2}},
		changesOK:      true,
		changes: model.RunChanges{
			RunID: "run-2", Timestamp: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
			Summary: model.RunSummary{PreviousRunID: "run-1", HeadlineFrom: 10, HeadlineTo: 12.5, OpenCount: 1,
				NewKeys: []string{"k1"}, ReopenedKeys: []string{}, ResolvedKeys: []string{}, NewAmount: 12.5},
			New: []model.RecommendationRecord{{Recommendation: model.Recommendation{Key: "k1", Kind: model.KindOrphan,
				TargetResourceID: "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1", Savings: 12.5, Currency: "EUR", Status: model.StatusOpen}}},
		},
	}
	graph := &fakeGraph{g: model.Graph{Month: "2026-10", Focus: model.GraphNode{ID: "tenant:t1", Kind: "tenant"}}}
	recs := service.NewRecommendationService(reader, reader, zerolog.Nop())
	budget := &fakeBudget{b: service.Budget{
		MonthsUsed: 5, Month: "2026-11", BasisMonth: "2026-10", HeadroomPct: 10,
		Environments: []service.BudgetEnvironment{{Environment: "prod", BudgetFigures: service.BudgetFigures{ReservationAmount: 100, Suggested: 110}}},
		Total:        &service.BudgetFigures{ReservationAmount: 100, Suggested: 110},
		Backtest:     []service.BudgetBacktest{{Month: "2026-10", Forecast: 9, Actual: 10, ErrorAmount: 1}},
	}}
	return NewHandler(tree, tree, recs, graph, budget, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()), tree, reader, graph
}

func TestMCP_ListsReadOnlyTools(t *testing.T) {
	t.Parallel()
	h, _, _, _ := mcpFixtureHandler()
	_, cs := mcpServer(t, h)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s is not marked read-only", tool.Name)
		}
		if tool.OutputSchema != nil {
			t.Errorf("tool %s has an output schema; results are text only", tool.Name)
		}
	}
	slices.Sort(names)
	want := []string{"budget_suggestion", "changes_since_last_sync", "cost_groups", "cost_tree", "cost_trend", "findings", "graph_neighbourhood"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
}

// TestMCP_ToolsReturnTheRouteJSON calls every tool against the fakes and checks it
// returns exactly what its HTTP route returns for the same scope.
func TestMCP_ToolsReturnTheRouteJSON(t *testing.T) {
	t.Parallel()
	h, tree, reader, graph := mcpFixtureHandler()
	base, cs := mcpServer(t, h)

	// The fakes return the same data whatever they are asked, so the route call may use
	// inputs that differ from the tool's. Each check runs right after the tool call and
	// before the route call (which writes the same fake fields), so a tool that drops an
	// input fails its check.
	checkMonth := func(want string) func() string {
		return func() string {
			if tree.gotMonth != want {
				return fmt.Sprintf("tree month = %q, want %q", tree.gotMonth, want)
			}
			return ""
		}
	}
	tests := []struct {
		tool  string
		args  map[string]any
		route string
		check func() string // "" when the port got the tool's inputs
	}{
		{"cost_trend", nil, "/api/trend", func() string { return "" }},
		{"budget_suggestion", nil, "/api/budget", func() string { return "" }},
		{"changes_since_last_sync", nil, "/api/changes", func() string { return "" }},
		{"cost_groups", map[string]any{"month": "2026-09", "level": "solution"}, "/api/groups?level=solution", func() string {
			if msg := checkMonth("2026-09")(); msg != "" {
				return msg
			}
			if tree.gotLevel != "solution" {
				return fmt.Sprintf("groups level = %q, want solution", tree.gotLevel)
			}
			return ""
		}},
		{"cost_tree", map[string]any{"level": "solution", "name": "contoso-app", "depth": "meter"}, "/api/tree", checkMonth("2026-10")},
		{"cost_tree", map[string]any{"month": "2026-08", "depth": "meter"}, "/api/tree", checkMonth("2026-08")},
		{"cost_tree", map[string]any{"depth": "meter"}, "/api/tree?month=2026-07", checkMonth("2026-10")},
		{"findings", map[string]any{"subscription": "s1", "include_stale": true}, "/api/recommendations/unified", func() string {
			if want := (model.RecommendationFilter{Subscription: "s1", IncludeStale: true}); reader.gotUnifiedFilter != want {
				return fmt.Sprintf("unified filter = %+v, want %+v", reader.gotUnifiedFilter, want)
			}
			return ""
		}},
		{"graph_neighbourhood", map[string]any{"ref": "resource-group:/subscriptions/S1/resourceGroups/RG1", "limit": 7}, "/api/graph?month=2026-07", func() string {
			wantRef := model.GraphRef{Kind: model.GraphKindResourceGroup, Key: "/subscriptions/s1/resourcegroups/rg1"}
			if graph.gotRef != wantRef || graph.gotLimit != 7 || graph.gotMonth != "2026-10" {
				return fmt.Sprintf("graph got %+v / %d / %s, want %+v / 7 / 2026-10", graph.gotRef, graph.gotLimit, graph.gotMonth, wantRef)
			}
			return ""
		}},
	}
	for _, tt := range tests {
		// Clear what the previous route call recorded, so a stale value cannot pass.
		tree.gotMonth, reader.gotUnifiedFilter = "", model.RecommendationFilter{}
		graph.gotRef, graph.gotLimit, graph.gotMonth = model.GraphRef{}, 0, ""

		got, isErr := callTool(t, cs, tt.tool, tt.args)
		if isErr {
			t.Fatalf("%s: tool error %q", tt.tool, got)
		}
		if msg := tt.check(); msg != "" {
			t.Errorf("%s %v: %s", tt.tool, tt.args, msg)
		}
		want := httpGetBody(t, base+tt.route)
		if !reflect.DeepEqual(decodeAny(t, []byte(got)), decodeAny(t, want)) {
			t.Errorf("%s:\n tool  %s\n route %s", tt.tool, got, want)
		}
	}

	// findings carries the action and the evidence.
	text, _ := callTool(t, cs, "findings", nil)
	var env unifiedEnvelope
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Items) != 1 || env.Items[0].Action != model.ActionDelete || string(env.Items[0].Detail) != `{"guidance":"delete it"}` {
		t.Fatalf("findings items = %+v, want one orphan with action and detail", env.Items)
	}
	// findings carries coverage and coverage_scope, as written in the fixture.
	if !strings.Contains(text, `"coverage":[{"check":"orphan-disk","ui_kind":"orphan","examined":10,"flagged":8,"not_flagged":2,"skipped":[]}],"coverage_scope":"tenant"`) {
		t.Fatalf("findings coverage missing: %s", text)
	}
}

// TestMCP_FindingsAKSOrphan: the findings tool serves an AKS-managed
// orphan as review-aks with its cluster, like the JSON route and the CSV.
func TestMCP_FindingsAKSOrphan(t *testing.T) {
	t.Parallel()
	h, _, reader, _ := mcpFixtureHandler()
	reader.rollupRows[0].AKSCluster = "aks-prod"
	_, cs := mcpServer(t, h)

	text, isErr := callTool(t, cs, "findings", nil)
	if isErr {
		t.Fatalf("tool error %q", text)
	}
	var env struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Items) != 1 || env.Items[0]["action"] != "review-aks" || env.Items[0]["aks_cluster"] != "aks-prod" {
		t.Fatalf("findings items = %v, want one review-aks orphan on aks-prod", env.Items)
	}
}

func TestMCP_CostTreeDefaultStopsAtDeepestLevel(t *testing.T) {
	t.Parallel()
	h, _, _, _ := mcpFixtureHandler()
	_, cs := mcpServer(t, h)

	text, isErr := callTool(t, cs, "cost_tree", nil)
	if isErr {
		t.Fatalf("tool error %q", text)
	}
	var root treeJSON
	if err := json.Unmarshal([]byte(text), &root); err != nil {
		t.Fatal(err)
	}
	comp := root.Children[0].Children[0].Children[0]
	if comp.Level != "component" || len(comp.Children) != 0 {
		t.Fatalf("component = %+v, want a component with its children cut", comp)
	}
	if comp.Amount != 8607.75 {
		t.Fatalf("component amount = %v, want the full 8607.75", comp.Amount)
	}

	// With no hierarchy levels the default depth is environment.
	h0, tree0, _, _ := mcpFixtureHandler()
	tree0.keys = []string{}
	_, cs0 := mcpServer(t, h0)
	text, isErr = callTool(t, cs0, "cost_tree", nil)
	if isErr {
		t.Fatalf("tool error %q", text)
	}
	root = treeJSON{}
	if err := json.Unmarshal([]byte(text), &root); err != nil {
		t.Fatal(err)
	}
	if env := root.Children[0]; env.Level != model.LevelEnvironment || len(env.Children) != 0 {
		t.Fatalf("environment = %+v, want an environment with its children cut", env)
	}
}

func TestMCP_ToolErrors(t *testing.T) {
	t.Parallel()
	const secret = "bolt://neo4j:7687 credentials rejected"
	tests := []struct {
		name    string
		setup   func(*fakeTree, *fakeGraph)
		tool    string
		args    map[string]any
		wantMsg string
	}{
		{"bad month", nil, "cost_groups", map[string]any{"month": "2026-13"}, "invalid month (want YYYY-MM)"},
		// cost_groups and cost_tree answer an unknown level with the same text.
		{"groups unknown level", func(f *fakeTree, _ *fakeGraph) {
			f.groupErr = service.UnknownLevelError("team", []string{"solution", "component"})
		}, "cost_groups", map[string]any{"level": "team"}, `unknown hierarchy level "team" (want one of solution, component)`},
		{"tree unknown level", nil, "cost_tree", map[string]any{"level": "team", "name": "x"}, `unknown hierarchy level "team" (want one of solution, component)`},
		{"tree hierarchy mismatch hides the resource", func(f *fakeTree, _ *fakeGraph) {
			f.treeErr = fmt.Errorf("%w: resource %s", service.ErrHierarchyMismatch, secret)
		}, "cost_tree", nil, "hierarchy mismatch: the graph holds data from a different hierarchy; wipe and re-sync"},
		{"level without name", nil, "cost_tree", map[string]any{"level": "solution"}, "level and name go together"},
		{"level below depth", nil, "cost_tree", map[string]any{"depth": "environment", "level": "solution", "name": "shop"}, "solution filter needs depth solution or deeper"},
		{"no name match", nil, "cost_tree", map[string]any{"level": "solution", "name": "nope"}, `no solution named "nope"`},
		{"no hierarchy recorded", func(f *fakeTree, _ *fakeGraph) { f.keysErr = service.ErrNoHierarchy }, "cost_tree", nil, "no hierarchy recorded"},
		{"old solution argument", nil, "cost_tree", map[string]any{"solution": "shop"}, "validating"},
		{"no complete month", func(f *fakeTree, _ *fakeGraph) { f.newestOK = false }, "cost_tree", nil, "no complete month synced"},
		{"tree service error hides cause", func(f *fakeTree, _ *fakeGraph) { f.treeErr = errors.New(secret) }, "cost_tree", nil, "computing tree"},
		{"trend service error hides cause", func(f *fakeTree, _ *fakeGraph) { f.trendErr = errors.New(secret) }, "cost_trend", nil, "computing trend"},
		{"unknown depth", nil, "cost_tree", map[string]any{"depth": "subscription"}, `unknown depth "subscription"`},
		{"unknown environment", nil, "cost_tree", map[string]any{"environment": "staging"}, `no environment named "staging"`},
		{"bad ref", nil, "graph_neighbourhood", map[string]any{"ref": "pod:x"}, "invalid ref (want <kind>:<key>)"},
		{"bad limit", nil, "graph_neighbourhood", map[string]any{"ref": "tenant:", "limit": 201}, "invalid limit (want 1-200)"},
		{"unsynced graph month", func(_ *fakeTree, g *fakeGraph) { g.err = service.ErrGraphMonthNotSynced }, "graph_neighbourhood", map[string]any{"ref": "tenant:", "month": "2020-01"}, "month not synced: 2020-01"},
		{"unknown argument", nil, "findings", map[string]any{"kind": "orphan"}, "validating"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, tree, _, graph := mcpFixtureHandler()
			if tt.setup != nil {
				tt.setup(tree, graph)
			}
			_, cs := mcpServer(t, h)
			text, isErr := callTool(t, cs, tt.tool, tt.args)
			if !isErr {
				t.Fatalf("no tool error; got %s", text)
			}
			if !strings.Contains(text, tt.wantMsg) {
				t.Fatalf("error = %q, want it to contain %q", text, tt.wantMsg)
			}
			if strings.Contains(text, secret) {
				t.Fatalf("error leaks the internal cause: %q", text)
			}
		})
	}
}

// postMCP sends a raw initialize request to /mcp with the given extra headers.
func postMCP(t *testing.T, base string, mutate func(*http.Request)) int {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	mutate(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, resp)
	return resp.StatusCode
}

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Errorf("closing response body: %v", err)
	}
}

func TestMCP_RefusesRebindingAndCrossOrigin(t *testing.T) {
	t.Parallel()
	// The rebinding check is AllowHosts (the SDK's own is off), so mount /mcp the
	// way serve does.
	h, _, _, _ := mcpFixtureHandler()
	srv := httptest.NewServer(AllowHosts(h.Handler(), nil))
	t.Cleanup(srv.Close)
	base := srv.URL

	if got := postMCP(t, base, func(*http.Request) {}); got != http.StatusOK {
		t.Fatalf("plain loopback request: status %d, want 200", got)
	}
	if got := postMCP(t, base, func(r *http.Request) { r.Host = "attacker.example" }); got != http.StatusForbidden {
		t.Fatalf("non-localhost Host over loopback: status %d, want 403", got)
	}
	// Without AllowHosts the handler alone no longer refuses it: the guard is the wrapper.
	bare := httptest.NewServer(h.Handler())
	t.Cleanup(bare.Close)
	if got := postMCP(t, bare.URL, func(r *http.Request) { r.Host = "attacker.example" }); got != http.StatusOK {
		t.Fatalf("bare handler, foreign Host: status %d, want 200 (SDK check disabled)", got)
	}
	if got := postMCP(t, base, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); got != http.StatusForbidden {
		t.Fatalf("cross-site browser request: status %d, want 403", got)
	}
}

// branchTree has two environments sharing one solution name.
func branchTree() model.TreeNode {
	res := func(name string) model.TreeNode {
		return model.TreeNode{Name: name, Level: model.LevelResource, Amount: 1, Children: []model.TreeNode{
			{Name: "compute", Level: model.LevelCategory, Amount: 1},
		}}
	}
	comp := func(name string, r ...model.TreeNode) model.TreeNode {
		return model.TreeNode{Name: name, Level: "component", Amount: 1, Children: r}
	}
	return model.TreeNode{Name: model.TenantName, Level: model.LevelTenant, Amount: 10, Children: []model.TreeNode{
		{Name: "prod", Level: model.LevelEnvironment, Amount: 6, PctOfParent: 60, Children: []model.TreeNode{
			{Name: "shop", Level: "solution", Amount: 4, Children: []model.TreeNode{comp("web", res("vm1"))}},
			{Name: "billing", Level: "solution", Amount: 2, Children: []model.TreeNode{comp("api", res("vm2"))}},
		}},
		{Name: "dev", Level: model.LevelEnvironment, Amount: 3, PctOfParent: 30, Children: []model.TreeNode{
			{Name: "shop", Level: "solution", Amount: 3, Children: []model.TreeNode{comp("web", res("vm3"))}},
		}},
		{Name: "test", Level: model.LevelEnvironment, Amount: 1, PctOfParent: 10, Children: []model.TreeNode{
			{Name: "lab", Level: "solution", Amount: 1, Children: []model.TreeNode{comp("x", res("vm4"))}},
		}},
		{Name: "empty", Level: model.LevelEnvironment}, // an environment with no solutions
	}}
}

// treePaths lists every node as "level:name/level:name…", for compact comparison.
func treePaths(n model.TreeNode, prefix string) []string {
	p := prefix + n.Level + ":" + n.Name
	out := []string{p}
	for _, c := range n.Children {
		out = append(out, treePaths(c, p+"/")...)
	}
	return out
}

func TestPruneTree(t *testing.T) {
	t.Parallel()
	const tn, pr, dv = "tenant:Tenant", "tenant:Tenant/environment:prod", "tenant:Tenant/environment:dev"
	tests := []struct {
		name                    string
		depth, environment, sol string
		want                    []string
		wantErr                 string
	}{
		{name: "depth environment", depth: "environment",
			want: []string{tn, pr, dv, tn + "/environment:test", tn + "/environment:empty"}},
		{name: "solution filter drops environments without it, childless ones too", depth: "solution", sol: "billing",
			want: []string{tn, pr, pr + "/solution:billing"}},
		{name: "environment branch", depth: "solution", environment: "prod",
			want: []string{tn, pr, pr + "/solution:shop", pr + "/solution:billing"}},
		{name: "solution across environments drops environments without it", depth: "solution", sol: "shop",
			want: []string{tn, pr, pr + "/solution:shop", dv, dv + "/solution:shop"}},
		{name: "environment and solution", depth: "component", environment: "dev", sol: "shop",
			want: []string{tn, dv, dv + "/solution:shop", dv + "/solution:shop/component:web"}},
		{name: "unknown depth", depth: "subscription", wantErr: `unknown depth "subscription"`},
		{name: "filter below depth", depth: "environment", sol: "shop", wantErr: "solution filter needs depth solution or deeper"},
		{name: "unknown environment", environment: "staging", wantErr: `no environment named "staging"`},
		{name: "unknown solution", sol: "nope", wantErr: `no solution named "nope"`},
		{name: "solution not in environment", environment: "test", sol: "shop", wantErr: `no solution named "shop" in environment "test"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := treeFilter{depth: tt.depth, environment: tt.environment}
			if tt.sol != "" {
				f.level, f.name = "solution", tt.sol
			}
			got, err := pruneTree(branchTree(), branchKeys, f)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if paths := treePaths(got, ""); !slices.Equal(paths, tt.want) {
				t.Fatalf("paths =\n %v\nwant\n %v", paths, tt.want)
			}
		})
	}

	// Totals are the tree's own: prod keeps 6 (and 60%) with only one solution shown.
	got, err := pruneTree(branchTree(), branchKeys, treeFilter{depth: "solution", level: "solution", name: "billing"})
	if err != nil {
		t.Fatal(err)
	}
	if prod := got.Children[0]; prod.Amount != 6 || prod.PctOfParent != 60 || got.Amount != 10 {
		t.Fatalf("totals recomputed: tenant %v, prod %v / %v%%", got.Amount, prod.Amount, prod.PctOfParent)
	}

	// A filter on the deeper level keeps only the branches holding that name.
	got, err = pruneTree(branchTree(), branchKeys, treeFilter{depth: "component", level: "component", name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{tn, pr, pr + "/solution:shop", pr + "/solution:shop/component:web", dv, dv + "/solution:shop", dv + "/solution:shop/component:web"}
	if paths := treePaths(got, ""); !slices.Equal(paths, want) {
		t.Fatalf("component filter paths =\n %v\nwant\n %v", paths, want)
	}
}

// branchKeys is the hierarchy branchTree is built with.
var branchKeys = []string{"solution", "component"}

// realisticTree builds a mid-sized estate's tree: 3 environments, 17 solutions,
// 64 components, 1,800 resources, 2,300 categories and 3,000 meters, with
// ARM-id-length resource ids. Counts, names, ids and amounts are invented.
func realisticTree() model.TreeNode {
	const envs, sols, comps, resources, categories, meters = 3, 17, 64, 1800, 2300, 3000
	root := model.TreeNode{Name: model.TenantName, Level: model.LevelTenant, Amount: 9000, MeterDetail: model.MeterDetailSynced}
	for e := range envs {
		root.Children = append(root.Children, model.TreeNode{Name: fmt.Sprintf("environment-%d", e), Level: model.LevelEnvironment, Amount: 3000, PctOfParent: 33.33})
	}
	solPath := make([][2]int, sols) // solution → (env index, index within env)
	for s := range sols {
		env := &root.Children[s%envs]
		solPath[s] = [2]int{s % envs, len(env.Children)}
		env.Children = append(env.Children, model.TreeNode{Name: fmt.Sprintf("solution-%02d", s), Level: "solution", Amount: 529.41, PctOfParent: 17.65})
	}
	compAt := make([]*model.TreeNode, 0, comps)
	for c := range comps {
		sp := solPath[c%sols]
		sol := &root.Children[sp[0]].Children[sp[1]]
		sol.Children = append(sol.Children, model.TreeNode{Name: fmt.Sprintf("component-%02d", c), Level: "component", Amount: 140.63, PctOfParent: 26.56})
	}
	for e := range root.Children {
		for s := range root.Children[e].Children {
			for c := range root.Children[e].Children[s].Children {
				compAt = append(compAt, &root.Children[e].Children[s].Children[c])
			}
		}
	}
	cat, meter := 0, 0
	for r := range resources {
		comp := compAt[r%comps]
		name := fmt.Sprintf("vm-%s-app-%04d", comp.Name, r)
		res := model.TreeNode{
			Name: name, Level: model.LevelResource, Amount: 5, PctOfParent: 3.56,
			Type: "microsoft.compute/virtualmachines", ResourceGroup: "rg-" + comp.Name, SKU: "Standard_D4s_v5",
			ID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-%012d/resourcegroups/rg-%s/providers/microsoft.compute/virtualmachines/%s", r%9, comp.Name, name),
		}
		nCat := 1
		if r < categories-resources {
			nCat = 2
		}
		for range nCat {
			c := model.TreeNode{Name: []string{"compute", "storage"}[len(res.Children)], Level: model.LevelCategory, Amount: 2.5, PctOfParent: 50}
			nMeter := 1
			if cat < meters-categories {
				nMeter = 2
			}
			for range nMeter {
				c.Children = append(c.Children, model.TreeNode{
					Name: fmt.Sprintf("D4s v5 meter %d", meter), Level: model.LevelMeter, Amount: 1.25, PctOfParent: 50,
					Kind: model.MeterKindMeter, SubCategory: "Dsv5 Series", Meter: fmt.Sprintf("D4s v5 meter %d", meter),
				})
				meter++
			}
			res.Children = append(res.Children, c)
			cat++
		}
		comp.Children = append(comp.Children, res)
	}
	return root
}

// TestMCP_CostTreeDefaultSizeOnRealisticTree pins the reason for the default depth:
// the full tree is over 1 MB, the default cut is a few KB.
func TestMCP_CostTreeDefaultSizeOnRealisticTree(t *testing.T) {
	t.Parallel()
	tree := realisticTree()
	full, err := json.Marshal(toTreeJSON(tree))
	if err != nil {
		t.Fatal(err)
	}
	pruned, err := pruneTree(tree, branchKeys, treeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	cut, err := json.Marshal(toTreeJSON(pruned))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("full tree %d bytes, default cost_tree %d bytes", len(full), len(cut))
	if len(full) < 1_000_000 {
		t.Fatalf("fixture is %d bytes; it must exceed 1 MB to pin the default cut", len(full))
	}
	if len(cut) > 16*1024 {
		t.Fatalf("default cost_tree is %d bytes, want <= 16 KiB", len(cut))
	}
	if strings.Contains(string(cut), `"level":"resource"`) {
		t.Fatal("default cost_tree contains resource nodes")
	}
}
