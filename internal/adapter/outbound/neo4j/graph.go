package neo4j

import (
	"context"
	"errors"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// errGraphKind is returned when a kind is not in the query whitelist. It is raised
// before any session is opened, so an unknown kind never reaches Cypher.
var errGraphKind = errors.New("graph kind not allowed")

// Cypher expressions mapping a bound containment node (any of the four labels) to its
// wire kind and key. Fixed text, never built from input.
func graphKindExpr(v string) string {
	return fmt.Sprintf(`CASE WHEN %[1]s:Tenant THEN 'tenant' WHEN %[1]s:Subscription THEN 'subscription' `+
		`WHEN %[1]s:ResourceGroup THEN 'resource-group' ELSE 'resource' END`, v)
}

func graphKeyExpr(v string) string {
	return fmt.Sprintf(`CASE WHEN %[1]s:Tenant THEN %[1]s.tenant_id WHEN %[1]s:Subscription THEN %[1]s.subscription_id `+
		`WHEN %[1]s:ResourceGroup THEN %[1]s.id ELSE %[1]s.resource_id END`, v)
}

// graphMonthAmount sums the month's amortized-view amount of the bound resource r, with the
// same reservationLumpExclusion as costRollupQuery, so every graph figure ties to the
// cost tree. carry lists the other variables kept through the aggregation.
func graphMonthAmount(v, carry string) string {
	return fmt.Sprintf(`
OPTIONAL MATCH (%[1]s)-[:INCURS]->(c:CostLine {billing_period: $bp})
WHERE %[3]s
WITH %[1]s%[2]s, sum(c.amount) AS amount`, v, carry, reservationLumpExclusion)
}

// graphResourceColumns returns the display columns of a bound node variable (any
// containment label; the resource-only columns read empty / 0 on containers).
func graphResourceColumns(v string) string {
	return fmt.Sprintf(`
       coalesce(%[1]s.name, %[2]s)  AS name,
       size(COLLECT { MATCH (%[1]s)-[x:ATTACHES_DISK]-(d:AzureResource) WHERE coalesce(x.source, 'vm') = 'vm'
                      RETURN DISTINCT d.resource_id }) AS disk_count,
       coalesce(%[1]s.type, '')         AS type,
       coalesce(%[1]s.status, '')       AS status,
       coalesce(%[1]s.location, '')     AS location,
       coalesce(%[1]s.arm_sku_name, '') AS arm_sku,
       coalesce(%[1]s.sku, '')          AS sku_json`, v, graphKeyExpr(v))
}

// graphReachHeads binds every resource under a container focus (key = $key) as r:
// the tenant through 1..3 CONTAINS hops, a subscription through 1..2, an RG through 1.
// This map is the container-kind whitelist.
var graphReachHeads = map[string]string{
	model.GraphKindTenant:        `MATCH (:Tenant {tenant_id: $key})-[:CONTAINS*1..3]->(r:AzureResource)`,
	model.GraphKindSubscription:  `MATCH (:Subscription {subscription_id: $key})-[:CONTAINS*1..2]->(r:AzureResource)`,
	model.GraphKindResourceGroup: `MATCH (:ResourceGroup {id: $key})-[:CONTAINS]->(r:AzureResource)`,
}

// graphFocusHeads binds the focus node as n, one fixed query per kind; the key is
// always the bound $key. A tenant with an empty key matches every :Tenant (the caller
// requires exactly one). This map is the full kind whitelist.
var graphFocusHeads = map[string]string{
	model.GraphKindTenant:        `MATCH (n:Tenant) WHERE $key = '' OR n.tenant_id = $key`,
	model.GraphKindSubscription:  `MATCH (n:Subscription {subscription_id: $key})`,
	model.GraphKindResourceGroup: `MATCH (n:ResourceGroup {id: $key})`,
	model.GraphKindResource:      `MATCH (n:AzureResource {resource_id: $key})`,
}

// graphContainerRowsTail keeps each resource once, sums its month amount, applies the
// resource filter (non-zero month amount, or live inventory that is not a cost-only stub
// or synthetic owner; the same predicate the service re-applies; here it only trims the
// rows sent over the wire) and adds the RG and subscription it sits in.
var graphContainerRowsTail = `
WITH DISTINCT r` + graphMonthAmount("r", "") + `
WHERE amount <> 0 OR (coalesce(r.status, '') = 'live' AND NOT coalesce(r.type, '') IN ['cost-only', 'synthetic'])
OPTIONAL MATCH (rg:ResourceGroup)-[:CONTAINS]->(r)
OPTIONAL MATCH (s:Subscription)-[:CONTAINS*1..2]->(r)
RETURN r.resource_id AS resource_id, amount,` + graphResourceColumns("r") + `,
       coalesce(s.subscription_id, '')            AS sub_id,
       coalesce(s.name, s.subscription_id, '')    AS sub_name,
       coalesce(rg.id, '')                        AS rg_id,
       coalesce(rg.name, rg.id, '')               AS rg_name,
       coalesce(rg.status, '')                    AS rg_status,
       coalesce(rg.location, '')                  AS rg_location
`

// graphFocusTotalTail is the independent conservation reference (the shown children
// plus the rest must add up to the focus's amount): it sums the
// cost lines of every resource under the focus directly, without the row query's
// filter or grouping.
var graphFocusTotalTail = fmt.Sprintf(`
WITH DISTINCT r
MATCH (r)-[:INCURS]->(c:CostLine {billing_period: $bp})
WHERE %s
RETURN sum(c.amount) AS total
`, reservationLumpExclusion)

// graphFocusTail reads the focus node: its month amount and disk count (meaningful for a
// resource), display columns, and its ancestors root → parent from the containment
// path from the tenant.
var graphFocusTail = `
OPTIONAL MATCH path = (:Tenant)-[:CONTAINS*1..3]->(n)
WITH n, head(collect(path)) AS path` + graphMonthAmount("n", ", path") + `
RETURN ` + graphKeyExpr("n") + ` AS key, amount,` + graphResourceColumns("n") + `,
       [x IN coalesce(nodes(path)[0..-1], []) | {kind: ` + graphKindExpr("x") + `, key: ` + graphKeyExpr("x") + `,
         name: coalesce(x.name, ` + graphKeyExpr("x") + `)}] AS ancestors
`

// graphParentColumns returns the kind, key and name of the optional direct parent p.
var graphParentColumns = `
       CASE WHEN p IS NULL THEN '' ELSE ` + graphKindExpr("p") + ` END AS parent_kind,
       CASE WHEN p IS NULL THEN '' ELSE ` + graphKeyExpr("p") + ` END AS parent_key,
       CASE WHEN p IS NULL THEN '' ELSE coalesce(p.name, ` + graphKeyExpr("p") + `) END AS parent_name`

// graphDiskLinksQuery returns every VM-source ATTACHES_DISK edge of the given
// resources in both directions, with the neighbour b at the other end, its month amount
// and direct parent. VMSS-instance edges are left out: a VMSS has one edge per
// instance disk, and they reach the wire only through a root focus's capped reach.
var graphDiskLinksQuery = `
UNWIND $ids AS id
MATCH (a:AzureResource {resource_id: id})-[e:ATTACHES_DISK]-(b:AzureResource)
WHERE coalesce(e.source, 'vm') = 'vm'
WITH e, b` + graphMonthAmount("b", ", e") + `
OPTIONAL MATCH (p)-[:CONTAINS]->(b)
RETURN startNode(e).resource_id AS source, endNode(e).resource_id AS target,
       e.lun AS lun, coalesce(e.caching, '') AS caching,
       b.resource_id AS resource_id, amount,` + graphResourceColumns("b") + `,` + graphParentColumns + `
`

// monthSyncedQuery is BillingPeriods narrowed to one month: the same "linked through
// INCURS" semantics, bounded by LIMIT 1 and seeded from the cost_line_billing_period
// index instead of scanning every month's cost lines.
const monthSyncedQuery = `
MATCH (:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp})
RETURN 1 AS hit
LIMIT 1
`

// collect runs one read query and returns all its records.
func (s *Store) collect(ctx context.Context, op, query string, params map[string]any) ([]*neo4jdriver.Record, error) {
	out, err := s.collectAll(ctx, op, params, query)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// collectAll runs the queries, with the same params, in ONE read transaction and
// returns each query's records in order. Collecting inside the transaction function
// keeps a driver retry from duplicating rows. Neo4j isolation is read-committed, so
// one transaction narrows the window between the reads but is not a snapshot.
func (s *Store) collectAll(ctx context.Context, op string, params map[string]any, queries ...string) ([][]*neo4jdriver.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database, AccessMode: neo4jdriver.AccessModeRead})
	defer closeSession(qctx, session, op)

	out, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		all := make([][]*neo4jdriver.Record, 0, len(queries))
		for _, q := range queries {
			records, err := tx.Run(qctx, q, params)
			if err != nil {
				return nil, fmt.Errorf("running %s: %w", op, err)
			}
			recs, err := records.Collect(qctx)
			if err != nil {
				return nil, fmt.Errorf("collecting %s: %w", op, err)
			}
			all = append(all, recs)
		}
		return all, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	all, _ := out.([][]*neo4jdriver.Record)
	return all, nil
}

