package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// bucketPrecedence orders the by_type buckets: a node reached from one root by
// several paths sits in the bucket of the earliest type here. manages_rg is last, so
// it is the bucket only of nodes reached through MANAGES_RG → CONTAINS alone.
var bucketPrecedence = map[string]int{
	model.GraphEdgeAttachesDisk:  0,
	model.GraphEdgeHasNIC:        1,
	model.GraphEdgeUsesPublicIP:  2,
	model.GraphEdgeInLBPool:      3,
	model.GraphEdgeHasNodePool:   4,
	model.GraphEdgePrivateLinkTo: 5,
	model.GraphEdgeManagesRG:     6,
}

// Attachments computes every root's cost with attachments for month, over the whole
// estate, and asserts K1 for every root against the adapter's independent exclusive
// total and K2 against its independent union total: a mismatch is an error. The map
// is keyed by root resource_id. On a mismatch the computed (untrusted) figures are
// returned with the error, so a caller can still tell which ids are roots; on a read
// error the map is nil. The checks hold within one minor unit of ccy, the estate's
// billing currency.
func (s *GraphService) Attachments(ctx context.Context, month string, ccy model.Currency) (map[string]model.Attachments, error) {
	in, err := s.reader.GraphAttachments(ctx, month)
	if err != nil {
		return nil, fmt.Errorf("reading attachments for %s: %w", month, err)
	}
	figs := buildAttachments(in)
	if err := checkExclusiveTotals(figs, in.Exclusive, ccy); err != nil {
		return figs, fmt.Errorf("attachments conservation failed in %s: %w", month, err)
	}
	if err := checkUnionTotal(figs, in.UnionAmount, ccy); err != nil {
		return figs, fmt.Errorf("attachments conservation failed in %s: %w", month, err)
	}
	return figs, nil
}

// RootAttachments returns the cost with attachments of resourceID for month, or nil
// when it is not a root (a non-root focus has no figure). shared_by is always the
// estate-wide count, so it is the same from any focus (K6).
func (s *GraphService) RootAttachments(ctx context.Context, month, resourceID string, ccy model.Currency) (*model.Attachments, error) {
	figs, err := s.Attachments(ctx, month, ccy)
	if err != nil {
		return nil, err
	}
	a, ok := figs[resourceID]
	if !ok {
		return nil, nil
	}
	return &a, nil
}

// checkExclusiveTotals asserts K1: for every root, with - own = Σ by_type = the
// independent exclusive total, within one minor unit of ccy. A total for an id that is
// not a root is a mismatch too, unless it is within tolerance of zero.
func checkExclusiveTotals(figs map[string]model.Attachments, exclusive map[string]float64, ccy model.Currency) error {
	tol := ccy.MinorUnit()
	for id, a := range figs {
		byType := 0.0
		for _, v := range a.ByType {
			byType += v
		}
		diff := a.WithAttachmentsAmount - a.OwnAmount
		if d := math.Abs(diff - byType); d > tol {
			return fmt.Errorf("root %s: with - own %s != Σ by_type %s (drift %.4f %s)", id, model.FormatMoney(diff, ccy), model.FormatMoney(byType, ccy), d, ccy)
		}
		if d := math.Abs(byType - exclusive[id]); d > tol {
			return fmt.Errorf("root %s: Σ by_type %s != independent exclusive total %s (drift %.4f %s)",
				id, model.FormatMoney(byType, ccy), model.FormatMoney(exclusive[id], ccy), d, ccy)
		}
	}
	for id, v := range exclusive {
		if _, ok := figs[id]; !ok && math.Abs(v) > tol {
			return fmt.Errorf("independent exclusive total %s for %s, which is not a root", model.FormatMoney(v, ccy), id)
		}
	}
	return nil
}

// checkUnionTotal asserts K2: Σ over roots of (with - own) + Σ amount of the distinct
// nodes with shared_by ≥ 2 = the independent union total, within one minor unit of
// ccy. A shared node sits in the Shared list of every root reaching it, so it is summed
// once by id.
func checkUnionTotal(figs map[string]model.Attachments, union float64, ccy model.Currency) error {
	sum := 0.0
	shared := make(map[string]float64)
	for _, a := range figs {
		sum += a.WithAttachmentsAmount - a.OwnAmount
		for _, n := range a.Shared {
			shared[n.ID] = n.Amount
		}
	}
	for _, v := range shared {
		sum += v
	}
	if d := math.Abs(sum - union); d > ccy.MinorUnit() {
		return fmt.Errorf("estate total: Σ exclusive + Σ shared %s != independent union total %s (drift %.4f %s)", model.FormatMoney(sum, ccy), model.FormatMoney(union, ccy), d, ccy)
	}
	return nil
}

