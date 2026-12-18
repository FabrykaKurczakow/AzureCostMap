package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port/porttest"
)

// requestedMetric asserts the client issued exactly ONE metric name (no comma) and
// returns it. Azure Monitor's data plane 400s on a comma-joined multi-metric request
// for the VM disk metrics (verified live), so the adapter MUST query one name
// per GET; this guards that contract.
func requestedMetric(t *testing.T, r *http.Request) string {
	t.Helper()
	name := r.URL.Query().Get("metricnames")
	if name == "" || strings.Contains(name, ",") {
		t.Errorf("metricnames = %q, want exactly one name (no comma): Azure Monitor 400s on comma-joined VM disk metrics", name)
	}
	return name
}

// metricsByName returns only the fixture series whose name matches, mimicking Azure's
// single-metric response (one name per request now returns just that metric's series).
func metricsByName(t *testing.T, fixture []byte, name string) metricsResponse {
	t.Helper()
	var full metricsResponse
	if err := json.Unmarshal(fixture, &full); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	out := metricsResponse{}
	for _, s := range full.Value {
		if s.Name.Value == name {
			out.Value = append(out.Value, s)
		}
	}
	return out
}

func writeMetrics(t *testing.T, w http.ResponseWriter, resp metricsResponse) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		t.Errorf("encode: %v", err)
	}
}

// singleMetricHandler stubs the Monitor endpoint the way the live API behaves: it
// asserts one metric name per request and returns only that metric's series from the
// fixture, counting requests so tests can assert one GET per metric name.
func singleMetricHandler(t *testing.T, fixture []byte, calls *int) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		*calls++
		name := requestedMetric(t, r)
		writeMetrics(t, w, metricsByName(t, fixture, name))
	}
}

func newTestMonitorClient(t *testing.T, baseURL string) *MonitorClient {
	t.Helper()
	c := NewMonitorClient(MonitorConfig{TokenProvider: fakeToken{}, Timeout: 5 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	c.wait = func(context.Context, time.Duration) error { return nil } // no real sleeps
	return c
}

func mustReadFixture(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", path, err)
	}
	return b
}

// singleChunkWindow is shorter than monitorChunk (7d), so chunkWindow yields one sub.
func singleChunkWindow() port.MetricWindow {
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	return port.MetricWindow{From: from, To: from.Add(24 * time.Hour), Label: "P14D"}
}

func TestMonitorClient_DiskMetrics_Percentiles(t *testing.T) {
	fixture := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_lun0.json")
	var calls int
	srv := httptest.NewServer(singleMetricHandler(t, fixture, &calls))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"}
	got, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, singleChunkWindow())
	if err != nil {
		t.Fatalf("DiskMetrics: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d metrics, want 1", len(got))
	}
	// Data disk → 3 percentile + 4 I/O metric names, 1 chunk → 7 single-metric GETs.
	if calls != 7 {
		t.Fatalf("calls = %d, want 7 (one GET per metric name: iops, bw, target + 4 I/O)", calls)
	}
	m := got[0]
	// Series 1..20 (nearest-rank): P95=rank19=19, P99=rank20=20; BW same; target=5000.
	if m.ResourceID != target.DiskResourceID || m.LUN != 0 || m.Window != "P14D" {
		t.Errorf("identity = (%q, lun %d, window %q), want (diskA, 0, P14D)", m.ResourceID, m.LUN, m.Window)
	}
	if m.IOPSP95 != 19 || m.IOPSP99 != 20 || m.BWP95 != 19 || m.TargetIOPS != 5000 {
		t.Errorf("metrics = iops_p95 %v iops_p99 %v bw_p95 %v target %v, want 19/20/19/5000",
			m.IOPSP95, m.IOPSP99, m.BWP95, m.TargetIOPS)
	}
	// The fixture carries no I/O series: the metric is still emitted, with NO hourly
	// series (no data is never laundered into zeros).
	if len(m.IOHours) != 0 || len(m.IOOps) != 0 || len(m.IOBytes) != 0 || !m.IOStart.IsZero() {
		t.Errorf("io series = (%v, %v, %v, %v), want empty and zero start", m.IOStart, m.IOHours, m.IOOps, m.IOBytes)
	}
}

// ioTimeseries builds one LUN's PT1H timeseries: hour offsets from
// singleChunkWindow().From → per-second averages (nil = a gap datapoint, no average).
func ioTimeseries(lun int, points map[int]*float64) metricTimeseries {
	md := metricMetadata{Value: strconv.Itoa(lun)}
	md.Name.Value = "lun"
	ts := metricTimeseries{Metadatavalues: []metricMetadata{md}}
	from := singleChunkWindow().From
	for h := 0; h < 24; h++ {
		if v, ok := points[h]; ok {
			stamp := from.Add(time.Duration(h) * time.Hour).Format(time.RFC3339)
			ts.Data = append(ts.Data, metricDatapoint{TimeStamp: stamp, Average: v})
		}
	}
	return ts
}

