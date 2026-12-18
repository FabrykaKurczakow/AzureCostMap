//go:build integration

// Integration test for UnifiedSavingsRollup against a live Neo4j. Enable with the
// same env vars and tag as the rest of the store integration suite (see
// integration_test.go). It reuses that file's helpers (testStore, seedRun,
// wipeRecommendations) and the store's public methods; it does NOT redefine them.
package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_UnifiedSavingsRollupContainmentAndCurrency seeds resource-backed
// recs, one rec whose target has NO :AzureResource (subscription still derivable via
// ParseARMID), and one USD rec, then asserts UnifiedSavingsRollup joins containment
// parents (subscription_name populated for resource-backed recs, blank-but-not-vanishing
// for the no-resource rec), reports evaluatedKinds, and that the resolved EUR rolls up
// sub→rg→resource with the USD survivor excluded from the EUR rollup.
func TestIntegration_UnifiedSavingsRollupContainmentAndCurrency(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	ts := time.Now().UTC()
	seedRun(t, st, "run-1", ts, []string{"a", "b"})
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	targetA := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a"
	targetB := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/b"
	// A target with NO :AzureResource node (subscription-scoped id, derivable via ParseARMID).
	targetNoRes := "/subscriptions/s1/providers/microsoft.advisor/recommendations/orphan-floating"
	// A USD-tagged rec that must be surfaced but excluded from the EUR rollup.
	targetUSD := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/b-usd"

	recs := []model.Recommendation{
		{
			Key:              model.RecommendationKey(model.KindOrphan, targetA),
			Kind:             model.KindOrphan,
			TargetResourceID: targetA,
			Savings:          10,
			Currency:         "EUR",
			Source:           model.SourceGraph,
			AsOfRun:          "run-1",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindOrphan, targetB),
			Kind:             model.KindOrphan,
			TargetResourceID: targetB,
			Savings:          20,
			Currency:         "EUR",
			Source:           model.SourceGraph,
			AsOfRun:          "run-1",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindUnderReserved, targetNoRes),
			Kind:             model.KindUnderReserved,
			TargetResourceID: targetNoRes,
			Savings:          7,
			Currency:         "EUR",
			Source:           model.SourceReservationAPI,
			AsOfRun:          "run-1",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindUnderReserved, targetUSD),
			Kind:             model.KindUnderReserved,
			TargetResourceID: targetUSD,
			Savings:          99,
			Currency:         "USD",
			Source:           model.SourceBenefitAPI,
			AsOfRun:          "run-1",
			DetailJSON:       "{}",
		},
	}
	if _, err := st.UpsertRecommendations(ctx, recs, run, nil); err != nil {
		t.Fatalf("upsert recommendations: %v", err)
	}

	rows, evaluatedKinds, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{})
	if err != nil {
		t.Fatalf("unified savings rollup: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4", len(rows))
	}

	byTarget := make(map[string]model.RecommendationContainmentRow, len(rows))
	for _, row := range rows {
		byTarget[row.TargetResourceID] = row
	}

	// Resource-backed recs: subscription_name populated, RG = rg1.
	if got := byTarget[targetA]; got.SubscriptionName != "Sub1" || got.SubscriptionID != "s1" || got.ResourceGroup != "rg1" {
		t.Fatalf("targetA containment = %+v, want Sub1/s1/rg1", got)
	}
	if got := byTarget[targetB]; got.SubscriptionName != "Sub1" || got.ResourceGroup != "rg1" {
		t.Fatalf("targetB containment = %+v, want Sub1/rg1", got)
	}

	// No-resource rec: subscription_name blank, RG blank, but subscription_id derived
	// from the ARM id (money must not vanish).
	noRes := byTarget[targetNoRes]
	if noRes.SubscriptionName != "" {
		t.Fatalf("no-resource subscription_name = %q, want blank", noRes.SubscriptionName)
	}
	if noRes.ResourceGroup != "" {
		t.Fatalf("no-resource resource_group = %q, want blank", noRes.ResourceGroup)
	}
	if noRes.SubscriptionID != "s1" {
		t.Fatalf("no-resource subscription_id = %q, want s1 (derived via ParseARMID)", noRes.SubscriptionID)
	}

	// evaluatedKinds carries both kinds present with a non-empty as_of_run.
	sawOrphan, sawUnderReserved := false, false
	for _, k := range evaluatedKinds {
		switch k {
		case model.KindOrphan:
			sawOrphan = true
		case model.KindUnderReserved:
			sawUnderReserved = true
		}
	}
	if !sawOrphan || !sawUnderReserved {
		t.Fatalf("evaluatedKinds = %v, want orphan + under-reserved present", evaluatedKinds)
	}

	// Build the EUR rollup the same way the service does: resolve → segregate → sum
	// only the EUR survivors up the containment chain.
	flat := make([]model.Recommendation, 0, len(rows))
	containment := make(map[string]model.RecommendationContainmentRow, len(rows))
	for _, row := range rows {
		flat = append(flat, row.Recommendation)
		containment[row.Kind+"|"+row.TargetResourceID] = row
	}
	// There is no ExcludeRawReservationAPIUnderReserved filter: the family-level/
	// reservation-api consolidation producers are gone, so a plain
	// KindUnderReserved/SourceReservationAPI EUR under-reserved survivor (targetNoRes)
	// now flows into the unified aggregate like any other EUR survivor.
	headline, err := model.Headline(flat, "EUR")
	if err != nil {
		t.Fatalf("computing headline: %v", err)
	}
	countedRecs, foreignRecs := headline.Counted, headline.Foreign

	if len(foreignRecs) != 1 || foreignRecs[0].TargetResourceID != targetUSD {
		t.Fatalf("usd survivors = %+v, want one targetUSD", foreignRecs)
	}

	// Sum the EUR survivors per subscription via their recovered containment rows.
	var countedSubTotal float64
	for _, r := range countedRecs {
		row := containment[r.Kind+"|"+r.TargetResourceID]
		if row.SubscriptionID != "s1" {
			t.Fatalf("amount survivor %q rolled up to sub %q, want s1", r.TargetResourceID, row.SubscriptionID)
		}
		countedSubTotal += r.Savings
	}
	// EUR = 10 (A) + 20 (B) + 7 (reservation-api under-reserved, included)
	// = 37; USD 99 excluded by currency.
	if math.Abs(countedSubTotal-37.0) > 1e-6 {
		t.Fatalf("amount sub total = %v, want 37.0 (USD excluded by currency)", countedSubTotal)
	}

	if math.Abs(headline.Total-37.0) > 1e-6 {
		t.Fatalf("headline Total = %v, want 37.0", headline.Total)
	}
}

