//go:build integration

// Integration tests for :DiskMetric persistence, run against a live Neo4j. Enable
// with the same env + tag as the rest of the store integration suite:
//
//	AZURECOSTMAP_TEST_NEO4J_URI=bolt://localhost:7689 \
//	AZURECOSTMAP_TEST_NEO4J_PASSWORD=azurecostmaptest \
//	AZURECOSTMAP_TEST_ALLOW_WIPE=1 \
//	go test -race -tags=integration ./internal/adapter/outbound/neo4j/...
package neo4j

import (
	"context"
	"slices"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_DiskMetricSupersedeByRun exercises the run-scoped lifecycle of
// :DiskMetric: a metric written in a run is linked to its disk via HAS_METRIC;
// re-measuring the same (disk, lun, window) in a later run overwrites the percentiles
// in place (MERGE onto the same node); a metric not re-written is DELETED by the
// supersede sweep; and an empty batch is a complete no-op (the no-mass-wipe guard).
func TestIntegration_DiskMetricSupersedeByRun(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)

	// Seed the two disks as :AzureResource nodes so HAS_METRIC has something to link.
	ts1 := time.Now().UTC()
	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, TenantID: "tenant"}
	seedRun(t, st, "run-1", ts1, []string{"diskA", "diskB"})

	const ridPrefix = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/"
	const window = "P14D"
	ridA := ridPrefix + "diskA"
	ridB := ridPrefix + "diskB"
	keyA := model.DiskMetricKey(ridA, 0, window)
	keyB := model.DiskMetricKey(ridB, 0, window)

	metricA := model.DiskMetric{
		Key: keyA, ResourceID: ridA, LUN: 0, Window: window,
		IOPSP95: 100, IOPSP99: 150, BWP95: 40, TargetIOPS: 5000,
	}

	// run-1: write metricA. It must be present, stamped run-1, and linked to diskA.
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{metricA}, run1); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	if n := countDiskMetrics(t, st, keyA); n != 1 {
		t.Fatalf("metricA node count after run-1 = %d, want 1", n)
	}
	if asOf, iops := readDiskMetricState(t, st, keyA); asOf != "run-1" || iops != 100 {
		t.Fatalf("metricA after run-1 = (%q, iops_p95=%v), want (run-1, 100)", asOf, iops)
	}
	if !hasMetricLink(t, st, ridA, keyA) {
		t.Fatalf("metricA after run-1: expected (:AzureResource %q)-[:HAS_METRIC]->(:DiskMetric)", ridA)
	}

	// run-2: write metricB only. metricA was NOT re-written → the supersede sweep must
	// DELETE it; metricB must be present, stamped run-2, and linked to diskB.
	ts2 := ts1.Add(time.Minute)
	run2 := model.SyncRun{ID: "run-2", Timestamp: ts2, TenantID: "tenant"}
	metricB := model.DiskMetric{
		Key: keyB, ResourceID: ridB, LUN: 0, Window: window,
		IOPSP95: 200, IOPSP99: 260, BWP95: 80, TargetIOPS: 5000,
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{metricB}, run2); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if n := countDiskMetrics(t, st, keyA); n != 0 {
		t.Fatalf("metricA node count after run-2 = %d, want 0 (superseded/deleted)", n)
	}
	if asOf, iops := readDiskMetricState(t, st, keyB); asOf != "run-2" || iops != 200 {
		t.Fatalf("metricB after run-2 = (%q, iops_p95=%v), want (run-2, 200)", asOf, iops)
	}
	if !hasMetricLink(t, st, ridB, keyB) {
		t.Fatalf("metricB after run-2: expected (:AzureResource %q)-[:HAS_METRIC]->(:DiskMetric)", ridB)
	}

	// run-3: re-measure diskB with NEW percentiles. It must overwrite in place — same
	// node (count stays 1), as_of_run=run-3, iops_p95 updated.
	ts3 := ts2.Add(time.Minute)
	run3 := model.SyncRun{ID: "run-3", Timestamp: ts3, TenantID: "tenant"}
	metricBv2 := metricB
	metricBv2.IOPSP95 = 222
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{metricBv2}, run3); err != nil {
		t.Fatalf("upsert run-3: %v", err)
	}
	if n := countDiskMetrics(t, st, keyB); n != 1 {
		t.Fatalf("metricB node count after run-3 = %d, want 1 (MERGE in place, not a new node)", n)
	}
	if asOf, iops := readDiskMetricState(t, st, keyB); asOf != "run-3" || iops != 222 {
		t.Fatalf("metricB after run-3 = (%q, iops_p95=%v), want (run-3, 222)", asOf, iops)
	}

	// run-4: EMPTY batch. The no-mass-wipe guard means nothing is upserted or swept —
	// metricB, the only metric, stays exactly as run-3 left it.
	ts4 := ts3.Add(time.Minute)
	run4 := model.SyncRun{ID: "run-4", Timestamp: ts4, TenantID: "tenant"}
	if err := st.UpsertDiskMetrics(ctx, nil, run4); err != nil {
		t.Fatalf("upsert run-4 empty: %v", err)
	}
	if n := countDiskMetrics(t, st, keyB); n != 1 {
		t.Fatalf("metricB node count after empty run-4 = %d, want 1 (empty batch must not sweep)", n)
	}
	if asOf, iops := readDiskMetricState(t, st, keyB); asOf != "run-3" || iops != 222 {
		t.Fatalf("metricB after empty run-4 = (%q, iops_p95=%v), want (run-3, 222) — empty batch must not change it", asOf, iops)
	}
}

