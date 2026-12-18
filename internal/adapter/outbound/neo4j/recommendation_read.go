package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// listRecommendationsQuery returns the :Recommendation findings matching the
// (kind, subscription, include_stale) scope, ordered by amount savings descending
// (target_resource_id as a stable tiebreak). Open-only by default; $include_stale
// opts stale findings in. The subscription filter matches the lowercased
// /subscriptions/<id>/ infix of a real ARM target AND ALSO anchors on the
// synthetic://savings-plan/<sub>/ prefix of per-sub savings-plan-context targets
// (so a real ARM target merely containing the substring cannot match), scoping
// per-sub SP-context recs to their subscription; the literal "Shared" tenant
// SP-context target (subs are GUIDs, never "Shared") surfaces only at tenant scope
// (the empty-subscription case). The under-reserved evaluated-empty markers
// (model.StatusEvaluatedEmpty) are ALWAYS excluded — they are evaluated-signal
// nodes, not findings, so a zero-saving marker never appears as a result regardless of
// $include_stale.
const listRecommendationsQuery = `
MATCH (r:Recommendation)
WHERE ($kind = '' OR r.kind = $kind)
  AND ($include_stale OR r.status = 'open')
  AND r.status <> 'evaluated-empty'
  AND ($subscription = '' OR toLower(r.target_resource_id) CONTAINS ('/subscriptions/' + toLower($subscription) + '/') OR toLower(r.target_resource_id) CONTAINS ('synthetic://savings-plan/' + toLower($subscription) + '/'))
RETURN r.kind AS kind, r.target_resource_id AS target_resource_id, r.savings_amount AS savings_amount,
       r.currency AS currency, r.source AS source, r.lookback AS lookback, r.status AS status,
       r.as_of_run AS as_of_run, r.as_of_ts AS as_of_ts, r.detail_json AS detail_json,
       r.aks_cluster AS aks_cluster, coalesce(r.kept_by_tag, false) AS kept_by_tag
ORDER BY r.savings_amount DESC, r.target_resource_id
`

// countEvaluatedRecommendationsQuery counts :Recommendation nodes in the (kind,
// subscription) scope IGNORING status that carry a non-empty as_of_run, so the
// caller can distinguish "pipeline never ran for this scope" from "ran, zero open
// findings". The subscription filter matches the /subscriptions/<id>/ infix of a
// real ARM target AND ALSO anchors on the synthetic://savings-plan/<sub>/ prefix of
// per-sub savings-plan-context targets (so a real ARM target merely containing the
// substring cannot match), scoping per-sub SP-context recs correctly; the literal
// "Shared" tenant SP-context target surfaces only at tenant scope (the
// empty-subscription case).
const countEvaluatedRecommendationsQuery = `
MATCH (r:Recommendation)
WHERE ($kind = '' OR r.kind = $kind)
  AND ($subscription = '' OR toLower(r.target_resource_id) CONTAINS ('/subscriptions/' + toLower($subscription) + '/') OR toLower(r.target_resource_id) CONTAINS ('synthetic://savings-plan/' + toLower($subscription) + '/'))
  AND r.as_of_run IS NOT NULL AND r.as_of_run <> ''
RETURN count(r) AS evaluated
`

// recListResult carries the list query's rows and the evaluated flag out of the
// single read transaction so the closure can return one any value.
type recListResult struct {
	records   []model.RecommendationRecord
	evaluated bool
}

