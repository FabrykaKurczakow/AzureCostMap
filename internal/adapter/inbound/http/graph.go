package http

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	// maxNodeParamBytes bounds the node= query parameter; a longer value is rejected
	// before it is parsed.
	maxNodeParamBytes = 1024
	defaultGraphLimit = 50
	maxGraphLimit     = 200
)

// graphKinds is the node-kind whitelist; an unknown kind is a 400 and never reaches
// the store.
var graphKinds = map[string]bool{
	model.GraphKindTenant:        true,
	model.GraphKindSubscription:  true,
	model.GraphKindResourceGroup: true,
	model.GraphKindResource:      true,
}

// graphJSON is the wire shape of GET /api/graph. Every field is always present:
// ancestors, nodes and edges encode as [] when empty; rest is null when nothing was
// cut (always for a resource focus). Every amount is in billing_currency.
type graphJSON struct {
	BillingCurrency string          `json:"billing_currency"`
	Month           string          `json:"month"`
	Focus           graphFocusJSON  `json:"focus"`
	Ancestors       []string        `json:"ancestors"`
	Nodes           []graphNodeJSON `json:"nodes"`
	Edges           []graphEdgeJSON `json:"edges"`
	Rest            *graphRestJSON  `json:"rest"`
}

// graphFocusJSON is the focus node plus its cost with attachments, null unless the
// focus is a root.
type graphFocusJSON struct {
	graphNodeJSON
	Attachments *graphAttachmentsJSON `json:"attachments"`
}

// graphNodeJSON is one node (and the focus). A stub's amount is display-only and never
// part of any sum. shared_by is the estate-wide number of roots reaching the node (0
// when none, on containers, and when the estate-wide figures failed for a non-root focus).
type graphNodeJSON struct {
	ID         string        `json:"id"`
	Kind       string        `json:"kind"`
	Name       string        `json:"name"`
	Amount     float64       `json:"amount"`
	ParentID   string        `json:"parent_id"`
	ParentName string        `json:"parent_name"`
	ChildCount int           `json:"child_count"`
	Stub       bool          `json:"stub"`
	SharedBy   int           `json:"shared_by"`
	Meta       graphMetaJSON `json:"meta"`
}

// graphMetaJSON is a node's display metadata. with_attachments_amount and
// attachments_as_of are null except on a root (as_of also null for a root with no
// relation edge, or with one lacking updated_at), and on every node when the
// estate-wide figures failed for a non-root focus; both are display-only, never summed.
// untracked ("deleted" | "bill-only" | "purchase") is on resource nodes whose
// spend is not on a current resource only; omitted otherwise.
type graphMetaJSON struct {
	Type                  string   `json:"type"`
	SKU                   string   `json:"sku"`
	Status                string   `json:"status"`
	Location              string   `json:"location"`
	Untracked             string   `json:"untracked,omitempty"`
	WithAttachmentsAmount *float64 `json:"with_attachments_amount"`
	AttachmentsAsOf       *string  `json:"attachments_as_of"`
}

// graphAttachmentsJSON is a root focus's cost with attachments. by_type sums the
// exclusive reach per relation type (with_attachments_amount - own_amount = Σ by_type);
// shared lists the reach nodes reached by ≥ 2 roots at full amount, never summed; rest is
// the reach cut from the listed nodes; as_of is the oldest reach-edge write time
// (RFC3339 UTC), null when the root has no relation edge or one lacks updated_at.
type graphAttachmentsJSON struct {
	OwnAmount             float64            `json:"own_amount"`
	WithAttachmentsAmount float64            `json:"with_attachments_amount"`
	ByType                map[string]float64 `json:"by_type"`
	Shared                []graphSharedJSON  `json:"shared"`
	Rest                  *graphRestJSON     `json:"rest"`
	AsOf                  *string            `json:"as_of"`
}

type graphSharedJSON struct {
	ID       string  `json:"id"`
	Amount   float64 `json:"amount"`
	SharedBy int     `json:"shared_by"`
}

// graphEdgeJSON is a directed edge. props is {lun, caching} on attaches_disk (lun -1
// is the OS disk), {pool} on in_lb_pool and {} on every other type.
type graphEdgeJSON struct {
	Source string             `json:"source"`
	Target string             `json:"target"`
	Type   string             `json:"type"`
	Props  graphEdgePropsJSON `json:"props"`
}

type graphEdgePropsJSON struct {
	LUN     *int    `json:"lun,omitempty"`
	Caching *string `json:"caching,omitempty"`
	Pool    *string `json:"pool,omitempty"`
}

type graphRestJSON struct {
	Count  int     `json:"count"`
	Amount float64 `json:"amount"`
}

// handleGraph serves GET /api/graph?month=YYYY-MM&node=<kind>:<key>&limit=<n>. month
// is required (no default); node absent means the tenant; limit defaults to 50 and
// must be 1–200. An unsynced month and an unknown node are distinct 404s.
func (h *Handler) handleGraph(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	month := q.Get("month")
	if month == "" {
		h.writeError(w, http.StatusBadRequest, "month is required (YYYY-MM)", errors.New("missing month"))
		return
	}
	if _, err := time.Parse("2006-01", month); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid month (want YYYY-MM)", err)
		return
	}
	ref, err := parseNodeParam(q.Get("node"))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid node (want <kind>:<key>)", err)
		return
	}
	limit := defaultGraphLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxGraphLimit {
			h.writeError(w, http.StatusBadRequest, "invalid limit (want 1-200)", fmt.Errorf("limit %q", raw))
			return
		}
		limit = n
	}

	ccy, ok := h.billingCurrency(w, r)
	if !ok {
		return
	}
	g, err := h.graph.Graph(r.Context(), month, ref, limit, ccy)
	if rerr := graphFailure(month, err); rerr != nil {
		h.writeError(w, rerr.status, rerr.msg, rerr.cause)
		return
	}
	h.writeJSON(w, http.StatusOK, toGraphJSON(g, ccy))
}

