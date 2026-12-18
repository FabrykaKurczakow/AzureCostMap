package neo4j

import (
	"context"
	"encoding/json"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// costRollupQuery reads the amortized FinOps view and aggregates each
// resource's CostLine amount per cost category for a billing period, grouped by the
// keys the tree service needs. It returns the subscription NAME (from the
// :Subscription node) for subscription identity/context only — environment is NO
// LONGER derived from it. Environment is now a stored per-resource property
// (r.environment) this query reads directly, coalescing to 'unknown' for
// nodes synced before the property existed. The subscription match is a
// variable-length 1..2 hop because a resource now hangs under its :ResourceGroup,
// which hangs under its :Subscription (the new normal: sub-[:CONTAINS]->rg-[:CONTAINS]->res),
// while RG-less / subscription-scoped resources still attach directly
// (sub-[:CONTAINS]->res). The tenant-level m365 synthetic has no :Subscription parent
// at either depth, so its name still coalesces to "". This query counts every
// period-billed resource REGARDLESS of live/archived status: the CostLine
// billing_period filter in the MATCH bounds the rows, NOT the resource status. That
// is required so an archived-but-billed resource — deleted mid-month, archived by the
// pre-cost archive-stale sweep, but still carrying its first-N-days actual CostLine —
// surfaces in BOTH the tree and the reconciliation, making the tree total equal the
// reconciliation total. The amortized-view predicate drops ONLY actual reservation
// Purchase/Refund lines (re-expressed by amortized lines); the WHERE exclusion is the shared
// reservationLumpExclusion const (defined in cost.go, same package) spliced into both
// queries (single source of truth) so they cannot drift and the tree ties to the
// reconciliation total.
// lines collects each summed :CostLine's metric, sku, amount and meter lists for
// the tree's meter level. It is an aggregate, so it adds no grouping key and
// leaves amount and every consumer's totals unchanged.
// Adding category to the RETURN groups one row per (resource, category): Cypher
// implicitly groups by every non-aggregated RETURN term. Solution, component, and
// environment are ALL read from stored per-resource properties (r.solution /
// r.component / r.environment, each coalescing to its unknown/unassigned default),
// so the query is a pure aggregation — nothing is derived in the service anymore.
// status feeds model.ClassifyUntracked; it is a per-resource property, so
// it adds no grouping split.
var costRollupQuery = fmt.Sprintf(`
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp})
WHERE %s
OPTIONAL MATCH (s:Subscription)-[:CONTAINS*1..2]->(r)
RETURN coalesce(s.name, '')               AS subscription_name,
       coalesce(r.subscription_id, '')    AS subscription_id,
       coalesce(r.component, 'unassigned') AS component,
       coalesce(r.solution, 'unknown')    AS solution,
       coalesce(r.environment, 'unknown') AS environment,
       r.resource_id                      AS resource_id,
       coalesce(r.name, r.resource_id)    AS resource_name,
       coalesce(r.type, '')               AS type,
       coalesce(r.resource_group, '')     AS resource_group,
       coalesce(r.arm_sku_name, '')       AS arm_sku,
       coalesce(r.sku, '')                AS sku_json,
       coalesce(r.status, '')             AS status,
       coalesce(c.category, 'other')      AS category,
       sum(c.amount)                  AS amount,
       collect({metric: c.metric, sku: coalesce(c.sku, ''), amount: c.amount,
                names: c.meter_names, subs: c.meter_sub_categories,
                amounts: c.meter_amounts}) AS lines
`, reservationLumpExclusion)

// CostRollupRows returns the amortized-view aggregated amount for a billing period, one
// row per (resource, cost category) — for any resource (live or archived) that
// incurred cost. The rows are raw — solution, component, and environment are all read
// from their stored per-resource properties (each coalescing to its unknown/
// unassigned default); nothing is derived in the service.
func (s *Store) CostRollupRows(ctx context.Context, billingPeriod string) ([]model.CostRollupRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "cost rollup")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		records, err := tx.Run(qctx, costRollupQuery, map[string]any{"bp": billingPeriod})
		if err != nil {
			return nil, fmt.Errorf("running cost rollup: %w", err)
		}
		var rows []model.CostRollupRow
		for records.Next(qctx) {
			rec := records.Record()
			subName, _ := rec.Get("subscription_name")
			subID, _ := rec.Get("subscription_id")
			component, _ := rec.Get("component")
			solution, _ := rec.Get("solution")
			environment, _ := rec.Get("environment")
			resourceID, _ := rec.Get("resource_id")
			resourceName, _ := rec.Get("resource_name")
			typ, _ := rec.Get("type")
			resourceGroup, _ := rec.Get("resource_group")
			armSKU, _ := rec.Get("arm_sku")
			skuJSON, _ := rec.Get("sku_json")
			status, _ := rec.Get("status")
			category, _ := rec.Get("category")
			amount, _ := rec.Get("amount")
			lines, err := rollupLines(mustGet(rec, "lines"))
			if err != nil {
				return nil, fmt.Errorf("resource %s category %s: %w", asString(resourceID), asString(category), err)
			}
			rows = append(rows, model.CostRollupRow{
				Lines:            lines,
				SubscriptionName: asString(subName),
				SubscriptionID:   asString(subID),
				Component:        asString(component),
				Solution:         asString(solution),
				Environment:      asString(environment),
				ResourceID:       asString(resourceID),
				ResourceName:     asString(resourceName),
				Type:             asString(typ),
				ResourceGroup:    asString(resourceGroup),
				SKU:              resolveSKU(s.logger, asString(resourceID), asString(armSKU), asString(skuJSON)),
				Status:           asString(status),
				Category:         asString(category),
				Amount:           asFloat(amount),
			})
		}
		if err := records.Err(); err != nil {
			return nil, fmt.Errorf("iterating cost rollup rows: %w", err)
		}
		return rows, nil
	})
	if err != nil {
		return nil, fmt.Errorf("cost rollup: %w", err)
	}
	rows, _ := result.([]model.CostRollupRow)
	return rows, nil
}

