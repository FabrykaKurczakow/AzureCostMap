package neo4j

import (
	"context"
	"fmt"
	"strings"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// deleteCostLinesQuery removes a billing period's existing :CostLine nodes so the
// subsequent MERGE replaces rather than appends — the idempotent-month guarantee.
const deleteCostLinesQuery = `
MATCH (c:CostLine {billing_period: $bp})
DETACH DELETE c
`

// upsertCostOwnersQuery MERGEs the owner :AzureResource nodes that CostLines hang
// off. It covers two cases without clobbering inventory:
//
//   - Synthetic owners (reservations/m365): ON CREATE sets their identity; their
//     subscription/tenant linkage is created here too.
//   - Real owners absent from inventory (deleted mid-month): ON CREATE sets a
//     minimal node so the amount is not lost and reconciliation ties.
//
// An owner already present from inventory keeps all its properties (the SET is
// guarded by ON CREATE), so cost ingest never overwrites a live resource's
// classification or metadata. Linkage is delegated to the shared
// linkResourceToParentFragment, so a cost owner routes into the graph exactly like an
// inventory resource: a cost owner carrying a resource_group is interposed under its
// :ResourceGroup (in turn under its :Subscription); an RG-less owner with a
// subscription links directly under its :Subscription; the tenant-level m365 owner
// (blank subscription_id) links under the single :Tenant.
//
// The ON CREATE block seeds a brand-new owner; the unconditional FOREACH heal that
// follows converges EXISTING cost-artifact owners (synthetic / cost-only) back to
// status='live' and refreshes their seen-bookkeeping every run. The heal also
// re-derives the scalars that are a deterministic function of the owner's identity
// (subscription_id, name, solution, component, type), so a pre-existing owner created by an
// earlier run with a blank or stale value (e.g. a reservation-waste owner with a
// blank subscription_id) converges to the correct value; ON CREATE alone would
// freeze it. This restores an owner that a sweep predating the type-exclusion (or
// any future scope edge case) archived, so its live cost is never stranded on a
// status='archived' node. The heal is gated on the node's OWN PERSISTED type, so a
// real inventory resource is untouched even if its id appears in the owners batch as
// a cost-only stub — its persisted type is its real ARM type (the stub's type is
// ON CREATE only, and the persisted value wins), so only the ON CREATE no-op applies
// to it. resource_id is the MERGE key and is never reassigned.
var upsertCostOwnersQuery = `
UNWIND $owners AS row
MERGE (res:AzureResource {resource_id: row.resource_id})
ON CREATE SET res.id_raw          = row.resource_id,
              res.name            = row.name,
              res.type            = row.type,
              res.subscription_id = row.subscription_id,
              res.resource_group  = row.resource_group,
              res.solution        = row.solution,
              res.component       = row.component,
              res.environment     = row.environment,
              res.provider        = 'azure',
              res.status          = 'live',
              res.created_at      = datetime(),
              res.first_seen_at   = $ts,
              res.last_seen_run   = $run,
              res.last_seen_at    = $ts,
              res.updated_at      = datetime()
FOREACH (_ IN CASE WHEN coalesce(res.type,'') IN ['synthetic','cost-only'] THEN [1] ELSE [] END |
  SET res.status         = 'live',
      res.archived_at     = null,
      res.subscription_id = row.subscription_id,
      res.name            = row.name,
      res.solution        = row.solution,
      res.component       = row.component,
      res.environment     = row.environment,
      res.type            = row.type,
      res.last_seen_run   = $run,
      res.last_seen_at    = $ts,
      res.updated_at      = datetime()
)
` + linkResourceToParentFragment

// upsertCostLinesQuery MERGEs each :CostLine by key and attaches it to its owning
// :AzureResource. The owner is guaranteed to exist (real from inventory, or
// MERGEd by upsertCostOwnersQuery), so MATCH is safe.
const upsertCostLinesQuery = `
UNWIND $lines AS l
MATCH (res:AzureResource {resource_id: l.resource_id})
MERGE (c:CostLine {key: l.key})
SET c.billing_period = l.billing_period,
    c.charge_type    = l.charge_type,
    c.metric         = l.metric,
    c.category       = l.category,
    c.reservation_id = l.reservation_id,
    c.sku            = l.sku,
    c.amount         = l.amount,
    c.currency       = l.currency,
    c.pricing_category  = l.pricing_category,
    c.commitment_id     = l.commitment_id,
    c.commitment_type   = l.commitment_type,
    c.commitment_status = l.commitment_status,
    c.meter_sub_category = l.meter_sub_category,
    c.meter_names          = l.meter_names,
    c.meter_sub_categories = l.meter_sub_categories,
    c.meter_amounts    = l.meter_amounts,
    c.updated_at     = datetime()
MERGE (res)-[:INCURS]->(c)
`

// ReplaceCostLines makes the billing period's :CostLine set exactly match lines.
// It deletes the period's existing CostLines (idempotent month replace), MERGEs
// the owner nodes (synthetics plus minimal stubs for orphan real owners) and their
// linkage, then MERGEs the lines onto their owners. Ownership stubs for real
// resources already in inventory are no-ops by the ON CREATE guard.
func (s *Store) ReplaceCostLines(ctx context.Context, billingPeriod string, synthetics []model.ResourceNode, lines []model.CostLineNode, run model.SyncRun) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}

	if err := s.deleteCostLines(ctx, billingPeriod); err != nil {
		return fmt.Errorf("deleting existing cost lines for %s: %w", billingPeriod, err)
	}

	if len(synthetics) > 0 {
		owners := make([]map[string]any, 0, len(synthetics))
		for _, o := range synthetics {
			owners = append(owners, ownerParams(o))
		}
		if err := s.runWriteBatches(ctx, upsertCostOwnersQuery, "owners", owners,
			map[string]any{"run": run.ID, "ts": run.Timestamp, "tenant_id": run.TenantID}); err != nil {
			return fmt.Errorf("upserting cost owners: %w", err)
		}
	}

	if len(lines) == 0 {
		return nil
	}
	if err := s.runWriteBatches(ctx, upsertCostLinesQuery, "lines", costLineBatch(lines), nil); err != nil {
		return fmt.Errorf("upserting cost lines: %w", err)
	}
	return nil
}

