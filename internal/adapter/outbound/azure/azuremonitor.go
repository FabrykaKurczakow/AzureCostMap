package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

const (
	// monitorAPIVersion pins the Metrics - List data-plane API. 2019-07-01+ is
	// required for multi-dimensional (LUN-split) metric reads.
	monitorAPIVersion = "2019-07-01"
	// monitorMaxRetries bounds throttling retries on a single metrics GET.
	monitorMaxRetries = 8
	// monitorChunk is the sub-window ("page") size the settled window is split into.
	// A multi-week PT1M query is large; querying in 7-day chunks keeps each response
	// bounded, and ALL chunks' datapoints are accumulated before reducing.
	monitorChunk = 7 * 24 * time.Hour

	// VM disk metric names (verified against the real Azure Monitor API). Data disks carry
	// a LUN dimension; the OS disk does not. These names MUST be queried ONE per request:
	// Azure Monitor's Metrics-List data plane 400s on a comma-joined multi-metric request
	// for them (verified live: "Failed to find metric configuration ... metric: Data Disk
	// IOPS Consumed Percentage,Data Disk Bandwidth Consumed Percentage,..."), while a
	// single-metric request returns data. See fetchMetrics / diskMetricForTarget.
	metricDataDiskIOPSConsumedPct = "Data Disk IOPS Consumed Percentage"
	metricDataDiskBWConsumedPct   = "Data Disk Bandwidth Consumed Percentage"
	metricDataDiskTargetIOPS      = "Data Disk Target IOPS"
	metricOSDiskIOPSConsumedPct   = "OS Disk IOPS Consumed Percentage"

	// Data-disk I/O rate metrics for the hourly series (verified against the real Azure
	// Monitor API: 200 with data, dimension LUN, case-exact per the MS Learn supported-
	// metrics reference — note the lower-case "sec" on the Bytes names). All four are
	// per-second rates, queried at PT1H / Average, ONE name per GET like the rest.
	metricDataDiskReadOps    = "Data Disk Read Operations/Sec"
	metricDataDiskWriteOps   = "Data Disk Write Operations/Sec"
	metricDataDiskReadBytes  = "Data Disk Read Bytes/sec"
	metricDataDiskWriteBytes = "Data Disk Write Bytes/sec"
)

// OSDiskLUN is the sentinel LUN marking a target as the OS disk (which has no LUN
// dimension and uses the OS Disk metrics). A DiskMetricTarget with LUN < 0 is an OS
// disk; LUN >= 0 is a data disk.
const OSDiskLUN = -1

// MonitorClient is the azuremonitor adapter implementing port.PlatformMetrics over
// the Azure Monitor Metrics REST API. Like ReservationClient it holds only
// configuration + an *http.Client (concurrent-safe) and a token provider; each call
// builds a fresh request. Needs the Monitor Reader role.
type MonitorClient struct {
	tokenProvider TokenProvider
	httpClient    *http.Client
	baseURL       string
	apiVersion    string
	chunk         time.Duration
	logger        zerolog.Logger
	// wait is the backoff-wait seam: production uses realWait; tests inject an
	// instant, deterministic wait to exercise the retry loop without sleeping.
	wait func(ctx context.Context, d time.Duration) error
}

// MonitorConfig configures a MonitorClient.
type MonitorConfig struct {
	TokenProvider TokenProvider
	Timeout       time.Duration
	Logger        zerolog.Logger
}

// NewMonitorClient builds a MonitorClient over management.azure.com.
func NewMonitorClient(cfg MonitorConfig) *MonitorClient {
	return &MonitorClient{
		tokenProvider: cfg.TokenProvider,
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSHandshakeTimeout: 10 * time.Second,
				MaxIdleConns:        10,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		baseURL:    "https://management.azure.com",
		apiVersion: monitorAPIVersion,
		chunk:      monitorChunk,
		logger:     cfg.Logger,
		wait:       realWait,
	}
}

var _ port.PlatformMetrics = (*MonitorClient)(nil)

// metricsResponse is the Azure Monitor Metrics-List envelope. Maximum is a pointer
// because gap datapoints omit it (decoded to nil) and must be skipped, not read as 0.
type metricsResponse struct {
	Value []metricSeries `json:"value"`
}

