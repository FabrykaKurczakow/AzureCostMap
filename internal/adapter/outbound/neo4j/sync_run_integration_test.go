//go:build integration

package neo4j

import (
	"context"
	"reflect"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_SyncRun records runs, reads them back with raw Cypher, and checks
// LatestCoverage serves the newest run with checks_ran true. Re-recording a run id
// overwrites it (MERGE), so the test is run-twice safe.
func TestIntegration_SyncRun(t *testing.T) {
	st := testStore(t)
	wipeSyncRuns(t, st)
	t.Cleanup(func() { wipeSyncRuns(t, st) })
	ctx := context.Background()

	got, err := st.LatestCoverage(ctx)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("LatestCoverage on no runs = %#v, %v; want an empty non-nil slice", got, err)
	}

	ts1 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	retier := model.Coverage{Check: model.CheckDiskRetier, Examined: 5, Flagged: 1, NotFlagged: 1,
		Skipped: []model.CoverageSkip{{Reason: model.SkipNoMetric, Count: 2}, {Reason: model.SkipOSDisk, Count: 1}}}
	advisor := model.Coverage{Check: model.CheckAdvisor, Examined: 2, Flagged: 2}
	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, BillingPeriod: "2026-11", ChecksRan: true}
	if err := st.RecordRun(ctx, run1, []model.Coverage{retier, advisor}, nil); err != nil {
		t.Fatalf("record run-1: %v", err)
	}
	props := readSyncRuns(t, st)["run-1"]
	wantJSON := `[{"check":"disk-retier","examined":5,"flagged":1,"not_flagged":1,"skipped":[{"reason":"no-metric","count":2},{"reason":"os-disk","count":1}]},` +
		`{"check":"advisor","examined":2,"flagged":2,"not_flagged":0,"skipped":[]}]`
	if props["billing_period"] != "2026-11" || props["checks_ran"] != true || props["coverage_json"] != wantJSON {
		t.Fatalf("run-1 props = %v", props)
	}
	if ts, ok := props["ts"].(time.Time); !ok || !ts.Equal(ts1) {
		t.Fatalf("run-1 ts = %v, want %v", props["ts"], ts1)
	}

	// A later skipped run carries no coverage and does not hide run-1's.
	run2 := model.SyncRun{ID: "run-2", Timestamp: ts1.Add(time.Hour), BillingPeriod: "2026-10"}
	if err := st.RecordRun(ctx, run2, []model.Coverage{advisor}, nil); err != nil {
		t.Fatalf("record run-2: %v", err)
	}
	if p := readSyncRuns(t, st)["run-2"]; p["checks_ran"] != false || p["coverage_json"] != nil {
		t.Fatalf("run-2 props = %v, want checks_ran false and no coverage_json", p)
	}
	// Sorted by check: advisor before disk-retier.
	want := []model.Coverage{advisor, retier}
	if got, err := st.LatestCoverage(ctx); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("LatestCoverage after skipped run = %+v, %v; want run-1's %+v", got, err, want)
	}

	// A newer run with checks wins; re-recording it overwrites the same node.
	waste := model.Coverage{Check: model.CheckReservationWaste, Examined: 16, Flagged: 11, NotFlagged: 5}
	run3 := model.SyncRun{ID: "run-3", Timestamp: ts1.Add(2 * time.Hour), BillingPeriod: "2026-11", ChecksRan: true}
	for range 2 {
		if err := st.RecordRun(ctx, run3, []model.Coverage{waste}, nil); err != nil {
			t.Fatalf("record run-3: %v", err)
		}
	}
	if n := len(readSyncRuns(t, st)); n != 3 {
		t.Fatalf(":SyncRun nodes = %d, want 3 (re-record MERGEs on run_id)", n)
	}
	if got, err := st.LatestCoverage(ctx); err != nil || !reflect.DeepEqual(got, []model.Coverage{waste}) {
		t.Fatalf("LatestCoverage = %+v, %v; want run-3's waste record", got, err)
	}
}

// readSyncRuns returns every :SyncRun's properties by run_id.
func readSyncRuns(t *testing.T, st *Store) map[string]map[string]any {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(context.Background(), session, "read sync runs")
	result, err := session.Run(context.Background(), `MATCH (r:SyncRun) RETURN r.run_id AS id, properties(r) AS props`, nil)
	if err != nil {
		t.Fatalf("reading sync runs: %v", err)
	}
	out := make(map[string]map[string]any)
	for result.Next(context.Background()) {
		rec := result.Record()
		id, _ := rec.Get("id")
		props, _ := rec.Get("props")
		out[id.(string)] = props.(map[string]any)
	}
	if err := result.Err(); err != nil {
		t.Fatalf("iterating sync runs: %v", err)
	}
	return out
}

// wipeSyncRuns deletes every :SyncRun (the label's own cleanup helper).
func wipeSyncRuns(t *testing.T, st *Store) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(context.Background(), session, "wipe sync runs")
	if _, err := session.Run(context.Background(), `MATCH (r:SyncRun) DETACH DELETE r`, nil); err != nil {
		t.Fatalf("wiping sync runs: %v", err)
	}
}