// MonthSynced reports whether month has any resource-linked (INCURS) cost line.
func (s *Store) MonthSynced(ctx context.Context, month string) (bool, error) {
	recs, err := s.collect(ctx, "month synced", monthSyncedQuery, map[string]any{"bp": month})
	if err != nil {
		return false, err
	}
	return len(recs) > 0, nil
}

// recordGetter returns a lookup over rec that yields nil for a missing key.
func recordGetter(rec *neo4jdriver.Record) func(string) any {
	return func(k string) any {
		v, _ := rec.Get(k)
		return v
	}
}

// graphMeta reads the display metadata columns of graphResourceColumns for a resource
// node, classifying it with model.ClassifyUntracked. Every resource read
// (focus, container rows, disk links, attachment reach) builds its meta here.
func (s *Store) graphMeta(get func(string) any, resourceID string) model.GraphMeta {
	typ, status := asString(get("type")), asString(get("status"))
	return model.GraphMeta{
		Type:      typ,
		SKU:       resolveSKU(s.logger, resourceID, asString(get("arm_sku")), asString(get("sku_json"))),
		Status:    status,
		Location:  asString(get("location")),
		Untracked: model.ClassifyUntracked(resourceID, typ, status),
	}
}

// graphParentID reads the wire id of the graphParentColumns parent ("" when none).
func graphParentID(get func(string) any) string {
	kind := asString(get("parent_kind"))
	if kind == "" {
		return ""
	}
	return model.GraphRef{Kind: kind, Key: asString(get("parent_key"))}.ID()
}