// ioResponse wraps timeseries as a single-metric Metrics-List response.
func ioResponse(name string, series ...metricTimeseries) metricsResponse {
	var s metricSeries
	s.Name.Value = name
	s.Timeseries = series
	return metricsResponse{Value: []metricSeries{s}}
}

func f(v float64) *float64 { return &v }

// TestMonitorClient_HourlyIO drives the full adapter path for a data disk: the three
// percentile metrics at PT1M/Maximum and the four I/O metrics at PT1H/Average, one GET
// each. Hour 0 has all four series; hour 1 is missing write bytes (a gap datapoint) and
// is dropped, not zero-filled; hour 2 is genuinely idle (real 0-valued points) and is
// kept as 0; hour 3 exists only on another LUN's series and must be ignored.
func TestMonitorClient_HourlyIO(t *testing.T) {
	fixture := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_lun0.json")
	io := map[string]metricsResponse{
		metricDataDiskReadOps: ioResponse(metricDataDiskReadOps,
			ioTimeseries(0, map[int]*float64{0: f(10), 1: f(1), 2: f(0)}),
			ioTimeseries(1, map[int]*float64{3: f(99)})), // a stray other-LUN series
		metricDataDiskWriteOps:   ioResponse(metricDataDiskWriteOps, ioTimeseries(0, map[int]*float64{0: f(5), 1: f(1), 2: f(0)})),
		metricDataDiskReadBytes:  ioResponse(metricDataDiskReadBytes, ioTimeseries(0, map[int]*float64{0: f(1000), 1: f(1), 2: f(0)})),
		metricDataDiskWriteBytes: ioResponse(metricDataDiskWriteBytes, ioTimeseries(0, map[int]*float64{0: f(500), 1: nil, 2: f(0)})),
	}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		name := requestedMetric(t, r)
		q := r.URL.Query()
		body, isIO := io[name]
		wantInterval, wantAgg := "PT1M", "Maximum"
		if isIO {
			wantInterval, wantAgg = "PT1H", "Average"
		}
		if q.Get("interval") != wantInterval || q.Get("aggregation") != wantAgg {
			t.Errorf("%s: interval/aggregation = %s/%s, want %s/%s", name, q.Get("interval"), q.Get("aggregation"), wantInterval, wantAgg)
		}
		if q.Get("$filter") != "LUN eq '0'" {
			t.Errorf("%s: $filter = %q, want LUN eq '0'", name, q.Get("$filter"))
		}
		if !isIO {
			body = metricsByName(t, fixture, name)
		}
		writeMetrics(t, w, body)
	}))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	window := singleChunkWindow()
	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "diskA"}
	got, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, window)
	if err != nil {
		t.Fatalf("DiskMetrics: %v", err)
	}
	if calls != 7 {
		t.Fatalf("calls = %d, want 7 (3 percentile + 4 I/O metric names, one GET each)", calls)
	}
	m := got[0]
	if m.IOPSP95 != 19 || m.IOPSP99 != 20 {
		t.Errorf("percentiles changed: p95 %v p99 %v, want 19/20", m.IOPSP95, m.IOPSP99)
	}
	if !m.IOStart.Equal(window.From) {
		t.Errorf("IOStart = %v, want window.From %v", m.IOStart, window.From)
	}
	wantHours := []int{0, 2}
	wantOps := []float64{(10 + 5) * 3600, 0}
	wantBytes := []float64{(1000 + 500) * 3600, 0}
	if !slices.Equal(m.IOHours, wantHours) || !slices.Equal(m.IOOps, wantOps) || !slices.Equal(m.IOBytes, wantBytes) {
		t.Errorf("series = hours %v ops %v bytes %v, want %v %v %v", m.IOHours, m.IOOps, m.IOBytes, wantHours, wantOps, wantBytes)
	}
}

