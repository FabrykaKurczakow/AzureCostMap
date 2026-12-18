package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog"
)

const (
	// argEndpoint is the Resource Graph query endpoint. The api-version is
	// verified against the 2024-04-01 reference (QueryRequest/QueryResponse
	// schema, $skipToken paging, resultTruncated).
	argEndpoint = "https://management.azure.com/providers/Microsoft.ResourceGraph/resources?api-version=2024-04-01"

	// argMaxPageSize is the ARG hard per-page cap. Requesting more is clamped
	// server-side; we never rely on a single page returning the whole estate.
	argMaxPageSize = 1000

	// argMaxRetries bounds throttling retries on a single page request.
	argMaxRetries = 5
)

// ARGClient issues paged Resource Graph queries scoped to a management group. It
// holds only configuration and an *http.Client (safe for concurrent use); each
// call builds a fresh request.
type ARGClient struct {
	tokenProvider TokenProvider
	httpClient    *http.Client
	endpoint      string
	pageSize      int
	logger        zerolog.Logger
}

// ARGConfig configures an ARGClient.
type ARGConfig struct {
	TokenProvider TokenProvider
	Timeout       time.Duration
	PageSize      int
	Logger        zerolog.Logger
}

// NewARGClient builds an ARGClient. PageSize is clamped to the ARG maximum.
func NewARGClient(cfg ARGConfig) *ARGClient {
	pageSize := cfg.PageSize
	if pageSize <= 0 || pageSize > argMaxPageSize {
		pageSize = argMaxPageSize
	}
	return &ARGClient{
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
		endpoint: argEndpoint,
		pageSize: pageSize,
		logger:   cfg.Logger,
	}
}

// queryRequest is the ARG POST body. Either subscriptions or managementGroups
// scopes the query; we always scope by management group.
type queryRequest struct {
	Query            string              `json:"query"`
	ManagementGroups []string            `json:"managementGroups,omitempty"`
	Subscriptions    []string            `json:"subscriptions,omitempty"`
	Options          queryRequestOptions `json:"options"`
}

// queryRequestOptions carries paging + format controls. resultFormat is pinned to
// objectArray so each data element is a JSON object keyed by projected column
// (matching the fixtures and the loader's expectations).
type queryRequestOptions struct {
	Top          int    `json:"$top,omitempty"`
	SkipToken    string `json:"$skipToken,omitempty"`
	ResultFormat string `json:"resultFormat"`
}

// queryResponse is the ARG response envelope. ResultTruncated is a string enum
// ("true"/"false"); SkipToken is present iff more pages remain.
type queryResponse struct {
	TotalRecords    int64            `json:"totalRecords"`
	Count           int64            `json:"count"`
	ResultTruncated string           `json:"resultTruncated"`
	SkipToken       string           `json:"$skipToken"`
	Data            []map[string]any `json:"data"`
}

// QueryAllPages runs query against the management group, following $skipToken
// until the token is empty, and returns the concatenated rows. The query MUST
// carry a stable `order by id asc` (the caller's responsibility) so paging is
// deterministic — without it pages can overlap or drop rows.
//
// Fail-loud contract: the loop continues only while the response returns a
// non-empty $skipToken. If a page reports resultTruncated=true but hands back no
// skipToken, that is an unexpected truncation — the data would be silently
// incomplete — and the call errors rather than returning a partial graph. As a
// final cross-check the accumulated row count is compared against the first
// page's totalRecords.
func (c *ARGClient) QueryAllPages(ctx context.Context, mgmtGroup, query string) ([]map[string]any, error) {
	var (
		all          []map[string]any
		skipToken    string
		page         int
		totalRecords int64
	)

	for {
		page++
		resp, err := c.queryPage(ctx, mgmtGroup, query, skipToken)
		if err != nil {
			return nil, fmt.Errorf("arg page %d: %w", page, err)
		}

		if page == 1 {
			totalRecords = resp.TotalRecords
		}
		all = append(all, resp.Data...)

		c.logger.Debug().
			Int("page", page).
			Int("page_rows", len(resp.Data)).
			Int("accumulated", len(all)).
			Int64("total_records", resp.TotalRecords).
			Str("result_truncated", resp.ResultTruncated).
			Bool("has_skip_token", resp.SkipToken != "").
			Msg("arg page fetched")

		if resp.SkipToken != "" {
			skipToken = resp.SkipToken
			continue
		}

		// No continuation token. If the server nonetheless flagged the result as
		// truncated, we'd be dropping rows silently — refuse to proceed.
		if isTruncated(resp.ResultTruncated) {
			return nil, fmt.Errorf("arg page %d reported resultTruncated=%q with no $skipToken: result is silently incomplete (%d rows accumulated, totalRecords=%d)",
				page, resp.ResultTruncated, len(all), totalRecords)
		}
		break
	}

	// Cross-check the accumulated count against the advertised total from the
	// first page. ARG can revise totalRecords mid-walk under concurrent estate
	// changes, so a mismatch is a warning, not a hard failure — but it's a loud
	// one, because it is exactly the signature of a paging bug.
	if totalRecords > 0 && int64(len(all)) != totalRecords {
		c.logger.Warn().
			Int("accumulated", len(all)).
			Int64("total_records", totalRecords).
			Int("pages", page).
			Msg("arg accumulated row count differs from first-page totalRecords (estate may have changed mid-crawl)")
	}

	return all, nil
}

// queryPage issues one ARG request and decodes the envelope, retrying on
// throttling (429) and transient 5xx with a bounded backoff.
func (c *ARGClient) queryPage(ctx context.Context, mgmtGroup, query, skipToken string) (*queryResponse, error) {
	body := queryRequest{
		Query:            query,
		ManagementGroups: []string{mgmtGroup},
		Options: queryRequestOptions{
			Top:          c.pageSize,
			SkipToken:    skipToken,
			ResultFormat: "objectArray",
		},
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshaling query: %w", err)
	}

	for attempt := 0; ; attempt++ {
		resp, retryAfter, err := c.doRequest(ctx, payload)
		if err == nil {
			return resp, nil
		}

		var throttled *retryableError
		if !asRetryable(err, &throttled) || attempt >= argMaxRetries {
			return nil, err
		}

		wait := backoff(attempt, retryAfter)
		c.logger.Warn().
			Int("attempt", attempt+1).
			Dur("wait", wait).
			Err(err).
			Msg("arg request throttled or transient; backing off")

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("context cancelled during backoff: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// doRequest performs a single POST and returns the decoded response. A 429 or 5xx
// is wrapped in a retryableError carrying any Retry-After hint.
func (c *ARGClient) doRequest(ctx context.Context, payload []byte) (*queryResponse, time.Duration, error) {
	token, err := bearerToken(ctx, c.tokenProvider)
	if err != nil {
		return nil, 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("sending arg request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("reading arg response: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		var decoded queryResponse
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, 0, fmt.Errorf("decoding arg response: %w", err)
		}
		return &decoded, 0, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, ra, &retryableError{status: resp.StatusCode, body: snippet(raw)}
	default:
		return nil, 0, fmt.Errorf("arg request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}
}

// isTruncated reports whether the ARG resultTruncated enum says "true".
func isTruncated(v string) bool {
	return v == "true"
}
