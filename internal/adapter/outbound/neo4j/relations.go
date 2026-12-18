package neo4j

import (
	"context"
	"fmt"
	"strconv"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Relation writers. Each edge type has its own fixed upsert and sweep
// Cypher. The upsert MATCHes both endpoints, so an edge whose endpoint is not in the
// graph is dropped by the MATCH (counted as dangling by the caller, never created);
// it MERGEs the edge, stamps as_of_run and updated_at, and returns how many edges it
// wrote. The sweep deletes that type's edges from older runs and runs only when the
// upsert wrote at least one edge, so an empty or all-dangling slice never wipes the
// type. Containment and cost reads only traverse typed
// CONTAINS / INCURS patterns, so none of these edges change a cost figure.

const (
	matchResourceEnds = `
UNWIND $edges AS e
MATCH (s:AzureResource {resource_id: e.source})
MATCH (t:AzureResource {resource_id: e.target})
`
	stampAndCount = `
SET r.as_of_run = $run, r.updated_at = datetime()
RETURN count(r) AS written
`

	upsertHasNICQuery         = matchResourceEnds + `MERGE (s)-[r:HAS_NIC]->(t)` + stampAndCount
	upsertUsesPublicIPQuery   = matchResourceEnds + `MERGE (s)-[r:USES_PUBLIC_IP]->(t)` + stampAndCount
	upsertPrivateLinkToQuery  = matchResourceEnds + `MERGE (s)-[r:PRIVATE_LINK_TO]->(t)` + stampAndCount
	upsertHasNodePoolQuery    = matchResourceEnds + `MERGE (s)-[r:HAS_NODE_POOL]->(t)` + stampAndCount
	upsertInLBPoolQuery       = matchResourceEnds + `MERGE (s)-[r:IN_LB_POOL {pool: e.pool}]->(t)` + stampAndCount
	upsertDiskAttachmentQuery = matchResourceEnds + `MERGE (s)-[r:ATTACHES_DISK {lun: e.lun}]->(t)
SET r.caching = e.caching, r.source = $source` + stampAndCount
	// MANAGES_RG targets the :ResourceGroup node (keyed by id), not an :AzureResource.
	upsertManagesRGQuery = `
UNWIND $edges AS e
MATCH (s:AzureResource {resource_id: e.source})
MATCH (t:ResourceGroup {id: e.target})
MERGE (s)-[r:MANAGES_RG]->(t)` + stampAndCount

	sweepHasNICQuery        = `MATCH ()-[r:HAS_NIC]->() WHERE r.as_of_run <> $run DELETE r`
	sweepUsesPublicIPQuery  = `MATCH ()-[r:USES_PUBLIC_IP]->() WHERE r.as_of_run <> $run DELETE r`
	sweepPrivateLinkToQuery = `MATCH ()-[r:PRIVATE_LINK_TO]->() WHERE r.as_of_run <> $run DELETE r`
	sweepHasNodePoolQuery   = `MATCH ()-[r:HAS_NODE_POOL]->() WHERE r.as_of_run <> $run DELETE r`
	sweepInLBPoolQuery      = `MATCH ()-[r:IN_LB_POOL]->() WHERE r.as_of_run <> $run DELETE r`
	sweepManagesRGQuery     = `MATCH ()-[r:MANAGES_RG]->() WHERE r.as_of_run <> $run DELETE r`
	// A VM edge written before edges carried a source has none; coalesce counts it as 'vm'. Scoping the sweep to
	// its own source keeps the VM writer (step 4b) and the VMSS writer (after the cost
	// pass) from deleting each other's edges.
	sweepDiskAttachmentQuery = `MATCH ()-[r:ATTACHES_DISK]->()
WHERE coalesce(r.source,'vm') = $source AND r.as_of_run <> $run
DELETE r`
)

// UpsertDiskAttachments writes one source's ATTACHES_DISK edges (lun, caching) and
// sweeps that source's prior-run edges. The edge is keyed by lun within (source, disk);
// caching is a mutable property.
func (s *Store) UpsertDiskAttachments(ctx context.Context, source string, edges []model.DiskAttachmentEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	if source != model.DiskSourceVM && source != model.DiskSourceVMSSInstance {
		return model.EdgeWriteResult{}, fmt.Errorf("unknown disk attachment source %q", source)
	}
	var b edgeBatch
	for _, e := range edges {
		b.add(e.VMResourceID+"\x00"+e.DiskResourceID+"\x00"+strconv.Itoa(e.LUN), map[string]any{
			"source":  e.VMResourceID,
			"target":  e.DiskResourceID,
			"lun":     e.LUN,
			"caching": e.Caching,
		})
	}
	params := map[string]any{"run": run.ID, "source": source}
	return s.writeRelation(ctx, upsertDiskAttachmentQuery, sweepDiskAttachmentQuery, b.rows, params)
}

// UpsertHasNIC writes VM → NIC edges.
func (s *Store) UpsertHasNIC(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	return s.writeRelation(ctx, upsertHasNICQuery, sweepHasNICQuery, relationRows(edges), map[string]any{"run": run.ID})
}

// UpsertUsesPublicIP writes NIC → public IP edges.
func (s *Store) UpsertUsesPublicIP(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	return s.writeRelation(ctx, upsertUsesPublicIPQuery, sweepUsesPublicIPQuery, relationRows(edges), map[string]any{"run": run.ID})
}

// UpsertPrivateLinkTo writes private endpoint → target edges.
func (s *Store) UpsertPrivateLinkTo(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	return s.writeRelation(ctx, upsertPrivateLinkToQuery, sweepPrivateLinkToQuery, relationRows(edges), map[string]any{"run": run.ID})
}

// UpsertHasNodePool writes AKS cluster → VMSS edges.
func (s *Store) UpsertHasNodePool(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	return s.writeRelation(ctx, upsertHasNodePoolQuery, sweepHasNodePoolQuery, relationRows(edges), map[string]any{"run": run.ID})
}

// UpsertManagesRG writes AKS cluster → resource group edges.
func (s *Store) UpsertManagesRG(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	return s.writeRelation(ctx, upsertManagesRGQuery, sweepManagesRGQuery, relationRows(edges), map[string]any{"run": run.ID})
}

// UpsertInLBPool writes NIC/VMSS → load balancer edges, one per pool.
func (s *Store) UpsertInLBPool(ctx context.Context, edges []model.LBPoolEdge, run model.SyncRun) (model.EdgeWriteResult, error) {
	var b edgeBatch
	for _, e := range edges {
		b.add(e.SourceID+"\x00"+e.LBID+"\x00"+e.Pool, map[string]any{"source": e.SourceID, "target": e.LBID, "pool": e.Pool})
	}
	return s.writeRelation(ctx, upsertInLBPoolQuery, sweepInLBPoolQuery, b.rows, map[string]any{"run": run.ID})
}

// edgeBatch collects distinct edge rows. Identical edges are sent once, so Sent counts
// distinct edges and Written + Dangling = Sent holds against the graph count.
type edgeBatch struct {
	seen map[string]struct{}
	rows []map[string]any
}

func (b *edgeBatch) add(key string, row map[string]any) {
	if b.seen == nil {
		b.seen = make(map[string]struct{})
	}
	if _, dup := b.seen[key]; dup {
		return
	}
	b.seen[key] = struct{}{}
	b.rows = append(b.rows, row)
}

func relationRows(edges []model.RelationEdge) []map[string]any {
	var b edgeBatch
	for _, e := range edges {
		b.add(e.SourceID+"\x00"+e.TargetID, map[string]any{"source": e.SourceID, "target": e.TargetID})
	}
	return b.rows
}

// writeRelation runs a relation upsert over rows and, only when it wrote at least one
// edge, the type's supersede sweep. An empty rows slice is a no-op.
func (s *Store) writeRelation(ctx context.Context, upsert, sweep string, rows []map[string]any, params map[string]any) (model.EdgeWriteResult, error) {
	if err := ctx.Err(); err != nil {
		return model.EdgeWriteResult{}, fmt.Errorf("context cancelled: %w", err)
	}
	res := model.EdgeWriteResult{Sent: len(rows)}
	if len(rows) == 0 {
		return res, nil
	}
	written, err := s.runCountedWriteBatches(ctx, upsert, "edges", rows, params)
	if err != nil {
		return res, fmt.Errorf("upserting edges: %w", err)
	}
	res.Written = written
	if written == 0 {
		return res, nil
	}
	if err := s.runSweep(ctx, sweep, params); err != nil {
		return res, fmt.Errorf("superseding edges: %w", err)
	}
	return res, nil
}

// runSweep runs a supersede sweep in its own write session.
func (s *Store) runSweep(ctx context.Context, query string, params map[string]any) error {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "supersede edges")

	_, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, query, params)
		if rerr != nil {
			return nil, fmt.Errorf("running sweep: %w", rerr)
		}
		if _, rerr := rows.Consume(qctx); rerr != nil {
			return nil, fmt.Errorf("consuming sweep: %w", rerr)
		}
		return nil, nil
	})
	return err
}