func TestCombineHourlyIO(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                       string
		rOps, wOps, rBytes, wBytes map[int]float64
		wantHours                  []int
		wantOps, wantBytes         []float64
	}{
		{
			name: "all four present, sorted, scaled by 3600",
			rOps: map[int]float64{5: 1, 0: 2}, wOps: map[int]float64{5: 1, 0: 0},
			rBytes: map[int]float64{5: 10, 0: 20}, wBytes: map[int]float64{5: 10, 0: 0},
			wantHours: []int{0, 5}, wantOps: []float64{7200, 7200}, wantBytes: []float64{72000, 72000},
		},
		{
			name: "hour missing from any one series is dropped",
			rOps: map[int]float64{0: 1, 1: 1, 2: 1, 3: 1}, wOps: map[int]float64{0: 1, 2: 1, 3: 1},
			rBytes: map[int]float64{0: 1, 1: 1, 3: 1}, wBytes: map[int]float64{0: 1, 1: 1, 2: 1},
			wantHours: []int{0}, wantOps: []float64{7200}, wantBytes: []float64{7200},
		},
		{
			name: "real zeros are kept (idle is not missing)",
			rOps: map[int]float64{4: 0}, wOps: map[int]float64{4: 0}, rBytes: map[int]float64{4: 0}, wBytes: map[int]float64{4: 0},
			wantHours: []int{4}, wantOps: []float64{0}, wantBytes: []float64{0},
		},
		{
			name: "no data gives empty series",
			rOps: map[int]float64{}, wOps: map[int]float64{1: 1}, rBytes: map[int]float64{1: 1}, wBytes: map[int]float64{1: 1},
			wantHours: nil, wantOps: []float64{}, wantBytes: []float64{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, o, b := combineHourlyIO(tt.rOps, tt.wOps, tt.rBytes, tt.wBytes)
			if !slices.Equal(h, tt.wantHours) || !slices.Equal(o, tt.wantOps) || !slices.Equal(b, tt.wantBytes) {
				t.Errorf("got %v %v %v, want %v %v %v", h, o, b, tt.wantHours, tt.wantOps, tt.wantBytes)
			}
		})
	}
}

// TestHourlyAverages_OffGridFailsLoud: a datapoint not on the window's hour grid (or
// outside it) means the PT1H contract broke; it must error, not land on a wrong offset.
func TestHourlyAverages_OffGridFailsLoud(t *testing.T) {
	t.Parallel()
	window := singleChunkWindow()
	for _, ts := range []string{"2026-06-01T00:30:00Z", "2026-05-31T23:00:00Z", "2026-06-02T00:00:00Z"} {
		body := fmt.Sprintf(`{"value":[{"name":{"value":%q},"timeseries":[{"metadatavalues":[{"name":{"value":"lun"},"value":"0"}],"data":[{"timeStamp":%q,"average":1}]}]}]}`,
			metricDataDiskReadOps, ts)
		var resp metricsResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if err := hourlyAverages(&resp, metricDataDiskReadOps, 0, window, map[int]float64{}); err == nil {
			t.Errorf("timestamp %s: want an off-grid error, got nil", ts)
		}
	}
}

// TestMonitorClient_Contract drives the fixture-backed adapter through the SAME
// shared contract the fake passes. It uses the MULTI-LUN fixture so the two
// targets (LUN 0, LUN 1) get genuinely distinct series — the contract would fail-loud
// for the LUN-1 target if the adapter did not isolate per-LUN.
func TestMonitorClient_Contract(t *testing.T) {
	fixture := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_multilun.json")
	var calls int
	srv := httptest.NewServer(singleMetricHandler(t, fixture, &calls))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	targets := []port.DiskMetricTarget{
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"},
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 1, DiskResourceID: "/subscriptions/s1/.../diskB"},
	}
	porttest.AssertPlatformMetricsContract(t, c, targets, singleChunkWindow())
}

// TestMonitorClient_LUNIsolation proves the adapter selects ONLY the target LUN's
// timeseries from a multi-LUN response (it does not trust the server $filter alone).
// The fixture carries lun0=1..20 and lun1=51..70 in one response.
func TestMonitorClient_LUNIsolation(t *testing.T) {
	fixture := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_multilun.json")
	var calls int
	srv := httptest.NewServer(singleMetricHandler(t, fixture, &calls))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	targets := []port.DiskMetricTarget{
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "diskA"},
		{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 1, DiskResourceID: "diskB"},
	}
	got, err := c.DiskMetrics(context.Background(), targets, singleChunkWindow())
	if err != nil {
		t.Fatalf("DiskMetrics: %v", err)
	}
	byID := map[string]float64{}
	targetByID := map[string]float64{}
	for _, m := range got {
		byID[m.ResourceID] = m.IOPSP95
		targetByID[m.ResourceID] = m.TargetIOPS
	}
	// lun0 → 1..20 → P95=19, target 5000; lun1 → 51..70 → P95=69, target 3000.
	if byID["diskA"] != 19 || byID["diskB"] != 69 {
		t.Fatalf("per-LUN P95 = diskA %v / diskB %v, want 19 / 69 (LUN series must not be merged)", byID["diskA"], byID["diskB"])
	}
	if targetByID["diskA"] != 5000 || targetByID["diskB"] != 3000 {
		t.Fatalf("per-LUN target = diskA %v / diskB %v, want 5000 / 3000", targetByID["diskA"], targetByID["diskB"])
	}
}