type metricSeries struct {
	Name struct {
		Value string `json:"value"`
	} `json:"name"`
	Timeseries []metricTimeseries `json:"timeseries"`
}

type metricTimeseries struct {
	Metadatavalues []metricMetadata  `json:"metadatavalues"`
	Data           []metricDatapoint `json:"data"`
}

// metricMetadata is one dimension value on a timeseries (e.g. name.value="lun",
// value="0"). The adapter matches the target LUN against this rather than trusting
// the server-side $filter alone.
type metricMetadata struct {
	Name struct {
		Value string `json:"value"`
	} `json:"name"`
	Value string `json:"value"`
}

type metricDatapoint struct {
	TimeStamp string   `json:"timeStamp"`
	Maximum   *float64 `json:"maximum"`
	Average   *float64 `json:"average"` // set only by the PT1H/Average I/O requests
}

// DiskMetrics implements port.PlatformMetrics: at most one model.DiskMetric per
// target, keyed by the disk's resource id, reduced to P95/P99 client-side. Empty
// targets is a no-op (no HTTP call). Two failure modes are split (see
// diskMetricForTarget): a transport / permission (403) / decode error for ANY target
// PROPAGATES (nil slice + error), aborting the sync before any write; a target whose
// IOPS metric returns ZERO datapoints is DROPPED (no metric emitted, logged at WARN),
// not fabricated as a looks-idle P95=0 — a deallocated VM keeps its
// attachment target but emits no platform datapoints, which is normal estate state, so
// dropping excludes it from right-sizing exactly as a no-metric disk already is.
func (c *MonitorClient) DiskMetrics(ctx context.Context, targets []port.DiskMetricTarget, window port.MetricWindow) ([]model.DiskMetric, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	out := make([]model.DiskMetric, 0, len(targets))
	for _, tg := range targets {
		dm, ok, err := c.diskMetricForTarget(ctx, tg, window)
		if err != nil {
			return nil, fmt.Errorf("disk metrics for %s lun %d: %w", tg.DiskResourceID, tg.LUN, err)
		}
		if !ok {
			continue // no-data target: dropped (logged in diskMetricForTarget), not an error.
		}
		out = append(out, dm)
	}
	return out, nil
}