// costLineBatch renders :CostLine nodes as the UNWIND parameter rows expected by
// upsertCostLinesQuery. The meter breakdown is three parallel lists, one
// index per (sub-category, meter), amounts unrounded; a line without meters (an
// amortized line) sends null, which SET turns into an absent property.
func costLineBatch(lines []model.CostLineNode) []map[string]any {
	batch := make([]map[string]any, 0, len(lines))
	for _, l := range lines {
		var names, subs, amounts any
		if len(l.Meters) > 0 {
			n := make([]string, len(l.Meters))
			sc := make([]string, len(l.Meters))
			a := make([]float64, len(l.Meters))
			for i, m := range l.Meters {
				n[i], sc[i], a[i] = m.Name, m.SubCategory, m.Amount
			}
			names, subs, amounts = n, sc, a
		}
		batch = append(batch, map[string]any{
			"meter_names":          names,
			"meter_sub_categories": subs,
			"meter_amounts":        amounts,
			"key":                  l.Key,
			"resource_id":          l.ResourceID,
			"billing_period":       l.BillingPeriod,
			"charge_type":          l.ChargeType,
			"metric":               l.Metric,
			"category":             l.Category,
			"reservation_id":       l.ReservationID,
			"sku":                  l.SKU,
			"amount":               l.Amount,
			"currency":             l.Currency,
			"pricing_category":     l.PricingCategory,
			"commitment_id":        l.CommitmentID,
			"commitment_type":      l.CommitmentType,
			"commitment_status":    l.CommitmentStatus,
			"meter_sub_category":   l.MeterSubCategory,
		})
	}
	return batch
}

// ownerParams renders a synthetic/stub owner :AzureResource for the MERGE.
// resource_group_id is the lowercased ARM id of the owning RG (or "" when RG-less),
// so the shared linkResourceToParentFragment can route an RG-bearing cost owner under
// its :ResourceGroup by key — mirroring the inventory batch builder.
func ownerParams(o model.ResourceNode) map[string]any {
	rgID := ""
	if o.ResourceGroup != "" {
		rgID = resourceGroupID(o.SubscriptionID, o.ResourceGroup)
	}
	return map[string]any{
		"resource_id":       o.ResourceID,
		"name":              o.Name,
		"type":              o.Type,
		"subscription_id":   o.SubscriptionID,
		"resource_group":    o.ResourceGroup,
		"resource_group_id": rgID,
		"solution":          o.Solution,
		"component":         o.Component,
		"environment":       o.Environment,
	}
}

