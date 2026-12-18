package neo4j

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const replaceReservationPurchasesQuery = `
MERGE (p:ReservationPurchases {billing_period: $bp})
SET p.order_ids   = $order_ids,
    p.amounts = $amounts,
    p.updated_at  = datetime()
`

const reservationPurchasesQuery = `
MATCH (p:ReservationPurchases {billing_period: $bp})
RETURN p.order_ids AS order_ids, p.amounts AS amounts
`

// reservationAmortizedByEnvQuery groups the period's amortized reservation lines
// (consumer, waste, unmatched) by order id and owning-resource environment.
const reservationAmortizedByEnvQuery = `
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'amortized', category: 'reservation'})
WHERE coalesce(c.reservation_id, '') <> ''
RETURN c.reservation_id AS rid, coalesce(r.environment, 'unknown') AS env, sum(c.amount) AS amount
`

const replaceMonthForecastQuery = `
MERGE (f:MonthForecast {billing_period: $bp})
SET f.data_through_day            = $n,
    f.days_in_month               = $days,
    f.usage_through_day_amount       = $through,
    f.usage_mtd_amount               = $mtd,
    f.pending_status              = $status,
    f.pending_order_ids           = $order_ids,
    f.pending_amounts         = $amounts,
    f.pending_by_environment_json = $by_env,
    f.updated_at                  = datetime()
`

const deleteMonthForecastQuery = `
MATCH (f:MonthForecast {billing_period: $bp})
DETACH DELETE f
`

const monthForecastQuery = `
MATCH (f:MonthForecast {billing_period: $bp})
RETURN f.data_through_day AS n, f.days_in_month AS days, f.usage_through_day_amount AS through,
       f.usage_mtd_amount AS mtd, f.pending_status AS status, f.pending_order_ids AS order_ids,
       f.pending_amounts AS amounts, f.pending_by_environment_json AS by_env
`