// diskMetricForTarget fetches the target's metrics across the chunked window,
// accumulates the per-metric maxima series, and reduces to a model.DiskMetric. The ok
// return distinguishes the two outcomes the caller must treat differently: (dm, true,
// nil) is a real measurement; (_, false, nil) is a no-data DROP (the target's IOPS
// series was empty — metrics disabled or the VM deallocated); (_, false, err) is a
// transport/permission/decode failure that must abort the sync.
func (c *MonitorClient) diskMetricForTarget(ctx context.Context, tg port.DiskMetricTarget, window port.MetricWindow) (model.DiskMetric, bool, error) {
	var names []string
	var filter, iopsMetric string
	if tg.LUN < 0 { // OS disk: no LUN dimension, only the OS IOPS consumed % metric.
		iopsMetric = metricOSDiskIOPSConsumedPct
		names = []string{metricOSDiskIOPSConsumedPct}
	} else { // data disk: the three data-disk metrics, split on the LUN dimension.
		iopsMetric = metricDataDiskIOPSConsumedPct
		names = []string{metricDataDiskIOPSConsumedPct, metricDataDiskBWConsumedPct, metricDataDiskTargetIOPS}
		filter = fmt.Sprintf("LUN eq '%d'", tg.LUN)
	}

	var iops, bw, target []float64
	for _, sub := range chunkWindow(window.From, window.To, c.chunk) {
		// One GET per metric NAME. Azure Monitor's data plane rejects a comma-joined
		// multi-metric request for these VM disk metrics with 400 BadRequest ("Failed to
		// find metric configuration ... metric: <name1>,<name2>,...") — verified live
		// against a real VM. A per-name request returns data; the switch below
		// merges each name's series back into the same iops/bw/target accumulators, so a
		// data disk issues len(names)×chunks single-metric GETs.
		for _, name := range names {
			resp, err := c.fetchMetrics(ctx, tg.VMResourceID, name, filter, "PT1M", "Maximum", sub.from, sub.to)
			if err != nil {
				// Transport / permission (403 → non-retried default branch) / decode error:
				// propagate so the sync aborts before any write (retains prior :DiskMetric).
				return model.DiskMetric{}, false, err
			}
			for _, v := range resp.Value {
				pts := seriesMaxima(v.Timeseries, tg.LUN)
				switch v.Name.Value {
				case iopsMetric:
					iops = append(iops, pts...)
				case metricDataDiskBWConsumedPct:
					bw = append(bw, pts...)
				case metricDataDiskTargetIOPS:
					target = append(target, pts...)
				}
			}
		}
	}

	// DROP on a totally absent IOPS series (every disk carries an IOPS metric). Zero
	// DATAPOINTS means no data was returned — metrics disabled, the VM deallocated, the
	// wrong VM/LUN, or a partial response — NOT an idle disk (a genuinely idle disk
	// returns 0-VALUED points, which are present and non-nil). Reporting a no-data disk
	// as idle (P95=0) would let right-sizing wrongly downsize a real disk: the
	// data-vanishes-while-green failure. Dropping the target emits NO
	// :DiskMetric, so the disk is excluded from right-sizing exactly as a no-metric disk
	// already is — safe, and it does not fabricate a percentile. This is DISTINCT from a
	// transport/permission failure above, which propagates and aborts the whole sync.
	// BWP95/TargetIOPS are NOT gated: the OS disk legitimately has neither metric, so
	// they reduce to 0 by design.
	if len(iops) == 0 {
		c.logger.Warn().
			Str("disk_resource_id", tg.DiskResourceID).
			Int("lun", tg.LUN).
			Str("iops_metric", iopsMetric).
			Str("from", window.From.Format(time.RFC3339)).
			Str("to", window.To.Format(time.RFC3339)).
			Msg("no disk IOPS datapoints over window (metrics disabled or VM deallocated); dropping target, not reporting it idle")
		return model.DiskMetric{}, false, nil
	}

	dm := model.DiskMetric{
		ResourceID: tg.DiskResourceID,
		LUN:        tg.LUN,
		Window:     window.Label,
		IOPSP95:    model.PercentileNearestRank(iops, 95),
		IOPSP99:    model.PercentileNearestRank(iops, 99),
		BWP95:      model.PercentileNearestRank(bw, 95),
		TargetIOPS: maxOf(target), // provisioned target is ~constant; its max over the window.
		// Key and AsOfRun left zero — the persistence layer owns them (port contract).
	}
	if tg.LUN < 0 {
		return dm, true, nil // the I/O rate metrics are data-disk (LUN) metrics only.
	}

	// Hourly I/O series, fetched only for a target that survived the drop above (a
	// deallocated VM costs no extra GETs). A disk with percentiles but no observed I/O
	// hour is still emitted, with empty series: the store then writes no io_* property.
	hours, ops, bytes, err := c.hourlyIO(ctx, tg, window)
	if err != nil {
		return model.DiskMetric{}, false, err
	}
	if len(hours) == 0 {
		c.logger.Warn().
			Str("disk_resource_id", tg.DiskResourceID).
			Int("lun", tg.LUN).
			Msg("no hour with all four disk I/O metrics over window; storing no hourly series")
		return dm, true, nil
	}
	dm.IOStart = window.From.UTC()
	dm.IOHours, dm.IOOps, dm.IOBytes = hours, ops, bytes
	return dm, true, nil
}

// hourlyIO fetches the four data-disk I/O rate metrics at PT1H / Average (one GET per
// metric per chunk) and combines them into the parallel hourly series of
// model.DiskMetric: offsets from window.From, total ops and total bytes per hour.
// window.From must be hour-aligned (sync's metricWindow guarantees it); a datapoint off
// the hour grid or outside the window fails loud rather than landing on a wrong offset.
func (c *MonitorClient) hourlyIO(ctx context.Context, tg port.DiskMetricTarget, window port.MetricWindow) (hours []int, ops, bytes []float64, err error) {
	names := []string{metricDataDiskReadOps, metricDataDiskWriteOps, metricDataDiskReadBytes, metricDataDiskWriteBytes}
	filter := fmt.Sprintf("LUN eq '%d'", tg.LUN)
	series := make([]map[int]float64, len(names))
	for i, name := range names {
		series[i] = map[int]float64{}
		for _, sub := range chunkWindow(window.From, window.To, c.chunk) {
			resp, err := c.fetchMetrics(ctx, tg.VMResourceID, name, filter, "PT1H", "Average", sub.from, sub.to)
			if err != nil {
				return nil, nil, nil, err
			}
			if err := hourlyAverages(resp, name, tg.LUN, window, series[i]); err != nil {
				return nil, nil, nil, fmt.Errorf("metric %q: %w", name, err)
			}
		}
	}
	hours, ops, bytes = combineHourlyIO(series[0], series[1], series[2], series[3])
	return hours, ops, bytes, nil
}

