package neo4j

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var (
	_ port.SyncRunRecorder = (*Store)(nil)
	_ port.SyncRunReader   = (*Store)(nil)
)

// coverageDoc is the stored shape of one coverage record in coverage_json.
type coverageDoc struct {
	Check      string    `json:"check"`
	Examined   int       `json:"examined"`
	Flagged    int       `json:"flagged"`
	NotFlagged int       `json:"not_flagged"`
	Skipped    []skipDoc `json:"skipped"`
}

type skipDoc struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// recordRunQuery MERGEs the run on run_id and overwrites every property; a null
// parameter removes its property, so a run without a summary carries none of the
// summary properties: headline_amount, headline_from_amount, previous_run_id,
// first_run, open_count, new_keys / reopened_keys / resolved_keys, their counted sums
// (new_amount / reopened_amount / resolved_amount), their foreign-currency key counts
// (new_foreign / reopened_foreign / resolved_foreign) and their context key counts
// (new_context / reopened_context / resolved_context).
const recordRunQuery = `
MERGE (r:SyncRun {run_id: $run_id})
SET r.ts                = $ts,
    r.billing_period    = $billing_period,
    r.checks_ran        = $checks_ran,
    r.coverage_json     = $coverage_json,
    r.headline_amount     = $s.headline_amount,
    r.headline_from_amount = $s.headline_from_amount,
    r.previous_run_id      = $s.previous_run_id,
    r.first_run            = $s.first_run,
    r.open_count           = $s.open_count,
    r.new_keys             = $s.new_keys,
    r.reopened_keys        = $s.reopened_keys,
    r.resolved_keys        = $s.resolved_keys,
    r.new_amount           = $s.new_amount,
    r.reopened_amount      = $s.reopened_amount,
    r.resolved_amount      = $s.resolved_amount,
    r.new_foreign          = $s.new_foreign,
    r.reopened_foreign     = $s.reopened_foreign,
    r.resolved_foreign     = $s.resolved_foreign,
    r.new_context          = $s.new_context,
    r.reopened_context     = $s.reopened_context,
    r.resolved_context     = $s.resolved_context
`

// summaryParams renders a run summary as recordRunQuery's $s map; every value is nil
// when summary is nil. previous_run_id and headline_from_amount are nil on a first run.
func summaryParams(summary *model.RunSummary) map[string]any {
	keys := []string{"headline_amount", "headline_from_amount", "previous_run_id", "first_run", "open_count",
		"new_keys", "reopened_keys", "resolved_keys", "new_amount", "reopened_amount", "resolved_amount",
		"new_foreign", "reopened_foreign", "resolved_foreign", "new_context", "reopened_context", "resolved_context"}
	p := make(map[string]any, len(keys))
	for _, k := range keys {
		p[k] = nil
	}
	if summary == nil {
		return p
	}
	p["headline_amount"] = summary.HeadlineTo
	p["first_run"] = summary.FirstRun
	p["open_count"] = summary.OpenCount
	p["new_keys"] = summary.NewKeys
	p["reopened_keys"] = summary.ReopenedKeys
	p["resolved_keys"] = summary.ResolvedKeys
	p["new_amount"] = summary.NewAmount
	p["reopened_amount"] = summary.ReopenedAmount
	p["resolved_amount"] = summary.ResolvedAmount
	p["new_foreign"] = summary.NewForeign
	p["reopened_foreign"] = summary.ReopenedForeign
	p["resolved_foreign"] = summary.ResolvedForeign
	p["new_context"] = summary.NewContext
	p["reopened_context"] = summary.ReopenedContext
	p["resolved_context"] = summary.ResolvedContext
	if !summary.FirstRun {
		p["previous_run_id"] = summary.PreviousRunID
		p["headline_from_amount"] = summary.HeadlineFrom
	}
	return p
}

