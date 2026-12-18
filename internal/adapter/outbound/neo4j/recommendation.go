package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// upsertRecommendationsQuery MERGEs each :Recommendation by its content-addressed
// key and stamps it as the current run's finding. ON CREATE seeds created_at; the
// unconditional SET marks the node status=row.status and as_of_run=$run on every
// upsert, so a previously-stale finding that reappears flips straight back to its
// emitted status (the MERGE lands on the same node because as_of_run is not part of
// the key). Status comes from the row: real findings default to 'open' (the batch
// substitutes 'open' for an empty Status), while the under-reserved evaluated-empty
// marker carries its own StatusEvaluatedEmpty. The node also records as_of_ts — the
// run's wall-clock timestamp — so the serve endpoint can compute a finding's age
// from when the run that wrote it ran.
//
// prev is the status before this SET (null on a node the MERGE just created),
// returned per row so the caller can classify new / reopened. stale_at is cleared on
// every upsert: a written finding is never stale, and this also heals nodes reopened
// by an older writer that kept their old stale_at.
const upsertRecommendationsQuery = `
UNWIND $recs AS row
MERGE (r:Recommendation {key: row.key})
ON CREATE SET r.created_at = datetime()
WITH r, row, r.status AS prev
SET r.kind               = row.kind,
    r.target_resource_id = row.target_resource_id,
    r.savings_amount        = row.savings_amount,
    r.currency           = row.currency,
    r.source             = row.source,
    r.lookback           = row.lookback,
    r.detail_json        = row.detail_json,
    r.aks_cluster        = row.aks_cluster,
    r.kept_by_tag        = row.kept_by_tag,
    r.status             = row.status,
    r.as_of_run          = $run,
    r.as_of_ts           = $as_of_ts,
    r.updated_at         = datetime(),
    r.stale_at           = null
RETURN row.key AS key, prev, row.status AS status, row.savings_amount AS savings_amount, row.currency AS currency,
       row.kind AS kind, row.target_resource_id AS target_resource_id, row.aks_cluster AS aks_cluster,
       row.kept_by_tag AS kept_by_tag
`

// staleSweepRecommendationsQuery flips every :Recommendation of a swept kind that was
// open but not re-emitted in the current run to status='stale', stamping stale_at
// (mirroring the inventory archived_at). Nodes are retained as history, never deleted;
// a finding that reappears in a later run flips back to open via the upsert. When
// $unmapped is true (every check evaluated, model.SweepsUnmapped), kinds no check emits
// ($mapped excludes them) are swept too, so retired kinds do not stay open forever.
// It returns the staled findings (the resolved set) with the saving they
// last stored.
const staleSweepRecommendationsQuery = `
MATCH (r:Recommendation)
WHERE (r.kind IN $kinds OR ($unmapped AND NOT r.kind IN $mapped))
  AND r.as_of_run <> $run AND r.status = 'open'
SET r.status = 'stale', r.stale_at = $ts
RETURN collect({key: r.key, savings_amount: r.savings_amount, currency: r.currency, kind: r.kind,
       target_resource_id: r.target_resource_id, aks_cluster: r.aks_cluster,
       kept_by_tag: coalesce(r.kept_by_tag, false)}) AS resolved
`