// ReplaceReservationPurchases implements port.GraphStore. Orders are written sorted
// so the record is deterministic.
func (s *Store) ReplaceReservationPurchases(ctx context.Context, billingPeriod string, byOrder map[string]float64) error {
	ids := make([]string, 0, len(byOrder))
	for id := range byOrder {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	amounts := make([]float64, 0, len(ids))
	for _, id := range ids {
		amounts = append(amounts, byOrder[id])
	}
	return s.write(ctx, "replace reservation purchases", replaceReservationPurchasesQuery,
		map[string]any{"bp": billingPeriod, "order_ids": ids, "amounts": amounts})
}

// ReservationPurchases implements port.GraphStore.
func (s *Store) ReservationPurchases(ctx context.Context, billingPeriod string) (byOrder map[string]float64, found bool, err error) {
	err = s.read(ctx, "reservation purchases", reservationPurchasesQuery, map[string]any{"bp": billingPeriod},
		func(rec *neo4jdriver.Record) error {
			idsRaw, _ := rec.Get("order_ids")
			amountsRaw, _ := rec.Get("amounts")
			ids, amounts := asStringSlice(idsRaw), asFloatSlice(amountsRaw)
			if len(ids) != len(amounts) {
				return fmt.Errorf("reservation purchases for %s: %d order ids vs %d amounts", billingPeriod, len(ids), len(amounts))
			}
			byOrder = make(map[string]float64, len(ids))
			for i, id := range ids {
				byOrder[id] = amounts[i]
			}
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	return byOrder, byOrder != nil, nil
}

// ReservationAmortizedByEnvironment implements port.GraphStore.
func (s *Store) ReservationAmortizedByEnvironment(ctx context.Context, billingPeriod string) (map[string]map[string]float64, error) {
	out := make(map[string]map[string]float64)
	err := s.read(ctx, "reservation amortized by environment", reservationAmortizedByEnvQuery, map[string]any{"bp": billingPeriod},
		func(rec *neo4jdriver.Record) error {
			rid, _ := rec.Get("rid")
			env, _ := rec.Get("env")
			amount, _ := rec.Get("amount")
			id := asString(rid)
			if out[id] == nil {
				out[id] = make(map[string]float64)
			}
			out[id][asString(env)] = asFloat(amount) // (rid, env) is unique per row: retry-safe
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReplaceMonthForecast implements port.GraphStore.
func (s *Store) ReplaceMonthForecast(ctx context.Context, f model.MonthForecast) error {
	ids := make([]string, 0, len(f.PendingOrders))
	amounts := make([]float64, 0, len(f.PendingOrders))
	for _, p := range f.PendingOrders {
		ids = append(ids, p.OrderID)
		amounts = append(amounts, p.Amount)
	}
	byEnv := f.PendingByEnvironment
	if byEnv == nil {
		byEnv = map[string]float64{}
	}
	byEnvJSON, err := json.Marshal(byEnv)
	if err != nil {
		return fmt.Errorf("marshaling pending by environment: %w", err)
	}
	return s.write(ctx, "replace month forecast", replaceMonthForecastQuery, map[string]any{
		"bp": f.BillingPeriod, "n": f.DataThroughDay, "days": f.DaysInMonth,
		"through": f.UsageThroughDay, "mtd": f.UsageMTD, "status": f.PendingStatus,
		"order_ids": ids, "amounts": amounts, "by_env": string(byEnvJSON),
	})
}

// DeleteMonthForecast implements port.GraphStore.
func (s *Store) DeleteMonthForecast(ctx context.Context, billingPeriod string) error {
	return s.write(ctx, "delete month forecast", deleteMonthForecastQuery, map[string]any{"bp": billingPeriod})
}

// MonthForecast implements port.TreeReader; nil when the period has no forecast.
func (s *Store) MonthForecast(ctx context.Context, billingPeriod string) (*model.MonthForecast, error) {
	var out *model.MonthForecast
	err := s.read(ctx, "month forecast", monthForecastQuery, map[string]any{"bp": billingPeriod},
		func(rec *neo4jdriver.Record) error {
			get := func(k string) any { v, _ := rec.Get(k); return v }
			ids, amounts := asStringSlice(get("order_ids")), asFloatSlice(get("amounts"))
			if len(ids) != len(amounts) {
				return fmt.Errorf("month forecast for %s: %d pending order ids vs %d amounts", billingPeriod, len(ids), len(amounts))
			}
			f := model.MonthForecast{
				BillingPeriod:        billingPeriod,
				DataThroughDay:       asInt(get("n")),
				DaysInMonth:          asInt(get("days")),
				UsageThroughDay:      asFloat(get("through")),
				UsageMTD:             asFloat(get("mtd")),
				PendingStatus:        asString(get("status")),
				PendingByEnvironment: map[string]float64{},
			}
			for i, id := range ids {
				f.PendingOrders = append(f.PendingOrders, model.PendingReservation{OrderID: id, Amount: amounts[i]})
			}
			if raw := asString(get("by_env")); raw != "" {
				if err := json.Unmarshal([]byte(raw), &f.PendingByEnvironment); err != nil {
					return fmt.Errorf("decoding pending by environment for %s: %w", billingPeriod, err)
				}
			}
			out = &f
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// write runs one write statement in its own queryTimeout-bounded transaction.
func (s *Store) write(ctx context.Context, op, query string, params map[string]any) error {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, op)

	_, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(qctx, query, params)
		if err != nil {
			return nil, fmt.Errorf("running %s: %w", op, err)
		}
		if _, err := result.Consume(qctx); err != nil {
			return nil, fmt.Errorf("consuming %s: %w", op, err)
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

// read runs one read statement and hands each record to each. The transaction
// function may be retried by the driver, so each must tolerate a re-run (the
// callers here only overwrite or rebuild their result).
func (s *Store) read(ctx context.Context, op, query string, params map[string]any, each func(*neo4jdriver.Record) error) error {
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database, AccessMode: neo4jdriver.AccessModeRead})
	defer closeSession(qctx, session, op)

	_, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		records, err := tx.Run(qctx, query, params)
		if err != nil {
			return nil, fmt.Errorf("running %s: %w", op, err)
		}
		for records.Next(qctx) {
			if err := each(records.Record()); err != nil {
				return nil, err
			}
		}
		return nil, records.Err()
	})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}
