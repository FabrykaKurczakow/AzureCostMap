// Package http is the inbound (driving) HTTP adapter for the serve command: a
// read-only JSON tree API over the cost graph plus the built SPA shell. It uses
// net/http's ServeMux with method patterns — no web framework.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	// uiNotBuiltMsg is the GET / body when the binary was built without the SPA.
	uiNotBuiltMsg = "UI not built — run `bun run build` in web/"
	// htmlCSP is the Content-Security-Policy every HTML response carries.
	htmlCSP = "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'"
	// immutableCache is set on hashed Vite assets under /assets/ (200 only).
	immutableCache = "public, max-age=31536000, immutable"
)

// TreeProvider is the inbound port the handler depends on: the application service
// that derives the cost tree and the trend and decides the default month. The app's
// TreeService satisfies it; handler tests substitute a fake.
type TreeProvider interface {
	// NewestCompleteMonth is the month a month-less /api/tree or /api/groups
	// answers for; ok=false when no synced month is complete.
	NewestCompleteMonth(ctx context.Context) (month string, ok bool, err error)
	// BillingCurrency is the estate's billing currency; found is false before the
	// first cost month is synced, and every money route then answers 404.
	BillingCurrency(ctx context.Context) (c model.Currency, found bool, err error)
	Tree(ctx context.Context, month string, ccy model.Currency) (model.TreeNode, error)
	Trend(ctx context.Context) (service.CostTrend, error)
}

// HierarchyProvider is the inbound port behind /api/groups and the MCP hierarchy
// tools: the recorded hierarchy level names and one level's flat totals. The app's
// TreeService satisfies it; handler tests substitute a fake.
type HierarchyProvider interface {
	// Groups returns one hierarchy level's flat totals ("" = the deepest level) and the
	// level used.
	Groups(ctx context.Context, month, level string) (string, []model.GroupTotal, error)
	// HierarchyKeys returns the recorded hierarchy level names, root to leaf.
	HierarchyKeys(ctx context.Context) ([]string, error)
}

// RecommendationLister is the inbound port the handler depends on to list
// :Recommendation findings. The app's RecommendationService satisfies it; handler
// tests substitute a fake. evaluated distinguishes "pipeline never ran for this
// scope" from "ran, zero open findings".
type RecommendationLister interface {
	List(ctx context.Context, filter model.RecommendationFilter) ([]model.RecommendationRecord, bool, error)
	// Unified returns the resolved, currency-segregated, containment-rolled-up view
	// the /api/recommendations/unified endpoint serves, in the estate currency.
	Unified(ctx context.Context, filter model.RecommendationFilter, estate model.Currency) (service.UnifiedResult, error)
	// Coverage returns the newest checks-ran sync's coverage records for the checks
	// that emit kind ("" = every check); never nil.
	Coverage(ctx context.Context, kind string) ([]model.Coverage, error)
	// Changes returns the newest sync's change summary; ok is false when
	// no sync has recorded one.
	Changes(ctx context.Context) (model.RunChanges, bool, error)
}

// GraphProvider is the inbound port behind /api/graph: one containment neighbourhood
// for a month. The app's GraphService satisfies it; handler tests substitute a fake.
type GraphProvider interface {
	Graph(ctx context.Context, month string, ref model.GraphRef, limit int, ccy model.Currency) (model.Graph, error)
}

// BudgetProvider is the inbound port behind /api/budget: next month's suggested
// budget. The app's BudgetService satisfies it; handler tests substitute a fake.
type BudgetProvider interface {
	Budget(ctx context.Context, estate model.Currency) (service.Budget, error)
}

// Handler serves the tree API, the recommendations API, the graph API, the budget API,
// the reservation-utilisation API and the SPA shell. It holds the providers, the built
// SPA filesystem and a logger; it is safe for concurrent use (no per-request state).
type Handler struct {
	tree        TreeProvider
	hierarchy   HierarchyProvider
	recs        RecommendationLister
	graph       GraphProvider
	budget      BudgetProvider
	utilisation UtilisationProvider
	assets      fs.FS
	logger      zerolog.Logger
}

// NewHandler builds a Handler from the tree provider, the hierarchy provider, the
// recommendation lister, the graph provider, the budget provider, the
// reservation-utilisation provider, the built SPA filesystem (index.html plus assets/;
// may be empty) and a logger.
func NewHandler(tree TreeProvider, hierarchy HierarchyProvider, recs RecommendationLister, graph GraphProvider, budget BudgetProvider, utilisation UtilisationProvider, assets fs.FS, logger zerolog.Logger) *Handler {
	return &Handler{tree: tree, hierarchy: hierarchy, recs: recs, graph: graph, budget: budget, utilisation: utilisation, assets: assets, logger: logger}
}

// treeRootJSON is the /api/tree body: the root tree node with the estate's billing
// currency beside its fields (children keep the plain treeJSON shape).
type treeRootJSON struct {
	BillingCurrency string `json:"billing_currency"`
	treeJSON
}

