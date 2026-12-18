package neo4j

import (
	"context"
	"fmt"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// attachmentRelTypes maps each relation edge type read for cost with attachments to
// its wire name. MANAGES_RG is read separately (its target is a :ResourceGroup).
var attachmentRelTypes = map[string]string{
	"ATTACHES_DISK":   model.GraphEdgeAttachesDisk,
	"HAS_NIC":         model.GraphEdgeHasNIC,
	"USES_PUBLIC_IP":  model.GraphEdgeUsesPublicIP,
	"IN_LB_POOL":      model.GraphEdgeInLBPool,
	"HAS_NODE_POOL":   model.GraphEdgeHasNodePool,
	"PRIVATE_LINK_TO": model.GraphEdgePrivateLinkTo,
}

// attachmentNodesQuery returns every resource the attachment computation may touch:
// a root candidate by type, an endpoint of a relation edge, or a member of an RG
// targeted by MANAGES_RG; each with its type and month amount.
var attachmentNodesQuery = `
MATCH (n:AzureResource)
WHERE n.type IN $rootTypes
   OR EXISTS { (n)-[:ATTACHES_DISK|HAS_NIC|USES_PUBLIC_IP|IN_LB_POOL|HAS_NODE_POOL|PRIVATE_LINK_TO]-(:AzureResource) }
   OR EXISTS { (:AzureResource)-[:MANAGES_RG]->(:ResourceGroup)-[:CONTAINS]->(n) }` + graphMonthAmount("n", "") + `
RETURN n.resource_id AS id, coalesce(n.type, '') AS type, amount
`

// attachmentLinksQuery returns every relation edge between resources, one row per
// edge (an NIC in two pools of one LB has two IN_LB_POOL rows), with its wire props
// and write time.
const attachmentLinksQuery = `
MATCH (a:AzureResource)-[e:ATTACHES_DISK|HAS_NIC|USES_PUBLIC_IP|IN_LB_POOL|HAS_NODE_POOL|PRIVATE_LINK_TO]->(b:AzureResource)
RETURN a.resource_id AS source, b.resource_id AS target, type(e) AS type,
       coalesce(e.pool, '') AS pool, coalesce(e.lun, 0) AS lun, coalesce(e.caching, '') AS caching,
       e.updated_at AS updated_at
`

// attachmentManagedRGsQuery returns each MANAGES_RG edge with the resources its RG
// CONTAINS and the edge's write time.
const attachmentManagedRGsQuery = `
MATCH (a:AzureResource)-[m:MANAGES_RG]->(g:ResourceGroup)
RETURN a.resource_id AS cluster, g.id AS rg, [(g)-[:CONTAINS]->(n:AzureResource) | n.resource_id] AS members,
       m.updated_at AS updated_at
`

// attachmentReachPairs is the shared head of the two independent references. It
// computes roots, the per-type reach and the K4 removals itself, in Cypher: a node
// reached by a cluster only through MANAGES_RG → CONTAINS leaves that cluster's reach
// when a root inside the cluster's managed RG reaches it directly (inside). It ends
// with one row per reached node n and the distinct roots rs whose reach holds it. The
// MANAGES_RG reach is not filtered to nodes with amount here: a 0 node adds nothing to
// any total and changes no other node's shared_by.
const attachmentReachPairs = `
MATCH (r:AzureResource)
WHERE r.type IN [$vm, $aks]
   OR (r.type = $vmss
       AND NOT EXISTS { (:AzureResource)-[:HAS_NODE_POOL]->(r) }
       AND NOT EXISTS { (:AzureResource)-[:MANAGES_RG]->(:ResourceGroup)-[:CONTAINS]->(r) })
WITH collect(r) AS roots
UNWIND roots AS r
WITH roots, r,
     COLLECT { MATCH (r)-[:MANAGES_RG]->(:ResourceGroup)-[:CONTAINS]->(x:AzureResource)
               WHERE x IN roots AND x <> r RETURN x } AS inside
CALL (r) {
  MATCH (r)-[:ATTACHES_DISK]->(n:AzureResource) WHERE r.type IN [$vm, $vmss] RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:HAS_NIC]->(n:AzureResource) WHERE r.type = $vm RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:HAS_NIC]->(:AzureResource)-[:USES_PUBLIC_IP|IN_LB_POOL]->(n:AzureResource) WHERE r.type = $vm
  RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:IN_LB_POOL]->(n:AzureResource) WHERE r.type = $vmss RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:HAS_NODE_POOL]->(n:AzureResource) WHERE r.type = $aks RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:HAS_NODE_POOL]->(:AzureResource)-[:ATTACHES_DISK|IN_LB_POOL]->(n:AzureResource) WHERE r.type = $aks
  RETURN n, false AS viaRG
  UNION
  MATCH (r)<-[:PRIVATE_LINK_TO]-(n:AzureResource) WHERE r.type = $aks RETURN n, false AS viaRG
  UNION
  MATCH (r)-[:MANAGES_RG]->(:ResourceGroup)-[:CONTAINS]->(n:AzureResource) WHERE r.type = $aks RETURN n, true AS viaRG
}
WITH roots, r, inside, n, collect(viaRG) AS via
WHERE NOT n IN roots
WITH collect({r: r, n: n, rgOnly: all(x IN via WHERE x), inside: inside}) AS pairs
WITH pairs, [p IN pairs WHERE NOT p.rgOnly | p] AS direct
UNWIND pairs AS p
WITH p, direct
WHERE NOT p.rgOnly OR NONE(d IN direct WHERE d.n = p.n AND d.r IN p.inside)
WITH p.n AS n, collect(DISTINCT p.r) AS rs`

// attachmentExclusiveQuery is the independent K1 reference: each root's exclusive
// total (Σ month amount of its reach nodes reached by no other root). Roots with no
// exclusive node return no row.
var attachmentExclusiveQuery = attachmentReachPairs + `
WHERE size(rs) = 1` + graphMonthAmount("n", ", rs") + `
RETURN rs[0].resource_id AS root_id, sum(amount) AS exclusive
`

// attachmentUnionQuery is the independent K2 reference: Σ month amount over the union of
// every root's reach, each node once.
var attachmentUnionQuery = attachmentReachPairs + `
WITH DISTINCT n` + graphMonthAmount("n", "") + `
RETURN sum(amount) AS union_total
`

// graphNodesQuery returns the display columns, month amount and direct parent of the
// given resources.
var graphNodesQuery = `
UNWIND $ids AS id
MATCH (b:AzureResource {resource_id: id})` + graphMonthAmount("b", "") + `
OPTIONAL MATCH (p)-[:CONTAINS]->(b)
RETURN b.resource_id AS key, amount,` + graphResourceColumns("b") + `,` + graphParentColumns + `
`

// graphRGNodesQuery returns the given resource groups with their direct parent.
var graphRGNodesQuery = `
UNWIND $rgs AS id
MATCH (b:ResourceGroup {id: id})
OPTIONAL MATCH (p)-[:CONTAINS]->(b)
RETURN b.id AS key, coalesce(b.name, b.id) AS name, coalesce(b.status, '') AS status,
       coalesce(b.location, '') AS location,` + graphParentColumns + `
`

// GraphAttachments reads the estate-wide material of cost with attachments for month
// and the two independent aggregates (exclusive total per root, union total), all in
// one read transaction.
func (s *Store) GraphAttachments(ctx context.Context, month string) (model.AttachmentInput, error) {
	params := map[string]any{
		"bp":        month,
		"vm":        model.ARMTypeVirtualMachine,
		"vmss":      model.ARMTypeScaleSet,
		"aks":       model.ARMTypeManagedCluster,
		"rootTypes": []string{model.ARMTypeVirtualMachine, model.ARMTypeScaleSet, model.ARMTypeManagedCluster},
	}
	out, err := s.collectAll(ctx, "graph attachments", params,
		attachmentNodesQuery, attachmentLinksQuery, attachmentManagedRGsQuery, attachmentExclusiveQuery, attachmentUnionQuery)
	if err != nil {
		return model.AttachmentInput{}, err
	}
	nodeRecs, linkRecs, rgRecs, exclRecs, unionRecs := out[0], out[1], out[2], out[3], out[4]
	if len(unionRecs) != 1 {
		return model.AttachmentInput{}, fmt.Errorf("graph attachments: union total returned %d rows, want 1", len(unionRecs))
	}

	in := model.AttachmentInput{
		Nodes:       make([]model.AttachmentNode, 0, len(nodeRecs)),
		Links:       make([]model.AttachmentLink, 0, len(linkRecs)),
		ManagedRGs:  make([]model.ManagedRG, 0, len(rgRecs)),
		Exclusive:   make(map[string]float64, len(exclRecs)),
		UnionAmount: asFloat(recordGetter(unionRecs[0])("union_total")),
	}
	for _, rec := range nodeRecs {
		get := recordGetter(rec)
		in.Nodes = append(in.Nodes, model.AttachmentNode{
			ID: asString(get("id")), Type: asString(get("type")), Amount: asFloat(get("amount")),
		})
	}
	for _, rec := range linkRecs {
		get := recordGetter(rec)
		t, ok := attachmentRelTypes[asString(get("type"))]
		if !ok {
			return model.AttachmentInput{}, fmt.Errorf("graph attachments: unexpected relation type %q", asString(get("type")))
		}
		l := model.AttachmentLink{
			Source: asString(get("source")), Target: asString(get("target")), Type: t,
			Pool: asString(get("pool")), LUN: int(asInt64(get("lun"))), Caching: asString(get("caching")),
		}
		if l.UpdatedAt, err = edgeTime(get("updated_at"), l.Type, l.Source, l.Target); err != nil {
			return model.AttachmentInput{}, err
		}
		in.Links = append(in.Links, l)
	}
	for _, rec := range rgRecs {
		get := recordGetter(rec)
		m := model.ManagedRG{
			ClusterID: asString(get("cluster")), RGID: asString(get("rg")), Members: asStringSlice(get("members")),
		}
		if m.UpdatedAt, err = edgeTime(get("updated_at"), model.GraphEdgeManagesRG, m.ClusterID, m.RGID); err != nil {
			return model.AttachmentInput{}, err
		}
		in.ManagedRGs = append(in.ManagedRGs, m)
	}
	for _, rec := range exclRecs {
		get := recordGetter(rec)
		in.Exclusive[asString(get("root_id"))] = asFloat(get("exclusive"))
	}
	return in, nil
}

// edgeTime reads a relation edge's updated_at. A missing value is the zero time: the
// service then gives the root a nil as_of (display-only, never an error). A value of
// another type is an error.
func edgeTime(v any, typ, source, target string) (time.Time, error) {
	if v == nil {
		return time.Time{}, nil
	}
	t, ok := v.(time.Time)
	if !ok {
		return time.Time{}, fmt.Errorf("graph attachments: %s edge %s → %s has updated_at %T, want a datetime", typ, source, target, v)
	}
	return t.UTC(), nil
}

// GraphNodes returns the display nodes of the given resources and resource groups,
// in one read transaction. Ids that match nothing are absent.
func (s *Store) GraphNodes(ctx context.Context, month string, resourceIDs, resourceGroupIDs []string) ([]model.GraphNode, error) {
	if len(resourceIDs) == 0 && len(resourceGroupIDs) == 0 {
		return nil, nil
	}
	params := map[string]any{"bp": month, "ids": resourceIDs, "rgs": resourceGroupIDs}
	if resourceIDs == nil {
		params["ids"] = []string{}
	}
	if resourceGroupIDs == nil {
		params["rgs"] = []string{}
	}
	out, err := s.collectAll(ctx, "graph nodes", params, graphNodesQuery, graphRGNodesQuery)
	if err != nil {
		return nil, err
	}
	nodes := make([]model.GraphNode, 0, len(out[0])+len(out[1]))
	for _, rec := range out[0] {
		get := recordGetter(rec)
		key := asString(get("key"))
		nodes = append(nodes, model.GraphNode{
			ID:         model.GraphRef{Kind: model.GraphKindResource, Key: key}.ID(),
			Kind:       model.GraphKindResource,
			Name:       asString(get("name")),
			Amount:     asFloat(get("amount")),
			ParentID:   graphParentID(get),
			ParentName: graphParentName(get),
			ChildCount: int(asInt64(get("disk_count"))),
			Meta:       s.graphMeta(get, key),
		})
	}
	for _, rec := range out[1] {
		get := recordGetter(rec)
		nodes = append(nodes, model.GraphNode{
			ID:         model.GraphRef{Kind: model.GraphKindResourceGroup, Key: asString(get("key"))}.ID(),
			Kind:       model.GraphKindResourceGroup,
			Name:       asString(get("name")),
			ParentID:   graphParentID(get),
			ParentName: graphParentName(get),
			Meta:       model.GraphMeta{Status: asString(get("status")), Location: asString(get("location"))},
		})
	}
	return nodes, nil
}
