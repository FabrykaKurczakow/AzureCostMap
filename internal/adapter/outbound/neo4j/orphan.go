package neo4j

import (
	"context"
	"fmt"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	dbtype "github.com/neo4j/neo4j-go-driver/v6/neo4j/dbtype"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// orphanDiskCandidatesQuery returns every live managed disk in the graph together with
// its per-line actual cost for the billing period.
//
// The cost aggregation runs inside a CALL { WITH d ... } subquery so it produces
// exactly ONE row per disk: the collect() over the disk's :CostLine matches is
// fully contained in the subquery, so adding the disk's scalar signal columns to
// the OUTER RETURN does NOT multiply the cost rows — there is no cross-product
// fan-out (a disk with three cost lines yields one outer row carrying a
// three-element amounts list, not three rows). The inner match is OPTIONAL MATCH
// on purpose: a plain MATCH would return zero subquery rows for a cost-less disk
// and DROP that disk from the outer result; OPTIONAL MATCH keeps it (collect()
// over zero optional rows yields an empty list). Raw per-line amounts are returned
// as a list rather than a Cypher sum() so the SERVICE can sum them through
// model.Money (currency-checked, drift-free, failing loudly on a mismatch)
// instead of trusting an unchecked aggregate.
const orphanDiskCandidatesQuery = `
MATCH (d:AzureResource)
WHERE d.type = 'microsoft.compute/disks' AND coalesce(d.status,'live') = 'live'
CALL {
  WITH d
  OPTIONAL MATCH (d)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
  RETURN collect(c.amount) AS amounts, [x IN collect(c) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies
}
RETURN d.resource_id AS resource_id,
       coalesce(d.name,'') AS name,
       coalesce(d.managed_by,'') AS managed_by,
       coalesce(d.disk_state,'') AS disk_state,
       coalesce(d.last_ownership_update_time,'') AS last_ownership_update_time,
       coalesce(d.subscription_id,'') AS subscription_id,
       coalesce(d.resource_group,'') AS resource_group,
       d.first_seen_at AS first_seen_at,
       amounts, currencies
`

// OrphanDiskCandidates returns every live managed disk (microsoft.compute/disks) in the
// graph with its per-line actual cost for billingPeriod. The store applies no
// attachment/age filter — it returns ALL live disks of the type; the application layer
// applies the orphan predicate and age threshold. Cost amounts are returned as raw
// per-line lists (no Cypher sum) so the service sums them through model.Money.
func (s *Store) OrphanDiskCandidates(ctx context.Context, billingPeriod string) ([]model.OrphanDiskCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "orphan disk candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, orphanDiskCandidatesQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.OrphanDiskCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			firstSeen, _ := asTime(mustGet(rec, "first_seen_at"))
			out = append(out, model.OrphanDiskCandidate{
				ResourceID:              asString(mustGet(rec, "resource_id")),
				Name:                    asString(mustGet(rec, "name")),
				ManagedBy:               asString(mustGet(rec, "managed_by")),
				DiskState:               asString(mustGet(rec, "disk_state")),
				LastOwnershipUpdateTime: asString(mustGet(rec, "last_ownership_update_time")),
				SubscriptionID:          asString(mustGet(rec, "subscription_id")),
				ResourceGroup:           asString(mustGet(rec, "resource_group")),
				FirstSeenAt:             firstSeen,
				CostAmounts:             asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies:          asStringSlice(mustGet(rec, "currencies")),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("orphan disk candidates: %w", err)
	}
	cands, _ := result.([]model.OrphanDiskCandidate)
	return cands, nil
}

// orphanPublicIPCandidatesQuery returns every live public IP address in the graph
// together with its per-line actual cost for the billing period.
//
// The cost aggregation runs inside a CALL { WITH n ... } subquery so it produces
// exactly ONE row per IP: the collect() over the IP's :CostLine matches is fully
// contained in the subquery, so adding the IP's scalar signal columns to the OUTER
// RETURN does NOT multiply the cost rows (no cross-product fan-out — an IP with
// three cost lines yields one outer row carrying a three-element amounts list, not
// three rows). The inner match is OPTIONAL on purpose: a plain MATCH would drop a
// cost-less IP. Raw per-line amounts are returned as a list (not a Cypher sum) so
// the SERVICE sums them through model.Money (currency-checked, drift-free,
// failing loudly on a mismatch).
const orphanPublicIPCandidatesQuery = `
MATCH (n:AzureResource)
WHERE n.type = 'microsoft.network/publicipaddresses' AND coalesce(n.status,'live') = 'live'
CALL {
  WITH n
  OPTIONAL MATCH (n)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
  RETURN collect(c.amount) AS amounts, [x IN collect(c) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies
}
RETURN n.resource_id AS resource_id,
       coalesce(n.name,'') AS name,
       coalesce(n.pip_unassociated,false) AS pip_unassociated,
       coalesce(n.pip_sku_name,'') AS pip_sku_name,
       coalesce(n.subscription_id,'') AS subscription_id,
       coalesce(n.resource_group,'') AS resource_group,
       n.first_seen_at AS first_seen_at,
       amounts, currencies
`

// OrphanPublicIPCandidates returns every live public IP (microsoft.network/
// publicipaddresses) in the graph with its per-line actual cost for billingPeriod.
// The store applies no association filter — it returns ALL live public IPs of the type;
// the application layer applies the unassociated predicate. Cost amounts are
// returned as raw per-line lists (no Cypher sum) so the service sums them through
// model.Money; the no-fan-out CALL{} subquery keeps exactly one row per IP so the
// parallel amounts/currencies lists carry every cost line exactly once.
func (s *Store) OrphanPublicIPCandidates(ctx context.Context, billingPeriod string) ([]model.PublicIPCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "orphan public-ip candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, orphanPublicIPCandidatesQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.PublicIPCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			firstSeen, _ := asTime(mustGet(rec, "first_seen_at"))
			out = append(out, model.PublicIPCandidate{
				ResourceID:     asString(mustGet(rec, "resource_id")),
				Name:           asString(mustGet(rec, "name")),
				Unassociated:   asBool(mustGet(rec, "pip_unassociated")),
				SKUName:        asString(mustGet(rec, "pip_sku_name")),
				SubscriptionID: asString(mustGet(rec, "subscription_id")),
				ResourceGroup:  asString(mustGet(rec, "resource_group")),
				FirstSeenAt:    firstSeen,
				CostAmounts:    asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies: asStringSlice(mustGet(rec, "currencies")),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("orphan public-ip candidates: %w", err)
	}
	cands, _ := result.([]model.PublicIPCandidate)
	return cands, nil
}

// orphanLoadBalancerCandidatesQuery returns every live load balancer in the graph
// together with its per-line actual cost for the billing period.
//
// The cost aggregation runs inside a CALL { WITH n ... } subquery so it produces
// exactly ONE row per load balancer: the collect() over the LB's :CostLine matches
// is fully contained in the subquery, so adding the LB's scalar signal column to the
// OUTER RETURN does NOT multiply the cost rows (no cross-product fan-out). The inner
// match is OPTIONAL on purpose so a cost-less LB is kept. Raw per-line amounts are
// returned as a list (not a Cypher sum) so the SERVICE sums them through model.Money
// (currency-checked, drift-free, failing loudly on a mismatch).
const orphanLoadBalancerCandidatesQuery = `
MATCH (n:AzureResource)
WHERE n.type = 'microsoft.network/loadbalancers' AND coalesce(n.status,'live') = 'live'
CALL {
  WITH n
  OPTIONAL MATCH (n)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
  RETURN collect(c.amount) AS amounts, [x IN collect(c) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies
}
RETURN n.resource_id AS resource_id,
       coalesce(n.name,'') AS name,
       coalesce(n.lb_backend_pool_count,0) AS lb_backend_pool_count,
       coalesce(n.lb_inbound_rule_count,0) AS lb_inbound_rule_count,
       coalesce(n.lb_outbound_rule_count,0) AS lb_outbound_rule_count,
       coalesce(n.subscription_id,'') AS subscription_id,
       coalesce(n.resource_group,'') AS resource_group,
       n.first_seen_at AS first_seen_at,
       amounts, currencies
`

// OrphanLoadBalancerCandidates returns every live load balancer (microsoft.network/
// loadbalancers) in the graph with its per-line actual cost for billingPeriod. The
// store applies no emptiness filter — it returns ALL live load balancers of the type; the
// application layer applies the empty predicate. Cost amounts are returned as raw
// per-line lists (no Cypher sum) so the service sums them through model.Money; the
// no-fan-out CALL{} subquery keeps exactly one row per LB so the parallel
// amounts/currencies lists carry every cost line exactly once.
func (s *Store) OrphanLoadBalancerCandidates(ctx context.Context, billingPeriod string) ([]model.LoadBalancerCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "orphan load-balancer candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, orphanLoadBalancerCandidatesQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.LoadBalancerCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			firstSeen, _ := asTime(mustGet(rec, "first_seen_at"))
			out = append(out, model.LoadBalancerCandidate{
				ResourceID:        asString(mustGet(rec, "resource_id")),
				Name:              asString(mustGet(rec, "name")),
				BackendPoolCount:  asInt64(mustGet(rec, "lb_backend_pool_count")),
				InboundRuleCount:  asInt64(mustGet(rec, "lb_inbound_rule_count")),
				OutboundRuleCount: asInt64(mustGet(rec, "lb_outbound_rule_count")),
				SubscriptionID:    asString(mustGet(rec, "subscription_id")),
				ResourceGroup:     asString(mustGet(rec, "resource_group")),
				FirstSeenAt:       firstSeen,
				CostAmounts:       asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies:    asStringSlice(mustGet(rec, "currencies")),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("orphan load-balancer candidates: %w", err)
	}
	cands, _ := result.([]model.LoadBalancerCandidate)
	return cands, nil
}

// orphanSnapshotCandidatesQuery returns every live managed-disk snapshot in the graph
// together with its per-line actual cost for the billing period.
//
// The cost aggregation runs inside a CALL { WITH n ... } subquery so it produces
// exactly ONE row per snapshot: the collect() over the snapshot's :CostLine matches
// is fully contained in the subquery, so adding the snapshot's scalar signal columns
// to the OUTER RETURN does NOT multiply the cost rows (no cross-product fan-out). The
// inner match is OPTIONAL on purpose so a cost-less snapshot is kept. Raw per-line
// amounts are returned as a list (not a Cypher sum) so the SERVICE sums them through
// model.Money (currency-checked, drift-free, failing loudly on a mismatch).
const orphanSnapshotCandidatesQuery = `
MATCH (n:AzureResource)
WHERE n.type = 'microsoft.compute/snapshots' AND coalesce(n.status,'live') = 'live'
CALL {
  WITH n
  OPTIONAL MATCH (n)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
  RETURN collect(c.amount) AS amounts, [x IN collect(c) WHERE x.amount IS NOT NULL | coalesce(x.currency,'')] AS currencies
}
RETURN n.resource_id AS resource_id,
       coalesce(n.name,'') AS name,
       coalesce(n.snapshot_time_created,'') AS snapshot_time_created,
       coalesce(n.snapshot_sku_tier,'') AS snapshot_sku_tier,
       coalesce(n.snapshot_source_disk_id,'') AS snapshot_source_disk_id,
       coalesce(n.subscription_id,'') AS subscription_id,
       coalesce(n.resource_group,'') AS resource_group,
       n.first_seen_at AS first_seen_at,
       amounts, currencies
`

// OrphanSnapshotCandidates returns every live managed-disk snapshot (microsoft.compute/
// snapshots) in the graph with its per-line actual cost for billingPeriod. The store
// applies no age or tier filter — it returns ALL live snapshots of the type; the
// application layer applies the stale/premium predicate and threshold. Cost amounts
// are returned as raw per-line lists (no Cypher sum) so the service sums them through
// model.Money; the no-fan-out CALL{} subquery keeps exactly one row per snapshot so
// the parallel amounts/currencies lists carry every cost line exactly once.
func (s *Store) OrphanSnapshotCandidates(ctx context.Context, billingPeriod string) ([]model.SnapshotCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "orphan snapshot candidates")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, orphanSnapshotCandidatesQuery, map[string]any{"bp": billingPeriod})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make([]model.SnapshotCandidate, 0)
		for rows.Next(qctx) {
			rec := rows.Record()
			firstSeen, _ := asTime(mustGet(rec, "first_seen_at"))
			out = append(out, model.SnapshotCandidate{
				ResourceID:     asString(mustGet(rec, "resource_id")),
				Name:           asString(mustGet(rec, "name")),
				TimeCreated:    asString(mustGet(rec, "snapshot_time_created")),
				SKUTier:        asString(mustGet(rec, "snapshot_sku_tier")),
				SourceDiskID:   asString(mustGet(rec, "snapshot_source_disk_id")),
				SubscriptionID: asString(mustGet(rec, "subscription_id")),
				ResourceGroup:  asString(mustGet(rec, "resource_group")),
				FirstSeenAt:    firstSeen,
				CostAmounts:    asFloatSlice(mustGet(rec, "amounts")),
				CostCurrencies: asStringSlice(mustGet(rec, "currencies")),
			})
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("orphan snapshot candidates: %w", err)
	}
	cands, _ := result.([]model.SnapshotCandidate)
	return cands, nil
}

// asBool coerces a Cypher boolean value to a bool, returning false for nil or a
// non-bool value.
func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// asInt64 coerces a Cypher integer value to an int64, returning 0 for nil or an
// unrecognized value. Neo4j returns integers as int64; int and float64 are accepted
// for robustness.
func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}

// asFloatSlice coerces a Cypher list value ([]any) to a []float64, applying asFloat
// to each element. A nil or non-list value yields a non-nil empty slice.
func asFloatSlice(v any) []float64 {
	items, ok := v.([]any)
	if !ok {
		return []float64{}
	}
	out := make([]float64, 0, len(items))
	for _, item := range items {
		out = append(out, asFloat(item))
	}
	return out
}

// asStringSlice coerces a Cypher list value ([]any) to a []string, applying
// asString to each element. A nil or non-list value yields a non-nil empty slice.
func asStringSlice(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, asString(item))
	}
	return out
}

// asTime coerces the temporal values the Neo4j driver returns to a time.Time. The
// driver may hand back a time.Time directly, or one of the dbtype temporal wrappers
// (LocalDateTime / Time / Date), each of which exposes a Time() accessor. A nil or
// unrecognized value yields the zero time and ok=false.
func asTime(v any) (time.Time, bool) {
	if v == nil {
		return time.Time{}, false
	}
	switch t := v.(type) {
	case time.Time:
		return t, true
	case dbtype.LocalDateTime:
		return t.Time(), true
	case dbtype.Time:
		return t.Time(), true
	case dbtype.Date:
		return t.Time(), true
	default:
		return time.Time{}, false
	}
}
