package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ErrGraphMonthNotSynced is returned for a well-formed month with no synced cost
// lines; the handler answers 404 "month not synced: <month>".
var ErrGraphMonthNotSynced = errors.New("month not synced")

// ErrGraphNodeNotFound is returned when the requested node key does not exist.
var ErrGraphNodeNotFound = errors.New("node not found")

// GraphService serves containment neighbourhoods of the graph for one month: a
// container focus (tenant, subscription, resource group) returns its direct children,
// top-N plus a conserved rest; a resource focus on a root returns its reach (cost
// with attachments); any other resource focus returns its VM ATTACHES_DISK neighbours.
type GraphService struct {
	reader port.GraphReader
	logger zerolog.Logger
}

// NewGraphService builds a GraphService from its outbound read port and a logger.
func NewGraphService(reader port.GraphReader, logger zerolog.Logger) *GraphService {
	return &GraphService{reader: reader, logger: logger}
}

// Graph returns the neighbourhood of ref for month, keeping at most limit children of
// a container focus. A tenant ref with an empty key means the tenant. It returns
// ErrGraphMonthNotSynced or ErrGraphNodeNotFound (wrapped) for the two 404 cases, and
// an error when the children do not conserve the focus total within one minor unit of
// ccy, the estate's billing currency.
func (s *GraphService) Graph(ctx context.Context, month string, ref model.GraphRef, limit int, ccy model.Currency) (model.Graph, error) {
	synced, err := s.reader.MonthSynced(ctx, month)
	if err != nil {
		return model.Graph{}, fmt.Errorf("checking month %s: %w", month, err)
	}
	if !synced {
		return model.Graph{}, fmt.Errorf("%w: %s", ErrGraphMonthNotSynced, month)
	}

	row, found, err := s.reader.GraphFocus(ctx, month, ref)
	if err != nil {
		return model.Graph{}, fmt.Errorf("reading focus %s: %w", ref.ID(), err)
	}
	if !found {
		return model.Graph{}, fmt.Errorf("%w: %s", ErrGraphNodeNotFound, ref.ID())
	}

	g := model.Graph{
		Month:     month,
		Focus:     row.Node,
		Ancestors: make([]string, 0, len(row.Ancestors)),
		Nodes:     []model.GraphNode{},
		Edges:     []model.GraphEdge{},
	}
	for _, a := range row.Ancestors {
		g.Ancestors = append(g.Ancestors, a.ID)
	}

	// Estate-wide attachments per request (~1 s measured); cache per month if p95 matters.
	figs, err := s.Attachments(ctx, month, ccy)
	if err != nil {
		if rootFocus(row.Node, figs) {
			return model.Graph{}, err
		}
		// The figures are display-only away from a root focus: serve the neighbourhood
		// without them (shared_by 0, attachment meta null) rather than fail it.
		s.logger.Warn().Err(err).Str("month", month).Str("focus", row.Node.ID).
			Msg("graph served without cost with attachments")
		figs = nil
	}

	switch a, isRoot := figs[refOf(g.Focus).Key]; {
	case row.Node.Kind != model.GraphKindResource:
		err = s.containerNeighbourhood(ctx, &g, limit, ccy)
	case isRoot:
		err = s.rootNeighbourhood(ctx, &g, a, ccy)
	default:
		err = s.resourceNeighbourhood(ctx, &g)
	}
	if err != nil {
		return model.Graph{}, err
	}
	annotateAttachments(&g, figs)
	return g, nil
}

// rootFocus reports whether focus is a root, for a failed Attachments call. figs is
// what that call returned: the untrusted figures on a K1/K2 mismatch (they still name
// the roots), nil on a read error, when a resource of a root type (VM, VMSS, AKS)
// counts as a root, so a node-pool VMSS then fails too.
func rootFocus(focus model.GraphNode, figs map[string]model.Attachments) bool {
	if focus.Kind != model.GraphKindResource {
		return false
	}
	if figs != nil {
		_, ok := figs[refOf(focus).Key]
		return ok
	}
	switch focus.Meta.Type {
	case model.ARMTypeVirtualMachine, model.ARMTypeScaleSet, model.ARMTypeManagedCluster:
		return true
	}
	return false
}

// maxReachListed caps the reach nodes a root focus lists; the remainder goes to
// attachments.rest while the figure keeps using the whole reach.
const maxReachListed = 200

