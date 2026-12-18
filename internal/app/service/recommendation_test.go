package service

import (
	"context"
	"math"
	"slices"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeReader implements port.RecommendationReader with canned rows so the service is
// tested in isolation from Neo4j. It captures the filter it received.
type fakeReader struct {
	listRecords    []model.RecommendationRecord
	listEvaluated  bool
	listErr        error
	rollupRows     []model.RecommendationContainmentRow
	evaluatedKinds []string
	rollupErr      error
	gotFilter      model.RecommendationFilter
	coverage       []model.Coverage
	coverageErr    error
	changes        model.RunChanges
	changesOK      bool
}

// LatestChanges implements port.SyncRunReader.
func (f *fakeReader) LatestChanges(_ context.Context) (model.RunChanges, bool, error) {
	return f.changes, f.changesOK, nil
}

func (f *fakeReader) ListRecommendations(
	_ context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationRecord, bool, error) {
	f.gotFilter = filter
	return f.listRecords, f.listEvaluated, f.listErr
}

func (f *fakeReader) UnifiedSavingsRollup(
	_ context.Context,
	filter model.RecommendationFilter,
) ([]model.RecommendationContainmentRow, []string, error) {
	f.gotFilter = filter
	return f.rollupRows, f.evaluatedKinds, f.rollupErr
}

// LatestCoverage implements port.SyncRunReader.
func (f *fakeReader) LatestCoverage(_ context.Context) ([]model.Coverage, error) {
	if f.coverage == nil {
		return []model.Coverage{}, f.coverageErr
	}
	return f.coverage, f.coverageErr
}

// TestCoverage_FiltersByKind: a kind gets only the checks that emit it (orphan: all
// four orphan checks); "" gets every check; a kind with no check gets [] (non-nil).
func TestCoverage_FiltersByKind(t *testing.T) {
	t.Parallel()
	recs := []model.Coverage{
		{Check: model.CheckAdvisor, Examined: 2, Flagged: 2},
		{Check: model.CheckDiskRetier, Examined: 23, Flagged: 10, NotFlagged: 6, Skipped: []model.CoverageSkip{{Reason: model.SkipOSDisk, Count: 7}}},
		{Check: model.CheckOrphanDisk, Examined: 40, Flagged: 8, NotFlagged: 32},
		{Check: model.CheckOrphanPublicIP, Examined: 9, Flagged: 2, NotFlagged: 7},
		{Check: model.CheckReservationWaste, Examined: 16, Flagged: 11, NotFlagged: 5},
	}
	svc := NewRecommendationService(&fakeReader{}, &fakeReader{coverage: recs}, zerolog.Nop())
	checks := func(kind string) []string {
		t.Helper()
		got, err := svc.Coverage(context.Background(), kind)
		if err != nil || got == nil {
			t.Fatalf("Coverage(%q) = %v, %v; want non-nil, no error", kind, got, err)
		}
		out := []string{}
		for _, c := range got {
			out = append(out, c.Check)
		}
		return out
	}
	for kind, want := range map[string][]string{
		"":                              {"advisor", "disk-retier", "orphan-disk", "orphan-public-ip", "reservation-waste"},
		model.KindOrphan:                {"orphan-disk", "orphan-public-ip"},
		model.KindDiskRetier:            {"disk-retier"},
		model.KindUnderReserved:         {"advisor"},
		model.KindUnderReservedResource: {},
	} {
		if got := checks(kind); !slices.Equal(got, want) {
			t.Errorf("Coverage(%q) checks = %v, want %v", kind, got, want)
		}
	}

	// Unified carries every check, whatever the subscription filter.
	res, err := NewRecommendationService(&fakeReader{}, &fakeReader{coverage: recs}, zerolog.Nop()).
		Unified(context.Background(), model.RecommendationFilter{Subscription: "s1"}, "EUR")
	if err != nil || len(res.Coverage) != 5 || res.Coverage[1].Examined != 23 {
		t.Fatalf("Unified coverage = %+v, %v; want all 5 records", res.Coverage, err)
	}
}

func containmentRow(
	kind, target, currency, subID, subName, rg string,
	savings float64,
) model.RecommendationContainmentRow {
	return model.RecommendationContainmentRow{
		RecommendationRecord: model.RecommendationRecord{
			Recommendation: model.Recommendation{
				Kind:             kind,
				TargetResourceID: target,
				Savings:          savings,
				Currency:         currency,
				Status:           model.StatusOpen,
			},
		},
		SubscriptionID:   subID,
		SubscriptionName: subName,
		ResourceGroup:    rg,
	}
}

func TestUnified_ResolutionLeavesNoViolations(t *testing.T) {
	t.Parallel()

	const target = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/x"
	r := &fakeReader{
		rollupRows: []model.RecommendationContainmentRow{
			containmentRow(model.KindOrphan, target, "EUR", "s1", "Sub1", "rg1", 5),
			containmentRow(model.KindDiskRetier, target, "EUR", "s1", "Sub1", "rg1", 50),
		},
		evaluatedKinds: []string{model.KindOrphan, model.KindDiskRetier},
	}
	svc := NewRecommendationService(r, r, zerolog.Nop())

	res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
	if err != nil {
		t.Fatalf("Unified error: %v", err)
	}
	if len(res.Counted) != 1 || res.Counted[0].Kind != model.KindOrphan {
		t.Fatalf("EUR survivors = %+v, want one orphan", res.Counted)
	}
	survivors := make([]model.Recommendation, 0, len(res.Counted))
	for _, rec := range res.Counted {
		survivors = append(survivors, rec.Recommendation)
	}
	if v := model.KindViolations(survivors); len(v) != 0 {
		t.Fatalf("KindViolations(survivors) = %v, want empty (at most one kind per resource)", v)
	}
}

func TestUnified_CurrencySegregation(t *testing.T) {
	t.Parallel()

	r := &fakeReader{
		rollupRows: []model.RecommendationContainmentRow{
			containmentRow(model.KindOrphan, "/subscriptions/s1/rg/eur", "EUR", "s1", "Sub1", "rg1", 40),
			containmentRow(model.KindUnderReserved, "/subscriptions/s1/rg/usd", "USD", "s1", "Sub1", "rg1", 99),
		},
		evaluatedKinds: []string{model.KindOrphan, model.KindUnderReserved},
	}
	svc := NewRecommendationService(r, r, zerolog.Nop())

	res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
	if err != nil {
		t.Fatalf("Unified error: %v", err)
	}
	if math.Abs(res.Total-40.0) > 1e-6 {
		t.Fatalf("Total = %v, want 40.0 (USD 99 must be excluded)", res.Total)
	}
	if len(res.Foreign) != 1 || res.Foreign[0].Currency != "USD" {
		t.Fatalf("USD items = %+v, want one USD record", res.Foreign)
	}
	if len(res.Counted) != 1 || res.Counted[0].Savings != 40.0 {
		t.Fatalf("EUR items = %+v, want one 40.0 record", res.Counted)
	}
}

func TestUnified_Degraded(t *testing.T) {
	t.Parallel()

	t.Run("subset evaluated lists absent expected kinds sorted", func(t *testing.T) {
		t.Parallel()
		r := &fakeReader{
			evaluatedKinds: []string{model.KindOrphan, model.KindUnderReserved},
		}
		svc := NewRecommendationService(r, r, zerolog.Nop())
		res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
		if err != nil {
			t.Fatalf("Unified error: %v", err)
		}
		// Expected = orphan, disk-retier, under-reserved, under-reserved-resource,
		// reservation-waste. Present = orphan, under-reserved → absent sorted:
		// disk-retier, reservation-waste, under-reserved-resource.
		want := []string{
			model.KindDiskRetier,
			model.KindReservationWaste, model.KindUnderReservedResource,
		}
		if len(res.Degraded) != len(want) {
			t.Fatalf("degraded = %v, want %v", res.Degraded, want)
		}
		for i := range want {
			if res.Degraded[i] != want[i] {
				t.Fatalf("degraded = %v, want %v", res.Degraded, want)
			}
		}
		if res.Unevaluated {
			t.Fatalf("unevaluated = true, want false (some kinds evaluated)")
		}
	})

	t.Run("all evaluated yields empty non-nil degraded", func(t *testing.T) {
		t.Parallel()
		r := &fakeReader{
			evaluatedKinds: []string{
				model.KindOrphan, model.KindDiskRetier,
				model.KindUnderReserved, model.KindUnderReservedResource,
				model.KindReservationWaste,
			},
		}
		svc := NewRecommendationService(r, r, zerolog.Nop())
		res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
		if err != nil {
			t.Fatalf("Unified error: %v", err)
		}
		if res.Degraded == nil {
			t.Fatalf("degraded must be non-nil")
		}
		if len(res.Degraded) != 0 {
			t.Fatalf("degraded = %v, want empty", res.Degraded)
		}
		if res.Unevaluated {
			t.Fatalf("unevaluated = true, want false")
		}
	})

	t.Run("nothing evaluated yields unevaluated true", func(t *testing.T) {
		t.Parallel()
		r := &fakeReader{evaluatedKinds: nil}
		svc := NewRecommendationService(r, r, zerolog.Nop())
		res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
		if err != nil {
			t.Fatalf("Unified error: %v", err)
		}
		if !res.Unevaluated {
			t.Fatalf("unevaluated = false, want true (nothing evaluated)")
		}
	})
}

func TestUnified_RollupSumsOnlyCountedUpContainment(t *testing.T) {
	t.Parallel()

	r := &fakeReader{
		rollupRows: []model.RecommendationContainmentRow{
			containmentRow(model.KindOrphan, "/subscriptions/s1/rg/r1", "EUR", "s1", "Sub1", "rg1", 10),
			containmentRow(model.KindOrphan, "/subscriptions/s1/rg/r2", "EUR", "s1", "Sub1", "rg1", 20),
			containmentRow(model.KindOrphan, "/subscriptions/s1/rg/r3", "EUR", "s1", "Sub1", "rg2", 5),
			containmentRow(model.KindUnderReserved, "/subscriptions/s1/rg/usd", "USD", "s1", "Sub1", "rg1", 1000),
		},
		evaluatedKinds: []string{model.KindOrphan, model.KindUnderReserved},
	}
	svc := NewRecommendationService(r, r, zerolog.Nop())

	res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
	if err != nil {
		t.Fatalf("Unified error: %v", err)
	}
	if len(res.Rollup) != 1 {
		t.Fatalf("rollup subs = %d, want 1", len(res.Rollup))
	}
	sub := res.Rollup[0]
	if sub.Subscription != "s1" || sub.SubscriptionName != "Sub1" {
		t.Fatalf("sub = %q / %q, want s1 / Sub1", sub.Subscription, sub.SubscriptionName)
	}
	// EUR sub total = 10+20+5 = 35; the USD 1000 is excluded.
	if math.Abs(sub.Amount-35.0) > 1e-6 {
		t.Fatalf("sub EUR = %v, want 35.0 (USD excluded)", sub.Amount)
	}
	if len(sub.ResourceGroups) != 2 {
		t.Fatalf("rgs = %d, want 2 (rg1, rg2)", len(sub.ResourceGroups))
	}
	// rg1 (30) sorts before rg2 (5) by EUR desc.
	if sub.ResourceGroups[0].Name != "rg1" || math.Abs(sub.ResourceGroups[0].Amount-30.0) > 1e-6 {
		t.Fatalf("rg[0] = %+v, want rg1 / 30.0", sub.ResourceGroups[0])
	}
	if sub.ResourceGroups[1].Name != "rg2" || math.Abs(sub.ResourceGroups[1].Amount-5.0) > 1e-6 {
		t.Fatalf("rg[1] = %+v, want rg2 / 5.0", sub.ResourceGroups[1])
	}
	// rg1 resources r2 (20) then r1 (10) by EUR desc.
	rg1 := sub.ResourceGroups[0]
	if len(rg1.Resources) != 2 {
		t.Fatalf("rg1 resources = %d, want 2", len(rg1.Resources))
	}
	if rg1.Resources[0].Amount != 20.0 || rg1.Resources[1].Amount != 10.0 {
		t.Fatalf("rg1 resource order = %+v, want 20 then 10", rg1.Resources)
	}
	if math.Abs(res.Total-35.0) > 1e-6 {
		t.Fatalf("Total = %v, want 35.0", res.Total)
	}
}

// TestUnified_UnderReservedResourceIncludedInTotal proves the per-resource
// reservation-savings estimator kind (KindUnderReservedResource, real resource target,
// EUR, Source=retail-estimate) is the unified primary and flows into the EUR
// total/rollup like any other EUR survivor. The fabricated
// KindUnderReserved/SourceGraph row below is a legacy-SHAPED fixture rec — NOT output of
// a live producer (the aggregate consolidation producer was deleted). The
// three rows sit on disjoint targets at distinct ranks, so all three survive resolution
// and their EUR sums to 100 + 30 + 77 = 207.0. The new kind MUST also still be
// retrievable via the per-kind List path (its own route).
func TestUnified_UnderReservedResourceIncludedInTotal(t *testing.T) {
	t.Parallel()

	const (
		sub      = "s1"
		slug     = "dsv5-series"
		vmTarget = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
	)
	// Legacy-SHAPED under-reserved fixture rec (synthetic family target, SourceGraph — no
	// longer emitted by any live producer) and the new per-resource estimator
	// (real VM target, SourceRetailEstimate) for the SAME VM.
	consolidatedTarget := model.UnderReservedTargetID(sub, slug)
	orphanTarget := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/orphan"

	mkRow := func(kind, target, source string, savings float64) model.RecommendationContainmentRow {
		return model.RecommendationContainmentRow{
			RecommendationRecord: model.RecommendationRecord{
				Recommendation: model.Recommendation{
					Kind:             kind,
					TargetResourceID: target,
					Savings:          savings,
					Currency:         "EUR",
					Source:           source,
					Status:           model.StatusOpen,
				},
			},
			SubscriptionID:   sub,
			SubscriptionName: "Sub1",
			ResourceGroup:    "rg1",
		}
	}

	newKindRec := model.RecommendationRecord{
		Recommendation: model.Recommendation{
			Kind:             model.KindUnderReservedResource,
			TargetResourceID: vmTarget,
			Savings:          77,
			Currency:         "EUR",
			Source:           model.SourceRetailEstimate,
			Status:           model.StatusOpen,
		},
	}

	r := &fakeReader{
		rollupRows: []model.RecommendationContainmentRow{
			mkRow(model.KindUnderReserved, consolidatedTarget, model.SourceGraph, 100),
			mkRow(model.KindUnderReservedResource, vmTarget, model.SourceRetailEstimate, 77),
			mkRow(model.KindOrphan, orphanTarget, model.SourceGraph, 30),
		},
		evaluatedKinds: []string{
			model.KindOrphan, model.KindDiskRetier,
			model.KindUnderReserved, model.KindReservationWaste,
		},
		// The per-kind List path returns the new kind regardless of the unified exclusion.
		listRecords:   []model.RecommendationRecord{newKindRec},
		listEvaluated: true,
	}
	svc := NewRecommendationService(r, r, zerolog.Nop())

	res, err := svc.Unified(context.Background(), model.RecommendationFilter{}, "EUR")
	if err != nil {
		t.Fatalf("Unified error: %v", err)
	}

	// All three disjoint-target rows survive: legacy under-reserved (100) + orphan (30)
	// + per-resource estimator (77) = 207.0.
	const wantTotal = 100.0 + 30.0 + 77.0
	if math.Abs(res.Total-wantTotal) > 1e-6 {
		t.Fatalf("Total = %v, want 207.0 — under-reserved-resource now included", res.Total)
	}
	if res.Total <= 100.0 {
		t.Fatalf("Total = %v, want > 100.0 (largest single contributor) — a silent collapse/dedupe of the three EUR targets would trip this", res.Total)
	}
	if len(res.Counted) != 3 {
		t.Fatalf("EUR survivors = %d, want 3 distinct contributors (none collapsed/deduped); got %+v", len(res.Counted), res.Counted)
	}

	// The per-resource estimator now survives into the unified EUR view, tagged as a
	// retail-estimate.
	var urrFound bool
	for _, rec := range res.Counted {
		if rec.Kind == model.KindUnderReservedResource {
			urrFound = true
			if rec.Source != model.SourceRetailEstimate {
				t.Fatalf("under-reserved-resource survivor Source = %q, want %q", rec.Source, model.SourceRetailEstimate)
			}
		}
	}
	if !urrFound {
		t.Fatalf("EUR survivors must include under-reserved-resource, got %+v", res.Counted)
	}

	var rollupTotal float64
	for _, s := range res.Rollup {
		rollupTotal += s.Amount
	}
	if math.Abs(rollupTotal-res.Total) > 1e-6 {
		t.Fatalf("rollup total = %v, want Total %v (tree total must equal Total)", rollupTotal, res.Total)
	}

	// The new kind is STILL served via the per-kind List path (its own route).
	got, evaluated, err := svc.List(context.Background(), model.RecommendationFilter{Kind: model.KindUnderReservedResource})
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	if !evaluated {
		t.Fatalf("List evaluated = false, want true")
	}
	if len(got) != 1 || got[0].Kind != model.KindUnderReservedResource {
		t.Fatalf("List(under-reserved-resource) = %+v, want one under-reserved-resource rec", got)
	}
}

func TestBuildRollup_SubscriptionName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		rows []model.RecommendationContainmentRow
		want string
	}{
		{
			name: "name carried from row",
			rows: []model.RecommendationContainmentRow{
				containmentRow(model.KindOrphan, "/r/a", "EUR", "s1", "ExampleOPS", "rg1", 10),
			},
			want: "ExampleOPS",
		},
		{
			name: "first non-blank name wins over earlier blank",
			rows: []model.RecommendationContainmentRow{
				containmentRow(model.KindOrphan, "/r/a", "EUR", "s1", "", "", 10),
				containmentRow(model.KindOrphan, "/r/b", "EUR", "s1", "ExampleOPS", "rg1", 5),
				containmentRow(model.KindOrphan, "/r/c", "EUR", "s1", "Other", "rg1", 1),
			},
			want: "ExampleOPS",
		},
		{
			name: "all blank stays blank (UI falls back to id)",
			rows: []model.RecommendationContainmentRow{
				containmentRow(model.KindOrphan, "/r/a", "EUR", "s1", "", "", 10),
			},
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := buildRollup(tc.rows, "EUR")
			if err != nil {
				t.Fatalf("buildRollup error: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("rollup subs = %d, want 1", len(got))
			}
			if got[0].Subscription != "s1" {
				t.Fatalf("subscription = %q, want s1", got[0].Subscription)
			}
			if got[0].SubscriptionName != tc.want {
				t.Fatalf("subscription_name = %q, want %q", got[0].SubscriptionName, tc.want)
			}
		})
	}
}

func TestUnified_PassesFilter(t *testing.T) {
	t.Parallel()

	r := &fakeReader{evaluatedKinds: []string{model.KindOrphan}}
	svc := NewRecommendationService(r, r, zerolog.Nop())

	_, err := svc.Unified(context.Background(), model.RecommendationFilter{
		Subscription: "SUBGUID",
		IncludeStale: true,
	}, "EUR")
	if err != nil {
		t.Fatalf("Unified error: %v", err)
	}
	if r.gotFilter.Subscription != "SUBGUID" {
		t.Fatalf("subscription = %q, want SUBGUID", r.gotFilter.Subscription)
	}
	if !r.gotFilter.IncludeStale {
		t.Fatalf("include_stale = false, want true")
	}
	if r.gotFilter.Kind != "" {
		t.Fatalf("kind = %q, want empty (unified is cross-kind)", r.gotFilter.Kind)
	}
}