// RecordRun implements port.SyncRunRecorder. coverage and summary are ignored when
// run.ChecksRan is false, so a skipped run never carries either.
func (s *Store) RecordRun(ctx context.Context, run model.SyncRun, coverage []model.Coverage, summary *model.RunSummary) error {
	var covJSON any
	if !run.ChecksRan {
		summary = nil
	}
	if run.ChecksRan {
		docs := make([]coverageDoc, 0, len(coverage))
		for _, c := range coverage {
			skips := make([]skipDoc, 0, len(c.Skipped))
			for _, sk := range c.Skipped {
				skips = append(skips, skipDoc{Reason: sk.Reason, Count: sk.Count})
			}
			docs = append(docs, coverageDoc{Check: c.Check, Examined: c.Examined, Flagged: c.Flagged, NotFlagged: c.NotFlagged, Skipped: skips})
		}
		b, err := json.Marshal(docs)
		if err != nil {
			return fmt.Errorf("encoding coverage for run %s: %w", run.ID, err)
		}
		covJSON = string(b)
	}
	return s.write(ctx, "record sync run", recordRunQuery, map[string]any{
		"run_id":         run.ID,
		"ts":             run.Timestamp,
		"billing_period": run.BillingPeriod,
		"checks_ran":     run.ChecksRan,
		"coverage_json":  covJSON,
		"s":              summaryParams(summary),
	})
}

// recordHierarchyQuery stores the hierarchy signature on the tenant root, both
// properties in one SET.
const recordHierarchyQuery = `
MERGE (t:Tenant {tenant_id: $tenant_id})
ON CREATE SET t.created_at = datetime()
SET t.env_tag_key = $env_tag_key, t.hierarchy_keys = $hierarchy_keys, t.updated_at = datetime()
`

// RecordHierarchy implements port.SyncRunRecorder.
func (s *Store) RecordHierarchy(ctx context.Context, tenantID string, sig model.HierarchySignature) error {
	return s.write(ctx, "record hierarchy", recordHierarchyQuery, map[string]any{
		"tenant_id":      tenantID,
		"env_tag_key":    sig.EnvTagKey,
		"hierarchy_keys": nonNil(sig.Keys), // a list even with 0 levels: [] is "recorded"
	})
}

// hierarchySignaturesQuery returns the signature of every tenant that carries one.
const hierarchySignaturesQuery = `
MATCH (t:Tenant) WHERE t.hierarchy_keys IS NOT NULL
RETURN t.tenant_id AS tenant_id, t.env_tag_key AS env_tag_key, t.hierarchy_keys AS hierarchy_keys
ORDER BY t.tenant_id
`

// hierarchySignature reads the recorded signature; found is false when no tenant
// carries one. Tenants carrying different signatures fail. An empty stored list is
// found with zero keys (the 0-level hierarchy).
func (s *Store) hierarchySignature(ctx context.Context) (sig model.HierarchySignature, found bool, err error) {
	err = s.read(ctx, "hierarchy signature", hierarchySignaturesQuery, nil, func(rec *neo4jdriver.Record) error {
		got := model.HierarchySignature{EnvTagKey: asString(mustGet(rec, "env_tag_key")), Keys: asStringSlice(mustGet(rec, "hierarchy_keys"))}
		if found && !got.Equal(sig) {
			return fmt.Errorf("tenant %s records hierarchy %v (env_tag_key %q), another tenant records %v (env_tag_key %q)",
				asString(mustGet(rec, "tenant_id")), got.Keys, got.EnvTagKey, sig.Keys, sig.EnvTagKey)
		}
		sig, found = got, true
		return nil
	})
	if err != nil {
		return model.HierarchySignature{}, false, err
	}
	return sig, found, nil
}

// hasResourcesQuery reports whether any :AzureResource exists.
const hasResourcesQuery = `RETURN EXISTS { MATCH (:AzureResource) } AS has_resources`

// HierarchyState implements port.SyncRunRecorder.
func (s *Store) HierarchyState(ctx context.Context) (model.HierarchyState, error) {
	sig, found, err := s.hierarchySignature(ctx)
	if err != nil {
		return model.HierarchyState{}, err
	}
	var has bool
	err = s.read(ctx, "has resources", hasResourcesQuery, nil, func(rec *neo4jdriver.Record) error {
		has, _ = mustGet(rec, "has_resources").(bool)
		return nil
	})
	if err != nil {
		return model.HierarchyState{}, err
	}
	return model.HierarchyState{Recorded: sig, Found: found, HasResources: has}, nil
}