// TestIntegration_DiskMetricCreatedWhenDiskAbsent locks in the documented Cypher
// behaviour of the upsert: a metric whose parent :AzureResource is NOT in the graph
// is still persisted (the MERGE+SET on the metric commit before the trailing MATCH),
// just left UNLINKED — there is no HAS_METRIC edge. It is then reaped by the next
// run's supersede sweep like any other prior-run metric. This exercises the one
// branch the supersede test does not: the disk-absent / metrics-only case.
func TestIntegration_DiskMetricCreatedWhenDiskAbsent(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)
	// Deliberately NO seedRun for the ghost disk — it does not exist in the graph.

	const window = "P14D"
	ridGhost := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/ghost"
	keyGhost := model.DiskMetricKey(ridGhost, 0, window)
	metric := model.DiskMetric{
		Key: keyGhost, ResourceID: ridGhost, LUN: 0, Window: window,
		IOPSP95: 10, IOPSP99: 20, BWP95: 5, TargetIOPS: 3000,
	}

	ts1 := time.Now().UTC()
	run1 := model.SyncRun{ID: "run-1", Timestamp: ts1, TenantID: "tenant"}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{metric}, run1); err != nil {
		t.Fatalf("upsert run-1: %v", err)
	}
	// The metric node IS created even though its disk is absent...
	if n := countDiskMetrics(t, st, keyGhost); n != 1 {
		t.Fatalf("ghost metric node count after run-1 = %d, want 1 (created regardless of disk presence)", n)
	}
	// ...but it carries ZERO incoming HAS_METRIC edges (no :AzureResource to MATCH).
	if n := countIncomingMetricLinks(t, st, keyGhost); n != 0 {
		t.Fatalf("ghost metric incoming HAS_METRIC edges = %d, want 0 (disk absent → unlinked)", n)
	}

	// Next run, ghost not re-written: the global supersede sweep reaps it like any
	// other prior-run metric (the unlinked node is not special-cased).
	ts2 := ts1.Add(time.Minute)
	run2 := model.SyncRun{ID: "run-2", Timestamp: ts2, TenantID: "tenant"}
	const otherRid = "/subscriptions/s1/resourcegroups/rg1/providers/p/r/diskB"
	seedRun(t, st, "run-2", ts2, []string{"diskB"})
	other := model.DiskMetric{
		Key: model.DiskMetricKey(otherRid, 0, window), ResourceID: otherRid, LUN: 0, Window: window,
		IOPSP95: 1, IOPSP99: 2, BWP95: 1, TargetIOPS: 3000,
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{other}, run2); err != nil {
		t.Fatalf("upsert run-2: %v", err)
	}
	if n := countDiskMetrics(t, st, keyGhost); n != 0 {
		t.Fatalf("ghost metric node count after run-2 = %d, want 0 (swept as a prior-run metric)", n)
	}
}