// rootNeighbourhood lists a root focus's reach (top maxReachListed by amount desc → id,
// ranked on the reach's own amount before any read, the remainder in AttachmentsRest),
// the RGs its MANAGES_RG edges target, and the reach edges whose two ends are both
// listed. Only the listed nodes and the RGs are read. It asserts Σ listed (display
// amount) + rest = Σ amount of the whole reach (shared nodes at full amount) within one
// minor unit of ccy. A node whose parent differs from the focus's parent is a stub.
func (s *GraphService) rootNeighbourhood(ctx context.Context, g *model.Graph, a model.Attachments, ccy model.Currency) error {
	ranked := slices.Clone(a.Reach)
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Amount != ranked[j].Amount {
			return ranked[i].Amount > ranked[j].Amount
		}
		return ranked[i].ID < ranked[j].ID
	})
	whole := 0.0
	for _, rn := range ranked {
		whole += rn.Amount
	}
	sum := 0.0
	if len(ranked) > maxReachListed {
		rest := &model.GraphRest{Count: len(ranked) - maxReachListed}
		for _, rn := range ranked[maxReachListed:] {
			rest.Amount += rn.Amount
		}
		g.AttachmentsRest = rest
		sum = rest.Amount
		ranked = ranked[:maxReachListed]
	}

	ids := make([]string, 0, len(ranked))
	for _, rn := range ranked {
		ids = append(ids, rn.ID)
	}
	var rgIDs []string
	for _, e := range a.Edges {
		if e.Type == model.GraphEdgeManagesRG {
			rgIDs = append(rgIDs, e.Target)
		}
	}
	nodes, err := s.reader.GraphNodes(ctx, g.Month, ids, rgIDs)
	if err != nil {
		return fmt.Errorf("reading reach of %s: %w", g.Focus.ID, err)
	}
	byID := make(map[string]model.GraphNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}

	listed := make([]model.GraphNode, 0, len(ranked))
	for _, rn := range ranked {
		n, ok := byID[resourceID(rn.ID)]
		if !ok {
			return fmt.Errorf("reach node %s of %s not found", rn.ID, g.Focus.ID)
		}
		sum += n.Amount
		listed = append(listed, n)
	}
	if drift := math.Abs(sum - whole); drift > ccy.MinorUnit() {
		return fmt.Errorf("reach conservation failed for %s in %s: Σ listed + rest %s != Σ reach %s (drift %.4f %s)",
			g.Focus.ID, g.Month, model.FormatMoney(sum, ccy), model.FormatMoney(whole, ccy), drift, ccy)
	}

	shown := map[string]bool{g.Focus.ID: true}
	for _, n := range listed {
		n.Stub = n.ParentID != g.Focus.ParentID
		g.Nodes = append(g.Nodes, n)
		shown[n.ID] = true
	}
	for _, id := range rgIDs {
		n, ok := byID[model.GraphRef{Kind: model.GraphKindResourceGroup, Key: id}.ID()]
		if !ok {
			return fmt.Errorf("managed resource group %s of %s not found", id, g.Focus.ID)
		}
		n.Amount = 0 // an edge target with no cost of its own
		n.Stub = n.ParentID != g.Focus.ParentID
		g.Nodes = append(g.Nodes, n)
		shown[n.ID] = true
	}
	for _, e := range a.Edges {
		src, dst := resourceID(e.Source), resourceID(e.Target)
		switch e.Type {
		case model.GraphEdgeManagesRG:
			dst = model.GraphRef{Kind: model.GraphKindResourceGroup, Key: e.Target}.ID()
		case model.GraphEdgeContains:
			src = model.GraphRef{Kind: model.GraphKindResourceGroup, Key: e.Source}.ID()
		}
		if shown[src] && shown[dst] {
			g.Edges = append(g.Edges, model.GraphEdge{
				Source: src, Target: dst, Type: e.Type, LUN: e.LUN, Caching: e.Caching, Pool: e.Pool,
			})
		}
	}
	g.Attachments = &a
	return nil
}

// annotateAttachments sets every resource node's estate-wide shared_by and, on a
// root, the display-only with-attachments figure and its as-of time.
func annotateAttachments(g *model.Graph, figs map[string]model.Attachments) {
	shared := sharedByIndex(figs)
	apply := func(n *model.GraphNode) {
		if n.Kind != model.GraphKindResource {
			return
		}
		key := refOf(*n).Key
		n.SharedBy = shared[key]
		if a, ok := figs[key]; ok {
			w := a.WithAttachmentsAmount
			n.Meta.WithAttachmentsAmount = &w
			n.Meta.AttachmentsAsOf = a.AsOf
		}
	}
	apply(&g.Focus)
	for i := range g.Nodes {
		apply(&g.Nodes[i])
	}
}