// HierarchyKeys implements port.TreeReader: the keys of the recorded signature.
func (s *Store) HierarchyKeys(ctx context.Context) (keys []string, found bool, err error) {
	sig, found, err := s.hierarchySignature(ctx)
	if err != nil {
		return nil, false, err
	}
	return sig.Keys, found, nil
}

// latestSummaryQuery selects the newest :SyncRun that carries a summary; only runs whose
// checks ran get one, and runs recorded before summaries existed have none.
const latestSummaryQuery = `
MATCH (r:SyncRun) WHERE r.headline_amount IS NOT NULL
RETURN r.run_id AS run_id, r.ts AS ts, r.headline_amount AS headline_amount,
       r.headline_from_amount AS headline_from_amount, r.previous_run_id AS previous_run_id,
       r.first_run AS first_run, r.open_count AS open_count,
       r.new_keys AS new_keys, r.reopened_keys AS reopened_keys, r.resolved_keys AS resolved_keys,
       r.new_amount AS new_amount, r.reopened_amount AS reopened_amount, r.resolved_amount AS resolved_amount,
       r.new_foreign AS new_foreign, r.reopened_foreign AS reopened_foreign, r.resolved_foreign AS resolved_foreign,
       r.new_context AS new_context, r.reopened_context AS reopened_context, r.resolved_context AS resolved_context
ORDER BY r.ts DESC, r.run_id DESC
LIMIT 1
`

// latestSummary reads the newest stored summary; ok is false when no run carries one.
func (s *Store) latestSummary(ctx context.Context) (runID string, ts time.Time, sum model.RunSummary, ok bool, err error) {
	err = s.read(ctx, "latest run summary", latestSummaryQuery, nil, func(rec *neo4jdriver.Record) error {
		runID = asString(mustGet(rec, "run_id"))
		var tsOK bool
		if ts, tsOK = asTime(mustGet(rec, "ts")); !tsOK {
			return fmt.Errorf("sync run %s has no readable ts", runID)
		}
		sum = model.RunSummary{
			FirstRun:        asBool(mustGet(rec, "first_run")),
			PreviousRunID:   asString(mustGet(rec, "previous_run_id")),
			HeadlineFrom:    asFloat(mustGet(rec, "headline_from_amount")),
			HeadlineTo:      asFloat(mustGet(rec, "headline_amount")),
			OpenCount:       asInt(mustGet(rec, "open_count")),
			NewKeys:         nonNil(asStringSlice(mustGet(rec, "new_keys"))),
			ReopenedKeys:    nonNil(asStringSlice(mustGet(rec, "reopened_keys"))),
			ResolvedKeys:    nonNil(asStringSlice(mustGet(rec, "resolved_keys"))),
			NewAmount:       asFloat(mustGet(rec, "new_amount")),
			ReopenedAmount:  asFloat(mustGet(rec, "reopened_amount")),
			ResolvedAmount:  asFloat(mustGet(rec, "resolved_amount")),
			NewForeign:      asInt(mustGet(rec, "new_foreign")),
			ReopenedForeign: asInt(mustGet(rec, "reopened_foreign")),
			ResolvedForeign: asInt(mustGet(rec, "resolved_foreign")),
			NewContext:      asInt(mustGet(rec, "new_context")),
			ReopenedContext: asInt(mustGet(rec, "reopened_context")),
			ResolvedContext: asInt(mustGet(rec, "resolved_context")),
		}
		ok = true
		return nil
	})
	return runID, ts, sum, ok, err
}

// nonNil returns s, or an empty slice when s is nil.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// PreviousRun implements port.SyncRunRecorder.
func (s *Store) PreviousRun(ctx context.Context) (*model.PreviousRun, error) {
	runID, _, sum, ok, err := s.latestSummary(ctx)
	if err != nil || !ok {
		return nil, err
	}
	return &model.PreviousRun{RunID: runID, HeadlineAmount: sum.HeadlineTo}, nil
}

