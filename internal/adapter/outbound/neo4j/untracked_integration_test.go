//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// untrackedCypherQuery is the independent reference for the untracked classification: it sums the
// month's amortized-view lines per resource straight from the graph and splits them
// into deleted/bill-only and purchase with its own predicates (no Go classifier),
// counting only resources whose net EUR is non-zero.
var untrackedCypherQuery = `
MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp})
WHERE ` + reservationLumpExclusion + `
WITH r, sum(c.amount) AS amount
WITH r, amount, toLower(r.resource_id) STARTS WITH '/providers/microsoft.billingbenefits/savingsplanorders/' AS purchase
RETURN sum(CASE WHEN purchase THEN amount ELSE 0 END) AS purchases,
       sum(CASE WHEN NOT purchase AND (r.type = 'cost-only' OR r.status = 'archived') THEN amount ELSE 0 END) AS untracked,
       count(CASE WHEN NOT purchase AND (r.type = 'cost-only' OR r.status = 'archived') AND amount <> 0 THEN 1 END) AS n
`

// TestIntegration_TrendUntrackedMatchesCypher checks /api/trend's untracked and
// purchase figures for a fixture month against a separate Cypher sum and a hand total:
// an archived resource, a cost-only stub billed in two categories (charge and credit),
// a cost-only stub whose lines cancel (not counted), a savings-plan purchase, and a
// synthetic owner (neither).
func TestIntegration_TrendUntrackedMatchesCypher(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	const bp = "2026-05"
	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"gone"})

	gone := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/gone"
	stub := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/stub1"
	zero := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.network/publicipaddresses/zero1"
	plan := "/providers/microsoft.billingbenefits/savingsplanorders/c0ffee01"
	synth := model.SyntheticUnattributedID("s1")
	owners := []model.ResourceNode{
		{ResourceID: stub, IDRaw: stub, Type: "cost-only", SubscriptionID: "s1"},
		{ResourceID: zero, IDRaw: zero, Type: "cost-only", SubscriptionID: "s1"},
		{ResourceID: plan, IDRaw: plan, Type: "cost-only"},
		{ResourceID: synth, IDRaw: synth, Type: "synthetic", SubscriptionID: "s1"},
	}
	line := func(id, charge, cat string, amount float64) model.CostLineNode {
		return model.CostLineNode{
			Key:        model.CostLineKey(id, bp, charge, cat, model.MetricActual, model.PricingUnknown),
			ResourceID: id, BillingPeriod: bp, ChargeType: charge, Metric: model.MetricActual,
			Category: cat, Amount: amount, Currency: "EUR",
		}
	}
	lines := []model.CostLineNode{
		line(gone, "Usage", model.CategoryCompute, 100.00),
		line(stub, "Usage", model.CategoryStorage, 12.34),
		line(stub, "Refund", model.CategoryOther, -2.00),
		line(zero, "Usage", model.CategoryNetwork, 5.00),
		line(zero, "Refund", model.CategoryOther, -5.00),
		line(plan, "Purchase", model.CategoryOther, 294.15),
		line(synth, "Usage", model.CategoryOther, 7.00),
	}
	if err := st.ReplaceCostLines(ctx, bp, owners, lines, model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}
	archiveOwnerInline(t, st, gone)

	trend, err := service.NewTreeService(st, zerolog.Nop()).Trend(ctx)
	if err != nil {
		t.Fatalf("trend: %v", err)
	}
	if len(trend.Series) != 1 || trend.Series[0].Month != bp {
		t.Fatalf("series = %+v, want one month %s", trend.Series, bp)
	}
	m := trend.Series[0]

	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database, AccessMode: neo4jdriver.AccessModeRead})
	defer func() { _ = session.Close(ctx) }()
	res, err := session.Run(ctx, untrackedCypherQuery, map[string]any{"bp": bp})
	if err != nil {
		t.Fatalf("running untracked reference: %v", err)
	}
	rec, err := res.Single(ctx)
	if err != nil {
		t.Fatalf("reading untracked reference: %v", err)
	}
	refUntracked := asFloat(mustGet(rec, "untracked"))
	refPurchases := asFloat(mustGet(rec, "purchases"))
	refCount := int(asInt64(mustGet(rec, "n")))

	// Hand total: gone 100.00 + stub (12.34 − 2.00); zero nets to 0.
	if math.Abs(refUntracked-110.34) > 1e-6 || math.Abs(refPurchases-294.15) > 1e-6 || refCount != 2 {
		t.Fatalf("cypher reference = %v / %v / %d, want 110.34 / 294.15 / 2 (fixture drifted)", refUntracked, refPurchases, refCount)
	}
	if math.Abs(m.Untracked.Amount-refUntracked) > 1e-6 || m.Untracked.Count != refCount {
		t.Fatalf("trend untracked = %v on %d, want %v on %d", m.Untracked.Amount, m.Untracked.Count, refUntracked, refCount)
	}
	if math.Abs(m.Purchases-refPurchases) > 1e-6 {
		t.Fatalf("trend purchases = %v, want %v", m.Purchases, refPurchases)
	}
}