// containerNeighbourhood groups the focus's filtered resource rows into its direct
// children, keeps the top limit, cuts the rest, asserts conservation against the
// independent focus total (within one minor unit of ccy), and adds the disk neighbours
// of the kept resources (as stubs when they are not kept children).
func (s *GraphService) containerNeighbourhood(ctx context.Context, g *model.Graph, limit int, ccy model.Currency) error {
	ref := refOf(g.Focus)
	// O(estate) per request; add a per-(month,node) cache if p95 passes ~500 ms.
	rows, total, err := s.reader.GraphContainer(ctx, g.Month, ref)
	if err != nil {
		return fmt.Errorf("reading children of %s: %w", g.Focus.ID, err)
	}

	children := groupChildren(g.Focus, rows)
	sortGraphNodes(children)
	kept := children
	if len(children) > limit {
		kept = children[:limit]
		rest := &model.GraphRest{Count: len(children) - limit}
		for _, c := range children[limit:] {
			rest.Amount += c.Amount
		}
		g.Rest = rest
	}

	sum := 0.0
	for _, c := range kept {
		sum += c.Amount
	}
	if g.Rest != nil {
		sum += g.Rest.Amount
	}
	if drift := math.Abs(sum - total); drift > ccy.MinorUnit() {
		return fmt.Errorf("graph conservation failed for %s in %s: Σ children + rest %s != focus total %s (drift %.4f %s)",
			g.Focus.ID, g.Month, model.FormatMoney(sum, ccy), model.FormatMoney(total, ccy), drift, ccy)
	}

	g.Focus.Amount = total
	g.Focus.ChildCount = len(children)
	g.Nodes = append(g.Nodes, kept...)

	keptIDs := make(map[string]bool, len(kept))
	var resourceKeys []string
	for _, c := range kept {
		keptIDs[c.ID] = true
		g.Edges = append(g.Edges, model.GraphEdge{Source: g.Focus.ID, Target: c.ID, Type: model.GraphEdgeContains})
		if c.Kind == model.GraphKindResource {
			resourceKeys = append(resourceKeys, refOf(c).Key)
		}
	}
	if len(resourceKeys) == 0 {
		return nil
	}
	links, err := s.reader.GraphDiskLinks(ctx, g.Month, resourceKeys)
	if err != nil {
		return fmt.Errorf("reading disk links under %s: %w", g.Focus.ID, err)
	}
	addDiskLinks(g, links, func(n model.GraphNode) bool { return !keptIDs[n.ID] })
	return nil
}

// resourceNeighbourhood adds a non-root resource focus's VM-source ATTACHES_DISK
// neighbours (both directions). A neighbour whose parent differs from the focus's parent is a stub.
// There is no limit, rest or conservation check for a resource focus.
func (s *GraphService) resourceNeighbourhood(ctx context.Context, g *model.Graph) error {
	links, err := s.reader.GraphDiskLinks(ctx, g.Month, []string{refOf(g.Focus).Key})
	if err != nil {
		return fmt.Errorf("reading disk links of %s: %w", g.Focus.ID, err)
	}
	parent := g.Focus.ParentID
	addDiskLinks(g, links, func(n model.GraphNode) bool { return n.ParentID != parent })
	return nil
}

// addDiskLinks appends each link's edge (deduplicated: two queried resources see the
// same edge from both ends) and each neighbour not already in g.Nodes, marking it a
// stub when isStub says so. Stub amount is display-only; conservation is already settled.
// A neighbour that is the focus itself is skipped.
func addDiskLinks(g *model.Graph, links []model.GraphDiskLink, isStub func(model.GraphNode) bool) {
	seenNode := make(map[string]bool, len(g.Nodes)+1)
	seenNode[g.Focus.ID] = true
	for _, n := range g.Nodes {
		seenNode[n.ID] = true
	}
	seenEdge := make(map[string]bool, len(links))
	var extra []model.GraphNode
	var edges []model.GraphEdge
	for _, l := range links {
		e := model.GraphEdge{
			Source:  resourceID(l.SourceID),
			Target:  resourceID(l.TargetID),
			Type:    model.GraphEdgeAttachesDisk,
			LUN:     l.LUN,
			Caching: l.Caching,
		}
		if k := fmt.Sprintf("%s|%s|%d", e.Source, e.Target, e.LUN); !seenEdge[k] {
			seenEdge[k] = true
			edges = append(edges, e)
		}
		n := l.Neighbour
		if seenNode[n.ID] {
			continue
		}
		seenNode[n.ID] = true
		n.Stub = isStub(n)
		extra = append(extra, n)
	}
	sortGraphNodes(extra)
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Source != edges[j].Source {
			return edges[i].Source < edges[j].Source
		}
		if edges[i].Target != edges[j].Target {
			return edges[i].Target < edges[j].Target
		}
		return edges[i].LUN < edges[j].LUN
	})
	g.Nodes = append(g.Nodes, extra...)
	g.Edges = append(g.Edges, edges...)
}