// TestMonitorClient_NoDatapointsDropsTarget proves a target whose IOPS metric returns
// zero matching datapoints is DROPPED (no :DiskMetric emitted), NOT an error and NOT a
// looks-idle P95=0. The response carries only a lun-5 series; the lun-0 target matches
// nothing, as happens for a deallocated VM that still has the attachment. Dropping
// preserves the "never launder no-data into P95=0" guarantee while letting a normal
// estate (with deallocated VMs) sync without aborting.
func TestMonitorClient_NoDatapointsDropsTarget(t *testing.T) {
	const body = `{"value":[
	  {"name":{"value":"Data Disk IOPS Consumed Percentage"},"timeseries":[
	    {"metadatavalues":[{"name":{"value":"lun"},"value":"5"}],"data":[{"timeStamp":"2026-06-01T00:00:00Z","maximum":7.0}]}
	  ]}
	]}`
	var calls int
	srv := httptest.NewServer(singleMetricHandler(t, []byte(body), &calls))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "diskA"}
	got, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, singleChunkWindow())
	if err != nil {
		t.Fatalf("no-data target must be dropped, not error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d metrics, want 0 (the no-data target must be dropped, never fabricated as P95=0)", len(got))
	}
}

// TestMonitorClient_PagingAccumulatesChunks proves "page-2 datapoints land": a window
// spanning two 7-day chunks is queried twice; the percentile reflects BOTH chunks. If
// only chunk-1 (1..10) landed, P95 would be 10; the combined 1..20 gives 19.
func TestMonitorClient_PagingAccumulatesChunks(t *testing.T) {
	chunk1 := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_chunk1.json")
	chunk2 := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_chunk2.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		name := requestedMetric(t, r)
		// Pick the fixture by which 7-day chunk this timespan covers, so per-name GETs
		// within one chunk all see the same chunk's data (chunk-1 iops 1..10, chunk-2 11..20).
		start, _, _ := strings.Cut(r.URL.Query().Get("timespan"), "/")
		body := chunk1
		if strings.HasPrefix(start, "2026-06-08") {
			body = chunk2
		}
		writeMetrics(t, w, metricsByName(t, body, name))
	}))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	window := port.MetricWindow{From: from, To: from.Add(14 * 24 * time.Hour), Label: "P14D"} // 2 chunks
	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"}

	got, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, window)
	if err != nil {
		t.Fatalf("DiskMetrics: %v", err)
	}
	// 2 chunks × (3 percentile + 4 I/O) metric names = 14 single-metric GETs.
	if calls != 14 {
		t.Fatalf("calls = %d, want 14 (2 chunks × 7 metric names, one GET each)", calls)
	}
	if got[0].IOPSP95 != 19 {
		t.Fatalf("iops_p95 = %v, want 19 (chunk-2 datapoints must have landed; chunk-1 alone gives 10)", got[0].IOPSP95)
	}
}

func TestMonitorClient_429Retries(t *testing.T) {
	fixture := mustReadFixture(t, "testdata/azuremonitor/vm_metrics_lun0.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			if _, err := w.Write([]byte(`{}`)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		writeMetrics(t, w, metricsByName(t, fixture, requestedMetric(t, r)))
	}))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"}
	got, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, singleChunkWindow())
	if err != nil {
		t.Fatalf("DiskMetrics after 429: %v", err)
	}
	if calls < 2 {
		t.Fatalf("calls = %d, want >=2 (one 429 retry)", calls)
	}
	if got[0].IOPSP99 != 20 {
		t.Fatalf("iops_p99 = %v, want 20 after successful retry", got[0].IOPSP99)
	}
}

func TestMonitorClient_EmptyTargetsNoCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("DiskMetrics(nil targets) must not make an HTTP call")
	}))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	got, err := c.DiskMetrics(context.Background(), nil, singleChunkWindow())
	if err != nil || len(got) != 0 {
		t.Fatalf("DiskMetrics(nil) = (%v, %v), want (empty, nil)", got, err)
	}
}

func TestMonitorClient_NonRetryableFailsLoud(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		if _, err := w.Write([]byte(`{"error":"forbidden"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestMonitorClient(t, srv.URL)

	target := port.DiskMetricTarget{VMResourceID: "/subscriptions/s1/.../vm1", LUN: 0, DiskResourceID: "/subscriptions/s1/.../diskA"}
	if _, err := c.DiskMetrics(context.Background(), []port.DiskMetricTarget{target}, singleChunkWindow()); err == nil {
		t.Fatal("expected fail-loud error on 403, got nil")
	}
}
