//go:build integration

package neo4j

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_ChangeLifecycle drives four runs through the writer and
// the :SyncRun summary the way sync does (upsert → previous run → open findings →
// summary → record), and checks every change set, headline and amount against hand-computed
// values. Run 4 repeats run 3 unchanged: the idempotence case (0/0/0, 32 → 32, 0).
// Wipes both labels before and after, so the gate can run it twice.
func TestIntegration_ChangeLifecycle(t *testing.T) {
	st := testStore(t)
	wipeRecommendations(t, st)
	wipeSyncRuns(t, st)
	t.Cleanup(func() {
		wipeRecommendations(t, st)
		wipeSyncRuns(t, st)
	})
	ctx := context.Background()

	rec := func(kind, target string, amount float64, ccy, status string) model.Recommendation {
		return model.Recommendation{Key: model.RecommendationKey(kind, target), Kind: kind, TargetResourceID: target,
			Savings: amount, Currency: ccy, Status: status, Source: model.SourceGraph, DetailJSON: "{}"}
	}
	a := func(amount float64) model.Recommendation {
		return rec(model.KindOrphan, "/subscriptions/s1/resourcegroups/rg/providers/p/a", amount, "EUR", "")
	}
	b := rec(model.KindDiskRetier, "/subscriptions/s1/resourcegroups/rg/providers/p/b", 20, "EUR", "")
	u := rec(model.KindSavingsPlanContext, "synthetic://savings-plan/Shared/x", 7, "USD", "")
	marker := rec(model.KindUnderReserved, model.UnderReservedScopeMarkerID("s1"), 0, "EUR", model.StatusEvaluatedEmpty)
	sweep := []string{model.KindOrphan, model.KindDiskRetier, model.KindUnderReserved, model.KindSavingsPlanContext}

	ts := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	syncRun := func(i int, recs ...model.Recommendation) (model.ChangeSet, model.RunSummary) {
		t.Helper()
		run := model.SyncRun{ID: "run-" + strconv.Itoa(i), Timestamp: ts.Add(time.Duration(i) * time.Hour), BillingPeriod: "2026-11", ChecksRan: true}
		changes, err := st.UpsertRecommendations(ctx, recs, run, sweep)
		if err != nil {
			t.Fatalf("run %d upsert: %v", i, err)
		}
		prev, err := st.PreviousRun(ctx)
		if err != nil {
			t.Fatalf("run %d previous: %v", i, err)
		}
		open, err := st.OpenFindings(ctx)
		if err != nil {
			t.Fatalf("run %d open findings: %v", i, err)
		}
		summary, err := model.BuildRunSummary(prev, changes, open, "EUR")
		if err != nil {
			t.Fatalf("run %d summary: %v", i, err)
		}
		if err := st.RecordRun(ctx, run, nil, &summary); err != nil {
			t.Fatalf("run %d record: %v", i, err)
		}
		return changes, summary
	}
	keys := func(cs []model.FindingChange) []string {
		out := []string{}
		for _, c := range cs {
			out = append(out, c.Key)
		}
		slices.Sort(out)
		return out
	}
	sorted := func(ks ...string) []string {
		out := append([]string{}, ks...)
		slices.Sort(out)
		return out
	}

	if _, ok, err := st.LatestChanges(ctx); err != nil || ok {
		t.Fatalf("LatestChanges with no runs = ok %v, err %v; want false", ok, err)
	}

	// Run 1: A 10, B 20, USD context, marker. New = A, B, U (the marker is never a
	// change). Headline 30 (USD not summed), 3 open, first run.
	c1, s1 := syncRun(1, a(10), b, u, marker)
	if got, want := keys(c1.New), sorted(a(10).Key, b.Key, u.Key); !slices.Equal(got, want) || len(c1.Reopened) != 0 || len(c1.Resolved) != 0 {
		t.Fatalf("run 1 changes = %+v, want new A, B, U only", c1)
	}
	if !s1.FirstRun || s1.HeadlineTo != 30 || s1.OpenCount != 3 || s1.NewAmount != 30 {
		t.Fatalf("run 1 summary = %+v, want first run, 30 EUR, 3 open, new 30 EUR", s1)
	}
	// The stored summary reads back U as the one context new key and no foreign key.
	if got, ok, err := st.LatestChanges(ctx); err != nil || !ok || got.Summary.NewContext != 1 || got.Summary.NewForeign != 0 || len(got.Summary.NewKeys) != 3 {
		t.Fatalf("run 1 LatestChanges summary = %+v ok %v err %v, want 3 new keys, 1 context, 0 foreign", got.Summary, ok, err)
	}

	// Run 2: B gone, A now 12. Resolved = B at its last stored 20. Headline 12;
	// other = (12 − 30) − (0 + 0 − 20) = 2 (A's amount change).
	c2, s2 := syncRun(2, a(12), u, marker)
	if len(c2.New) != 0 || len(c2.Reopened) != 0 || len(c2.Resolved) != 1 || c2.Resolved[0] != (model.FindingChange{Key: b.Key, Kind: model.KindDiskRetier, Savings: 20, Currency: "EUR"}) {
		t.Fatalf("run 2 changes = %+v, want only B resolved at 20 EUR", c2)
	}
	if s2.FirstRun || s2.PreviousRunID != "run-1" || s2.HeadlineFrom != 30 || s2.HeadlineTo != 12 || s2.ResolvedAmount != 20 || s2.OtherAmount() != 2 {
		t.Fatalf("run 2 summary = %+v other %v, want run-1, 30 -> 12, resolved 20, other 2", s2, s2.OtherAmount())
	}

	// Run 3: B back. Reopened = B 20, its stale_at cleared; the marker (evaluated-empty
	// over evaluated-empty) is no change. Headline 32; other = (32 − 12) − 20 = 0.
	c3, s3 := syncRun(3, a(12), b, u, marker)
	if len(c3.New) != 0 || len(c3.Resolved) != 0 || len(c3.Reopened) != 1 || c3.Reopened[0].Key != b.Key {
		t.Fatalf("run 3 changes = %+v, want only B reopened", c3)
	}
	if s3.HeadlineFrom != 12 || s3.HeadlineTo != 32 || s3.ReopenedAmount != 20 || s3.OtherAmount() != 0 {
		t.Fatalf("run 3 summary = %+v, want 12 -> 32, reopened 20, other 0", s3)
	}
	if staleAt := readStaleAt(t, st, b.Key); staleAt != nil {
		t.Fatalf("B stale_at after reopen = %v, want null", staleAt)
	}

	// Run 4: unchanged data. Nothing new, reopened or resolved; 32 → 32, 0 other.
	c4, s4 := syncRun(4, a(12), b, u, marker)
	if len(c4.New)+len(c4.Reopened)+len(c4.Resolved) != 0 {
		t.Fatalf("run 4 changes = %+v, want none", c4)
	}
	if s4.PreviousRunID != "run-3" || s4.HeadlineFrom != 32 || s4.HeadlineTo != 32 || s4.NewAmount != 0 || s4.ResolvedAmount != 0 || s4.OtherAmount() != 0 {
		t.Fatalf("run 4 summary = %+v, want run-3, 32 -> 32, all zero", s4)
	}

	// A later run whose checks did not run stores no summary and is not the baseline.
	if err := st.RecordRun(ctx, model.SyncRun{ID: "run-5", Timestamp: ts.Add(5 * time.Hour), BillingPeriod: "2026-10"}, nil, &s4); err != nil {
		t.Fatalf("record skipped run: %v", err)
	}
	if p := readSyncRuns(t, st)["run-5"]; p["headline_amount"] != nil || p["new_keys"] != nil {
		t.Fatalf("skipped run props = %v, want no summary", p)
	}

	// The served read is run 4's summary with empty lists.
	got, ok, err := st.LatestChanges(ctx)
	if err != nil || !ok || got.RunID != "run-4" || got.Summary.PreviousRunID != "run-3" || got.Summary.HeadlineTo != 32 ||
		len(got.New)+len(got.Reopened)+len(got.Resolved) != 0 {
		t.Fatalf("LatestChanges = %+v ok %v err %v, want run-4 with no changes", got, ok, err)
	}
}

