package neo4j

import (
	"context"
	"fmt"
	"sort"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

var (
	_ port.ReservationUtilisationWriter = (*Store)(nil)
	_ port.BudgetReader                 = (*Store)(nil)
	_ port.ReservationUtilisationReader = (*Store)(nil)
)

const reservationUtilisationQuery = `
MATCH (u:ReservationUtilisation {billing_period: $bp})
RETURN u.key AS key, u.order_id AS order_id, u.sku AS sku, u.purchase_amount AS purchase_amount,
       u.used_amount AS used_amount, u.waste_amount AS waste_amount, u.util_pct AS util_pct,
       u.currency AS currency, u.expiry_date AS expiry_date, u.provisioning_state AS provisioning_state
`

// ReservationUtilisation implements port.BudgetReader. A missing expiry_date reads as
// the zero time; a malformed one is an error. Rows are collected by key so a driver
// retry of the read rebuilds rather than duplicates them.
func (s *Store) ReservationUtilisation(ctx context.Context, billingPeriod string) ([]model.ReservationUtilisation, error) {
	byKey := make(map[string]model.ReservationUtilisation)
	err := s.read(ctx, "reservation utilisation", reservationUtilisationQuery, map[string]any{"bp": billingPeriod},
		func(rec *neo4jdriver.Record) error {
			get := func(k string) any { v, _ := rec.Get(k); return v }
			row := model.ReservationUtilisation{
				Key:               asString(get("key")),
				OrderID:           asString(get("order_id")),
				BillingPeriod:     billingPeriod,
				SKU:               asString(get("sku")),
				Purchase:          asFloat(get("purchase_amount")),
				Used:              asFloat(get("used_amount")),
				Waste:             asFloat(get("waste_amount")),
				UtilPct:           asFloat(get("util_pct")),
				Currency:          asString(get("currency")),
				ProvisioningState: asString(get("provisioning_state")),
			}
			if raw := asString(get("expiry_date")); raw != "" {
				d, err := time.Parse(time.DateOnly, raw)
				if err != nil {
					return fmt.Errorf("reservation utilisation %s: parsing expiry_date: %w", row.Key, err)
				}
				row.ExpiryDate = d
			}
			byKey[row.Key] = row
			return nil
		})
	if err != nil {
		return nil, err
	}
	out := make([]model.ReservationUtilisation, 0, len(byKey))
	for _, row := range byKey {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OrderID < out[j].OrderID })
	return out, nil
}

// allReservationUtilisationQuery reads the fields the utilisation API serves, every month.
const allReservationUtilisationQuery = `
MATCH (u:ReservationUtilisation)
RETURN u.key AS key, u.order_id AS order_id, u.billing_period AS billing_period, u.sku AS sku,
       u.purchase_amount AS purchase_amount, u.used_amount AS used_amount, u.waste_amount AS waste_amount,
       u.util_pct AS util_pct, u.currency AS currency
`

// AllReservationUtilisation implements port.ReservationUtilisationReader. Rows are
// collected by key so a driver retry of the read cannot duplicate them; expiry_date
// and provisioning_state are not read (nothing serves them).
func (s *Store) AllReservationUtilisation(ctx context.Context) ([]model.ReservationUtilisation, error) {
	byKey := make(map[string]model.ReservationUtilisation)
	err := s.read(ctx, "reservation utilisation", allReservationUtilisationQuery, nil,
		func(rec *neo4jdriver.Record) error {
			row, err := utilisationRow(func(k string) any { v, _ := rec.Get(k); return v })
			if err != nil {
				return err
			}
			byKey[row.Key] = row
			return nil
		})
	if err != nil {
		return nil, err
	}
	rows := make([]model.ReservationUtilisation, 0, len(byKey))
	for _, r := range byKey {
		rows = append(rows, r)
	}
	return rows, nil
}

// utilisationRow maps one allReservationUtilisationQuery record (read through get) to
// a row. A null or empty key, order_id or billing_period is an error: grouping and
// the by-key retry guard depend on them, and "" would silently merge distinct rows.
func utilisationRow(get func(string) any) (model.ReservationUtilisation, error) {
	row := model.ReservationUtilisation{
		Key:           asString(get("key")),
		OrderID:       asString(get("order_id")),
		BillingPeriod: asString(get("billing_period")),
		SKU:           asString(get("sku")),
		Purchase:      asFloat(get("purchase_amount")),
		Used:          asFloat(get("used_amount")),
		Waste:         asFloat(get("waste_amount")),
		UtilPct:       asFloat(get("util_pct")),
		Currency:      asString(get("currency")),
	}
	if row.Key == "" || row.OrderID == "" || row.BillingPeriod == "" {
		return model.ReservationUtilisation{}, fmt.Errorf("reservation utilisation row %q: missing key, order_id or billing_period (order_id %q, billing_period %q)",
			row.Key, row.OrderID, row.BillingPeriod)
	}
	return row, nil
}

// replaceReservationUtilisationQuery first deletes the period's nodes whose key is not
// in the new set (an order that dropped out on re-sync), then MERGEs the new rows,
// overwriting every property so a re-sync converges. One statement, so one
// transaction. count(*) always yields one row, so the UNWIND runs even when nothing
// was deleted; an empty $rows deletes the whole period and writes nothing. A null
// expiry_date removes the property.
const replaceReservationUtilisationQuery = `
OPTIONAL MATCH (old:ReservationUtilisation {billing_period: $bp})
WHERE NOT old.key IN $keys
DETACH DELETE old
WITH count(*) AS swept
UNWIND $rows AS row
MERGE (u:ReservationUtilisation {key: row.key})
SET u.order_id           = row.order_id,
    u.billing_period     = row.billing_period,
    u.sku                = row.sku,
    u.purchase_amount       = row.purchase_amount,
    u.used_amount           = row.used_amount,
    u.waste_amount          = row.waste_amount,
    u.util_pct           = row.util_pct,
    u.currency           = row.currency,
    u.expiry_date        = row.expiry_date,
    u.provisioning_state = row.provisioning_state
`

// UpsertReservationUtilisation implements port.ReservationUtilisationWriter.
// expiry_date is written as an ISO date string (YYYY-MM-DD), or null when unknown.
// A row from another billing period is rejected before anything is written.
func (s *Store) UpsertReservationUtilisation(ctx context.Context, billingPeriod string, rows []model.ReservationUtilisation) error {
	keys := make([]string, 0, len(rows))
	batch := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		if r.BillingPeriod != billingPeriod {
			return fmt.Errorf("reservation utilisation row %s is for %s, not %s", r.Key, r.BillingPeriod, billingPeriod)
		}
		var expiry any
		if !r.ExpiryDate.IsZero() {
			expiry = r.ExpiryDate.UTC().Format(time.DateOnly)
		}
		keys = append(keys, r.Key)
		batch = append(batch, map[string]any{
			"key":                r.Key,
			"order_id":           r.OrderID,
			"billing_period":     r.BillingPeriod,
			"sku":                r.SKU,
			"purchase_amount":    r.Purchase,
			"used_amount":        r.Used,
			"waste_amount":       r.Waste,
			"util_pct":           r.UtilPct,
			"currency":           r.Currency,
			"expiry_date":        expiry,
			"provisioning_state": r.ProvisioningState,
		})
	}
	return s.write(ctx, "replace reservation utilisation", replaceReservationUtilisationQuery,
		map[string]any{"bp": billingPeriod, "keys": keys, "rows": batch})
}