// TestIntegration_DiskMetricHourlySeries writes a metric carrying the hourly
// I/O series and reads it back (io_start as a datetime, the three parallel lists in
// order). It then re-measures the SAME key with no series and asserts all four io_*
// properties are GONE (IS NULL) — not empty lists, not zeros — so a disk with no I/O
// data never reads as idle and never keeps a previous run's series. Re-runnable: the
// setup wipe removes every :DiskMetric it creates.
func TestIntegration_DiskMetricHourlySeries(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)

	ts1 := time.Now().UTC()
	seedRun(t, st, "run-1", ts1, []string{"diskIO"})
	const window = "P14D"
	rid := "/subscriptions/s1/resourcegroups/rg1/providers/p/r/diskIO"
	key := model.DiskMetricKey(rid, 2, window)
	start := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)
	metric := model.DiskMetric{
		Key: key, ResourceID: rid, LUN: 2, Window: window,
		IOPSP95: 7, IOPSP99: 9, BWP95: 1, TargetIOPS: 2300,
		IOStart: start, IOHours: []int{0, 1, 335}, IOOps: []float64{9156, 0, 898400}, IOBytes: []float64{1.52e8, 0, 1.63e10},
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{metric}, model.SyncRun{ID: "run-1", Timestamp: ts1}); err != nil {
		t.Fatalf("upsert with series: %v", err)
	}
	rec := readDiskMetricIO(t, st, key)
	gotStart, ok := rec["io_start"].(time.Time)
	if !ok || !gotStart.Equal(start) {
		t.Fatalf("io_start = %v (%T), want %v as a datetime", rec["io_start"], rec["io_start"], start)
	}
	wantLists := map[string][]any{
		"io_hours": {int64(0), int64(1), int64(335)},
		"io_ops":   {9156.0, 0.0, 898400.0},
		"io_bytes": {1.52e8, 0.0, 1.63e10},
	}
	for prop, want := range wantLists {
		got, ok := rec[prop].([]any)
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s = %v (%T), want %v", prop, rec[prop], rec[prop], want)
		}
	}
	if p95, _ := rec["iops_p95"].(float64); p95 != 7 {
		t.Errorf("iops_p95 = %v, want 7 (percentiles unchanged alongside the series)", rec["iops_p95"])
	}

	// run-2: same disk, no I/O data → none of the four properties may remain.
	ts2 := ts1.Add(time.Minute)
	noSeries := model.DiskMetric{Key: key, ResourceID: rid, LUN: 2, Window: window, IOPSP95: 8, IOPSP99: 9, BWP95: 1, TargetIOPS: 2300}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{noSeries}, model.SyncRun{ID: "run-2", Timestamp: ts2}); err != nil {
		t.Fatalf("upsert without series: %v", err)
	}
	rec = readDiskMetricIO(t, st, key)
	for _, prop := range []string{"io_start", "io_hours", "io_ops", "io_bytes"} {
		if rec[prop] != nil {
			t.Errorf("%s = %v after a no-data re-measure, want absent (IS NULL)", prop, rec[prop])
		}
	}
	if p95, _ := rec["iops_p95"].(float64); p95 != 8 {
		t.Errorf("iops_p95 = %v, want 8", rec["iops_p95"])
	}
}