// rollupLines decodes costRollupQuery's collected lines. A line whose three meter lists
// are absent (or empty) gets nil Meters; lists of unequal length are corrupt data and
// an error, never zipped to the shortest.
func rollupLines(v any) ([]model.RollupLine, error) {
	items, _ := v.([]any)
	out := make([]model.RollupLine, 0, len(items))
	for _, item := range items {
		m, _ := item.(map[string]any)
		names := asStringSlice(m["names"])
		subs := asStringSlice(m["subs"])
		amounts := asFloatSlice(m["amounts"])
		if len(names) != len(subs) || len(names) != len(amounts) {
			return nil, fmt.Errorf("meter lists differ in length (names %d, sub-categories %d, amounts %d)",
				len(names), len(subs), len(amounts))
		}
		line := model.RollupLine{Metric: asString(m["metric"]), SKU: asString(m["sku"]), Amount: asFloat(m["amount"])}
		for i := range names {
			line.Meters = append(line.Meters, model.MeterAmount{SubCategory: subs[i], Name: names[i], Amount: amounts[i]})
		}
		out = append(out, line)
	}
	return out, nil
}

// resolveSKU picks a resource's display SKU: armSKU (r.arm_sku_name, the VM size) if
// set, else the "name" of the stored SKU JSON (r.sku), else "". The SKU is display-only,
// so unparseable JSON is logged at Debug and yields "" rather than failing the cost read.
func resolveSKU(logger zerolog.Logger, resourceID, armSKU, skuJSON string) string {
	if armSKU != "" {
		return armSKU
	}
	if skuJSON == "" {
		return ""
	}
	var sku struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(skuJSON), &sku); err != nil {
		logger.Debug().Err(err).Str("resource_id", resourceID).Msg("unparseable sku json; sku left empty")
		return ""
	}
	return sku.Name
}

// billingPeriodsQuery lists the synced billing periods. It matches through INCURS
// (the same pattern costRollupQuery uses) so every listed month is one the tree can
// render; a bare :CostLine scan would also pick up orphaned lines.
const billingPeriodsQuery = `
MATCH (:AzureResource)-[:INCURS]->(c:CostLine)
WHERE c.billing_period IS NOT NULL
RETURN DISTINCT c.billing_period AS bp
ORDER BY bp
`

// BillingPeriods returns every billing period (YYYY-MM) with resource-linked cost
// lines, ascending.
func (s *Store) BillingPeriods(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "billing periods")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		records, err := tx.Run(qctx, billingPeriodsQuery, nil)
		if err != nil {
			return nil, fmt.Errorf("running billing periods: %w", err)
		}
		var periods []string
		for records.Next(qctx) {
			bp, _ := records.Record().Get("bp")
			periods = append(periods, asString(bp))
		}
		if err := records.Err(); err != nil {
			return nil, fmt.Errorf("iterating billing periods: %w", err)
		}
		return periods, nil
	})
	if err != nil {
		return nil, fmt.Errorf("billing periods: %w", err)
	}
	periods, _ := result.([]string)
	return periods, nil
}
