package azure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// maxResponseBytes caps how much of any ARM response body we read into memory. A
// full ARG page of ~1000 resource rows is well under this; the limit guards
// against a pathological/erroneous response exhausting memory.
const maxResponseBytes = 64 << 20 // 64 MiB

// retryableError marks an ARM response (429 or 5xx) that the caller may retry.
// retryAfter and hintHeader carry the server's back-off hint (see retryHint); both
// are zero when the response had none.
type retryableError struct {
	status     int
	body       string
	retryAfter time.Duration
	hintHeader string
}

func (e *retryableError) Error() string {
	return fmt.Sprintf("retryable arm response: status %d: %s", e.status, e.body)
}

// asRetryable reports whether err (or any error it wraps) is a *retryableError,
// binding it into target on success.
func asRetryable(err error, target **retryableError) bool {
	return errors.As(err, target)
}

// Throttling headers, in seconds. Cost Management and Consumption throttle with their
// own headers rather than (or besides) the standard Retry-After:
//   - qpuRetryAfterHeader: Query API, "Manage costs with automation", section "Query
//     API query processing units" (learn.microsoft.com/azure/cost-management-billing/costs/manage-automation).
//   - consumptionRetryAfterHeader: Consumption APIs, ErrorResponse definition
//     (learn.microsoft.com/rest/api/consumption/reservations-summaries/list?view=rest-consumption-2023-05-01).
//   - entityRetryAfterHeader, clientTypeRetryAfterHeader: not in the reference docs,
//     but carried by every live Query API 429 (2026-12-18 sync), together with the
//     remaining-request counters below. The entity quota allowed about 4 requests per
//     minute; the client-type quota was already exhausted when the run started.
const (
	qpuRetryAfterHeader         = "x-ms-ratelimit-microsoft.costmanagement-qpu-retry-after"
	consumptionRetryAfterHeader = "x-ms-ratelimit-microsoft.consumption-retry-after"
	entityRetryAfterHeader      = "x-ms-ratelimit-microsoft.costmanagement-entity-retry-after"
	clientTypeRetryAfterHeader  = "x-ms-ratelimit-microsoft.costmanagement-clienttype-retry-after"
	entityRemainingHeader       = "x-ms-ratelimit-remaining-microsoft.costmanagement-entity-requests"
	clientTypeRemainingHeader   = "x-ms-ratelimit-remaining-microsoft.costmanagement-clienttype-requests"
)

// serviceRetryAfterHeaders are the service-specific retry-after headers; retryHint
// takes the largest present.
var serviceRetryAfterHeaders = []string{qpuRetryAfterHeader, consumptionRetryAfterHeader, entityRetryAfterHeader, clientTypeRetryAfterHeader}

// retryHint returns the server's back-off hint and the header it came from: the
// largest of the service-specific throttling headers, else the standard
// Retry-After, else (0, "") so the caller falls back to exponential backoff.
func retryHint(h http.Header) (wait time.Duration, from string) {
	for _, name := range serviceRetryAfterHeaders {
		if d := parseRetryAfter(h.Get(name)); d > wait {
			wait, from = d, name
		}
	}
	if wait > 0 {
		return wait, from
	}
	if d := parseRetryAfter(h.Get("Retry-After")); d > 0 {
		return d, "Retry-After"
	}
	return 0, ""
}

// retryableResponse wraps a 429/5xx response in a retryableError carrying its
// back-off hint. On 429 it logs, at WARN, the raw Retry-After and every
// x-ms-ratelimit-* header (quota counters and retry-after values, never the URL),
// so a throttled run shows which quota ran out.
func retryableResponse(resp *http.Response, raw []byte, logger zerolog.Logger) *retryableError {
	wait, from := retryHint(resp.Header)
	if resp.StatusCode == http.StatusTooManyRequests {
		ev := logger.Warn().Int("status", resp.StatusCode)
		for name, vals := range resp.Header {
			if lower := strings.ToLower(name); lower == "retry-after" || strings.HasPrefix(lower, "x-ms-ratelimit-") {
				ev = ev.Str(lower, strings.Join(vals, ","))
			}
		}
		ev.Msg("throttled: response rate-limit headers")
	}
	return &retryableError{status: resp.StatusCode, body: snippet(raw), retryAfter: wait, hintHeader: from}
}

// backoff returns the wait before the next attempt: the larger of the server's hint
// (capped at maxHintWait) and the exponential step (1s, 2s, 4s, ... capped at 30s).
// Taking the larger keeps the total retry budget at least the exponential one
// (about two minutes over costMaxRetries) even when the server keeps hinting a few
// seconds, so the retries still outlast a one-minute quota window.
func backoff(attempt int, retryAfter time.Duration) time.Duration {
	// A server hint may exceed the 30 s exponential cap (the Query API's hourly QPU
	// quota can ask for minutes) and is honoured up to this bound, so one bad header
	// cannot stall a sync indefinitely.
	const maxHintWait = 5 * time.Minute
	const base = time.Second
	const maxWait = 30 * time.Second
	wait := time.Duration(math.Pow(2, float64(attempt))) * base
	if wait > maxWait || wait <= 0 {
		wait = maxWait
	}
	return max(wait, min(retryAfter, maxHintWait))
}

// parseRetryAfter reads a retry-after header expressed in seconds (a fraction is
// rounded up). Non-numeric, non-positive or absent values yield 0 (the caller falls
// back to exponential backoff).
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || secs <= 0 || math.IsInf(secs, 0) || math.IsNaN(secs) {
		return 0
	}
	if secs > 24*60*60 {
		secs = 24 * 60 * 60 // keep the Duration from overflowing; backoff caps it further
	}
	return time.Duration(math.Ceil(secs)) * time.Second
}

// closeBody closes an HTTP response body, logging any close error at debug level.
// Used in defer paths where the close error must not mask the caller's primary
// result but should not be silently dropped (errcheck check-blank).
func closeBody(c io.Closer, logger zerolog.Logger) {
	if err := c.Close(); err != nil {
		logger.Debug().Err(err).Msg("closing response body")
	}
}

// realWait is the shared backoff-wait seam: it blocks for d or until ctx is
// cancelled, returning ctx.Err() on cancellation. It is injected into clients so
// tests can substitute an instant, deterministic wait.
func realWait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// checkNextLink returns next when it is empty (no more pages) or points at the same
// scheme, host and port as base, the client's own endpoint. Every production base is
// an https Azure host (management.azure.com, prices.azure.com), so a nextLink is only
// followed to that host over https; the bearer token is never sent elsewhere. Azure
// spells the default port out (prices.azure.com:443), so an absent port and the
// scheme's default compare equal. A foreign link is an error: stopping silently
// would hand back a partial result.
func checkNextLink(next, base string) (string, error) {
	if next == "" {
		return "", nil
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parsing base url: %w", err)
	}
	n, err := url.Parse(next)
	if err != nil {
		return "", fmt.Errorf("parsing nextLink: %w", err)
	}
	if n.Scheme != b.Scheme || !strings.EqualFold(n.Hostname(), b.Hostname()) || urlPort(n) != urlPort(b) {
		// Only scheme and host are echoed: the path and query may carry tokens.
		return "", fmt.Errorf("refusing nextLink to %s://%s: not the client endpoint %s://%s", n.Scheme, n.Host, b.Scheme, b.Host)
	}
	return next, nil
}

// urlPort is u's port, or the scheme's default when none is given.
func urlPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// snippet trims a response body to a bounded, log-safe string.
func snippet(b []byte) string {
	const maxLen = 512
	if len(b) > maxLen {
		return string(b[:maxLen]) + "…"
	}
	return string(b)
}