// readDiskMetricIO reads the io_* properties and iops_p95 of one :DiskMetric.
func readDiskMetricIO(t *testing.T, st *Store, key string) map[string]any {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	result, err := session.Run(context.Background(),
		`MATCH (m:DiskMetric {key: $key})
		 RETURN m.io_start AS io_start, m.io_hours AS io_hours, m.io_ops AS io_ops,
		        m.io_bytes AS io_bytes, m.iops_p95 AS iops_p95`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running disk metric io query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading disk metric io: %v", err)
	}
	return rec.AsMap()
}

func wipeDiskMetrics(t *testing.T, st *Store) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()
	if _, err := session.Run(context.Background(), `MATCH (m:DiskMetric) DETACH DELETE m`, nil); err != nil {
		t.Fatalf("wiping disk metrics: %v", err)
	}
}

// readDiskMetricState reads the as_of_run and iops_p95 for one :DiskMetric.
func readDiskMetricState(t *testing.T, st *Store, key string) (asOfRun string, iopsP95 float64) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (m:DiskMetric {key: $key}) RETURN m.as_of_run AS as_of_run, m.iops_p95 AS iops_p95`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running disk metric state query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading disk metric state: %v", err)
	}

	asOfVal, ok := rec.Get("as_of_run")
	if !ok {
		t.Fatalf("disk metric state missing as_of_run column")
	}
	asOfRun, ok = asOfVal.(string)
	if !ok {
		t.Fatalf("disk metric as_of_run is %T, want string", asOfVal)
	}

	iopsVal, ok := rec.Get("iops_p95")
	if !ok {
		t.Fatalf("disk metric state missing iops_p95 column")
	}
	iopsP95, ok = iopsVal.(float64)
	if !ok {
		t.Fatalf("disk metric iops_p95 is %T, want float64", iopsVal)
	}
	return asOfRun, iopsP95
}

// countDiskMetrics returns how many :DiskMetric nodes carry the given key.
func countDiskMetrics(t *testing.T, st *Store, key string) int64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (m:DiskMetric {key: $key}) RETURN count(m) AS n`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running disk metric count query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading disk metric count: %v", err)
	}
	v, ok := rec.Get("n")
	if !ok {
		t.Fatalf("count result missing n column")
	}
	n, ok := v.(int64)
	if !ok {
		t.Fatalf("count n is %T, want int64", v)
	}
	return n
}

// countIncomingMetricLinks returns how many HAS_METRIC edges point INTO the
// :DiskMetric with the given key (from any node). Used to assert an unlinked metric.
func countIncomingMetricLinks(t *testing.T, st *Store, key string) int64 {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (m:DiskMetric {key: $key}) OPTIONAL MATCH (m)<-[r:HAS_METRIC]-() RETURN count(r) AS n`,
		map[string]any{"key": key})
	if err != nil {
		t.Fatalf("running incoming HAS_METRIC count query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading incoming HAS_METRIC count: %v", err)
	}
	v, _ := rec.Get("n")
	n, ok := v.(int64)
	if !ok {
		t.Fatalf("incoming link count n is %T, want int64", v)
	}
	return n
}

// hasMetricLink reports whether (:AzureResource {resource_id})-[:HAS_METRIC]->
// (:DiskMetric {key}) exists.
func hasMetricLink(t *testing.T, st *Store, resourceID, key string) bool {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(context.Background()) }()

	result, err := session.Run(context.Background(),
		`MATCH (d:AzureResource {resource_id: $rid})-[:HAS_METRIC]->(m:DiskMetric {key: $key}) RETURN count(*) AS n`,
		map[string]any{"rid": resourceID, "key": key})
	if err != nil {
		t.Fatalf("running HAS_METRIC link query: %v", err)
	}
	rec, err := result.Single(context.Background())
	if err != nil {
		t.Fatalf("reading HAS_METRIC link count: %v", err)
	}
	v, _ := rec.Get("n")
	n, ok := v.(int64)
	if !ok {
		t.Fatalf("link count n is %T, want int64", v)
	}
	return n > 0
}