// graphFailure maps a GraphProvider error to its client-safe form: an unsynced month
// and an unknown node are distinct 404s, anything else a 500. nil means no error. It
// is shared by /api/graph and the MCP graph_neighbourhood tool.
func graphFailure(month string, err error) *requestError {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, service.ErrGraphMonthNotSynced):
		return &requestError{http.StatusNotFound, "month not synced: " + month, err}
	case errors.Is(err, service.ErrGraphNodeNotFound):
		return &requestError{http.StatusNotFound, "node not found", err}
	default:
		return &requestError{http.StatusInternalServerError, "computing graph", err}
	}
}

// parseNodeParam parses node=<kind>:<key>. Empty means the tenant (key resolved by
// the store). It splits on the first ':' (keys such as synthetic://m365 contain more),
// rejects values over 1,024 bytes and kinds outside the whitelist, and lowercases the
// key (graph keys are stored lowercased).
func parseNodeParam(raw string) (model.GraphRef, error) {
	if len(raw) > maxNodeParamBytes {
		return model.GraphRef{}, fmt.Errorf("node is %d bytes, max %d", len(raw), maxNodeParamBytes)
	}
	if raw == "" {
		return model.GraphRef{Kind: model.GraphKindTenant}, nil
	}
	kind, key, ok := strings.Cut(raw, ":")
	if !ok {
		return model.GraphRef{}, errors.New("node has no ':'")
	}
	if !graphKinds[kind] {
		return model.GraphRef{}, fmt.Errorf("unknown node kind %q", kind)
	}
	return model.GraphRef{Kind: kind, Key: strings.ToLower(key)}, nil
}

func toGraphJSON(g model.Graph, ccy model.Currency) graphJSON {
	out := graphJSON{
		BillingCurrency: string(ccy),
		Month:           g.Month,
		Focus:           graphFocusJSON{graphNodeJSON: toGraphNodeJSON(g.Focus)},
		Ancestors:       append([]string{}, g.Ancestors...),
		Nodes:           make([]graphNodeJSON, 0, len(g.Nodes)),
		Edges:           make([]graphEdgeJSON, 0, len(g.Edges)),
		Rest:            toGraphRestJSON(g.Rest),
	}
	for _, n := range g.Nodes {
		out.Nodes = append(out.Nodes, toGraphNodeJSON(n))
	}
	for _, e := range g.Edges {
		ej := graphEdgeJSON{Source: e.Source, Target: e.Target, Type: e.Type}
		switch e.Type {
		case model.GraphEdgeAttachesDisk:
			lun, caching := e.LUN, e.Caching
			ej.Props = graphEdgePropsJSON{LUN: &lun, Caching: &caching}
		case model.GraphEdgeInLBPool:
			pool := e.Pool
			ej.Props = graphEdgePropsJSON{Pool: &pool}
		}
		out.Edges = append(out.Edges, ej)
	}
	if a := g.Attachments; a != nil {
		aj := &graphAttachmentsJSON{
			OwnAmount: a.OwnAmount, WithAttachmentsAmount: a.WithAttachmentsAmount,
			ByType: make(map[string]float64, len(a.ByType)),
			Shared: make([]graphSharedJSON, 0, len(a.Shared)),
			Rest:   toGraphRestJSON(g.AttachmentsRest),
			AsOf:   rfc3339(a.AsOf),
		}
		for t, v := range a.ByType {
			aj.ByType[t] = v
		}
		for _, s := range a.Shared {
			aj.Shared = append(aj.Shared, graphSharedJSON{
				ID: model.GraphRef{Kind: model.GraphKindResource, Key: s.ID}.ID(), Amount: s.Amount, SharedBy: s.SharedBy,
			})
		}
		out.Focus.Attachments = aj
	}
	return out
}

func toGraphRestJSON(r *model.GraphRest) *graphRestJSON {
	if r == nil {
		return nil
	}
	return &graphRestJSON{Count: r.Count, Amount: r.Amount}
}

// rfc3339 formats t in RFC3339 UTC, or nil.
func rfc3339(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func toGraphNodeJSON(n model.GraphNode) graphNodeJSON {
	return graphNodeJSON{
		ID: n.ID, Kind: n.Kind, Name: n.Name, Amount: n.Amount,
		ParentID: n.ParentID, ParentName: n.ParentName, ChildCount: n.ChildCount, Stub: n.Stub, SharedBy: n.SharedBy,
		Meta: graphMetaJSON{
			Type: n.Meta.Type, SKU: n.Meta.SKU, Status: n.Meta.Status, Location: n.Meta.Location,
			Untracked:             n.Meta.Untracked,
			WithAttachmentsAmount: n.Meta.WithAttachmentsAmount, AttachmentsAsOf: rfc3339(n.Meta.AttachmentsAsOf),
		},
	}
}