// ListRecommendations returns the :Recommendation findings matching filter (open
// only unless filter.IncludeStale), ordered by amount savings descending, plus an
// evaluated flag. evaluated is true iff at least one node in the (kind,
// subscription) scope exists ignoring status and carries a non-empty as_of_run —
// distinguishing "pipeline never ran for this scope" (evaluated=false) from "ran,
// zero open findings" (evaluated=true, empty records). The list and the count run
// in one read transaction for a consistent snapshot.
func (s *Store) ListRecommendations(
	ctx context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "list recommendations")

	listParams := map[string]any{
		"kind":          filter.Kind,
		"subscription":  filter.Subscription,
		"include_stale": filter.IncludeStale,
	}
	countParams := map[string]any{
		"kind":         filter.Kind,
		"subscription": filter.Subscription,
	}

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, listRecommendationsQuery, listParams)
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.RecommendationRecord, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			asOfTS, _ := asTime(mustGet(rec, "as_of_ts"))
			out = append(out, model.RecommendationRecord{
				Recommendation: model.Recommendation{
					Kind:             asString(mustGet(rec, "kind")),
					TargetResourceID: asString(mustGet(rec, "target_resource_id")),
					Savings:          asFloat(mustGet(rec, "savings_amount")),
					Currency:         asString(mustGet(rec, "currency")),
					Source:           asString(mustGet(rec, "source")),
					Lookback:         asString(mustGet(rec, "lookback")),
					Status:           asString(mustGet(rec, "status")),
					AsOfRun:          asString(mustGet(rec, "as_of_run")),
					DetailJSON:       asString(mustGet(rec, "detail_json")),
					AKSCluster:       asString(mustGet(rec, "aks_cluster")),
					KeptByTag:        asBool(mustGet(rec, "kept_by_tag")),
				},
				AsOfTS: asOfTS,
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}

		crows, cerr := tx.Run(qctx, countEvaluatedRecommendationsQuery, countParams)
		if cerr != nil {
			return nil, fmt.Errorf("running count: %w", cerr)
		}
		crec, cerr := crows.Single(qctx)
		if cerr != nil {
			return nil, fmt.Errorf("reading count: %w", cerr)
		}
		return recListResult{records: out, evaluated: asInt(mustGet(crec, "evaluated")) > 0}, nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("listing recommendations: %w", err)
	}
	res, _ := result.(recListResult)
	return res.records, res.evaluated, nil
}

// unifiedRollupQuery returns the cross-kind flat findings in scope, each joined to
// its containment parents. The WHERE mirrors listRecommendationsQuery ($kind empty =
// all kinds; $include_stale OR open; the evaluated-empty markers excluded; the
// subscription filter matches the /subscriptions/<id>/ infix of a real ARM target
// AND ALSO anchors on the synthetic://savings-plan/<sub>/ prefix of per-sub
// savings-plan-context targets (so a real ARM target merely containing the substring
// cannot match), scoping per-sub SP-context recs correctly, while the literal "Shared"
// tenant SP-context target surfaces only at tenant scope, the empty-subscription case).
// There is NO :HAS_RECOMMENDATION edge — a :Recommendation
// hangs off no :AzureResource node — so containment is derived by an OPTIONAL MATCH on
// the resource_id, and the :Subscription via the 1..2-hop :CONTAINS chain (matching
// costRollupQuery). When no :AzureResource matches the target, subscription_name /
// subscription_id / resource_group coalesce to blank and the caller recovers the
// subscription from the ARM id so the amount is not lost. The row contract is exactly one
// row per recommendation finding (kind,target), path-count-independent: a resource
// reachable from its subscription via both the direct 1-hop and the via-RG 2-hop
// :CONTAINS path matches the chain twice, so subscription_name is collapsed with
// head(collect(DISTINCT s.name)) — the aggregation makes Cypher implicitly GROUP BY the
// non-aggregated RETURN terms, mirroring costRollupQuery's grouping, so the duplicate
// paths fold into a single row.
const unifiedRollupQuery = `
MATCH (r:Recommendation)
WHERE ($kind = '' OR r.kind = $kind)
  AND ($include_stale OR r.status = 'open')
  AND r.status <> 'evaluated-empty'
  AND ($subscription = '' OR toLower(r.target_resource_id) CONTAINS ('/subscriptions/' + toLower($subscription) + '/') OR toLower(r.target_resource_id) CONTAINS ('synthetic://savings-plan/' + toLower($subscription) + '/'))
OPTIONAL MATCH (res:AzureResource {resource_id: r.target_resource_id})
OPTIONAL MATCH (s:Subscription)-[:CONTAINS*1..2]->(res)
RETURN r.kind AS kind, r.target_resource_id AS target_resource_id, r.savings_amount AS savings_amount,
       r.currency AS currency, r.source AS source, r.lookback AS lookback, r.status AS status,
       r.as_of_run AS as_of_run, r.as_of_ts AS as_of_ts, r.detail_json AS detail_json,
       r.aks_cluster AS aks_cluster, coalesce(r.kept_by_tag, false) AS kept_by_tag,
       head(collect(DISTINCT coalesce(s.name, ''))) AS subscription_name,
       coalesce(res.subscription_id, '') AS subscription_id,
       coalesce(res.resource_group, '')  AS resource_group
ORDER BY r.savings_amount DESC, r.target_resource_id
`