// sharedByIndex returns the estate-wide shared_by of every node in any root's reach.
func sharedByIndex(figs map[string]model.Attachments) map[string]int {
	out := make(map[string]int)
	for _, a := range figs {
		for _, n := range a.Reach {
			out[n.ID] = n.SharedBy
		}
	}
	return out
}

// attachmentGraph is the relation material indexed for traversal.
type attachmentGraph struct {
	out             map[string]map[string][]model.AttachmentLink // source → type → edges
	privateLinkFrom map[string][]model.AttachmentLink            // PRIVATE_LINK_TO target → edges
	managedBy       map[string][]model.ManagedRG                 // cluster → its managed RGs
	nodes           map[string]model.AttachmentNode
}

// buildAttachments computes roots, reach, K4 removals, shared_by and the figures from
// the raw estate material.
func buildAttachments(in model.AttachmentInput) map[string]model.Attachments {
	ag := attachmentGraph{
		out:             make(map[string]map[string][]model.AttachmentLink),
		privateLinkFrom: make(map[string][]model.AttachmentLink),
		managedBy:       make(map[string][]model.ManagedRG),
		nodes:           make(map[string]model.AttachmentNode, len(in.Nodes)),
	}
	for _, n := range in.Nodes {
		ag.nodes[n.ID] = n
	}
	nodePoolTarget := make(map[string]bool)
	for _, l := range in.Links {
		if ag.out[l.Source] == nil {
			ag.out[l.Source] = make(map[string][]model.AttachmentLink)
		}
		ag.out[l.Source][l.Type] = append(ag.out[l.Source][l.Type], l)
		switch l.Type {
		case model.GraphEdgePrivateLinkTo:
			ag.privateLinkFrom[l.Target] = append(ag.privateLinkFrom[l.Target], l)
		case model.GraphEdgeHasNodePool:
			nodePoolTarget[l.Target] = true
		}
	}
	managedMember := make(map[string]bool)
	for _, m := range in.ManagedRGs {
		for _, id := range m.Members {
			managedMember[id] = true
		}
		ag.managedBy[m.ClusterID] = append(ag.managedBy[m.ClusterID], m)
	}

	isRoot := func(n model.AttachmentNode) bool {
		switch n.Type {
		case model.ARMTypeVirtualMachine, model.ARMTypeManagedCluster:
			return true
		case model.ARMTypeScaleSet:
			return !nodePoolTarget[n.ID] && !managedMember[n.ID]
		}
		return false
	}
	roots := make(map[string]model.AttachmentNode)
	for id, n := range ag.nodes {
		if isRoot(n) {
			roots[id] = n
		}
	}

	// reach[root][node] = bucket type (the highest-precedence type over its paths).
	reach := make(map[string]map[string]string, len(roots))
	edges := make(map[string][]model.AttachmentLink, len(roots))
	for id, r := range roots {
		reach[id], edges[id] = ag.rootReach(r)
	}

	// insideRoots[cluster] = the roots that sit in one of the cluster's managed RGs.
	insideRoots := make(map[string]map[string]bool)
	for cluster, rgs := range ag.managedBy {
		for _, m := range rgs {
			for _, id := range m.Members {
				if _, ok := roots[id]; ok && id != cluster {
					if insideRoots[cluster] == nil {
						insideRoots[cluster] = make(map[string]bool)
					}
					insideRoots[cluster][id] = true
				}
			}
		}
	}

	// K4: a root is in no reach; a node reached by a cluster only through MANAGES_RG →
	// CONTAINS leaves the cluster's reach when a root inside that cluster's managed RG
	// reaches it directly. A root outside the RG does not remove it: the node is then
	// reached from two roots and is shared.
	directBy := make(map[string]map[string]bool) // node → roots reaching it by a direct path
	for rootID, rs := range reach {
		for n, t := range rs {
			if _, isRootNode := roots[n]; isRootNode {
				delete(rs, n)
				continue
			}
			if t != model.GraphEdgeManagesRG {
				if directBy[n] == nil {
					directBy[n] = make(map[string]bool)
				}
				directBy[n][rootID] = true
			}
		}
	}
	sharedBy := make(map[string]int)
	for rootID, rs := range reach {
		for n, t := range rs {
			if t == model.GraphEdgeManagesRG && reachedByAny(directBy[n], insideRoots[rootID]) {
				delete(rs, n)
				continue
			}
			sharedBy[n]++
		}
	}

	figs := make(map[string]model.Attachments, len(roots))
	for rootID, rs := range reach {
		a := model.Attachments{
			RootID:    rootID,
			OwnAmount: roots[rootID].Amount,
			ByType:    map[string]float64{},
			Shared:    []model.ReachNode{},
			Reach:     make([]model.ReachNode, 0, len(rs)),
		}
		a.WithAttachmentsAmount = a.OwnAmount
		for n, t := range rs {
			rn := model.ReachNode{ID: n, Amount: ag.nodes[n].Amount, Type: t, SharedBy: sharedBy[n]}
			a.Reach = append(a.Reach, rn)
			if rn.SharedBy >= 2 {
				a.Shared = append(a.Shared, rn)
				continue
			}
			a.ByType[t] += rn.Amount
			a.WithAttachmentsAmount += rn.Amount
		}
		sort.Slice(a.Reach, func(i, j int) bool { return a.Reach[i].ID < a.Reach[j].ID })
		sort.Slice(a.Shared, func(i, j int) bool { return a.Shared[i].ID < a.Shared[j].ID })
		a.Edges, a.AsOf = reachEdges(rootID, rs, edges[rootID])
		figs[rootID] = a
	}
	return figs
}

