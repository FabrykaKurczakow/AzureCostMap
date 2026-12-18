package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// treeTiers are the cost tree's tiers, root to leaf. A cost_tree depth names one.
var treeTiers = []string{
	model.LevelTenant, model.LevelEnvironment, model.LevelSolution, model.LevelComponent,
	model.LevelResource, model.LevelCategory, model.LevelMeter,
}

// defaultTreeDepth is where cost_tree stops when no depth is given. The full tree of
// a large estate can exceed a megabyte, too large for a model's context; down to
// component it is a few KB. Resources (and their categories and meters) are the bulk.
const defaultTreeDepth = model.LevelComponent

// monthInput is the input of cost_components.
type monthInput struct {
	Month string `json:"month,omitempty" jsonschema:"billing month as YYYY-MM; default: the newest complete month"`
}

// costTreeInput is the input of cost_tree.
type costTreeInput struct {
	Month       string `json:"month,omitempty" jsonschema:"billing month as YYYY-MM; default: the newest complete month"`
	Depth       string `json:"depth,omitempty" jsonschema:"deepest tier to include: tenant, environment, solution, component (default), resource, category or meter; resource or deeper over the whole estate is hundreds of KB, so pair it with environment or solution"`
	Environment string `json:"environment,omitempty" jsonschema:"show only the environment with this exact name"`
	Solution    string `json:"solution,omitempty" jsonschema:"show only solutions with this exact name"`
}

// findingsInput is the input of findings.
type findingsInput struct {
	Subscription string `json:"subscription,omitempty" jsonschema:"subscription id; only findings on resources in that subscription"`
	IncludeStale bool   `json:"include_stale,omitempty" jsonschema:"also return superseded (stale) findings; default false"`
}

// graphInput is the input of graph_neighbourhood.
type graphInput struct {
	Month string `json:"month,omitempty" jsonschema:"billing month as YYYY-MM; default: the newest complete month"`
	Ref   string `json:"ref" jsonschema:"focus node as <kind>:<key>; kind is tenant, subscription, resource-group or resource; key is the id (an ARM id for resource groups and resources); tenant: or an empty string means the tenant"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum nodes returned, 1-200; default 50"`
}

// mcpHandler builds the read-only MCP endpoint mounted at /mcp: a stateless
// streamable-HTTP server answering with plain JSON. The SDK's DNS-rebinding check is
// disabled: it only acts on connections that arrive on a loopback address (never on
// a LAN bind or in a container), and there it would 403 the extra names configured
// in serve.allowed_hosts. Serve's AllowHosts wrapper, which checks the Host of every
// request to the whole handler, replaces it; this handler relies on being mounted
// behind it. Stdlib cross-origin protection rejects browser cross-site requests.
// Every tool reads through the handler's existing ports and returns the same JSON
// shape as its HTTP route, as a single text block (no structured copy, which would
// double the size).
func (h *Handler) mcpHandler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "azurecostmap", Version: "dev"}, nil)
	closedWorld := false
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closedWorld}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "cost_trend",
		Description: "Amortized cost per environment in the estate's billing currency (billing_currency) for every synced billing month. Same JSON as GET /api/trend.",
		Annotations: readOnly,
	}, h.toolCostTrend)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "cost_components",
		Description: "Cost per component in the estate's billing currency (billing_currency) for one month, largest first, with share of total. Same JSON as GET /api/components.",
		Annotations: readOnly,
	}, h.toolCostComponents)
	mcp.AddTool(server, &mcp.Tool{
		Name: "cost_tree",
		Description: "The cost tree for one month in the estate's billing currency (billing_currency on the root): " +
			"tenant > environment > solution > component > resource > category > meter. " +
			"Same node JSON as GET /api/tree, cut below depth (default component; the full tree is too large). " +
			"A node at the depth tier has its children omitted. environment / solution keep only that branch. " +
			"amount and pct are always the node's full figures, never recomputed for the filtered view.",
		Annotations: readOnly,
	}, h.toolCostTree)
	mcp.AddTool(server, &mcp.Tool{
		Name: "findings",
		Description: "The resolved cost-saving findings: counted findings in the billing currency (billing_currency) with their total, " +
			"foreign-currency findings and savings-plan context listed separately, never summed; degraded kinds, and the per-subscription rollup. " +
			"Each finding has an action and its evidence (detail). " +
			"kept_items lists delete-type findings on resources tagged azurecostmap=keep; they are not in the totals. " +
			"Same JSON as GET /api/recommendations/unified.",
		Annotations: readOnly,
	}, h.toolFindings)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "graph_neighbourhood",
		Description: "One containment neighbourhood of the resource graph for a month: the focus node, its ancestors, up to limit children and edges. Same JSON as GET /api/graph.",
		Annotations: readOnly,
	}, h.toolGraph)
	mcp.AddTool(server, &mcp.Tool{
		Name: "budget_suggestion",
		Description: "Suggested budget for the month after the newest complete month, per environment and in total: the reservation part " +
			"(orders still active), a smoothed on-demand forecast with its error band, and the suggestion with headroom; plus the " +
			"in-progress month's estimate and an out-of-sample back-test. Same JSON as GET /api/budget.",
		Annotations: readOnly,
	}, h.toolBudget)
	mcp.AddTool(server, &mcp.Tool{
		Name: "changes_since_last_sync",
		Description: "What the newest sync changed: new, reopened and resolved findings with their sums in the billing currency " +
			"(foreign-currency findings and savings-plan context listed and counted separately, never summed), " +
			"the headline before and after, and other_amount, the movement from changed amounts and overlaps. first_run is true when there " +
			"is no earlier sync to compare. Same JSON as GET /api/changes.",
		Annotations: readOnly,
	}, h.toolChanges)

	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		// AllowHosts (wrapped around the whole handler by serve) is the Host check;
		// see the mcpHandler doc for why the SDK's own one is off.
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true},
	)
	return http.NewCrossOriginProtection().Handler(streamable)
}