// UpsertRecommendations MERGEs the run's findings then supersedes the prior run's
// open-but-vanished findings of sweepKinds to stale (port.GraphStore contract). A mapped
// kind outside sweepKinds is never swept, so a check that failed or did not run cannot
// resolve its findings; kinds no check emits are swept only when sweepKinds holds every
// mapped kind. An empty recs with non-empty sweepKinds still sweeps (an evaluated check
// with no findings). The sweep runs only after a successful upsert.
//
// It returns the change set: a row written open over no node is new, over
// a stale node reopened; anything else (open over open, an evaluated-empty marker, open
// over an evaluated-empty node) is no change. Swept findings are resolved.
func (s *Store) UpsertRecommendations(ctx context.Context, recs []model.Recommendation, run model.SyncRun, sweepKinds []string) (model.ChangeSet, error) {
	changes := model.ChangeSet{New: []model.FindingChange{}, Reopened: []model.FindingChange{}, Resolved: []model.FindingChange{}}
	if err := ctx.Err(); err != nil {
		return changes, fmt.Errorf("context cancelled: %w", err)
	}

	if len(recs) > 0 {
		rows, err := s.runCollectBatches(ctx, upsertRecommendationsQuery, "recs",
			recommendationBatch(recs), map[string]any{"run": run.ID, "as_of_ts": run.Timestamp})
		if err != nil {
			return changes, fmt.Errorf("upserting recommendations: %w", err)
		}
		// A key repeated in one batch: the class comes from its first open row (later
		// rows see the status the first one wrote), the values from its last open row
		// (what the node keeps).
		type classified struct {
			prev   any
			change model.FindingChange
		}
		byKey := make(map[string]*classified, len(rows))
		order := make([]string, 0, len(rows))
		for _, row := range rows {
			if asString(mustGet(row, "status")) != model.StatusOpen {
				continue
			}
			key := asString(mustGet(row, "key"))
			c := model.FindingChange{
				Key: key, Kind: asString(mustGet(row, "kind")), Savings: asFloat(mustGet(row, "savings_amount")), Currency: asString(mustGet(row, "currency")),
				Kept: keptChange(mustGet(row, "kind"), mustGet(row, "target_resource_id"), mustGet(row, "aks_cluster"), mustGet(row, "kept_by_tag")),
			}
			if e, ok := byKey[key]; ok {
				e.change = c
				continue
			}
			byKey[key] = &classified{prev: mustGet(row, "prev"), change: c}
			order = append(order, key)
		}
		for _, key := range order {
			e := byKey[key]
			switch {
			case e.prev == nil:
				changes.New = append(changes.New, e.change)
			case asString(e.prev) == model.StatusStale:
				changes.Reopened = append(changes.Reopened, e.change)
			}
		}
	}

	if len(sweepKinds) == 0 {
		return changes, nil
	}
	resolved, err := s.staleSweepRecommendations(ctx, run, sweepKinds)
	if err != nil {
		return changes, fmt.Errorf("sweeping stale recommendations: %w", err)
	}
	changes.Resolved = resolved
	return changes, nil
}

// keptChange is model.KeptDeleteType over a returned row's kind, target, aks_cluster and
// kept_by_tag.
func keptChange(kind, target, aksCluster, keptByTag any) bool {
	return model.KeptDeleteType(model.Recommendation{
		Kind: asString(kind), TargetResourceID: asString(target), AKSCluster: asString(aksCluster), KeptByTag: asBool(keptByTag),
	})
}

// recommendationBatch renders :Recommendation nodes as the UNWIND parameter rows
// expected by upsertRecommendationsQuery.
func recommendationBatch(recs []model.Recommendation) []map[string]any {
	batch := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		// Real-finding producers leave Status empty and let the writer own the
		// lifecycle, so default to 'open'; the under-reserved evaluated-empty marker
		// carries its own status, which is preserved.
		status := r.Status
		if status == "" {
			status = model.StatusOpen
		}
		batch = append(batch, map[string]any{
			"key":                r.Key,
			"kind":               r.Kind,
			"target_resource_id": r.TargetResourceID,
			"savings_amount":     r.Savings,
			"currency":           r.Currency,
			"source":             r.Source,
			"lookback":           r.Lookback,
			"detail_json":        r.DetailJSON,
			"aks_cluster":        r.AKSCluster,
			"kept_by_tag":        r.KeptByTag,
			"status":             status,
		})
	}
	return batch
}

// staleSweepRecommendations runs the supersede-by-run sweep and returns the findings it
// flipped to stale. It runs in its own session, after a successful upsert.
func (s *Store) staleSweepRecommendations(ctx context.Context, run model.SyncRun, kinds []string) ([]model.FindingChange, error) {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "stale sweep recommendations")

	result, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, staleSweepRecommendationsQuery, map[string]any{
			"run":      run.ID,
			"ts":       run.Timestamp,
			"kinds":    kinds,
			"unmapped": model.SweepsUnmapped(kinds),
			"mapped":   model.MappedKinds(),
		})
		if err != nil {
			return nil, fmt.Errorf("running sweep: %w", err)
		}
		rec, err := rows.Single(qctx)
		if err != nil {
			return nil, fmt.Errorf("reading resolved findings: %w", err)
		}
		list, _ := mustGet(rec, "resolved").([]any)
		out := make([]model.FindingChange, 0, len(list))
		for _, item := range list {
			m, _ := item.(map[string]any)
			out = append(out, model.FindingChange{Key: asString(m["key"]), Kind: asString(m["kind"]), Savings: asFloat(m["savings_amount"]), Currency: asString(m["currency"]),
				Kept: keptChange(m["kind"], m["target_resource_id"], m["aks_cluster"], m["kept_by_tag"])})
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	out, _ := result.([]model.FindingChange)
	return out, nil
}