// reachedByAny reports whether any root in by is also in set.
func reachedByAny(by, set map[string]bool) bool {
	for r := range by {
		if set[r] {
			return true
		}
	}
	return false
}

// reachEdges keeps the traversed edges whose resource endpoints are the root or in
// its final reach (an RG endpoint is always kept), deduplicated and sorted, and
// returns the oldest UpdatedAt among the kept relation edges (contains never counts).
// A kept relation edge with no UpdatedAt (zero) makes the oldest unknown: nil.
func reachEdges(rootID string, rs map[string]string, traversed []model.AttachmentLink) ([]model.AttachmentLink, *time.Time) {
	in := func(id string) bool {
		_, ok := rs[id]
		return ok || id == rootID
	}
	seen := make(map[string]bool, len(traversed))
	out := make([]model.AttachmentLink, 0, len(traversed))
	var asOf *time.Time
	unknown := false
	for _, e := range traversed {
		switch e.Type {
		case model.GraphEdgeManagesRG:
			// cluster → RG: the cluster is the root, the RG is an edge target only.
		case model.GraphEdgeContains:
			if !in(e.Target) {
				continue
			}
		default:
			if !in(e.Source) || !in(e.Target) {
				continue
			}
		}
		k := fmt.Sprintf("%s|%s|%s|%s|%d", e.Source, e.Type, e.Target, e.Pool, e.LUN)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
		switch {
		case e.Type == model.GraphEdgeContains:
		case e.UpdatedAt.IsZero():
			unknown = true
		case asOf == nil || e.UpdatedAt.Before(*asOf):
			t := e.UpdatedAt.UTC()
			asOf = &t
		}
	}
	if unknown {
		asOf = nil
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		if a.Pool != b.Pool {
			return a.Pool < b.Pool
		}
		return a.LUN < b.LUN
	})
	return out, asOf
}

// rootReach walks the fixed, directed traversal of one root (max depth 3) and returns
// each reached node with its bucket type, and every edge it traversed. MANAGES_RG →
// CONTAINS reaches only members with amount in the month (negative included).
func (ag attachmentGraph) rootReach(r model.AttachmentNode) (map[string]string, []model.AttachmentLink) {
	rs := make(map[string]string)
	var traversed []model.AttachmentLink
	add := func(n, t string) {
		if cur, ok := rs[n]; !ok || bucketPrecedence[t] < bucketPrecedence[cur] {
			rs[n] = t
		}
	}
	follow := func(src, t string) []string {
		var targets []string
		for _, e := range ag.out[src][t] {
			add(e.Target, t)
			traversed = append(traversed, e)
			targets = append(targets, e.Target)
		}
		return targets
	}
	asScaleSet := func(v string) {
		follow(v, model.GraphEdgeAttachesDisk)
		follow(v, model.GraphEdgeInLBPool)
	}
	switch r.Type {
	case model.ARMTypeVirtualMachine:
		follow(r.ID, model.GraphEdgeAttachesDisk)
		for _, nic := range follow(r.ID, model.GraphEdgeHasNIC) {
			follow(nic, model.GraphEdgeUsesPublicIP)
			follow(nic, model.GraphEdgeInLBPool)
		}
	case model.ARMTypeScaleSet:
		asScaleSet(r.ID)
	case model.ARMTypeManagedCluster:
		for _, v := range follow(r.ID, model.GraphEdgeHasNodePool) {
			asScaleSet(v)
		}
		for _, e := range ag.privateLinkFrom[r.ID] {
			add(e.Source, model.GraphEdgePrivateLinkTo)
			traversed = append(traversed, e)
		}
		for _, m := range ag.managedBy[r.ID] {
			traversed = append(traversed, model.AttachmentLink{
				Source: r.ID, Target: m.RGID, Type: model.GraphEdgeManagesRG, UpdatedAt: m.UpdatedAt,
			})
			for _, id := range m.Members {
				if ag.nodes[id].Amount != 0 {
					add(id, model.GraphEdgeManagesRG)
					traversed = append(traversed, model.AttachmentLink{Source: m.RGID, Target: id, Type: model.GraphEdgeContains})
				}
			}
		}
	}
	return rs, traversed
}