// groupsJSON is the /api/groups body: one hierarchy level's flat totals.
type groupsJSON struct {
	BillingCurrency string      `json:"billing_currency"`
	Level           string      `json:"level"`
	Groups          []groupJSON `json:"groups"`
}

// trendJSON is the /api/trend body.
type trendJSON struct {
	BillingCurrency string `json:"billing_currency"`
	service.CostTrend
}

// budgetJSON is the /api/budget body.
type budgetJSON struct {
	BillingCurrency string `json:"billing_currency"`
	service.Budget
}

// treeJSON is the wire shape of a tree node: nested {name, level?, amount, pct?, type?,
// resource_group?, id?, sku?, kind?, sub_category?, meter?, meter_detail?, children?}. level
// identifies the tier (tenant…category, meter) so the UI can style nodes; pct is
// omitted on the root (0); type, resource_group, id (the resource_id) and sku only on
// resource nodes (sku also omitted when unknown); children omitted on leaves. Meter
// nodes (level "meter") are the children of a category and carry kind
// ("meter" | "no_meter" | "reservation") and, for Azure meters, sub_category and meter
// (the raw meter name; name may carry a sub-category prefix). Compare mode keys meter
// nodes on (sub_category, meter, kind).
// meter_detail is on the root only: "synced", or "not_synced" for a month whose lines
// predate meter detail (no category then has children).
// untracked ("deleted" | "bill-only" | "purchase") and original_type (the ARM type
// parsed from the id) are on resource nodes whose spend is not on a current resource
// only; a live resource or synthetic owner omits both.
type treeJSON struct {
	Name          string     `json:"name"`
	Level         string     `json:"level,omitempty"`
	Amount        float64    `json:"amount"`
	Pct           float64    `json:"pct,omitempty"`
	Type          string     `json:"type,omitempty"`
	ResourceGroup string     `json:"resource_group,omitempty"`
	ID            string     `json:"id,omitempty"`
	SKU           string     `json:"sku,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	SubCategory   string     `json:"sub_category,omitempty"`
	Meter         string     `json:"meter,omitempty"`
	MeterDetail   string     `json:"meter_detail,omitempty"`
	Untracked     string     `json:"untracked,omitempty"`
	OriginalType  string     `json:"original_type,omitempty"`
	Children      []treeJSON `json:"children,omitempty"`
}

// groupJSON is one row of the flat /api/groups response.
type groupJSON struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Pct    float64 `json:"pct"`
}

// recommendationsEnvelope is the PINNED served recommendations contract served by
// the per-kind recommendation endpoints. Unevaluated is true when the pipeline never ran for
// the requested scope; in that case Items is an empty []. When Unevaluated is
// false, Items may still be an empty [] — meaning the pipeline ran and produced no
// open findings — which is DISTINCT from the unevaluated case.
//
// KeptItems holds the kept delete-type findings (model.KeptDeleteType),
// same item shape; they are not in Items, so a client's Σ Items stays the counted
// subtotal. Always [] when none.
//
// Coverage is the newest checks-ran sync's records for the checks that
// emit the requested kind (every check when no kind is set); [] when no such sync
// exists. CoverageScope is always "tenant": a subscription filter does not change it.
//
// Items holds only counted-kind findings in BillingCurrency (model.ClassifyFinding);
// ForeignItems the counted kinds in another currency and ContextItems the context
// kinds in any currency. Only Items may be summed. All four lists are [] when empty.
type recommendationsEnvelope struct {
	BillingCurrency string               `json:"billing_currency"`
	Unevaluated     bool                 `json:"unevaluated"`
	Items           []recommendationJSON `json:"items"`
	ForeignItems    []recommendationJSON `json:"foreign_items"`
	ContextItems    []recommendationJSON `json:"context_items"`
	KeptItems       []recommendationJSON `json:"kept_items"`
	Coverage        []coverageJSON       `json:"coverage"`
	CoverageScope   string               `json:"coverage_scope"`
}

// coverageScopeTenant is the only coverage scope: the checks run over the whole tenant.
const coverageScopeTenant = "tenant"

// coverageJSON is one check's coverage record on the wire. UIKind is the
// web Optimization kind that shows it (model.CheckUIKind; "all" = the unified view
// only). Skipped is always [] when the check skipped nothing.
type coverageJSON struct {
	Check      string             `json:"check"`
	UIKind     string             `json:"ui_kind"`
	Examined   int                `json:"examined"`
	Flagged    int                `json:"flagged"`
	NotFlagged int                `json:"not_flagged"`
	Skipped    []coverageSkipJSON `json:"skipped"`
}

// coverageSkipJSON is the count of examined items a check skipped for one reason code.
type coverageSkipJSON struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// toCoverageJSON maps coverage records to the wire shape; never nil.
func toCoverageJSON(coverage []model.Coverage) []coverageJSON {
	out := make([]coverageJSON, 0, len(coverage))
	for _, c := range coverage {
		skips := make([]coverageSkipJSON, 0, len(c.Skipped))
		for _, s := range c.Skipped {
			skips = append(skips, coverageSkipJSON{Reason: s.Reason, Count: s.Count})
		}
		out = append(out, coverageJSON{
			Check: c.Check, UIKind: model.CheckUIKind(c.Check),
			Examined: c.Examined, Flagged: c.Flagged, NotFlagged: c.NotFlagged, Skipped: skips,
		})
	}
	return out
}

// recommendationJSON is one finding in the PINNED served recommendations contract.
// AgeSeconds is the wall-clock age of the run
// that last wrote the finding (0 when the run timestamp is unknown); Stale flags a
// superseded finding (status == stale).
//
// Currency is the finding's own currency: Savings is never converted, so every
// consumer of the contract can disambiguate the money value. Which list a finding is in
// (items, foreign_items, context_items, kept_items) decides whether it may be summed.
//
// Detail is the finding's stored detail_json object, passed through verbatim
// (per-kind shape; disk-retier's is model.retierDetail). Omitted when the finding has no detail or its detail is not
// valid JSON.
//
// Action is what the operator does about the
// finding, from model.ActionFor (one of the model.Action* values). Always present;
// "" when the finding carries no single action (e.g. an unknown kind).
type recommendationJSON struct {
	Kind             string          `json:"kind"`
	Action           string          `json:"action"`
	TargetResourceID string          `json:"target_resource_id"`
	Savings          float64         `json:"savings_amount"`
	Currency         string          `json:"currency"`
	Source           string          `json:"source"`
	AsOfRun          string          `json:"as_of_run"`
	Lookback         string          `json:"lookback"`
	AgeSeconds       float64         `json:"age_seconds"`
	Stale            bool            `json:"stale"`
	Detail           json.RawMessage `json:"detail,omitempty"`
	// AKSCluster is the AKS cluster whose node resource group holds the
	// target; omitted when the finding is not AKS-managed.
	AKSCluster string `json:"aks_cluster,omitempty"`
	// KeptByTag is true when the target resource carries azurecostmap=keep.
	// Always sent.
	KeptByTag bool `json:"kept_by_tag"`
}

// unifiedEnvelope is the wire shape of GET /api/recommendations/unified: the
// resolved cross-kind view in BillingCurrency (model.Headline). TotalAmount sums only
// Items, the counted survivors in BillingCurrency; ForeignItems carries the counted
// kinds in another currency and ContextItems the context kinds in any currency, both
// TAGGED but NOT summed (no FX). Degraded is always rendered as [] (never null) — the
// expected kinds that did not evaluate. Rollup is the drill-down tree over Items:
// {subscription, amount, resource_groups:[{name, amount, resources:[{resource_id, amount}]}]}.
// Unevaluated is true when nothing evaluated in scope at all. KeptItems holds the kept
// delete-type findings in any currency, set aside before resolution and never in
// TotalAmount, Items or Rollup; every list is [] when empty. Coverage and CoverageScope
// are as on recommendationsEnvelope, with every check.
type unifiedEnvelope struct {
	BillingCurrency string                       `json:"billing_currency"`
	TotalAmount     float64                      `json:"total_amount"`
	Items           []recommendationJSON         `json:"items"`
	ForeignItems    []recommendationJSON         `json:"foreign_items"`
	ContextItems    []recommendationJSON         `json:"context_items"`
	KeptItems       []recommendationJSON         `json:"kept_items"`
	Degraded        []string                     `json:"degraded"`
	Rollup          []service.SubscriptionRollup `json:"rollup"`
	Unevaluated     bool                         `json:"unevaluated"`
	Coverage        []coverageJSON               `json:"coverage"`
	CoverageScope   string                       `json:"coverage_scope"`
}

// errorJSON is the error envelope for 4xx/5xx responses.
type errorJSON struct {
	Error string `json:"error"`
	// Code is a stable machine-readable reason, set only where a client branches on
	// it (codeNoCostData); the message stays human prose.
	Code string `json:"code,omitempty"`
}

// codeNoCostData is the error code of the 404 every money route returns before the
// first cost sync (no billing currency recorded).
const codeNoCostData = "no_cost_data"

// Handler returns the assembled http.Handler the serve command mounts: the JSON
// API routes, the SPA shell (GET /, /index.html, /assets/) and the API healthz,
// wrapped so every response carries X-Content-Type-Options: nosniff. There is no
// SPA fallback route (navigation lives in the URL hash), so any other path is a
// 404. It is called once at serve startup and logs a warning when the UI is not
// built. Liveness/readiness for the orchestrator stay in the cli serve mux.
func (h *Handler) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tree", h.handleTree)
	mux.HandleFunc("GET /api/groups", h.handleGroups)
	mux.HandleFunc("GET /api/trend", h.handleTrend)
	mux.HandleFunc("GET /api/budget", h.handleBudget)
	mux.HandleFunc("GET /api/recommendations", h.handleRecommendations)
	// Reservation gaps (under-reserved) and waste are two distinct kinds, each served
	// on its own route with the kind PRE-SET. See handleReservationGaps for why two
	// routes rather than one combined endpoint.
	mux.HandleFunc("GET /api/recommendations/reservation-gaps", h.handleReservationGaps)
	mux.HandleFunc("GET /api/recommendations/reservation-waste", h.handleReservationWaste)
	mux.HandleFunc("GET /api/recommendations/disk-retier", h.handleDiskRetier)
	mux.HandleFunc("GET /api/recommendations/reservation-resource", h.handleReservationResource)
	// The unified cross-kind amount view. Like the per-kind routes above, this is a
	// MORE-SPECIFIC pattern than GET /api/recommendations, and Go 1.22+ ServeMux
	// routes the most-specific matching pattern — so /api/recommendations/unified is
	// never shadowed by the generic /api/recommendations handler.
	mux.HandleFunc("GET /api/recommendations/unified", h.handleUnified)
	// The same unified set as CSV rows; also more specific than
	// GET /api/recommendations.
	mux.HandleFunc("GET /api/recommendations/export.csv", h.handleExportCSV)
	// What the newest sync changed.
	mux.HandleFunc("GET /api/changes", h.handleChanges)
	mux.HandleFunc("GET /api/graph", h.handleGraph)
	mux.HandleFunc("GET /api/reservations/utilisation", h.handleReservationUtilisation)
	mux.HandleFunc("GET /api/healthz", h.handleHealthz)
	// The read-only MCP server. No method in the pattern: the
	// streamable transport answers POST and rejects GET/DELETE itself in stateless mode.
	mux.Handle("/mcp", h.mcpHandler())

	mux.HandleFunc("GET /{$}", h.handleIndex)
	mux.HandleFunc("GET /index.html", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /assets/", h.handleAsset)

	if _, err := fs.Stat(h.assets, "index.html"); err != nil {
		h.logger.Warn().Msg(uiNotBuiltMsg)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// handleIndex serves GET / as index.html with Cache-Control: no-cache and the HTML
// CSP, or a 503 when the binary was built without the SPA.
func (h *Handler) handleIndex(w http.ResponseWriter, r *http.Request) {
	if _, err := fs.Stat(h.assets, "index.html"); err != nil {
		http.Error(w, uiNotBuiltMsg, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Security-Policy", htmlCSP)
	http.ServeFileFS(w, r, h.assets, "index.html")
}

// handleAsset serves GET /assets/<file>: regular files only (a directory is a 404,
// never a listing), with the immutable cache header set only on a 200.
func (h *Handler) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	info, err := fs.Stat(h.assets, name)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	// #nosec G703 -- name is opened through the embedded fs.FS, which rejects any path failing fs.ValidPath (no "..", no absolute paths); traversal attempts were verified to 404/redirect.
	http.ServeFileFS(&cacheOn200Writer{ResponseWriter: w}, r, h.assets, name)
}

// cacheOn200Writer adds the immutable Cache-Control header only when the response
// status is 200, so a 206/304/error from ServeFileFS is never marked immutable.
type cacheOn200Writer struct {
	http.ResponseWriter
	wroteHeader bool
}

// WriteHeader sets the immutable cache header on a 200, then forwards the status.
func (c *cacheOn200Writer) WriteHeader(status int) {
	if !c.wroteHeader {
		c.wroteHeader = true
		if status == http.StatusOK {
			c.Header().Set("Cache-Control", immutableCache)
		}
	}
	c.ResponseWriter.WriteHeader(status)
}

// Write commits an implicit 200 through WriteHeader before writing the body.
func (c *cacheOn200Writer) Write(b []byte) (int, error) {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(b)
}

// handleTree serves GET /api/tree?month=YYYY-MM as the nested tree JSON. A missing
// month defaults to the newest complete month (see resolveMonth); an invalid month
// is a 400.
func (h *Handler) handleTree(w http.ResponseWriter, r *http.Request) {
	month, ok := h.resolveMonth(w, r)
	if !ok {
		return
	}
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	node, err := h.tree.Tree(r.Context(), month, ccy)
	if err != nil {
		rerr := hierarchyError("computing tree", err)
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return
	}
	h.writeJSON(w, http.StatusOK, treeRootJSON{BillingCurrency: string(ccy), treeJSON: toTreeJSON(node)})
}

// handleGroups serves GET /api/groups?month=YYYY-MM&level=<tag> as one hierarchy
// level's flat, amount-desc totals with the billing currency and the level used. A
// missing level means the deepest one; an unknown level, or a hierarchy with no levels,
// is a 400.
func (h *Handler) handleGroups(w http.ResponseWriter, r *http.Request) {
	month, ok := h.resolveMonth(w, r)
	if !ok {
		return
	}
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	level, totals, err := h.hierarchy.Groups(r.Context(), month, r.URL.Query().Get("level"))
	if err != nil {
		rerr := hierarchyError("computing groups", err)
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return
	}
	h.writeJSON(w, http.StatusOK, toGroupsJSON(level, totals, ccy))
}

// toGroupsJSON maps group totals to the /api/groups wire shape.
func toGroupsJSON(level string, totals []model.GroupTotal, ccy model.Currency) groupsJSON {
	out := make([]groupJSON, 0, len(totals))
	for _, t := range totals {
		out = append(out, groupJSON{Name: t.Name, Amount: t.Amount, Pct: t.Pct})
	}
	return groupsJSON{BillingCurrency: string(ccy), Level: level, Groups: out}
}

// Client-safe 409 messages for a graph whose hierarchy cannot be served. The detail
// (the resource id, the stored values and the recorded keys) is only logged.
const (
	noHierarchyMsg       = "no hierarchy recorded; re-sync"
	hierarchyMismatchMsg = "hierarchy mismatch: the graph holds data from a different hierarchy; wipe and re-sync"
)

// hierarchyError maps a tree/groups service error to a request error. A bad level
// request is a 400 with the service text (it names the level and the valid ones); a
// graph without recorded keys, or with a stored hierarchy that does not match them, is
// a 409 with a generic message naming the fix; anything else is a 500 with the generic
// msg. The full error is the cause, which writeError and toolFail log.
func hierarchyError(msg string, err error) *requestError {
	switch {
	case errors.Is(err, service.ErrNoLevels), errors.Is(err, service.ErrUnknownLevel):
		return &requestError{http.StatusBadRequest, err.Error(), err}
	case errors.Is(err, service.ErrNoHierarchy):
		return &requestError{http.StatusConflict, noHierarchyMsg, err}
	case errors.Is(err, service.ErrHierarchyMismatch):
		return &requestError{http.StatusConflict, hierarchyMismatchMsg, err}
	default:
		return &requestError{http.StatusInternalServerError, msg, err}
	}
}

// handleTrend serves GET /api/trend: per-environment amortized cost for every synced
// billing period, as {billing_currency, environments:[…], series:[{month, total_amount,
// reservation_amount, by_environment, by_environment_reservation_amount, estimate?}]};
// estimate is present only for a month still in progress at its last sync.
func (h *Handler) handleTrend(w http.ResponseWriter, r *http.Request) {
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	trend, err := h.tree.Trend(r.Context())
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "computing trend", err)
		return
	}
	h.writeJSON(w, http.StatusOK, trendJSON{BillingCurrency: string(ccy), CostTrend: trend})
}

// handleBudget serves GET /api/budget: next month's suggested budget per environment
// (service.Budget, every field always sent) with the billing currency.
func (h *Handler) handleBudget(w http.ResponseWriter, r *http.Request) {
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	budget, err := h.budget.Budget(r.Context(), ccy)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "computing budget", err)
		return
	}
	h.writeJSON(w, http.StatusOK, budgetJSON{BillingCurrency: string(ccy), Budget: budget})
}

// handleRecommendations serves GET /api/recommendations as the pinned
// recommendations envelope. Query params: ?kind=, ?subscription=, ?include_stale=
// (true/false; absent means false). A malformed include_stale is a 400; a
// successful list — even empty or unevaluated — is always a 200.
func (h *Handler) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	includeStale, ok := h.parseIncludeStale(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	filter := model.RecommendationFilter{
		Kind:         q.Get("kind"),
		Subscription: q.Get("subscription"),
		IncludeStale: includeStale,
	}
	h.listAndRender(w, r, filter)
}

// handleReservationGaps serves GET /api/recommendations/reservation-gaps: the
// under-reserved (coverage gap) findings, with the kind PRE-SET to
// model.KindUnderReserved. It honors ?subscription= and ?include_stale= but IGNORES
// any client ?kind= — the kind is fixed by the endpoint.
//
// Two routes (gaps + waste) rather than one combined endpoint because a single
// /api/recommendations/reservations returning both kinds would require
// model.RecommendationFilter.Kind to accept a SET of kinds. That field is a single
// string and the Cypher reader matches exactly one kind, so the filter contract
// stays as it is. Two routes map 1:1 onto the existing
// single-kind filter + the shared envelope with zero new filter semantics.
func (h *Handler) handleReservationGaps(w http.ResponseWriter, r *http.Request) {
	h.handleRecommendationsByKind(w, r, model.KindUnderReserved)
}

// handleReservationWaste serves GET /api/recommendations/reservation-waste: the
// reservation-waste findings, with the kind PRE-SET to model.KindReservationWaste.
// Like the gaps endpoint it honors ?subscription= and ?include_stale= and ignores
// any client ?kind=. See handleReservationGaps for why this is a separate route.
func (h *Handler) handleReservationWaste(w http.ResponseWriter, r *http.Request) {
	h.handleRecommendationsByKind(w, r, model.KindReservationWaste)
}

// handleDiskRetier serves GET /api/recommendations/disk-retier: the disk re-tier
// findings, one per Premium SSD v1 data disk, kind PRE-SET to
// model.KindDiskRetier. Like the gaps endpoint it honors ?subscription= and
// ?include_stale= and ignores any client ?kind=.
func (h *Handler) handleDiskRetier(w http.ResponseWriter, r *http.Request) {
	h.handleRecommendationsByKind(w, r, model.KindDiskRetier)
}

// handleReservationResource serves GET /api/recommendations/reservation-resource: the
// per-resource reservation-savings findings, kind PRE-SET to
// model.KindUnderReservedResource. It is a MORE-SPECIFIC pattern than
// GET /api/recommendations and so is never shadowed by the generic handler (Go 1.22+
// ServeMux most-specific routing). See handleReservationGaps for why a dedicated route.
func (h *Handler) handleReservationResource(w http.ResponseWriter, r *http.Request) {
	h.handleRecommendationsByKind(w, r, model.KindUnderReservedResource)
}

// handleRecommendationsByKind is the shared body of the per-kind endpoints (reservation
// gaps/waste + disk right-sizing): it builds the filter with kind PRE-SET (ignoring any
// client ?kind=), honors ?subscription= and ?include_stale=, and renders via the same
// path as the generic endpoint.
func (h *Handler) handleRecommendationsByKind(w http.ResponseWriter, r *http.Request, kind string) {
	includeStale, ok := h.parseIncludeStale(w, r)
	if !ok {
		return
	}
	filter := model.RecommendationFilter{
		Kind:         kind,
		Subscription: r.URL.Query().Get("subscription"),
		IncludeStale: includeStale,
	}
	h.listAndRender(w, r, filter)
}

// listAndRender lists findings for the given filter and writes the pinned envelope.
// A list error is a 500; a successful list — even empty or unevaluated — is a 200.
func (h *Handler) listAndRender(w http.ResponseWriter, r *http.Request, filter model.RecommendationFilter) {
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	records, evaluated, err := h.recs.List(r.Context(), filter)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "listing recommendations", err)
		return
	}
	coverage, err := h.recs.Coverage(r.Context(), filter.Kind)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "reading coverage", err)
		return
	}
	env, err := h.renderRecommendations(records, evaluated, ccy)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "classifying recommendations", err)
		return
	}
	env.Coverage = toCoverageJSON(coverage)
	h.writeJSON(w, http.StatusOK, env)
}

// handleUnified serves GET /api/recommendations/unified: the resolved cross-kind view
// in the billing currency. It honors ?subscription= and ?include_stale= (no ?kind= —
// the view is cross-kind by design). No recorded billing currency is a 404, a
// malformed include_stale a 400, a service error a 500; a successful response — even
// empty or unevaluated — is a 200 with the unifiedEnvelope body.
func (h *Handler) handleUnified(w http.ResponseWriter, r *http.Request) {
	result, ccy, ok := h.unified(w, r)
	if !ok {
		return
	}
	h.writeJSON(w, http.StatusOK, h.toUnifiedEnvelope(result, ccy))
}

// toUnifiedEnvelope maps the service's unified result to its wire shape. It is shared
// by the unified route and the MCP findings tool.
func (h *Handler) toUnifiedEnvelope(result service.UnifiedResult, ccy model.Currency) unifiedEnvelope {
	now := time.Now().UTC()
	render := func(recs []model.RecommendationRecord) []recommendationJSON {
		out := make([]recommendationJSON, 0, len(recs))
		for _, rec := range recs {
			out = append(out, h.toRecommendationJSON(rec, now))
		}
		return out
	}
	return unifiedEnvelope{
		BillingCurrency: string(ccy),
		TotalAmount:     result.Total,
		Items:           render(result.Counted),
		ForeignItems:    render(result.Foreign),
		ContextItems:    render(result.Context),
		KeptItems:       render(result.Kept),
		Degraded:        result.Degraded,
		Rollup:          result.Rollup,
		Unevaluated:     result.Unevaluated,
		Coverage:        toCoverageJSON(result.Coverage),
		CoverageScope:   coverageScopeTenant,
	}
}

// unified is the shared front half of the unified view and its CSV export: it parses
// ?subscription= and ?include_stale=, reads the billing currency and calls the
// service. No recorded currency is a 404, a malformed include_stale a 400 and a
// service error a 500; on ok=false the response is already written.
func (h *Handler) unified(w http.ResponseWriter, r *http.Request) (service.UnifiedResult, model.Currency, bool) {
	includeStale, ok := h.parseIncludeStale(w, r)
	if !ok {
		return service.UnifiedResult{}, "", false
	}
	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return service.UnifiedResult{}, "", false
	}
	filter := model.RecommendationFilter{
		Subscription: r.URL.Query().Get("subscription"),
		IncludeStale: includeStale,
	}
	result, err := h.recs.Unified(r.Context(), filter, ccy)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, "unifying recommendations", err)
		return service.UnifiedResult{}, "", false
	}
	return result, ccy, true
}

// parseIncludeStale reads the ?include_stale= query parameter (true/false; absent
// means false). Missing → (false, true); present-but-malformed → a 400 (and
// ok=false, response already written); valid → (parsed, true). It is the single
// place the include_stale parse lives, shared by the generic and reservation routes.
func (h *Handler) parseIncludeStale(w http.ResponseWriter, r *http.Request) (value, ok bool) {
	raw := r.URL.Query().Get("include_stale")
	if raw == "" {
		return false, true
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid include_stale (want true/false)", err)
		return false, false
	}
	return parsed, true
}

// renderRecommendations maps read records to the pinned envelope: it computes each
// finding's wall-clock age (clamping clock skew), carries the currency tag and the
// trust facets, and sets Unevaluated from the pipeline's evaluated flag. It is the
// single render path shared by the generic and reservation endpoints.
//
// Kept delete-type findings go to KeptItems by the headline's set-aside rule
// (model.KeptDeleteType, the first step of model.Headline); every other finding is
// split by model.ClassifyFinding against estate into Items, ForeignItems and
// ContextItems, so a client's Σ Items is the counted subtotal. A finding with no valid
// currency is an error. The list is not resolved or re-sorted here: a per-kind list has
// one finding per target, and the generic unfiltered list has never been resolved; all
// keep the reader's order.
func (h *Handler) renderRecommendations(
	records []model.RecommendationRecord,
	evaluated bool,
	estate model.Currency,
) (recommendationsEnvelope, error) {
	now := time.Now().UTC()
	env := recommendationsEnvelope{
		BillingCurrency: string(estate),
		Unevaluated:     !evaluated,
		Items:           make([]recommendationJSON, 0, len(records)),
		ForeignItems:    make([]recommendationJSON, 0),
		ContextItems:    make([]recommendationJSON, 0),
		KeptItems:       make([]recommendationJSON, 0),
		Coverage:        []coverageJSON{},
		CoverageScope:   coverageScopeTenant,
	}
	for _, rec := range records {
		item := h.toRecommendationJSON(rec, now)
		if model.KeptDeleteType(rec.Recommendation) {
			env.KeptItems = append(env.KeptItems, item)
			continue
		}
		bucket, err := model.ClassifyFinding(rec.Recommendation, estate)
		if err != nil {
			return recommendationsEnvelope{}, err
		}
		switch bucket {
		case model.BucketForeign:
			env.ForeignItems = append(env.ForeignItems, item)
		case model.BucketContext:
			env.ContextItems = append(env.ContextItems, item)
		default:
			env.Items = append(env.Items, item)
		}
	}
	return env, nil
}

// toRecommendationJSON maps one read record to the pinned per-item wire shape: it
// computes the wall-clock age (clamped to >=0 for clock skew), carries the currency
// tag and trust facets, and flags a stale (superseded) finding. It is the single
// per-item mapping shared by the list and unified render paths; now is passed once by
// the caller so a whole batch shares one clock read.
//
// The stored detail_json is passed through verbatim as Detail. An empty detail is
// omitted. A detail that is not valid JSON is omitted and logged as a warning rather
// than failing the whole response: the finding and its money stay visible, and a raw
// invalid RawMessage would otherwise make the encoder emit a broken body.
func (h *Handler) toRecommendationJSON(rec model.RecommendationRecord, now time.Time) recommendationJSON {
	var detail json.RawMessage
	switch {
	case rec.DetailJSON == "":
	case json.Valid([]byte(rec.DetailJSON)):
		detail = json.RawMessage(rec.DetailJSON)
	default:
		h.logger.Warn().Str("kind", rec.Kind).Str("target_resource_id", rec.TargetResourceID).
			Msg("recommendation detail_json is not valid JSON; detail omitted")
	}
	age := 0.0
	if !rec.AsOfTS.IsZero() {
		age = now.Sub(rec.AsOfTS).Seconds()
		if age < 0 {
			// Clock skew between the sync host and this serve host can stamp a
			// finding "in the future"; clamp so age_seconds is monotonic for
			// downstream consumers that sort/threshold on it.
			age = 0
		}
	}
	return recommendationJSON{
		Kind:             rec.Kind,
		Action:           model.ActionFor(rec.Kind, rec.TargetResourceID, rec.AKSCluster != ""),
		TargetResourceID: rec.TargetResourceID,
		Savings:          rec.Savings,
		Currency:         rec.Currency,
		Source:           rec.Source,
		AsOfRun:          rec.AsOfRun,
		Lookback:         rec.Lookback,
		AgeSeconds:       age,
		Stale:            rec.Status == model.StatusStale,
		Detail:           detail,
		AKSCluster:       rec.AKSCluster,
		KeptByTag:        rec.KeptByTag,
	}
}

// handleHealthz serves GET /api/healthz as a static ok envelope.
func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	h.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// resolveMonth reads and validates the ?month=YYYY-MM query parameter. Missing →
// the newest complete month, or a 404 "no complete month synced" when there is none
// (a 500 when it cannot be decided); present-but-malformed → a 400. On the
// ok=false path it has already written the response.
func (h *Handler) resolveMonth(w http.ResponseWriter, r *http.Request) (month string, ok bool) {
	month, rerr := h.pickMonth(r.Context(), r.URL.Query().Get("month"))
	if rerr != nil {
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return "", false
	}
	return month, true
}

// noCurrencyMsg is the 404 body of every money route before the first cost sync.
const noCurrencyMsg = "no billing currency recorded: run sync --month YYYY-MM"

// billingCurrency reads the estate's billing currency for a money route. With none
// recorded it writes a 404 (noCurrencyMsg), on a read failure a 500; on ok=false the
// response is already written.
func (h *Handler) billingCurrency(w http.ResponseWriter, r *http.Request) (model.Currency, bool) {
	ccy, rerr := h.pickCurrency(r.Context())
	if rerr != nil {
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return "", false
	}
	return ccy, true
}

// pickCurrency is the currency rule shared by the HTTP routes and the MCP tools: the
// stored billing currency, a 404 when none is recorded, a 500 when it cannot be read.
func (h *Handler) pickCurrency(ctx context.Context) (model.Currency, *requestError) {
	ccy, found, err := h.tree.BillingCurrency(ctx)
	if err != nil {
		return "", &requestError{http.StatusInternalServerError, "reading billing currency", err}
	}
	if !found {
		return "", &requestError{http.StatusNotFound, noCurrencyMsg, model.ErrNoCurrency}
	}
	return ccy, nil
}

// requestError is a request failure from a transport-neutral helper: the HTTP status
// it maps to, the client-safe message, and the internal cause (logged, never shown).
// The HTTP routes and the MCP tools both render it.
type requestError struct {
	status int
	msg    string
	cause  error
}

// pickMonth is the month rule shared by the HTTP routes and the MCP tools: an empty
// raw month means the newest complete month (404 when none is synced, 500 when it
// cannot be decided); otherwise raw must be YYYY-MM (400).
func (h *Handler) pickMonth(ctx context.Context, raw string) (string, *requestError) {
	if raw == "" {
		newest, found, err := h.tree.NewestCompleteMonth(ctx)
		if err != nil {
			return "", &requestError{http.StatusInternalServerError, "resolving default month", err}
		}
		if !found {
			return "", &requestError{http.StatusNotFound, "no complete month synced", nil}
		}
		return newest, nil
	}
	if _, err := time.Parse("2006-01", raw); err != nil {
		return "", &requestError{http.StatusBadRequest, "invalid month (want YYYY-MM)", err}
	}
	return raw, nil
}

// toTreeJSON maps a domain TreeNode to its wire shape recursively.
func toTreeJSON(n model.TreeNode) treeJSON {
	out := treeJSON{
		Name:          n.Name,
		Level:         n.Level,
		Amount:        n.Amount,
		Pct:           n.PctOfParent,
		Type:          n.Type,
		ResourceGroup: n.ResourceGroup,
		ID:            n.ID,
		SKU:           n.SKU,
		Kind:          n.Kind,
		SubCategory:   n.SubCategory,
		Meter:         n.Meter,
		MeterDetail:   n.MeterDetail,
		Untracked:     n.Untracked,
		OriginalType:  n.OriginalType,
	}
	if len(n.Children) > 0 {
		out.Children = make([]treeJSON, 0, len(n.Children))
		for _, c := range n.Children {
			out.Children = append(out.Children, toTreeJSON(c))
		}
	}
	return out
}

// writeJSON encodes v as the response body with the given status and JSON
// content-type. An encode failure is logged (the header is already committed).
func (h *Handler) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		h.logger.Debug().Err(err).Msg("encoding json response")
	}
}

// writeError logs the internal cause and returns the client-safe envelope. The
// public message never leaks the wrapped error's internals; the cause is logged at
// the level the status implies (logAtError). A 404 caused by model.ErrNoCurrency
// (pickCurrency: nothing synced yet) carries code codeNoCostData.
func (h *Handler) writeError(w http.ResponseWriter, status int, msg string, cause error) {
	if logAtError(status) {
		h.logger.Error().Err(cause).Int("status", status).Msg(msg)
	} else {
		h.logger.Warn().Err(cause).Int("status", status).Msg(msg)
	}
	body := errorJSON{Error: msg}
	if status == http.StatusNotFound && errors.Is(cause, model.ErrNoCurrency) {
		body.Code = codeNoCostData
	}
	h.writeJSON(w, status, body)
}

// logAtError reports whether a request error's cause is logged at error level: a 5xx,
// or a 409 (the graph's hierarchy cannot be served until an operator re-syncs; the
// body is generic, so the log carries the detail). Other 4xx log at warn.
func logAtError(status int) bool {
	return status >= http.StatusInternalServerError || status == http.StatusConflict
}
