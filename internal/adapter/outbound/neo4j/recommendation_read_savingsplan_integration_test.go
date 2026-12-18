//go:build integration

// Integration test for the recommendation read's subscription filter against the synthetic
// savings-plan-context targets. It pins both directions of the scope filter so a
// regression that silently drops (or leaks) per-sub SP-context EUR is caught:
// at a per-subscription scope only that subscription's SP-context target may
// surface, while the tenant scope (empty subscription) must surface all of them.
// It reuses integration_test.go's helpers (testStore, seedRun, wipeRecommendations)
// and the store's public methods; it does NOT redefine them.
package neo4j

import (
	"context"
	"testing"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_SavingsPlanContextSubscriptionFilter seeds three savings-plan-context
// recs — two per-subscription (subA, subB) and one tenant-wide Shared — built via the
// real model.BenefitContextTargetID so the test stays coupled to the synthetic target
// shape. It then asserts UnifiedSavingsRollup's subscription filter in BOTH directions:
// a subA-scoped query surfaces ONLY subA's target (subB and Shared excluded), and a
// tenant-scoped (empty-subscription) query surfaces ALL THREE. This is the both-directions
// money-vanishes guard: an over-broad filter would leak subB at subA scope, and an
// over-narrow filter would drop the per-sub targets at tenant scope.
func TestIntegration_SavingsPlanContextSubscriptionFilter(t *testing.T) {
	const (
		subA = "11111111-1111-1111-1111-111111111111"
		subB = "22222222-2222-2222-2222-222222222222"
		sku  = "standard-d4s-v5"
		term = "P1Y"
	)

	targetA := model.BenefitContextTargetID(subA, "Single", sku, term)
	targetB := model.BenefitContextTargetID(subB, "Single", sku, term)
	targetShared := model.BenefitContextTargetID("", "Shared", sku, term)

	ctx := context.Background()
	st := testStore(t)
	wipeRecommendations(t, st)

	ts := time.Now().UTC()
	seedRun(t, st, "run-sp", ts, nil)
	run := model.SyncRun{ID: "run-sp", Timestamp: ts, TenantID: "tenant"}

	recs := []model.Recommendation{
		{
			Key:              model.RecommendationKey(model.KindSavingsPlanContext, targetA),
			Kind:             model.KindSavingsPlanContext,
			TargetResourceID: targetA,
			Savings:          10,
			Currency:         "USD",
			Source:           model.SourceBenefitAPI,
			AsOfRun:          "run-sp",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindSavingsPlanContext, targetB),
			Kind:             model.KindSavingsPlanContext,
			TargetResourceID: targetB,
			Savings:          20,
			Currency:         "USD",
			Source:           model.SourceBenefitAPI,
			AsOfRun:          "run-sp",
			DetailJSON:       "{}",
		},
		{
			Key:              model.RecommendationKey(model.KindSavingsPlanContext, targetShared),
			Kind:             model.KindSavingsPlanContext,
			TargetResourceID: targetShared,
			Savings:          30,
			Currency:         "USD",
			Source:           model.SourceBenefitAPI,
			AsOfRun:          "run-sp",
			DetailJSON:       "{}",
		},
	}
	if _, err := st.UpsertRecommendations(ctx, recs, run, nil); err != nil {
		t.Fatalf("upsert recommendations: %v", err)
	}

	collectTargets := func(t *testing.T, rows []model.RecommendationContainmentRow) map[string]bool {
		t.Helper()
		set := make(map[string]bool, len(rows))
		for _, row := range rows {
			set[row.TargetResourceID] = true
		}
		return set
	}

	// Direction 1: subA scope — only subA's per-sub target may surface.
	rows, _, err := st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{Subscription: subA})
	if err != nil {
		t.Fatalf("unified savings rollup (subA scope): %v", err)
	}
	gotA := collectTargets(t, rows)
	if !gotA[targetA] {
		t.Fatalf("direction subA: targetA %q MISSING — subA's own SP-context must surface at subA scope", targetA)
	}
	if gotA[targetB] {
		t.Fatalf("direction subA: targetB %q PRESENT — subB's SP-context must NOT leak into subA scope", targetB)
	}
	if gotA[targetShared] {
		t.Fatalf("direction subA: targetShared %q PRESENT — tenant-wide Shared SP-context must NOT surface at a per-sub scope", targetShared)
	}

	// Direction 2: tenant scope (empty subscription) — all three must surface.
	rows, _, err = st.UnifiedSavingsRollup(ctx, model.RecommendationFilter{Subscription: ""})
	if err != nil {
		t.Fatalf("unified savings rollup (tenant scope): %v", err)
	}
	gotTenant := collectTargets(t, rows)
	if !gotTenant[targetShared] {
		t.Fatalf("direction tenant: targetShared %q MISSING — tenant-wide Shared SP-context must surface at tenant scope", targetShared)
	}
	if !gotTenant[targetA] {
		t.Fatalf("direction tenant: targetA %q MISSING — per-sub SP-context must surface at tenant scope", targetA)
	}
	if !gotTenant[targetB] {
		t.Fatalf("direction tenant: targetB %q MISSING — per-sub SP-context must surface at tenant scope", targetB)
	}
}