// hourlyAverages adds every non-nil Average datapoint of the named metric's target-LUN
// timeseries to into, keyed by its hour offset from window.From. A nil Average is a gap
// (no data), which stays absent — it is never stored as 0. The map also absorbs a bucket
// repeated across a chunk boundary.
func hourlyAverages(resp *metricsResponse, name string, lun int, window port.MetricWindow, into map[int]float64) error {
	for _, v := range resp.Value {
		if !strings.EqualFold(v.Name.Value, name) {
			continue
		}
		for _, ts := range v.Timeseries {
			if !timeseriesHasLUN(ts, lun) {
				continue
			}
			for _, d := range ts.Data {
				if d.Average == nil {
					continue
				}
				t, err := time.Parse(time.RFC3339, d.TimeStamp)
				if err != nil {
					return fmt.Errorf("parsing datapoint timestamp %q: %w", d.TimeStamp, err)
				}
				off := t.Sub(window.From)
				if off < 0 || !t.Before(window.To) || off%time.Hour != 0 {
					return fmt.Errorf("datapoint %s is off the hourly grid of window %s/%s",
						d.TimeStamp, window.From.UTC().Format(time.RFC3339), window.To.UTC().Format(time.RFC3339))
				}
				into[int(off/time.Hour)] = *d.Average
			}
		}
	}
	return nil
}

// combineHourlyIO joins the four per-hour rate series into sorted parallel lists. An
// hour is kept only when ALL FOUR series have a datapoint for it: filling a missing one
// with 0 would understate that hour (the never-store-zeros rule), and io_hours is
// defined as exactly these hours. A dropped hour is unobserved, and the
// detector prices it at the tier's hourly transaction cap. Each
// value is a per-second Average over the hour, so the hourly total is (read + write) × 3600.
func combineHourlyIO(readOps, writeOps, readBytes, writeBytes map[int]float64) (hours []int, ops, bytes []float64) {
	for h := range readOps {
		_, w := writeOps[h]
		_, rb := readBytes[h]
		_, wb := writeBytes[h]
		if w && rb && wb {
			hours = append(hours, h)
		}
	}
	sort.Ints(hours)
	ops = make([]float64, len(hours))
	bytes = make([]float64, len(hours))
	for i, h := range hours {
		ops[i] = (readOps[h] + writeOps[h]) * 3600
		bytes[i] = (readBytes[h] + writeBytes[h]) * 3600
	}
	return hours, ops, bytes
}

// seriesMaxima flattens every non-nil Maximum datapoint from the timeseries belonging
// to the target LUN. For a DATA disk (lun >= 0) only timeseries whose `lun` metadata
// equals lun are included — the adapter does NOT trust the server-side $filter alone:
// if a response ever carries more than one LUN's timeseries (filter dropped, multi-match,
// or a future API change), merging them would silently dilute one disk's percentiles
// with another's (the same blind-trust-the-server class fixed for the retail SKU guard).
// For the OS disk (lun < 0) there is no LUN dimension, so all timeseries are included.
func seriesMaxima(timeseries []metricTimeseries, lun int) []float64 {
	var out []float64
	for _, ts := range timeseries {
		if lun >= 0 && !timeseriesHasLUN(ts, lun) {
			continue
		}
		for _, d := range ts.Data {
			if d.Maximum != nil {
				out = append(out, *d.Maximum)
			}
		}
	}
	return out
}

// timeseriesHasLUN reports whether ts carries a `lun` dimension value equal to lun.
func timeseriesHasLUN(ts metricTimeseries, lun int) bool {
	want := strconv.Itoa(lun)
	for _, md := range ts.Metadatavalues {
		if strings.EqualFold(md.Name.Value, "lun") && md.Value == want {
			return true
		}
	}
	return false
}

