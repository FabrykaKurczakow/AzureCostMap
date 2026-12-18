package neo4j

import (
	"context"
	"encoding/json"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// vmRegionsQuery returns the distinct lowercased locations of the graph's virtual
// machines. Blank locations are dropped.
const vmRegionsQuery = `
MATCH (r:AzureResource)
WHERE r.type = 'microsoft.compute/virtualmachines'
WITH DISTINCT toLower(coalesce(r.location,'')) AS region
WHERE region <> ''
RETURN region
ORDER BY region
`

// VMRegions returns the distinct lowercased VM locations. It is the ISF pass's
// region selector — the catalog is fetched for exactly the regions the estate has
// VMs in, so it follows the estate rather than a hardcoded region.
func (s *Store) VMRegions(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "vm regions")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, vmRegionsQuery, nil)
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]string, 0)
		for rows.Next(qctx) {
			out = append(out, asString(mustGet(rows.Record(), "region")))
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("vm regions: %w", err)
	}
	regions, _ := result.([]string)
	return regions, nil
}

// vmSKUNamesQuery returns each VM's resource id and its raw sku property (a JSON
// string written by the inventory upsert); VMSKUNames decodes it in Go.
const vmSKUNamesQuery = `
MATCH (r:AzureResource)
WHERE r.type = 'microsoft.compute/virtualmachines' AND r.sku IS NOT NULL
RETURN r.resource_id AS resource_id, r.sku AS sku
`

// VMSKUNames returns each VM's resource id paired with its ARM sku name (the sku JSON's
// name). The link pass matches these against the derived ISF families in Go. A VM
// whose sku name is empty or absent is dropped; a sku that is not valid JSON fails,
// naming the resource.
func (s *Store) VMSKUNames(ctx context.Context) ([]model.VMSKURef, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "vm sku names")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, vmSKUNamesQuery, nil)
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.VMSKURef, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			id := asString(mustGet(rec, "resource_id"))
			var sku struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(asString(mustGet(rec, "sku"))), &sku); err != nil {
				return nil, fmt.Errorf("decoding sku of %s: %w", id, err)
			}
			if sku.Name == "" {
				continue
			}
			out = append(out, model.VMSKURef{ResourceID: id, SKUName: sku.Name})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("vm sku names: %w", err)
	}
	refs, _ := result.([]model.VMSKURef)
	return refs, nil
}

// upsertISFFamiliesQuery MERGEs each :ISFFamily by its group and refreshes the
// ratios_json / normalized_unit in place (created_at ON CREATE).
const upsertISFFamiliesQuery = `
UNWIND $families AS row
MERGE (f:ISFFamily {group: row.group})
ON CREATE SET f.created_at = datetime()
SET f.ratios_json     = row.ratios_json,
    f.normalized_unit = row.normalized_unit,
    f.updated_at      = datetime()
`

// UpsertISFFamilies MERGEs the derived ISF families by group. An empty batch is a
// no-op guard (so a region with no eligible SKUs never touches the graph).
func (s *Store) UpsertISFFamilies(ctx context.Context, families []model.ISFFamily) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	if len(families) == 0 {
		return nil
	}
	batch := make([]map[string]any, 0, len(families))
	for _, f := range families {
		batch = append(batch, map[string]any{
			"group":           f.Group,
			"ratios_json":     f.RatiosJSON,
			"normalized_unit": f.NormalizedUnit,
		})
	}
	if err := s.runWriteBatches(ctx, upsertISFFamiliesQuery, "families", batch, nil); err != nil {
		return fmt.Errorf("upserting isf families: %w", err)
	}
	return nil
}

// linkResourcesToISFFamiliesQuery sets each VM's IN_ISF_FAMILY membership AUTHORITATIVELY
// from its row: it deletes every IN_ISF_FAMILY edge to a family that is NOT the current
// match (and ALL of them when the row's group is empty), then conditionally (re)attaches
// the single current-family edge. So a VM resized to another family loses its stale edge,
// and a VM resized out of ISF (empty group) loses all edges, so no VM is counted in two
// families. The OPTIONAL MATCH is evaluated before the FOREACH, so the just-merged edge cannot
// be re-matched and deleted. MATCH (not MERGE) on AzureResource: a row for a VM absent from
// the graph is a no-op (VMs are never created here). Idempotent: unchanged data keeps its
// edge (MERGE), only others are deleted. Only VMs present in the batch are touched (no
// global edge wipe). MERGE cannot be guarded by CASE directly, so the FOREACH-on-a-CASE-
// list idiom runs the attach body once for a non-empty group and zero times otherwise.
const linkResourcesToISFFamiliesQuery = `
UNWIND $links AS row
MATCH (r:AzureResource {resource_id: row.resource_id})
// Drop every IN_ISF_FAMILY edge to a family that is NOT the current match
// (and ALL of them when row.group = '').
OPTIONAL MATCH (r)-[rel:IN_ISF_FAMILY]->(other:ISFFamily)
WHERE row.group = '' OR other.group <> row.group
DELETE rel
// Conditionally (re)attach the single current-family edge. MERGE can't be
// guarded by CASE directly, so use the FOREACH-on-a-CASE-list idiom: the body
// runs once when row.group <> '' and zero times otherwise.
WITH r, row
FOREACH (_ IN CASE WHEN row.group <> '' THEN [1] ELSE [] END |
  MERGE (f:ISFFamily {group: row.group})
  MERGE (r)-[:IN_ISF_FAMILY]->(f)
)
`

// LinkResourcesToISFFamilies sets the IN_ISF_FAMILY membership for each VM in links
// AUTHORITATIVELY: this pass makes every VM's membership EXACTLY its current SKU match
// (one family) or NONE, removing any stale edge. Matching is done in the service
// (model.MatchSKUToFamily): a matched VM carries its group; a no-match VM carries an
// empty group, which deletes ALL of that VM's IN_ISF_FAMILY edges. An empty batch is a
// no-op. Idempotent: unchanged data keeps its edge, only stale edges are removed.
func (s *Store) LinkResourcesToISFFamilies(ctx context.Context, links []model.ISFLink) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	if len(links) == 0 {
		return nil
	}
	batch := make([]map[string]any, 0, len(links))
	for _, l := range links {
		batch = append(batch, map[string]any{
			"resource_id": l.ResourceID,
			"group":       l.Group,
		})
	}
	if err := s.runWriteBatches(ctx, linkResourcesToISFFamiliesQuery, "links", batch, nil); err != nil {
		return fmt.Errorf("linking resources to isf families: %w", err)
	}
	return nil
}