// TestIntegration_UnifiedSavingsRollupOverlappingKindResolves seeds two EUR recs on the
// SAME resource target — an orphan (rank 0) and a per-resource under-reserved-resource
// (rank 2) — then asserts UnifiedSavingsRollup + the service's resolve→segregate→roll-up
// pipeline keeps exactly one survivor (the higher-rank orphan), suppressing the
// under-reserved-resource on that target, rolls it up to Sub1/s1/rg1 at EUR 40, leaves no
// USD survivor, and totals 40.0.
func TestIntegration_UnifiedSavingsRollupOverlappingKindResolves(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	ts := time.Now().UTC()
	seedRun(t, st, "run-ovl", ts, []string{"ovl"})
	run := model.SyncRun{ID: "run-ovl", Timestamp: ts, TenantID: "tenant"}

	target := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/ovl"

	recs := []model.Recommendation{
		{
			Key:              model.RecommendationKey(model.KindOrphan, target),
			Kind:             model.KindOrphan,
			TargetResourceID: target,
			Savings:          40,
			Currency:         "EUR",
			Source:           model.SourceGraph,
			AsOfRun:          "run-ovl",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindUnderReservedResource, target),
			Kind:             model.KindUnderReservedResource,
			TargetResourceID: target,
			Savings:          15,
			Currency:         "EUR",
			Source:           model.SourceRetailEstimate,
			AsOfRun:          "run-ovl",
			DetailJSON:       "{}",
		},
	}
	if _, err := st.UpsertRecommendations(ctx, recs, run, nil); err != nil {
		t.Fatalf("upsert recommendations: %v", err)
	}

	rows, _, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{})
	if err != nil {
		t.Fatalf("unified savings rollup: %v", err)
	}

	// Resolve exactly as the service does: flatten → mutual-exclusion → segregate, then
	// recover containment by (kind|target).
	flat := make([]model.Recommendation, 0, len(rows))
	containment := make(map[string]model.RecommendationContainmentRow, len(rows))
	for _, row := range rows {
		flat = append(flat, row.Recommendation)
		containment[row.Kind+"|"+row.TargetResourceID] = row
	}
	headline, err := model.Headline(flat, "EUR")
	if err != nil {
		t.Fatalf("computing headline: %v", err)
	}
	countedRecs, foreignRecs := headline.Counted, headline.Foreign

	// Exactly one survivor for the ovl target, and it is the orphan (under-reserved-resource
	// suppressed by rank).
	var ovlSurvivors []model.Recommendation
	for _, r := range countedRecs {
		if r.TargetResourceID == target {
			ovlSurvivors = append(ovlSurvivors, r)
		}
	}
	if len(ovlSurvivors) != 1 {
		t.Fatalf("got %d survivors for ovl target, want 1: %+v", len(ovlSurvivors), ovlSurvivors)
	}
	survivor := ovlSurvivors[0]
	if survivor.Kind != model.KindOrphan {
		t.Fatalf("ovl survivor kind = %q, want orphan (under-reserved-resource suppressed by rank)", survivor.Kind)
	}

	row := containment[survivor.Kind+"|"+survivor.TargetResourceID]
	if row.SubscriptionID != "s1" || row.SubscriptionName != "Sub1" || row.ResourceGroup != "rg1" {
		t.Fatalf("ovl survivor containment = %+v, want Sub1/s1/rg1", row)
	}
	if math.Abs(survivor.Savings-40.0) > 1e-6 {
		t.Fatalf("ovl survivor savings = %v, want 40.0", survivor.Savings)
	}

	if len(foreignRecs) != 0 {
		t.Fatalf("usd survivors = %+v, want none", foreignRecs)
	}

	if math.Abs(headline.Total-40.0) > 1e-6 {
		t.Fatalf("headline Total = %v, want 40.0", headline.Total)
	}
}