// OpenFindings implements port.SyncRunRecorder: the open findings ListRecommendations
// serves with no filter (evaluated-empty markers excluded).
func (s *Store) OpenFindings(ctx context.Context) ([]model.Recommendation, error) {
	recs, _, err := s.ListRecommendations(ctx, model.RecommendationFilter{})
	if err != nil {
		return nil, fmt.Errorf("reading open findings: %w", err)
	}
	out := make([]model.Recommendation, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Recommendation)
	}
	return out, nil
}

// recommendationsByKeyQuery reads :Recommendation nodes by key with the list query's
// columns, whatever their status.
const recommendationsByKeyQuery = `
MATCH (r:Recommendation) WHERE r.key IN $keys
RETURN r.key AS key, r.kind AS kind, r.target_resource_id AS target_resource_id, r.savings_amount AS savings_amount,
       r.currency AS currency, r.source AS source, r.lookback AS lookback, r.status AS status,
       r.as_of_run AS as_of_run, r.as_of_ts AS as_of_ts, r.detail_json AS detail_json,
       r.aks_cluster AS aks_cluster, coalesce(r.kept_by_tag, false) AS kept_by_tag
ORDER BY r.savings_amount DESC, r.target_resource_id
`

// LatestChanges implements port.SyncRunReader.
func (s *Store) LatestChanges(ctx context.Context) (model.RunChanges, bool, error) {
	runID, ts, sum, ok, err := s.latestSummary(ctx)
	if err != nil || !ok {
		return model.RunChanges{}, false, err
	}
	keys := make([]string, 0, len(sum.NewKeys)+len(sum.ReopenedKeys)+len(sum.ResolvedKeys))
	keys = append(append(append(keys, sum.NewKeys...), sum.ReopenedKeys...), sum.ResolvedKeys...)
	byKey := make(map[string]model.RecommendationRecord, len(keys))
	var order []string
	err = s.read(ctx, "changed recommendations", recommendationsByKeyQuery, map[string]any{"keys": keys}, func(rec *neo4jdriver.Record) error {
		key := asString(mustGet(rec, "key"))
		asOfTS, _ := asTime(mustGet(rec, "as_of_ts"))
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] = model.RecommendationRecord{
			Recommendation: model.Recommendation{
				Key:              key,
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
		}
		return nil
	})
	if err != nil {
		return model.RunChanges{}, false, err
	}
	pick := func(want []string) []model.RecommendationRecord {
		in := make(map[string]struct{}, len(want))
		for _, k := range want {
			in[k] = struct{}{}
		}
		out := make([]model.RecommendationRecord, 0, len(want))
		for _, k := range order {
			if _, ok := in[k]; ok {
				out = append(out, byKey[k])
			}
		}
		return out
	}
	return model.RunChanges{
		RunID: runID, Timestamp: ts, Summary: sum,
		New: pick(sum.NewKeys), Reopened: pick(sum.ReopenedKeys), Resolved: pick(sum.ResolvedKeys),
	}, true, nil
}

const latestCoverageQuery = `
MATCH (r:SyncRun) WHERE r.checks_ran = true
RETURN r.coverage_json AS coverage_json
ORDER BY r.ts DESC, r.run_id DESC
LIMIT 1
`

// LatestCoverage implements port.SyncRunReader.
func (s *Store) LatestCoverage(ctx context.Context) ([]model.Coverage, error) {
	var raw string
	err := s.read(ctx, "latest coverage", latestCoverageQuery, nil, func(rec *neo4jdriver.Record) error {
		v, _ := rec.Get("coverage_json")
		raw = asString(v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := []model.Coverage{}
	if raw == "" {
		return out, nil
	}
	var docs []coverageDoc
	if err := json.Unmarshal([]byte(raw), &docs); err != nil {
		return nil, fmt.Errorf("decoding coverage_json: %w", err)
	}
	for _, d := range docs {
		c := model.Coverage{Check: d.Check, Examined: d.Examined, Flagged: d.Flagged, NotFlagged: d.NotFlagged}
		for _, sk := range d.Skipped {
			c.Skipped = append(c.Skipped, model.CoverageSkip{Reason: sk.Reason, Count: sk.Count})
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Check < out[j].Check })
	return out, nil
}
