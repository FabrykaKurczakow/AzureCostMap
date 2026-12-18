package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// errIncompleteFetch marks a cost fetch that aborted because at least one
// subscription failed, leaving the returned rows a partial month. A caller can
// match it with errors.Is to distinguish an aborted partial fetch from other
// failures.
var errIncompleteFetch = errors.New("cost fetch incomplete")

const (
	// costAPIVersion pins the Cost Management Query API (synchronous query
	// endpoint). timeframe=Custom with an explicit timePeriod is required;
	// TheLastMonth is rejected by this endpoint.
	costAPIVersion = "2023-11-01"

	// costMaxRetries bounds throttling retries on a single Query API request.
	// Cost Management throttles aggressively, so this is higher than ARG's.
	costMaxRetries = 8

	// costRequestInterval is waited before every Query API POST. The Query API
	// quota is per tenant: 12 QPU per 10 s, 60 per minute, 600 per hour, and one
	// month of data costs 1 QPU ("Manage costs with automation", Query API query
	// processing units). Every query here spans at most one month, so one POST per
	// 1.2 s stays at <= 9 per 10 s and <= 50 per minute, leaving headroom for other
	// tenant users (portal, exports). Limitation: fixed pacing assumes 1 QPU per
	// request; a multi-month window would need a proportionally longer wait.
	costRequestInterval = 1200 * time.Millisecond

	// quotaResetFallback is the pause after a response reports an entity or
	// client-type quota with 0 requests left but carries no matching retry-after.
	// Live, both quotas reset within about a minute.
	quotaResetFallback = 60 * time.Second
)

// CostClient queries the Cost Management Query API per subscription. Like
// ARGClient it holds only configuration and an *http.Client (safe for concurrent
// use); each call builds a fresh request.
type CostClient struct {
	tokenProvider TokenProvider
	httpClient    *http.Client
	baseURL       string
	apiVersion    string
	logger        zerolog.Logger
	// wait is the pacing and backoff-wait seam: production uses realWait; tests
	// inject an instant or recording wait.
	wait func(ctx context.Context, d time.Duration) error
}

// CostConfig configures a CostClient.
type CostConfig struct {
	TokenProvider TokenProvider
	Timeout       time.Duration
	Logger        zerolog.Logger
}

// NewCostClient builds a CostClient.
func NewCostClient(cfg CostConfig) *CostClient {
	return &CostClient{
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
		apiVersion: costAPIVersion,
		logger:     cfg.Logger,
		wait:       realWait,
	}
}

// costQueryBody is the Query API request body: actual cost over a custom window,
// no granularity (one bucket per group), summing Cost, grouped by ResourceId then
// ChargeType.
type costQueryBody struct {
	Type       string           `json:"type"`
	Timeframe  string           `json:"timeframe"`
	TimePeriod costTimePeriod   `json:"timePeriod"`
	Dataset    costQueryDataset `json:"dataset"`
}

type costTimePeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type costQueryDataset struct {
	Granularity string                          `json:"granularity"`
	Aggregation map[string]costQueryAggregation `json:"aggregation"`
	Grouping    []costQueryGrouping             `json:"grouping"`
}

type costQueryAggregation struct {
	Name     string `json:"name"`
	Function string `json:"function"`
}

type costQueryGrouping struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// costQueryResponse is the Query API envelope. rows is an array of arrays
// positional to columns; we map by column NAME, never position.
type costQueryResponse struct {
	Properties struct {
		Columns  []costColumn `json:"columns"`
		Rows     [][]any      `json:"rows"`
		NextLink string       `json:"nextLink"`
	} `json:"properties"`
}

type costColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// FetchCostLines fans the Query API out across subscriptions and aggregates the
// rows. A per-subscription failure is FATAL to the whole fetch: any failed
// subscription is dropped from both the returned rows and their summed total,
// which is the exact reference the ingestion-conservation check compares against
// the graph write. A partial fetch would silently truncate that reference to
// match a truncated write, so the gate would pass green while an entire
// subscription's spend went missing. To prevent committing a partial month,
// every subscription is still attempted (and each failure logged), but if any
// fails the call returns no rows and an error wrapping errIncompleteFetch.
func (c *CostClient) FetchCostLines(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.CostRow, error) {
	payload, err := json.Marshal(buildCostBody(from, to))
	if err != nil {
		return nil, fmt.Errorf("marshaling cost query: %w", err)
	}

	var all []model.CostRow
	var failed []string
	var firstErr error
	var pause time.Duration // quota pause carried from one request to the next
	for _, subID := range subscriptionIDs {
		rows, err := c.fetchSubscription(ctx, subID, payload, &pause)
		if err != nil {
			c.logger.Error().Err(err).Str("subscription_id", subID).
				Msg("cost query failed for subscription; aborting the whole fetch to avoid a partial month")
			failed = append(failed, subID)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		all = append(all, rows...)
	}

	if len(failed) > 0 {
		return nil, errors.Join(
			fmt.Errorf("cost fetch incomplete: %d of %d subscription(s) failed (%v); aborting to avoid committing a partial month: %w", len(failed), len(subscriptionIDs), failed, errIncompleteFetch),
			firstErr,
		)
	}
	return all, nil
}

// buildCostBody constructs the request body for a custom-window actual-cost query
// grouped by ResourceId and ChargeType.
func buildCostBody(from, to time.Time) costQueryBody {
	return costQueryBody{
		Type:      "ActualCost",
		Timeframe: "Custom",
		TimePeriod: costTimePeriod{
			From: from.UTC().Format(time.RFC3339),
			To:   to.UTC().Format(time.RFC3339),
		},
		Dataset: costQueryDataset{
			Granularity: "None",
			Aggregation: map[string]costQueryAggregation{
				"totalCost": {Name: "Cost", Function: "Sum"},
			},
			Grouping: []costQueryGrouping{
				{Type: "Dimension", Name: "ResourceId"},
				{Type: "Dimension", Name: "ChargeType"},
				{Type: "Dimension", Name: "MeterCategory"},
				{Type: "Dimension", Name: "MeterSubCategory"},
				{Type: "Dimension", Name: "Meter"},
				{Type: "Dimension", Name: "PricingModel"},
			},
		},
	}
}

// FetchDailyCosts runs a cheap Daily-granularity ActualCost query grouped by
// ChargeType only (no ResourceId) per subscription over [from, to] and returns the
// per-(day, charge type) buckets of every subscription. Like FetchCostLines, any
// subscription failure fails the whole call: a partial set would understate the
// usage rate while looking healthy.
func (c *CostClient) FetchDailyCosts(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.DailyCost, error) {
	body := buildCostBody(from, to)
	body.Dataset.Granularity = "Daily"
	body.Dataset.Grouping = []costQueryGrouping{{Type: "Dimension", Name: "ChargeType"}}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshaling daily cost query: %w", err)
	}

	var all []model.DailyCost
	var pause time.Duration // quota pause carried from one request to the next
	for _, subID := range subscriptionIDs {
		err := c.forEachPage(ctx, subID, payload, &pause, func(resp *costQueryResponse) error {
			rows, perr := parseDailyRows(resp)
			all = append(all, rows...)
			return perr
		})
		if err != nil {
			return nil, fmt.Errorf("daily cost query: %w", err)
		}
	}
	return all, nil
}