// TestIntegration_UnifiedSavingsRollupDuplicateContainmentPathCollapsesToOneRow seeds a
// resource reachable from its subscription via BOTH the via-RG 2-hop chain and a direct
// 1-hop :CONTAINS edge, then asserts UnifiedSavingsRollup still emits exactly one row for
// the rec targeting it. The pre-aggregation query (raw RETURN over OPTIONAL MATCH
// (s)-[:CONTAINS*1..2]->(res)) would emit two identical rows and double the EUR; the
// head(collect(DISTINCT s.name)) collapse folds the duplicate paths into one row.
func TestIntegration_UnifiedSavingsRollupDuplicateContainmentPathCollapsesToOneRow(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	ts := time.Now().UTC()
	seedRun(t, st, "run-dup", ts, []string{"dup"})

	target := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/dup"

	// Add a DIRECT sub-[:CONTAINS]->res edge so dup is reachable via two paths (the
	// seeded via-RG 2-hop chain AND this 1-hop edge).
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	result, err := session.Run(
		context.Background(),
		`MATCH (sub:Subscription {subscription_id:'s1'}) MATCH (res:AzureResource {resource_id:$id}) MERGE (sub)-[:CONTAINS]->(res)`,
		map[string]any{"id": target},
	)
	if err != nil {
		t.Fatalf("merging direct edge: %v", err)
	}
	if _, err := result.Consume(context.Background()); err != nil {
		t.Fatalf("draining direct edge merge: %v", err)
	}

	recs := []model.Recommendation{{
		Key:              model.RecommendationKey(model.KindOrphan, target),
		Kind:             model.KindOrphan,
		TargetResourceID: target,
		Savings:          5,
		Currency:         "EUR",
		Source:           model.SourceGraph,
		AsOfRun:          "run-dup",
		DetailJSON:       "{}",
	}}
	if _, err := st.UpsertRecommendations(ctx, recs, model.SyncRun{ID: "run-dup", Timestamp: ts, TenantID: "tenant"}, nil); err != nil {
		t.Fatalf("upsert recommendations: %v", err)
	}

	rows, _, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{})
	if err != nil {
		t.Fatalf("unified savings rollup: %v", err)
	}

	count := 0
	var matched model.RecommendationContainmentRow
	for _, row := range rows {
		if row.TargetResourceID == target {
			count++
			matched = row
		}
	}
	if count != 1 {
		t.Fatalf("got %d rows for dup target, want 1 (collapse failed): %+v", count, matched)
	}
	if matched.SubscriptionName != "Sub1" || matched.SubscriptionID != "s1" || matched.ResourceGroup != "rg1" {
		t.Fatalf("dup row containment = %+v, want Sub1/s1/rg1", matched)
	}
}