// evaluatedKindsQuery returns the DISTINCT set of kinds carried by ≥1 :Recommendation
// node with a non-empty as_of_run, IGNORING status and IGNORING $kind, honoring the
// subscription scope: it matches the /subscriptions/<id>/ infix of a real ARM target
// AND ALSO anchors on the synthetic://savings-plan/<sub>/ prefix of per-sub
// savings-plan-context targets (so a real ARM target merely containing the substring
// cannot match), while the literal "Shared" tenant SP-context target surfaces only at
// tenant scope (the empty-subscription case). It feeds the degraded-kinds computation: a kind present here
// was evaluated this run even if it produced zero findings.
const evaluatedKindsQuery = `
MATCH (r:Recommendation)
WHERE ($subscription = '' OR toLower(r.target_resource_id) CONTAINS ('/subscriptions/' + toLower($subscription) + '/') OR toLower(r.target_resource_id) CONTAINS ('synthetic://savings-plan/' + toLower($subscription) + '/'))
  AND r.as_of_run IS NOT NULL AND r.as_of_run <> ''
RETURN DISTINCT r.kind AS kind
`

// unifiedRollupResult carries the joined rows and the evaluated-kinds set out of the
// single read transaction so the closure can return one any value.
type unifiedRollupResult struct {
	rows           []model.RecommendationContainmentRow
	evaluatedKinds []string
}

// UnifiedSavingsRollup returns the cross-kind flat findings in scope joined to their
// containment parents, plus the DISTINCT set of kinds evaluated in scope. Containment
// is derived from the target_resource_id join (there is no :HAS_RECOMMENDATION edge);
// when no :AzureResource matches, the subscription is recovered from the ARM id via
// model.ParseARMID so the finding's amount never vanishes. It returns exactly one row per
// finding (kind,target), path-count-independent, so a resource reachable via multiple
// :CONTAINS paths does not duplicate the amount. The list and the evaluated-kinds query run
// in one read transaction for a consistent snapshot.
func (s *Store) UnifiedSavingsRollup(
	ctx context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationContainmentRow, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "unified savings rollup")

	listParams := map[string]any{
		"kind":          filter.Kind,
		"subscription":  filter.Subscription,
		"include_stale": filter.IncludeStale,
	}
	kindsParams := map[string]any{"subscription": filter.Subscription}

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, unifiedRollupQuery, listParams)
		if rerr != nil {
			return nil, fmt.Errorf("running rollup query: %w", rerr)
		}
		out := make([]model.RecommendationContainmentRow, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			asOfTS, _ := asTime(mustGet(rec, "as_of_ts"))
			target := asString(mustGet(rec, "target_resource_id"))
			// Subscription fallback (money-vanishes guard): prefer the resource node's
			// subscription_id; when no :AzureResource matched, derive it from the ARM id
			// so the finding still rolls up to its subscription bucket.
			subID := asString(mustGet(rec, "subscription_id"))
			if subID == "" {
				subID = model.ParseARMID(target).SubscriptionID
			}
			out = append(out, model.RecommendationContainmentRow{
				RecommendationRecord: model.RecommendationRecord{
					Recommendation: model.Recommendation{
						Kind:             asString(mustGet(rec, "kind")),
						TargetResourceID: target,
						Savings:          asFloat(mustGet(rec, "savings_amount")),
						Currency:         asString(mustGet(rec, "currency")),
						Source:           asString(mustGet(rec, "source")),
						Lookback:         asString(mustGet(rec, "lookback")),
						Status:           asString(mustGet(rec, "status")),
						AsOfRun:          asString(mustGet(rec, "as_of_run")),
						DetailJSON:       asString(mustGet(rec, "detail_json")),
						AKSCluster:       asString(mustGet(rec, "aks_cluster")),
						KeptByTag:        asBool(mustGet(rec, "kept_by_tag")),
					},
					AsOfTS: asOfTS,
				},
				SubscriptionID:   subID,
				SubscriptionName: asString(mustGet(rec, "subscription_name")),
				ResourceGroup:    asString(mustGet(rec, "resource_group")),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rollup rows: %w", rerr)
		}

		krows, kerr := tx.Run(qctx, evaluatedKindsQuery, kindsParams)
		if kerr != nil {
			return nil, fmt.Errorf("running evaluated kinds: %w", kerr)
		}
		kinds := make([]string, 0)
		for krows.Next(qctx) {
			kinds = append(kinds, asString(mustGet(krows.Record(), "kind")))
		}
		if kerr := krows.Err(); kerr != nil {
			return nil, fmt.Errorf("iterating evaluated kinds: %w", kerr)
		}
		return unifiedRollupResult{rows: out, evaluatedKinds: kinds}, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("unified savings rollup: %w", err)
	}
	res, _ := result.(unifiedRollupResult)
	return res.rows, res.evaluatedKinds, nil
}