// parseDailyRows maps a Daily query page onto DailyCost by column name. UsageDate is
// a Number of the form yyyymmdd (Query API 2023-11-01 docs sample); any other shape
// errors rather than silently reading as day 0.
func parseDailyRows(resp *costQueryResponse) ([]model.DailyCost, error) {
	cols, err := resolveColumns(resp.Properties.Columns)
	if err != nil {
		return nil, err
	}
	dateIdx := -1
	for i, col := range resp.Properties.Columns {
		if strings.EqualFold(col.Name, "UsageDate") {
			dateIdx = i
		}
	}
	if dateIdx < 0 {
		return nil, fmt.Errorf("daily cost response missing UsageDate column (columns: %s)", columnNames(resp.Properties.Columns))
	}

	if err := requireCurrencyColumn(resp, cols); err != nil {
		return nil, err
	}
	out := make([]model.DailyCost, 0, len(resp.Properties.Rows))
	for _, row := range resp.Properties.Rows {
		currency, err := model.ParseCurrency(cellString(row, cols.currency))
		if err != nil {
			return nil, fmt.Errorf("daily cost row currency: %w", err)
		}
		raw, err := cellFloat(row, dateIdx)
		if err != nil {
			return nil, fmt.Errorf("daily cost row usage date: %w", err)
		}
		date, err := time.Parse("20060102", fmt.Sprintf("%d", int64(raw)))
		if err != nil {
			return nil, fmt.Errorf("daily cost row usage date %v is not yyyymmdd: %w", raw, err)
		}
		amount, err := cellFloat(row, cols.cost)
		if err != nil {
			return nil, fmt.Errorf("daily cost row for %s: %w", date.Format(time.DateOnly), err)
		}
		out = append(out, model.DailyCost{Date: date, ChargeType: cellString(row, cols.chargeType), Amount: amount, Currency: currency})
	}
	return out, nil
}