// graphParentName reads the display name of the graphParentColumns parent.
func graphParentName(get func(string) any) string {
	return graphName(asString(get("parent_kind")), asString(get("parent_name")))
}

// graphName is the display name of a node of kind: the tenant takes the cost tree's
// root name, so /api/graph and /api/tree agree; the :Tenant node's stored name is the
// management group id. Every other kind keeps its stored name.
func graphName(kind, name string) string {
	if kind == model.GraphKindTenant {
		return model.TenantName
	}
	return name
}

// GraphFocus looks up the focus node of ref for month. found is false when no node
// has the key; more than one match (only possible for the keyless tenant) is an error.
func (s *Store) GraphFocus(ctx context.Context, month string, ref model.GraphRef) (model.GraphFocusRow, bool, error) {
	head, ok := graphFocusHeads[ref.Kind]
	if !ok {
		return model.GraphFocusRow{}, false, fmt.Errorf("%w: %q", errGraphKind, ref.Kind)
	}
	recs, err := s.collect(ctx, "graph focus", head+graphFocusTail, map[string]any{"key": ref.Key, "bp": month})
	if err != nil {
		return model.GraphFocusRow{}, false, err
	}
	switch len(recs) {
	case 0:
		return model.GraphFocusRow{}, false, nil
	case 1:
	default:
		return model.GraphFocusRow{}, false, fmt.Errorf("graph focus %s matched %d nodes, want 1", ref.ID(), len(recs))
	}
	get := recordGetter(recs[0])
	key := asString(get("key"))
	node := model.GraphNode{
		ID:   model.GraphRef{Kind: ref.Kind, Key: key}.ID(),
		Kind: ref.Kind,
		Name: graphName(ref.Kind, asString(get("name"))),
	}
	if ref.Kind == model.GraphKindResource {
		node.Amount = asFloat(get("amount"))
		node.ChildCount = int(asInt64(get("disk_count")))
		node.Meta = s.graphMeta(get, key)
	} else {
		node.Meta = model.GraphMeta{Status: asString(get("status")), Location: asString(get("location"))}
	}

	row := model.GraphFocusRow{Node: node, Ancestors: []model.GraphNode{}}
	items, _ := get("ancestors").([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		kind := asString(m["kind"])
		row.Ancestors = append(row.Ancestors, model.GraphNode{
			ID:   model.GraphRef{Kind: kind, Key: asString(m["key"])}.ID(),
			Kind: kind,
			Name: graphName(kind, asString(m["name"])),
		})
	}
	if n := len(row.Ancestors); n > 0 {
		row.Node.ParentID, row.Node.ParentName = row.Ancestors[n-1].ID, row.Ancestors[n-1].Name
	}
	return row, true, nil
}

// GraphContainer returns one row per resource passing the resource filter under a
// container focus and
// the focus's month amount from its own aggregate query (the conservation reference).
// Both reads run in one read transaction so a sync committing between two separate
// transactions cannot skew one against the other.
func (s *Store) GraphContainer(ctx context.Context, month string, ref model.GraphRef) ([]model.GraphResourceRow, float64, error) {
	head, ok := graphReachHeads[ref.Kind]
	if !ok {
		return nil, 0, fmt.Errorf("%w: %q is not a container", errGraphKind, ref.Kind)
	}
	out, err := s.collectAll(ctx, "graph container", map[string]any{"key": ref.Key, "bp": month},
		head+graphContainerRowsTail, head+graphFocusTotalTail)
	if err != nil {
		return nil, 0, err
	}
	recs, totals := out[0], out[1]
	if len(totals) != 1 {
		return nil, 0, fmt.Errorf("graph focus total %s returned %d rows, want 1", ref.ID(), len(totals))
	}
	total := asFloat(recordGetter(totals[0])("total"))

	rows := make([]model.GraphResourceRow, 0, len(recs))
	for _, rec := range recs {
		get := recordGetter(rec)
		id := asString(get("resource_id"))
		rows = append(rows, model.GraphResourceRow{
			ResourceID:            id,
			Name:                  asString(get("name")),
			Amount:                asFloat(get("amount")),
			DiskCount:             int(asInt64(get("disk_count"))),
			Meta:                  s.graphMeta(get, id),
			SubscriptionID:        asString(get("sub_id")),
			SubscriptionName:      asString(get("sub_name")),
			ResourceGroupID:       asString(get("rg_id")),
			ResourceGroupName:     asString(get("rg_name")),
			ResourceGroupStatus:   asString(get("rg_status")),
			ResourceGroupLocation: asString(get("rg_location")),
		})
	}
	return rows, total, nil
}

// GraphDiskLinks returns the ATTACHES_DISK edges of resourceIDs (both directions),
// each with the neighbour at the other end.
func (s *Store) GraphDiskLinks(ctx context.Context, month string, resourceIDs []string) ([]model.GraphDiskLink, error) {
	if len(resourceIDs) == 0 {
		return nil, nil
	}
	recs, err := s.collect(ctx, "graph disk links", graphDiskLinksQuery, map[string]any{"ids": resourceIDs, "bp": month})
	if err != nil {
		return nil, err
	}
	links := make([]model.GraphDiskLink, 0, len(recs))
	for _, rec := range recs {
		get := recordGetter(rec)
		id := asString(get("resource_id"))
		parent := graphParentID(get)
		links = append(links, model.GraphDiskLink{
			SourceID: asString(get("source")),
			TargetID: asString(get("target")),
			LUN:      int(asInt64(get("lun"))),
			Caching:  asString(get("caching")),
			Neighbour: model.GraphNode{
				ID:         model.GraphRef{Kind: model.GraphKindResource, Key: id}.ID(),
				Kind:       model.GraphKindResource,
				Name:       asString(get("name")),
				Amount:     asFloat(get("amount")),
				ParentID:   parent,
				ParentName: graphParentName(get),
				ChildCount: int(asInt64(get("disk_count"))),
				Meta:       s.graphMeta(get, id),
			},
		})
	}
	return links, nil
}