// maxOf returns the maximum of values, or 0 for an empty slice.
func maxOf(values []float64) float64 {
	top := 0.0
	for i, v := range values {
		if i == 0 || v > top {
			top = v
		}
	}
	return top
}

// subWindow is one chunk of the settled window.
type subWindow struct {
	from time.Time
	to   time.Time
}

// chunkWindow splits [from, to] into consecutive sub-windows of at most chunk
// duration. A zero/negative span returns a single empty-ish window so the caller
// still issues one query (Azure clamps it). Always returns at least one chunk.
//
// The sub-windows touch at their boundary (chunk N's `to` == chunk N+1's `from`),
// which is SAFE because Azure Monitor's `timespan` is inclusive-start / exclusive-end
// (verified, MS Learn): the PT1M bucket at the shared boundary is returned by exactly
// one chunk, so accumulating all chunks' datapoints does not double-count it.
func chunkWindow(from, to time.Time, chunk time.Duration) []subWindow {
	if !to.After(from) || chunk <= 0 {
		return []subWindow{{from: from, to: to}}
	}
	var out []subWindow
	for start := from; start.Before(to); start = start.Add(chunk) {
		end := start.Add(chunk)
		if end.After(to) {
			end = to
		}
		out = append(out, subWindow{from: start, to: end})
	}
	return out
}

// fetchMetrics issues one Metrics-List GET for a SINGLE metric name over [from, to]
// at the given interval and aggregation (PT1M/Maximum for the percentiles, PT1H/Average
// for the hourly I/O series) and decodes the envelope, retrying on 429/5xx with bounded
// backoff. Metrics MUST be queried one name per request: Azure Monitor's data plane 400s
// on a comma-joined multi-metric request for these VM disk metrics (verified live);
// the caller loops over names and merges the per-name responses.
func (c *MonitorClient) fetchMetrics(ctx context.Context, vmResourceID, name, filter, interval, aggregation string, from, to time.Time) (*metricsResponse, error) {
	q := url.Values{}
	q.Set("api-version", c.apiVersion)
	q.Set("metricnames", name)
	q.Set("timespan", from.UTC().Format(time.RFC3339)+"/"+to.UTC().Format(time.RFC3339))
	q.Set("interval", interval)
	q.Set("aggregation", aggregation)
	if filter != "" {
		q.Set("$filter", filter)
	}
	rawURL := fmt.Sprintf("%s/%s/providers/microsoft.insights/metrics?%s",
		c.baseURL, strings.TrimPrefix(vmResourceID, "/"), q.Encode())

	raw, err := c.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	var resp metricsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decoding metrics response: %w", err)
	}
	return &resp, nil
}

// get performs a GET against rawURL, retrying on throttling (429) and transient 5xx
// with bounded backoff. Mirrors ReservationClient.get.
func (c *MonitorClient) get(ctx context.Context, rawURL string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		raw, retryAfter, err := c.doGet(ctx, rawURL)
		if err == nil {
			return raw, nil
		}

		var throttled *retryableError
		if !asRetryable(err, &throttled) || attempt >= monitorMaxRetries {
			return nil, err
		}

		delay := backoff(attempt, retryAfter)
		c.logger.Warn().
			Int("attempt", attempt+1).
			Dur("wait", delay).
			Err(err).
			Msg("monitor request throttled or transient; backing off")

		if err := c.wait(ctx, delay); err != nil {
			return nil, fmt.Errorf("context cancelled during backoff: %w", err)
		}
	}
}

// doGet performs a single authenticated GET and returns the raw body. A 429 or 5xx is
// wrapped in a retryableError carrying any Retry-After hint.
func (c *MonitorClient) doGet(ctx context.Context, rawURL string) ([]byte, time.Duration, error) {
	token, err := bearerToken(ctx, c.tokenProvider)
	if err != nil {
		return nil, 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, 0, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("sending monitor request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("reading monitor response: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		return raw, 0, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, ra, &retryableError{status: resp.StatusCode, body: snippet(raw)}
	default:
		return nil, 0, fmt.Errorf("monitor request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}
}