// fetchSubscription runs the query for one subscription, following nextLink (a
// full URL re-POSTed with the same body) until it is absent.
func (c *CostClient) fetchSubscription(ctx context.Context, subscriptionID string, payload []byte, pause *time.Duration) ([]model.CostRow, error) {
	var out []model.CostRow
	err := c.forEachPage(ctx, subscriptionID, payload, pause, func(resp *costQueryResponse) error {
		rows, err := parseCostRows(resp, subscriptionID)
		out = append(out, rows...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// forEachPage POSTs the query for one subscription and hands each decoded page to
// handle, following nextLink (a full URL re-POSTed with the same body) until it is
// absent. A query or handle error aborts with the subscription and page annotated.
//
// Every request waits at least costRequestInterval, or *pause when longer: the
// quota pause the previous response asked for (quotaPause). The caller owns pause
// so it carries across subscriptions within one fetch.
func (c *CostClient) forEachPage(ctx context.Context, subscriptionID string, payload []byte, pause *time.Duration, handle func(*costQueryResponse) error) error {
	url := fmt.Sprintf(
		"%s/subscriptions/%s/providers/Microsoft.CostManagement/query?api-version=%s",
		c.baseURL, subscriptionID, c.apiVersion,
	)

	page := 0
	for url != "" {
		page++
		if err := c.wait(ctx, max(costRequestInterval, *pause)); err != nil {
			return fmt.Errorf("subscription %s page %d: context cancelled while pacing: %w", subscriptionID, page, err)
		}
		resp, next, err := c.queryPage(ctx, url, payload)
		if err != nil {
			return fmt.Errorf("subscription %s page %d: %w", subscriptionID, page, err)
		}
		*pause = next
		if err := handle(resp); err != nil {
			return fmt.Errorf("subscription %s page %d: %w", subscriptionID, page, err)
		}

		c.logger.Debug().
			Str("subscription_id", subscriptionID).
			Int("page", page).
			Int("page_rows", len(resp.Properties.Rows)).
			Bool("has_next_link", resp.Properties.NextLink != "").
			Msg("cost page fetched")

		if url, err = checkNextLink(resp.Properties.NextLink, c.baseURL); err != nil {
			return fmt.Errorf("subscription %s page %d: %w", subscriptionID, page, err)
		}
	}
	return nil
}

// queryPage POSTs one Query API request and decodes the envelope, retrying on
// throttling (429) and transient 5xx with bounded backoff. It also returns the
// pause the successful response asks for before the next request (quotaPause).
func (c *CostClient) queryPage(ctx context.Context, url string, payload []byte) (*costQueryResponse, time.Duration, error) {
	for attempt := 0; ; attempt++ {
		resp, next, err := c.doRequest(ctx, url, payload)
		if err == nil {
			return resp, next, nil
		}

		var throttled *retryableError
		if !asRetryable(err, &throttled) || attempt >= costMaxRetries {
			return nil, 0, err
		}

		wait := backoff(attempt, throttled.retryAfter)
		c.logger.Warn().
			Int("attempt", attempt+1).
			Dur("wait", wait).
			Str("hint_header", throttled.hintHeader).
			Dur("hint", throttled.retryAfter).
			Err(err).
			Msg("cost request throttled or transient; backing off")

		if err := c.wait(ctx, wait); err != nil {
			return nil, 0, fmt.Errorf("context cancelled during backoff: %w", err)
		}
	}
}

// doRequest performs a single POST and returns the decoded response and the pause
// to take before the next request (quotaPause). A 429 or 5xx is wrapped in a
// retryableError carrying the larger of the server's back-off hint (retryHint) and
// the quota pause, so a retry never lands while a quota still reports 0 left.
func (c *CostClient) doRequest(ctx context.Context, url string, payload []byte) (*costQueryResponse, time.Duration, error) {
	token, err := bearerToken(ctx, c.tokenProvider)
	if err != nil {
		return nil, 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("sending cost request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("reading cost response: %w", err)
	}

	pause, pauseHeader := quotaPause(resp.Header)
	switch {
	case resp.StatusCode == http.StatusOK:
		var decoded costQueryResponse
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, 0, fmt.Errorf("decoding cost response: %w", err)
		}
		if pause > 0 {
			c.logger.Warn().Str("hint_header", pauseHeader).Dur("pause", pause).
				Msg("cost management request quota exhausted; pausing before the next request")
		}
		return &decoded, pause, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		rerr := retryableResponse(resp, raw, c.logger)
		if pause > rerr.retryAfter {
			rerr.retryAfter, rerr.hintHeader = pause, pauseHeader
		}
		return nil, 0, rerr
	default:
		return nil, 0, fmt.Errorf("cost request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}
}

// quotaPause returns how long to wait before the next Cost Management request
// (CostClient's Query API, ReservationClient's benefitRecommendations), and the
// header that decided it, from a response's remaining-request counters: when the
// entity or client-type quota reports 0 requests left, the matching retry-after,
// or quotaResetFallback when that header is absent. The largest wins; (0, "") when
// no counter is exhausted or none is present.
func quotaPause(h http.Header) (pause time.Duration, from string) {
	for _, q := range [][2]string{
		{entityRemainingHeader, entityRetryAfterHeader},
		{clientTypeRemainingHeader, clientTypeRetryAfterHeader},
	} {
		left, ok := remainingRequests(h.Get(q[0]))
		if !ok || left > 0 {
			continue
		}
		d, name := parseRetryAfter(h.Get(q[1])), q[1]
		if d == 0 {
			d, name = quotaResetFallback, q[0]
		}
		if d > pause {
			pause, from = d, name
		}
	}
	return pause, from
}

// remainingRequests parses a remaining-requests counter such as "DefaultQuota:3"
// (comma-separated name:count pairs) and returns the smallest count. ok is false
// when no pair parses.
func remainingRequests(v string) (left int, ok bool) {
	for _, pair := range strings.Split(v, ",") {
		_, count, found := strings.Cut(pair, ":")
		if !found {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(count))
		if err != nil {
			continue
		}
		if !ok || n < left {
			left, ok = n, true
		}
	}
	return left, ok
}

// costColumns is the name→index map for one Query API page. Columns are mapped by
// NAME because their order is not contractually fixed.
type costColumns struct {
	cost             int
	resourceID       int
	chargeType       int
	meterCategory    int
	meterSubCategory int
	meter            int
	pricingModel     int
	currency         int
}

// resolveColumns locates the columns we read by name. Cost and ChargeType are
// required; ResourceId, MeterCategory, MeterSubCategory, Meter and PricingModel may be
// absent, so a missing index is -1 and read as empty. A missing Meter reads as "" so
// CoarseCategory keeps the pre-split storage attribution. Currency is required on any
// page with rows (requireCurrencyColumn).
func resolveColumns(columns []costColumn) (costColumns, error) {
	cols := costColumns{cost: -1, resourceID: -1, chargeType: -1, meterCategory: -1, meterSubCategory: -1, meter: -1, pricingModel: -1, currency: -1}
	for i, col := range columns {
		switch strings.ToLower(col.Name) {
		case "cost":
			cols.cost = i
		case "resourceid":
			cols.resourceID = i
		case "chargetype":
			cols.chargeType = i
		case "metercategory":
			cols.meterCategory = i
		case "metersubcategory":
			cols.meterSubCategory = i
		case "meter":
			cols.meter = i
		case "pricingmodel":
			cols.pricingModel = i
		case "currency":
			cols.currency = i
		}
	}
	if cols.cost < 0 {
		return costColumns{}, fmt.Errorf("cost response missing required Cost column (columns: %s)", columnNames(columns))
	}
	if cols.chargeType < 0 {
		return costColumns{}, fmt.Errorf("cost response missing required ChargeType column (columns: %s)", columnNames(columns))
	}
	return cols, nil
}

// requireCurrencyColumn fails with model.ErrNoCurrency when a page has rows but no
// Currency column: an amount without its currency is never admitted. A zero-row page
// may lack columns.
func requireCurrencyColumn(resp *costQueryResponse, cols costColumns) error {
	if len(resp.Properties.Rows) > 0 && cols.currency < 0 {
		return fmt.Errorf("cost response has rows but no Currency column (columns: %s): %w",
			columnNames(resp.Properties.Columns), model.ErrNoCurrency)
	}
	return nil
}

// columnNames renders the column names for an error message.
func columnNames(columns []costColumn) string {
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, c.Name)
	}
	return strings.Join(names, ",")
}

// parseCostRows maps the positional rows onto model.CostRow by column name,
// lowercasing the resource and subscription ids. The subscription id is the one
// queried (the Query API per-sub scope does not echo it as a column).
func parseCostRows(resp *costQueryResponse, subscriptionID string) ([]model.CostRow, error) {
	cols, err := resolveColumns(resp.Properties.Columns)
	if err != nil {
		return nil, err
	}

	if err := requireCurrencyColumn(resp, cols); err != nil {
		return nil, err
	}
	out := make([]model.CostRow, 0, len(resp.Properties.Rows))
	for _, row := range resp.Properties.Rows {
		resourceID := strings.ToLower(cellString(row, cols.resourceID))
		currency, err := model.ParseCurrency(cellString(row, cols.currency))
		if err != nil {
			return nil, fmt.Errorf("cost row for resource %q: %w", resourceID, err)
		}
		amount, err := cellFloat(row, cols.cost)
		if err != nil {
			return nil, fmt.Errorf("cost row for resource %q: %w", resourceID, err)
		}
		pricingModel := cellString(row, cols.pricingModel)
		out = append(out, model.CostRow{
			ResourceID:       resourceID,
			SubscriptionID:   strings.ToLower(subscriptionID),
			ChargeType:       cellString(row, cols.chargeType),
			MeterCategory:    cellString(row, cols.meterCategory),
			MeterSubCategory: cellString(row, cols.meterSubCategory),
			Meter:            cellString(row, cols.meter),
			PricingModel:     pricingModel,
			Amount:           amount,
			Currency:         currency,
		})
	}
	return out, nil
}

// cellString reads a string cell at idx, tolerating a missing column (idx < 0) or
// a non-string value.
func cellString(row []any, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	s, _ := row[idx].(string)
	return s
}

// cellFloat reads a numeric cell at idx. JSON numbers decode to float64; a
// missing cell (idx out of range) reads as 0. A cell present but of an
// unexpected type errors rather than silently dropping the value.
func cellFloat(row []any, idx int) (float64, error) {
	if idx < 0 || idx >= len(row) {
		return 0, nil
	}
	switch n := row[idx].(type) {
	case float64:
		return n, nil
	case int64:
		return float64(n), nil
	default:
		return 0, fmt.Errorf("cost cell has unexpected type %T: refusing to silently drop the value", row[idx])
	}
}