// deleteCostLines removes the billing period's existing :CostLine nodes.
func (s *Store) deleteCostLines(ctx context.Context, billingPeriod string) error {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "delete cost lines")

	_, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(qctx, deleteCostLinesQuery, map[string]any{"bp": billingPeriod})
		if err != nil {
			return nil, fmt.Errorf("running delete: %w", err)
		}
		if _, err := result.Consume(qctx); err != nil {
			return nil, fmt.Errorf("consuming result: %w", err)
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// sumCostQuery returns the per-component amount breakdown of the ACTUAL billed lines
// for a billing period. Only metric='actual' lines are counted: this is the
// billed figure the ingestion-conservation check compares with the fetched API total,
// and the actual-view reference the amortized view is checked against. Without the metric filter
// the sum would double-count once the amortization pass has written its
// metric='amortized' re-expression of the reservation purchase amount into the same
// period. A resource with no component property coalesces to 'unassigned'.
const sumCostQuery = `
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
RETURN coalesce(r.component, 'unassigned') AS component, sum(c.amount) AS amount
`

// SumCost returns the total amount and the per-component breakdown for a billing
// period — the reconciliation input.
func (s *Store) SumCost(ctx context.Context, billingPeriod string) (total float64, byComponent map[string]float64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "sum cost")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, sumCostQuery, map[string]any{"bp": billingPeriod})
		if err != nil {
			return nil, fmt.Errorf("running sum: %w", err)
		}
		byComponent := make(map[string]float64)
		for rows.Next(qctx) {
			rec := rows.Record()
			component, _ := rec.Get("component")
			amount, _ := rec.Get("amount")
			byComponent[asString(component)] = asFloat(amount)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterating sum rows: %w", err)
		}
		return byComponent, nil
	})
	if err != nil {
		return 0, nil, fmt.Errorf("sum cost: %w", err)
	}

	byComponent, _ = result.(map[string]float64)
	for _, amount := range byComponent {
		total += amount
	}
	return total, byComponent, nil
}

// liveResourceIDsQuery returns every :AzureResource id (real, synthetic, and
// cost-only stubs alike) — the inventory set the amortizer matches consumers
// against. Ids are already lowercased on write; coalesce guards a null property.
const liveResourceIDsQuery = `
MATCH (r:AzureResource)
RETURN coalesce(r.resource_id, '') AS resource_id
`

// LiveResourceIDs returns the set of all :AzureResource ids (lowercased) for the
// amortizer's consumer-inventory match. A reservation consumer instanceId present
// here is a matched consumer; one absent routes to a per-order unmatched bucket.
func (s *Store) LiveResourceIDs(ctx context.Context) (map[string]struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "live resource ids")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, liveResourceIDsQuery, nil)
		if err != nil {
			return nil, fmt.Errorf("running query: %w", err)
		}
		ids := make(map[string]struct{})
		for rows.Next(qctx) {
			id := asString(mustGet(rows.Record(), "resource_id"))
			if id != "" {
				ids[strings.ToLower(id)] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterating rows: %w", err)
		}
		return ids, nil
	})
	if err != nil {
		return nil, fmt.Errorf("live resource ids: %w", err)
	}
	ids, _ := result.(map[string]struct{})
	return ids, nil
}

// deleteAmortizedLinesQuery removes a billing period's existing amortized lines so
// re-running the amortization pass replaces rather than appends. It targets only
// metric='amortized' lines, leaving the actual (billed) lines untouched.
const deleteAmortizedLinesQuery = `
MATCH (c:CostLine {billing_period: $bp, metric: 'amortized'})
DETACH DELETE c
`

// WriteAmortization replaces the period's amortized :CostLine set: it deletes the
// existing amortized lines (idempotent re-run), MERGEs the waste/unmatched
// synthetic owners (real consumer resources already exist), then MERGEs the
// amortized lines onto their owners. owners are the combined waste+unmatched
// synthetics; lines are the combined consumer + waste + unmatched amortized lines.
func (s *Store) WriteAmortization(ctx context.Context, billingPeriod string, owners []model.ResourceNode, lines []model.CostLineNode, run model.SyncRun) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}

	if err := s.deleteAmortizedLines(ctx, billingPeriod); err != nil {
		return fmt.Errorf("deleting existing amortized lines for %s: %w", billingPeriod, err)
	}

	if len(owners) > 0 {
		batch := make([]map[string]any, 0, len(owners))
		for _, o := range owners {
			batch = append(batch, ownerParams(o))
		}
		if err := s.runWriteBatches(ctx, upsertCostOwnersQuery, "owners", batch,
			map[string]any{"run": run.ID, "ts": run.Timestamp, "tenant_id": run.TenantID}); err != nil {
			return fmt.Errorf("upserting amortization owners: %w", err)
		}
	}

	if len(lines) == 0 {
		return nil
	}
	if err := s.runWriteBatches(ctx, upsertCostLinesQuery, "lines", costLineBatch(lines), nil); err != nil {
		return fmt.Errorf("upserting amortized lines: %w", err)
	}
	return nil
}