func (h *Handler) toolCostTrend(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("cost_trend", rerr)
	}
	trend, err := h.tree.Trend(ctx)
	if err != nil {
		return h.toolFail("cost_trend", &requestError{http.StatusInternalServerError, "computing trend", err})
	}
	return h.toolJSON("cost_trend", trendJSON{BillingCurrency: string(ccy), CostTrend: trend})
}

func (h *Handler) toolBudget(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("budget_suggestion", rerr)
	}
	budget, err := h.budget.Budget(ctx, ccy)
	if err != nil {
		return h.toolFail("budget_suggestion", &requestError{http.StatusInternalServerError, "computing budget", err})
	}
	return h.toolJSON("budget_suggestion", budgetJSON{BillingCurrency: string(ccy), Budget: budget})
}

func (h *Handler) toolCostComponents(ctx context.Context, _ *mcp.CallToolRequest, in monthInput) (*mcp.CallToolResult, any, error) {
	month, rerr := h.pickMonth(ctx, in.Month)
	if rerr != nil {
		return h.toolFail("cost_components", rerr)
	}
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("cost_components", rerr)
	}
	totals, err := h.tree.Components(ctx, month)
	if err != nil {
		return h.toolFail("cost_components", &requestError{http.StatusInternalServerError, "computing components", err})
	}
	return h.toolJSON("cost_components", toComponentsJSON(totals, ccy))
}

func (h *Handler) toolCostTree(ctx context.Context, _ *mcp.CallToolRequest, in costTreeInput) (*mcp.CallToolResult, any, error) {
	month, rerr := h.pickMonth(ctx, in.Month)
	if rerr != nil {
		return h.toolFail("cost_tree", rerr)
	}
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("cost_tree", rerr)
	}
	// Validate depth before the (expensive) tree query.
	if _, err := treeCut(in.Depth, in.Environment, in.Solution); err != nil {
		return h.toolFail("cost_tree", &requestError{http.StatusBadRequest, err.Error(), err})
	}
	node, err := h.tree.Tree(ctx, month, ccy)
	if err != nil {
		return h.toolFail("cost_tree", &requestError{http.StatusInternalServerError, "computing tree", err})
	}
	pruned, err := pruneTree(node, in.Depth, in.Environment, in.Solution)
	if err != nil {
		return h.toolFail("cost_tree", &requestError{http.StatusBadRequest, err.Error(), err})
	}
	return h.toolJSON("cost_tree", treeRootJSON{BillingCurrency: string(ccy), treeJSON: toTreeJSON(pruned)})
}

func (h *Handler) toolFindings(ctx context.Context, _ *mcp.CallToolRequest, in findingsInput) (*mcp.CallToolResult, any, error) {
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("findings", rerr)
	}
	result, err := h.recs.Unified(ctx, model.RecommendationFilter{Subscription: in.Subscription, IncludeStale: in.IncludeStale}, ccy)
	if err != nil {
		return h.toolFail("findings", &requestError{http.StatusInternalServerError, "unifying recommendations", err})
	}
	return h.toolJSON("findings", h.toUnifiedEnvelope(result, ccy))
}

func (h *Handler) toolGraph(ctx context.Context, _ *mcp.CallToolRequest, in graphInput) (*mcp.CallToolResult, any, error) {
	// /api/graph requires a month; the tool defaults it like the other month tools.
	month, rerr := h.pickMonth(ctx, in.Month)
	if rerr != nil {
		return h.toolFail("graph_neighbourhood", rerr)
	}
	ref, err := parseNodeParam(in.Ref)
	if err != nil {
		return h.toolFail("graph_neighbourhood", &requestError{http.StatusBadRequest, "invalid ref (want <kind>:<key>)", err})
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultGraphLimit
	}
	if limit < 1 || limit > maxGraphLimit {
		return h.toolFail("graph_neighbourhood", &requestError{http.StatusBadRequest, "invalid limit (want 1-200)", fmt.Errorf("limit %d", limit)})
	}
	ccy, rerr := h.pickCurrency(ctx)
	if rerr != nil {
		return h.toolFail("graph_neighbourhood", rerr)
	}
	g, err := h.graph.Graph(ctx, month, ref, limit, ccy)
	if rerr := graphFailure(month, err); rerr != nil {
		return h.toolFail("graph_neighbourhood", rerr)
	}
	return h.toolJSON("graph_neighbourhood", toGraphJSON(g, ccy))
}