// TestIntegration_LatestChangesItems: the served lists are the stored nodes read by key,
// a resolved one as last stored (stale, last saving), and a first run keeps first_run.
func TestIntegration_LatestChangesItems(t *testing.T) {
	st := testStore(t)
	wipeRecommendations(t, st)
	wipeSyncRuns(t, st)
	t.Cleanup(func() {
		wipeRecommendations(t, st)
		wipeSyncRuns(t, st)
	})
	ctx := context.Background()

	target := func(n string) string { return "/subscriptions/s1/resourcegroups/rg/providers/p/" + n }
	gone := model.Recommendation{Key: model.RecommendationKey(model.KindOrphan, target("gone")), Kind: model.KindOrphan,
		TargetResourceID: target("gone"), Savings: 7.25, Currency: "EUR", Source: model.SourceGraph, DetailJSON: "{}"}
	fresh := model.Recommendation{Key: model.RecommendationKey(model.KindOrphan, target("new")), Kind: model.KindOrphan,
		TargetResourceID: target("new"), Savings: 10, Currency: "EUR", Source: model.SourceGraph, DetailJSON: "{}"}
	ts := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	sweep := []string{model.KindOrphan}

	if _, err := st.UpsertRecommendations(ctx, []model.Recommendation{gone}, model.SyncRun{ID: "run-1", Timestamp: ts}, sweep); err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if err := st.RecordRun(ctx, model.SyncRun{ID: "run-1", Timestamp: ts, ChecksRan: true},
		nil, &model.RunSummary{FirstRun: true, HeadlineTo: 7.25, OpenCount: 1, NewKeys: []string{gone.Key}, ReopenedKeys: []string{}, ResolvedKeys: []string{}, NewAmount: 7.25}); err != nil {
		t.Fatalf("record run 1: %v", err)
	}
	if got, ok, err := st.LatestChanges(ctx); err != nil || !ok || !got.Summary.FirstRun || got.Summary.PreviousRunID != "" || len(got.New) != 1 {
		t.Fatalf("run 1 LatestChanges = %+v ok %v err %v, want first run with one new item", got, ok, err)
	}

	run2 := model.SyncRun{ID: "run-2", Timestamp: ts.Add(time.Hour), ChecksRan: true}
	changes, err := st.UpsertRecommendations(ctx, []model.Recommendation{fresh}, run2, sweep)
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	summary, err := model.BuildRunSummary(&model.PreviousRun{RunID: "run-1", HeadlineAmount: 7.25}, changes, []model.Recommendation{fresh}, "EUR")
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if err := st.RecordRun(ctx, run2, nil, &summary); err != nil {
		t.Fatalf("record run 2: %v", err)
	}
	got, ok, err := st.LatestChanges(ctx)
	if err != nil || !ok {
		t.Fatalf("LatestChanges: ok %v err %v", ok, err)
	}
	if len(got.New) != 1 || got.New[0].TargetResourceID != target("new") || got.New[0].Status != model.StatusOpen || got.New[0].Savings != 10 {
		t.Errorf("new = %+v, want the open 10 EUR finding", got.New)
	}
	if len(got.Resolved) != 1 || got.Resolved[0].TargetResourceID != target("gone") || got.Resolved[0].Status != model.StatusStale ||
		got.Resolved[0].Savings != 7.25 || got.Resolved[0].AsOfRun != "run-1" {
		t.Errorf("resolved = %+v, want the stale 7.25 EUR finding as last stored", got.Resolved)
	}
	if got.Summary.HeadlineFrom != 7.25 || got.Summary.HeadlineTo != 10 || got.Summary.ResolvedAmount != 7.25 || got.Summary.NewAmount != 10 {
		t.Errorf("summary = %+v, want 7.25 -> 10, new 10, resolved 7.25", got.Summary)
	}
}

