package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// Census returns node counts for the current graph. Counts are read in a single
// read transaction so they reflect one consistent snapshot.
func (s *Store) Census(ctx context.Context) (model.Census, error) {
	if err := ctx.Err(); err != nil {
		return model.Census{}, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	const query = `
		CALL {
			MATCH (t:Tenant) RETURN count(t) AS tenants
		}
		CALL {
			MATCH (s:Subscription) RETURN count(s) AS subscriptions
		}
		CALL {
			MATCH (g:ResourceGroup) RETURN count(g) AS resource_groups
		}
		CALL {
			MATCH (g:ResourceGroup) WHERE g.status = 'live' RETURN count(g) AS live_resource_groups
		}
		CALL {
			MATCH (r:AzureResource) RETURN count(r) AS resources
		}
		CALL {
			MATCH (r:AzureResource) WHERE r.status = 'live' RETURN count(r) AS live_resources
		}
		CALL {
			MATCH (r:AzureResource) WHERE NOT ()-[:CONTAINS]->(r) RETURN count(r) AS orphans
		}
		RETURN tenants, subscriptions, resource_groups, live_resource_groups,
		       resources, live_resources, orphans
	`

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "census")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, query, nil)
		if err != nil {
			return nil, fmt.Errorf("running census: %w", err)
		}
		rec, err := rows.Single(qctx)
		if err != nil {
			return nil, fmt.Errorf("reading census: %w", err)
		}
		summary := model.Census{
			Tenants:            recInt(rec, "tenants"),
			Subscriptions:      recInt(rec, "subscriptions"),
			ResourceGroups:     recInt(rec, "resource_groups"),
			LiveResourceGroups: recInt(rec, "live_resource_groups"),
			Resources:          recInt(rec, "resources"),
			LiveResources:      recInt(rec, "live_resources"),
			Orphans:            recInt(rec, "orphans"),
		}
		return summary, nil
	})
	if err != nil {
		return model.Census{}, fmt.Errorf("census: %w", err)
	}
	summary, _ := result.(model.Census)
	return summary, nil
}

// recInt reads an int-typed field from a record.
func recInt(rec *neo4jdriver.Record, key string) int {
	v, _ := rec.Get(key)
	return asInt(v)
}

// asInt coerces the int-like values the Neo4j driver returns (typically int64) to
// a Go int. Negative results clip to 0 — counts cannot be negative.
func asInt(v any) int {
	switch n := v.(type) {
	case int64:
		if n < 0 {
			return 0
		}
		return int(n)
	case int:
		if n < 0 {
			return 0
		}
		return n
	case float64:
		if n < 0 {
			return 0
		}
		return int(n)
	default:
		return 0
	}
}