// toolJSON renders v as the tool result's single JSON text block.
func (h *Handler) toolJSON(tool string, v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return h.toolFail(tool, &requestError{http.StatusInternalServerError, "encoding result", err})
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

// toolFail logs the internal cause like writeError does and returns only the
// client-safe message; the SDK turns a returned error into a tool error result.
func (h *Handler) toolFail(tool string, rerr *requestError) (*mcp.CallToolResult, any, error) {
	ev := h.logger.Warn()
	if rerr.status >= http.StatusInternalServerError {
		ev = h.logger.Error()
	}
	ev.Err(rerr.cause).Str("tool", tool).Msg(rerr.msg)
	return nil, nil, errors.New(rerr.msg)
}

// treeCut validates cost_tree's depth and branch filters and returns the index of the
// deepest tier to keep. A branch filter on a tier below depth is an error.
func treeCut(depth, environment, solution string) (int, error) {
	if depth == "" {
		depth = defaultTreeDepth
	}
	maxTier := slices.Index(treeTiers, depth)
	if maxTier < 0 {
		return 0, fmt.Errorf("unknown depth %q (want one of %s)", depth, strings.Join(treeTiers, ", "))
	}
	if environment != "" && maxTier < slices.Index(treeTiers, model.LevelEnvironment) {
		return 0, errors.New("an environment filter needs depth environment or deeper")
	}
	if solution != "" && maxTier < slices.Index(treeTiers, model.LevelSolution) {
		return 0, errors.New("a solution filter needs depth solution or deeper")
	}
	return maxTier, nil
}

// pruneTree cuts the tree below the depth tier and, when environment or solution is
// set, to that branch: other environments / solutions are left out, and an
// environment with no matching solution is left out too. Amounts and pct are the tree's
// own and never recomputed, so a node keeps its full total even when only one branch
// below it is shown. An unknown depth or a branch name that matches nothing is an
// error.
func pruneTree(root model.TreeNode, depth, environment, solution string) (model.TreeNode, error) {
	maxTier, err := treeCut(depth, environment, solution)
	if err != nil {
		return model.TreeNode{}, err
	}
	if environment != "" && !hasTreeNode(root, model.LevelEnvironment, environment) {
		return model.TreeNode{}, fmt.Errorf("no environment named %q", environment)
	}
	branch := map[string]string{}
	deepestFilter := -1
	if environment != "" {
		branch[model.LevelEnvironment] = environment
		deepestFilter = slices.Index(treeTiers, model.LevelEnvironment)
	}
	if solution != "" {
		branch[model.LevelSolution] = solution
		deepestFilter = slices.Index(treeTiers, model.LevelSolution)
	}
	out, ok := pruneNode(root, maxTier, deepestFilter, branch)
	if !ok || (solution != "" && !hasTreeNode(out, model.LevelSolution, solution)) {
		if environment != "" {
			return model.TreeNode{}, fmt.Errorf("no solution named %q in environment %q", solution, environment)
		}
		return model.TreeNode{}, fmt.Errorf("no solution named %q", solution)
	}
	return out, nil
}

// pruneNode applies pruneTree to one node. ok=false drops the node: its name fails
// the branch filter for its tier, or it sits above the deepest filtered tier and has
// no matching descendant.
func pruneNode(n model.TreeNode, maxTier, deepestFilter int, branch map[string]string) (model.TreeNode, bool) {
	if want, filtered := branch[n.Level]; filtered && n.Name != want {
		return model.TreeNode{}, false
	}
	tier := slices.Index(treeTiers, n.Level)
	if tier >= maxTier {
		n.Children = nil
		return n, true
	}
	kids := make([]model.TreeNode, 0, len(n.Children))
	for _, c := range n.Children {
		if p, ok := pruneNode(c, maxTier, deepestFilter, branch); ok {
			kids = append(kids, p)
		}
	}
	// Above the deepest filtered tier, a node with no matching descendant is not on the
	// branch, whether its children were filtered out or it never had any.
	if len(kids) == 0 && tier < deepestFilter {
		return model.TreeNode{}, false
	}
	n.Children = kids
	return n, true
}

// hasTreeNode reports whether the tree holds a node of the given tier and name.
func hasTreeNode(n model.TreeNode, level, name string) bool {
	if n.Level == level {
		return n.Name == name
	}
	for _, c := range n.Children {
		if hasTreeNode(c, level, name) {
			return true
		}
	}
	return false
}