// TestIntegration_ChangeSetDuplicateKeyAndKept (review): a key repeated in one batch is
// one new finding with the last row's saving (what the node keeps), and a kept
// delete-type finding is flagged Kept both when written and when the sweep resolves it.
func TestIntegration_ChangeSetDuplicateKeyAndKept(t *testing.T) {
	st := testStore(t)
	wipeRecommendations(t, st)
	t.Cleanup(func() { wipeRecommendations(t, st) })
	ctx := context.Background()

	const target = "/subscriptions/s1/resourcegroups/rg/providers/p/dup"
	dup := func(amount float64) model.Recommendation {
		return model.Recommendation{Key: model.RecommendationKey(model.KindOrphan, target), Kind: model.KindOrphan, TargetResourceID: target,
			Savings: amount, Currency: "EUR", Source: model.SourceGraph, DetailJSON: "{}"}
	}
	const keptTarget = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/keep"
	kept := model.Recommendation{Key: model.RecommendationKey(model.KindOrphan, keptTarget), Kind: model.KindOrphan, TargetResourceID: keptTarget,
		Savings: 50, Currency: "EUR", Source: model.SourceGraph, DetailJSON: "{}", KeptByTag: true}
	ts := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	sweep := []string{model.KindOrphan}

	changes, err := st.UpsertRecommendations(ctx, []model.Recommendation{dup(5), dup(8), kept}, model.SyncRun{ID: "run-1", Timestamp: ts}, sweep)
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	want := []model.FindingChange{
		{Key: dup(0).Key, Kind: model.KindOrphan, Savings: 8, Currency: "EUR"},
		{Key: kept.Key, Kind: model.KindOrphan, Savings: 50, Currency: "EUR", Kept: true},
	}
	if !slices.Equal(changes.New, want) || len(changes.Reopened) != 0 || len(changes.Resolved) != 0 {
		t.Fatalf("run 1 changes = %+v, want new %+v", changes, want)
	}

	changes, err = st.UpsertRecommendations(ctx, []model.Recommendation{dup(8)}, model.SyncRun{ID: "run-2", Timestamp: ts.Add(time.Hour)}, sweep)
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if len(changes.Resolved) != 1 || changes.Resolved[0] != want[1] || len(changes.New) != 0 {
		t.Fatalf("run 2 changes = %+v, want only the kept finding resolved, Kept true", changes)
	}
}

// readStaleAt returns a :Recommendation's stale_at (nil when unset).
func readStaleAt(t *testing.T, st *Store, key string) any {
	t.Helper()
	ctx := context.Background()
	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(ctx, session, "read stale_at")
	res, err := session.Run(ctx, `MATCH (r:Recommendation {key: $key}) RETURN r.stale_at AS s`, map[string]any{"key": key})
	if err != nil {
		t.Fatalf("reading stale_at: %v", err)
	}
	row, err := res.Single(ctx)
	if err != nil {
		t.Fatalf("reading stale_at row: %v", err)
	}
	v, _ := row.Get("s")
	return v
}
