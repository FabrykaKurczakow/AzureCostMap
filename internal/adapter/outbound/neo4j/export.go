package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var _ port.CostExportReader = (*Store)(nil)

// costExportQuery returns every :CostLine of a billing period once, anchored on the
// line (not the owner) so a line with no INCURS owner is still seen, and with the
// owner and subscription counts the reader checks. The subscription is collapsed
// per line, so the variable-length CONTAINS match cannot multiply rows; its
// OPTIONAL MATCH keeps lines whose owner has no subscription (savings-plan purchase
// stub, tenant-level m365). Owner fields and their defaults mirror costRollupQuery.
// in_amortized_view is the third splice of the shared reservationLumpExclusion; a
// null predicate counts as false, as it does in the WHERE of the two sum queries.
var costExportQuery = fmt.Sprintf(`
MATCH (c:CostLine {billing_period: $bp})
OPTIONAL MATCH (o)-[:INCURS]->(c)
WITH c, collect(o) AS owners
WITH c, owners,
     CASE WHEN size(owners) = 1 AND 'AzureResource' IN labels(owners[0]) THEN owners[0] END AS r
OPTIONAL MATCH (s:Subscription)-[:CONTAINS*1..2]->(r)
WITH c, size(owners) AS owner_count, r, collect(DISTINCT s) AS subs
RETURN c.key                                AS key,
       owner_count,
       r IS NOT NULL                        AS owner_ok,
       size(subs)                           AS sub_count,
       coalesce(c.billing_period, '')       AS billing_period,
       coalesce(c.metric, '')               AS metric,
       coalesce(c.charge_type, '')          AS charge_type,
       coalesce(c.category, '')             AS category,
       coalesce(c.pricing_category, '')     AS pricing_category,
       coalesce(c.commitment_id, '')        AS commitment_id,
       coalesce(c.commitment_type, '')      AS commitment_type,
       coalesce(c.commitment_status, '')    AS commitment_status,
       c.amount                             AS amount,
       coalesce(c.currency, '')             AS currency,
       coalesce(r.resource_id, '')          AS owner_id,
       coalesce(r.type, '')                 AS owner_type,
       coalesce(r.name, r.resource_id, '')  AS owner_name,
       coalesce(r.location, '')             AS location,
       coalesce(r.environment, 'unknown')   AS environment,
       coalesce(r.solution, 'unknown')      AS solution,
       coalesce(r.component, 'unassigned')  AS component,
       coalesce(r.subscription_id, '')      AS subscription_id,
       coalesce(subs[0].name, '')           AS subscription_name,
       coalesce(r.tags_json, '')            AS tags_json,
       coalesce((%s), false) AS in_amortized_view
ORDER BY key
`, reservationLumpExclusion)

// CostExportRows returns every :CostLine of the billing period exactly once with its
// owner (type and name resolved per owner kind), the owner's subscription and the
// amortized-view flag. It fails, naming the line's key, when a line does not have
// exactly one :AzureResource INCURS owner or its owner sits under more than one
// subscription: either would drop or double the line in every export total.
func (s *Store) CostExportRows(ctx context.Context, billingPeriod string) ([]model.CostExportRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "cost export rows")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		records, err := tx.Run(qctx, costExportQuery, map[string]any{"bp": billingPeriod})
		if err != nil {
			return nil, fmt.Errorf("running cost export: %w", err)
		}
		var rows []model.CostExportRow
		for records.Next(qctx) {
			row, err := costExportRow(records.Record())
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
		if err := records.Err(); err != nil {
			return nil, fmt.Errorf("iterating cost export rows: %w", err)
		}
		return rows, nil
	})
	if err != nil {
		return nil, fmt.Errorf("cost export rows for %s: %w", billingPeriod, err)
	}
	rows, _ := result.([]model.CostExportRow)
	return rows, nil
}

// costExportRow checks one costExportQuery record and converts it to a row.
func costExportRow(rec *neo4jdriver.Record) (model.CostExportRow, error) {
	key := asString(mustGet(rec, "key"))
	owners, _ := mustGet(rec, "owner_count").(int64)
	if owners != 1 {
		return model.CostExportRow{}, fmt.Errorf("cost line %q has %d INCURS owners, want exactly 1", key, owners)
	}
	if ok, _ := mustGet(rec, "owner_ok").(bool); !ok {
		return model.CostExportRow{}, fmt.Errorf("cost line %q: INCURS owner is not an :AzureResource", key)
	}
	if subs, _ := mustGet(rec, "sub_count").(int64); subs > 1 {
		return model.CostExportRow{}, fmt.Errorf("cost line %q: owner sits under %d subscriptions, want at most 1", key, subs)
	}
	inView, _ := mustGet(rec, "in_amortized_view").(bool)
	ownerID := asString(mustGet(rec, "owner_id"))
	_, ownerType, ownerName := model.ResolveExportOwner(ownerID,
		asString(mustGet(rec, "owner_type")), asString(mustGet(rec, "owner_name")))
	return model.CostExportRow{
		Key:              key,
		BillingPeriod:    asString(mustGet(rec, "billing_period")),
		Metric:           asString(mustGet(rec, "metric")),
		ChargeType:       asString(mustGet(rec, "charge_type")),
		Category:         asString(mustGet(rec, "category")),
		PricingCategory:  asString(mustGet(rec, "pricing_category")),
		CommitmentID:     asString(mustGet(rec, "commitment_id")),
		CommitmentType:   asString(mustGet(rec, "commitment_type")),
		CommitmentStatus: asString(mustGet(rec, "commitment_status")),
		Amount:           asFloat(mustGet(rec, "amount")),
		Currency:         asString(mustGet(rec, "currency")),
		OwnerID:          ownerID,
		OwnerType:        ownerType,
		OwnerName:        ownerName,
		Location:         asString(mustGet(rec, "location")),
		Environment:      asString(mustGet(rec, "environment")),
		Solution:         asString(mustGet(rec, "solution")),
		Component:        asString(mustGet(rec, "component")),
		SubscriptionID:   asString(mustGet(rec, "subscription_id")),
		SubscriptionName: asString(mustGet(rec, "subscription_name")),
		InAmortizedView:  inView,
		TagsJSON:         asString(mustGet(rec, "tags_json")),
	}, nil
}