// keepResource is the resource filter: a resource is shown when it has non-zero
// amount in the month (negative included), or is live inventory (not a cost-only stub or
// a synthetic owner).
func keepResource(amount float64, meta model.GraphMeta) bool {
	return amount != 0 || (meta.Status == "live" && meta.Type != "cost-only" && meta.Type != "synthetic")
}

// groupChildren folds resource rows under a container focus into the focus's direct
// children: subscriptions (tenant focus), resource groups (subscription focus), or the
// resources themselves. A container child's amount is Σ its rows and its ChildCount is its
// number of distinct direct children passing keepResource. Only children passing it are
// returned.
func groupChildren(focus model.GraphNode, rows []model.GraphResourceRow) []model.GraphNode {
	type container struct {
		node model.GraphNode
		kids map[string]bool
	}
	containers := make(map[string]*container)
	var order []string
	var out []model.GraphNode

	for _, r := range rows {
		if !keepResource(r.Amount, r.Meta) {
			continue
		}
		res := model.GraphNode{
			ID: resourceID(r.ResourceID), Kind: model.GraphKindResource, Name: r.Name, Amount: r.Amount,
			ParentID: focus.ID, ParentName: focus.Name, ChildCount: r.DiskCount, Meta: r.Meta,
		}
		var child model.GraphNode
		var grandchild string
		switch {
		case focus.Kind == model.GraphKindTenant && r.SubscriptionID != "":
			child = model.GraphNode{
				ID:   model.GraphRef{Kind: model.GraphKindSubscription, Key: r.SubscriptionID}.ID(),
				Kind: model.GraphKindSubscription, Name: r.SubscriptionName,
			}
			grandchild = res.ID
			if r.ResourceGroupID != "" {
				grandchild = model.GraphRef{Kind: model.GraphKindResourceGroup, Key: r.ResourceGroupID}.ID()
			}
		case focus.Kind == model.GraphKindSubscription && r.ResourceGroupID != "":
			child = model.GraphNode{
				ID:   model.GraphRef{Kind: model.GraphKindResourceGroup, Key: r.ResourceGroupID}.ID(),
				Kind: model.GraphKindResourceGroup, Name: r.ResourceGroupName,
				Meta: model.GraphMeta{Status: r.ResourceGroupStatus, Location: r.ResourceGroupLocation},
			}
			grandchild = res.ID
		default:
			out = append(out, res)
			continue
		}
		c, ok := containers[child.ID]
		if !ok {
			child.ParentID, child.ParentName = focus.ID, focus.Name
			c = &container{node: child, kids: make(map[string]bool)}
			containers[child.ID] = c
			order = append(order, child.ID)
		}
		c.node.Amount += r.Amount
		c.kids[grandchild] = true
	}
	for _, id := range order {
		c := containers[id]
		c.node.ChildCount = len(c.kids)
		if c.node.Amount != 0 || c.node.ChildCount > 0 {
			out = append(out, c.node)
		}
	}
	return out
}

// sortGraphNodes orders nodes by amount desc, then name asc, then id asc.
func sortGraphNodes(nodes []model.GraphNode) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Amount != nodes[j].Amount {
			return nodes[i].Amount > nodes[j].Amount
		}
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].ID < nodes[j].ID
	})
}

// resourceID is the wire id of a resource_id.
func resourceID(key string) string {
	return model.GraphRef{Kind: model.GraphKindResource, Key: key}.ID()
}

// refOf recovers a node's GraphRef from its "<kind>:<key>" id.
func refOf(n model.GraphNode) model.GraphRef {
	return model.GraphRef{Kind: n.Kind, Key: strings.TrimPrefix(n.ID, n.Kind+":")}
}