// deleteAmortizedLines removes the period's existing amortized :CostLine nodes.
func (s *Store) deleteAmortizedLines(ctx context.Context, billingPeriod string) error {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "delete amortized lines")

	_, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(qctx, deleteAmortizedLinesQuery, map[string]any{"bp": billingPeriod})
		if err != nil {
			return nil, fmt.Errorf("running delete: %w", err)
		}
		if _, err := result.Consume(qctx); err != nil {
			return nil, fmt.Errorf("consuming result: %w", err)
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// reservationLumpExclusion is the single shared amortized-view exclusion predicate
// spliced into both sumAmortizedViewQuery and costRollupQuery so the two queries
// count the same population and cannot drift. Refund lines are excluded with
// Purchase lines because the amortization pass nets them into P_order (purchaseByOrder).
const reservationLumpExclusion = "NOT (c.metric = 'actual' AND c.charge_type IN ['Purchase', 'Refund'] AND c.category = 'reservation')"

// sumAmortizedViewQuery computes the amortized FinOps view total for a period,
// broken down by cost category and by owning-resource component. Only actual
// *reservation* Purchase and Refund lines are EXCLUDED: that net reservation amount is
// re-expressed by the amortized lines (consumer used + waste + unmatched), so
// counting both would double the reservation spend. Non-reservation actual
// Purchases (e.g. Savings Plan / Marketplace) are NOT reservation buys and have no
// amortized re-expression, so they survive under their own resource as category
// 'other'. Both this query and tree.go's costRollupQuery count the SAME
// period-billed population regardless of live/archived status — the CostLine
// billing_period filter bounds the rows, not the resource status — and both queries
// are built from the shared reservationLumpExclusion const (single source of truth) so
// they cannot drift and the tree total ties to this reconciliation total.
var sumAmortizedViewQuery = fmt.Sprintf(`
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp})
WHERE %s
RETURN coalesce(c.category, 'other') AS category,
       coalesce(r.component, 'unassigned') AS component,
       c.amount AS amount
`, reservationLumpExclusion)

// SumAmortizedView returns the amortized-view total amount for a period and its
// per-category and per-component breakdowns. The total is the reconciliation gate
// for the amortization pass: it must equal the actual-view total (the reservation
// purchase amount is replaced, not double-counted).
func (s *Store) SumAmortizedView(ctx context.Context, billingPeriod string) (total float64, byCategory, byComponent map[string]float64, err error) {
	if cerr := ctx.Err(); cerr != nil {
		return 0, nil, nil, fmt.Errorf("context cancelled: %w", cerr)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "sum amortized view")

	byCategory = make(map[string]float64)
	byComponent = make(map[string]float64)

	_, err = session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, sumAmortizedViewQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running sum: %w", rerr)
		}
		for rows.Next(qctx) {
			rec := rows.Record()
			amount := asFloat(mustGet(rec, "amount"))
			byCategory[asString(mustGet(rec, "category"))] += amount
			byComponent[asString(mustGet(rec, "component"))] += amount
			total += amount
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return nil, nil
	})
	if err != nil {
		return 0, nil, nil, fmt.Errorf("sum amortized view: %w", err)
	}
	return total, byCategory, byComponent, nil
}

// sumActualCostBySubQuery returns the per-subscription actual-cost amount for a
// period, grouped by the owning resource's subscription_id (blank coalesces to
// ”). Only metric='actual' lines are counted — the billed figure that ties to
// the per-subscription Excel oracle (amortized re-expressions are excluded).
const sumActualCostBySubQuery = `
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
RETURN coalesce(r.subscription_id, '') AS sub, sum(c.amount) AS amount
`

// SumActualCostBySubscription returns the actual (billed) amount per subscription for a
// billing period — keyed by the owning resource's lowercased subscription_id (blank
// coalesces to "") — plus the grand total. The grand total EXCLUDES the blank-
// subscription ("") bucket; that "" key stays present in bySub. Excluding it keeps a
// non-empty blank-sub bucket from offsetting a per-subscription miss in the aggregate
// reconcile check — the misrouted amount instead surfaces as its own failing line via
// the reconcile per-subscription gate. It is the reconcile command's per-subscription
// join input against the Excel oracle.
func (s *Store) SumActualCostBySubscription(ctx context.Context, billingPeriod string) (bySub map[string]float64, total float64, err error) {
	if cerr := ctx.Err(); cerr != nil {
		return nil, 0, fmt.Errorf("context cancelled: %w", cerr)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "sum actual cost by subscription")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, sumActualCostBySubQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running sum: %w", rerr)
		}
		out := make(map[string]float64)
		for rows.Next(qctx) {
			rec := rows.Record()
			out[asString(mustGet(rec, "sub"))] = asFloat(mustGet(rec, "amount"))
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("sum actual cost by subscription: %w", err)
	}

	bySub, _ = result.(map[string]float64)
	for sub, amount := range bySub {
		if sub == "" {
			continue
		}
		total += amount
	}
	return bySub, total, nil
}

// mustGet reads a named record value, tolerating absence (returns nil) so the
// asString/asFloat coercers can apply their own zero-value defaults.
func mustGet(rec *neo4jdriver.Record, key string) any {
	v, _ := rec.Get(key)
	return v
}

// asString coerces a record value to a string.
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// asFloat coerces the numeric values the driver returns to float64.
func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	default:
		return 0
	}
}
