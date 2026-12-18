package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// findingContextQuery returns one row per requested id with its metric='actual' cost
// lines of the period: the raw amounts and currencies (summed by the caller through
// model.Money) and the reservation, compute-reservation and savings-plan line counts,
// keyed on pricing_category (model.PricingReservation / model.PricingSavingsPlan) and,
// for the compute gate, category. Both matches are OPTIONAL so an id with no lines or no
// node still gets a row (found tells them apart); collect(c) drops the null match, so its
// lists are empty. A line with no amount is counted in null_amounts, not read as 0. A
// line with no currency fails in the reader; it is never defaulted.
const findingContextQuery = `
UNWIND $ids AS id
OPTIONAL MATCH (r:AzureResource {resource_id: id})
OPTIONAL MATCH (r)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual'})
WITH id, r IS NOT NULL AS found, collect(c) AS lines
RETURN id, found,
       size([x IN lines WHERE x.amount IS NULL]) AS null_amounts,
       [x IN lines WHERE x.amount IS NOT NULL | x.amount] AS amounts,
       [x IN lines WHERE x.amount IS NOT NULL | coalesce(x.currency, '')] AS currencies,
       size([x IN lines WHERE x.pricing_category = 'reservation']) AS reservation_lines,
       size([x IN lines WHERE x.pricing_category = 'reservation' AND x.category = 'compute']) AS compute_reservation_lines,
       size([x IN lines WHERE x.pricing_category = 'savings-plan']) AS savings_plan_lines
`

// FindingContext returns the bill and commitment line counts of each requested
// resource for the billing period. Every id gets an entry; one with no cost lines has a
// zero bill. The bill is summed through model.Money, so mixed currencies fail loud.
func (s *Store) FindingContext(ctx context.Context, billingPeriod string, resourceIDs []string) (map[string]model.FindingContext, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context cancelled: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{
		DatabaseName: s.database,
		AccessMode:   neo4jdriver.AccessModeRead,
	})
	defer closeSession(qctx, session, "finding context")

	result, err := session.ExecuteRead(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, rerr := tx.Run(qctx, findingContextQuery, map[string]any{"bp": billingPeriod, "ids": resourceIDs})
		if rerr != nil {
			return nil, fmt.Errorf("running query: %w", rerr)
		}
		out := make(map[string]model.FindingContext, len(resourceIDs))
		for rows.Next(qctx) {
			rec := rows.Record()
			id := asString(mustGet(rec, "id"))
			if n := asInt64(mustGet(rec, "null_amounts")); n > 0 {
				return nil, fmt.Errorf("bill of %s: %d cost lines have no amount", id, n)
			}
			amounts := asFloatSlice(mustGet(rec, "amounts"))
			currencies := asStringSlice(mustGet(rec, "currencies"))
			moneys := make([]model.Money, len(amounts))
			for i, a := range amounts {
				ccy, cerr := model.ParseCurrency(currencies[i])
				if cerr != nil {
					return nil, fmt.Errorf("bill of %s: %w", id, cerr)
				}
				moneys[i] = model.NewMoney(a, ccy)
			}
			bill, serr := model.Sum(moneys...)
			if serr != nil {
				return nil, fmt.Errorf("summing bill of %s: %w", id, serr)
			}
			out[id] = model.FindingContext{
				Found:                   asBool(mustGet(rec, "found")),
				Bill:                    bill,
				ReservationLines:        int(asInt64(mustGet(rec, "reservation_lines"))),
				ComputeReservationLines: int(asInt64(mustGet(rec, "compute_reservation_lines"))),
				SavingsPlanLines:        int(asInt64(mustGet(rec, "savings_plan_lines"))),
			}
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, fmt.Errorf("iterating rows: %w", rerr)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("finding context: %w", err)
	}
	contexts, _ := result.(map[string]model.FindingContext)
	return contexts, nil
}
