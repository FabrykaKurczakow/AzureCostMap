package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	// ordersAPIVersion pins the Capacity reservationOrders list endpoint.
	ordersAPIVersion = "2022-11-01"
	// consumptionAPIVersion pins the Consumption reservationSummaries /
	// reservationDetails endpoints.
	consumptionAPIVersion = "2023-05-01"

	// reservationMaxRetries bounds throttling retries on a single GET. The
	// consumption APIs throttle, so this mirrors the cost client's generosity.
	reservationMaxRetries = 8
)

// ReservationClient queries the Capacity and Consumption APIs for reservation
// orders, their utilization (reservationSummaries), and their per-consumer usage
// (reservationDetails). Like CostClient it holds only configuration and an
// *http.Client (safe for concurrent use); each call builds a fresh request.
type ReservationClient struct {
	tokenProvider  TokenProvider
	httpClient     *http.Client
	baseURL        string
	ordersAPI      string
	consumptionAPI string
	logger         zerolog.Logger
	// wait is the backoff-wait seam: production uses realWait; tests inject an
	// instant, deterministic wait to exercise the retry loop without sleeping.
	wait func(ctx context.Context, d time.Duration) error
}

// ReservationConfig configures a ReservationClient.
type ReservationConfig struct {
	TokenProvider TokenProvider
	Timeout       time.Duration
	Logger        zerolog.Logger
}

// NewReservationClient builds a ReservationClient.
func NewReservationClient(cfg ReservationConfig) *ReservationClient {
	return &ReservationClient{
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
		baseURL:        "https://management.azure.com",
		ordersAPI:      ordersAPIVersion,
		consumptionAPI: consumptionAPIVersion,
		logger:         cfg.Logger,
		wait:           realWait,
	}
}

// reservationOrderMeta is the subset of a reservationOrder we carry forward: the
// lowercased order id, the lowercased owning subscription parsed from
// billingScopeId, the display name (for logs), and the lifecycle facts the
// current-month estimate's pending-reservation check needs (expiry zero when
// absent or unparseable).
type reservationOrderMeta struct {
	OrderID           string
	SubscriptionID    string
	DisplayName       string
	ProvisioningState string
	ExpiryDate        time.Time
}

// FetchReservations lists the reservation orders whose validity could overlap
// [from, to] (whatever their provisioningState) and, per order, fetches
// utilization (reservationSummaries) and per-consumer weights
// (reservationDetails) over [from, to]. It returns the usage WITHOUT purchase
// amount — the service joins P_order from the cost-ingest Purchase rows. A
// per-order usage failure is FATAL: skipping the order would make the service treat
// its purchase as 0% used (full waste), a false figure no conservation gate catches.
func (c *ReservationClient) FetchReservations(ctx context.Context, from, to time.Time) ([]model.ReservationUsage, error) {
	orders, err := c.fetchOrders(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("listing reservation orders: %w", err)
	}

	out := make([]model.ReservationUsage, 0, len(orders))
	for _, ord := range orders {
		avgUtilPct, sku, weights, ferr := c.fetchOrderUsage(ctx, ord.OrderID, from, to)
		if ferr != nil {
			return nil, fmt.Errorf("fetching usage for reservation order %s (%s): %w", ord.OrderID, ord.DisplayName, ferr)
		}
		out = append(out, model.ReservationUsage{
			OrderID:                  ord.OrderID,
			SubscriptionID:           ord.SubscriptionID,
			SKU:                      sku,
			AvgUtilizationPercentage: avgUtilPct,
			Weights:                  weights,
			ProvisioningState:        ord.ProvisioningState,
			ExpiryDate:               ord.ExpiryDate,
		})
	}
	return out, nil
}

// orderListResponse is the reservationOrders list envelope.
type orderListResponse struct {
	Value []struct {
		Name       string `json:"name"`
		Properties struct {
			DisplayName       string `json:"displayName"`
			BillingScopeID    string `json:"billingScopeId"`
			ProvisioningState string `json:"provisioningState"`
			// Dates stay strings and are parsed per order, so one malformed value
			// cannot fail the whole page decode. Shapes verified against the live
			// 2022-11-01 list: createdDateTime / benefitStartTime are RFC 3339 with
			// fractional seconds, expiryDate is date-only (YYYY-MM-DD).
			CreatedDateTime  string `json:"createdDateTime"`
			BenefitStartTime string `json:"benefitStartTime"`
			ExpiryDate       string `json:"expiryDate"`
		} `json:"properties"`
	} `json:"value"`
	NextLink string `json:"nextLink"`
}

// fetchOrders lists reservation orders, following nextLink, and keeps every order
// whose validity could overlap [from, to] regardless of provisioningState: an
// order exchanged or renewed later is "Cancelled" now but was live (and billed)
// in earlier months, and Azure still serves its summaries/details. The owning
// subscription is parsed (lowercased) from properties.billingScopeId
// (/subscriptions/<subId>).
func (c *ReservationClient) fetchOrders(ctx context.Context, from, to time.Time) ([]reservationOrderMeta, error) {
	u := fmt.Sprintf("%s/providers/Microsoft.Capacity/reservationOrders?api-version=%s", c.baseURL, c.ordersAPI)

	var out []reservationOrderMeta
	page := 0
	for u != "" {
		page++
		raw, err := c.get(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("orders page %d: %w", page, err)
		}
		var resp orderListResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding orders page %d: %w", page, err)
		}
		for _, v := range resp.Value {
			p := v.Properties
			if !c.orderMayOverlap(v.Name, p.CreatedDateTime, p.BenefitStartTime, p.ExpiryDate, from, to) {
				continue
			}
			expiry, err := time.Parse(time.DateOnly, p.ExpiryDate)
			if err != nil {
				expiry = time.Time{} // unknown expiry; orderMayOverlap already warned
			}
			out = append(out, reservationOrderMeta{
				OrderID:           strings.ToLower(v.Name),
				SubscriptionID:    subscriptionFromBillingScope(p.BillingScopeID),
				DisplayName:       p.DisplayName,
				ProvisioningState: p.ProvisioningState,
				ExpiryDate:        expiry,
			})
		}
		if u, err = checkNextLink(resp.NextLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("orders page %d: %w", page, err)
		}
	}
	return out, nil
}

// orderMayOverlap reports whether an order's validity [start, expiry] could
// overlap [from, to], compared on UTC calendar days inclusive at both ends (the
// same granularity as the usageDate filter). start is the EARLIER of
// createdDateTime and benefitStartTime: live data has orders whose benefit began
// months before their createdDateTime, so createdDateTime alone would drop a live
// order. A missing or unparseable date leaves that bound open and the order is
// kept (with a Warn): fetching an order with no usage costs two empty GETs, while
// dropping a live one turns its whole purchase into false 100% waste.
func (c *ReservationClient) orderMayOverlap(name, created, benefitStart, expiry string, from, to time.Time) bool {
	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)

	var start time.Time
	for _, s := range []string{created, benefitStart} {
		if t, err := time.Parse(time.RFC3339, s); err == nil && (start.IsZero() || t.Before(start)) {
			start = t
		}
	}
	end, endErr := time.Parse(time.DateOnly, expiry)

	if start.IsZero() || endErr != nil {
		c.logger.Warn().
			Str("order_id", strings.ToLower(name)).
			Str("created_date_time", created).
			Str("benefit_start_time", benefitStart).
			Str("expiry_date", expiry).
			Msg("reservation order validity date missing or unparseable; fetching it anyway")
	}
	if !start.IsZero() && start.UTC().Truncate(24*time.Hour).After(toDay) {
		return false
	}
	if endErr == nil && end.Before(fromDay) {
		return false
	}
	return true
}

// subscriptionFromBillingScope parses the lowercased subscription id out of a
// billingScopeId of the form /subscriptions/<subId>. An unrecognized scope yields
// an empty string.
func subscriptionFromBillingScope(scope string) string {
	const marker = "/subscriptions/"
	lower := strings.ToLower(scope)
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return ""
	}
	rest := lower[idx+len(marker):]
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	return rest
}

// summariesResponse is the reservationSummaries envelope (utilization source).
type summariesResponse struct {
	Value []struct {
		Properties struct {
			ReservedHours            float64 `json:"reservedHours"`
			AvgUtilizationPercentage float64 `json:"avgUtilizationPercentage"`
			SKUName                  string  `json:"skuName"`
		} `json:"properties"`
	} `json:"value"`
	NextLink string `json:"nextLink"`
}

// detailsResponse is the reservationDetails envelope (consumer weights source).
type detailsResponse struct {
	Value []struct {
		Properties struct {
			UsedHours  float64 `json:"usedHours"`
			InstanceID string  `json:"instanceId"`
		} `json:"properties"`
	} `json:"value"`
	NextLink string `json:"nextLink"`
}

// fetchOrderUsage fetches an order's utilization (summaries) and per-consumer
// weights (details) over [from, to]. The order's single avgUtilPct is Azure's
// server-computed average utilization aggregated across the per-day summaries rows
// via a reserved-hours-weighted mean (Σ avgUtilizationPercentage×reservedHours / Σ
// reservedHours) — using each day's reserved hours purely as the WEIGHT for that
// day's percentage is legitimate in the FETCH layer, and the result is the
// authoritative utilization the amortizer uses (never the naive summed-hours
// ratio). weights[lowercase(instanceId)] += usedHours come from details. sku is the
// last non-empty skuName seen in summaries.
func (c *ReservationClient) fetchOrderUsage(ctx context.Context, orderID string, from, to time.Time) (avgUtilPct float64, sku string, weights map[string]float64, err error) {
	filter := reservationDateFilter(from, to)

	// Summaries — utilization.
	var weightedUtilNum, weightSum float64
	sumURL := fmt.Sprintf(
		"%s/providers/Microsoft.Capacity/reservationorders/%s/providers/Microsoft.Consumption/reservationSummaries?grain=daily&api-version=%s&$filter=%s",
		c.baseURL, orderID, c.consumptionAPI, filter,
	)
	page := 0
	for sumURL != "" {
		page++
		raw, gerr := c.get(ctx, sumURL)
		if gerr != nil {
			return 0, "", nil, fmt.Errorf("summaries page %d: %w", page, gerr)
		}
		var resp summariesResponse
		if uerr := json.Unmarshal(raw, &resp); uerr != nil {
			return 0, "", nil, fmt.Errorf("decoding summaries page %d: %w", page, uerr)
		}
		for _, v := range resp.Value {
			// Surface any out-of-range utilization loudly but do NOT abort: the
			// downstream model clamps Utilization() to [0,1], so a benign Azure
			// rounding quirk (e.g. 100.0001) must not kill an otherwise-good sync. A
			// Warn here plus the model clamp is sufficient — operators see the
			// anomaly, money stays conserved. The aggregation below keeps the raw
			// weighted mean (clamping is the model's job, not the fetch layer's).
			if pct := v.Properties.AvgUtilizationPercentage; pct < 0 || pct > 100 {
				c.logger.Warn().
					Str("order_id", orderID).
					Float64("avg_utilization_percentage", pct).
					Msg("reservation summaries utilization out of range [0,100]; clamped downstream")
			}
			weightedUtilNum += v.Properties.AvgUtilizationPercentage * v.Properties.ReservedHours
			weightSum += v.Properties.ReservedHours
			if v.Properties.SKUName != "" {
				sku = v.Properties.SKUName
			}
		}
		if sumURL, gerr = checkNextLink(resp.NextLink, c.baseURL); gerr != nil {
			return 0, "", nil, fmt.Errorf("summaries page %d: %w", page, gerr)
		}
	}
	if weightSum != 0 {
		avgUtilPct = weightedUtilNum / weightSum
	}

	// Details — consumer weights.
	weights = make(map[string]float64)
	detURL := fmt.Sprintf(
		"%s/providers/Microsoft.Capacity/reservationorders/%s/providers/Microsoft.Consumption/reservationDetails?api-version=%s&$filter=%s",
		c.baseURL, orderID, c.consumptionAPI, filter,
	)
	page = 0
	for detURL != "" {
		page++
		raw, gerr := c.get(ctx, detURL)
		if gerr != nil {
			return 0, "", nil, fmt.Errorf("details page %d: %w", page, gerr)
		}
		var resp detailsResponse
		if uerr := json.Unmarshal(raw, &resp); uerr != nil {
			return 0, "", nil, fmt.Errorf("decoding details page %d: %w", page, uerr)
		}
		for _, v := range resp.Value {
			inst := strings.ToLower(v.Properties.InstanceID)
			if inst == "" {
				continue
			}
			weights[inst] += v.Properties.UsedHours
		}
		if detURL, gerr = checkNextLink(resp.NextLink, c.baseURL); gerr != nil {
			return 0, "", nil, fmt.Errorf("details page %d: %w", page, gerr)
		}
	}

	return avgUtilPct, sku, weights, nil
}

// reservationDateFilter builds the URL-encoded $filter clause bounding usageDate to
// [from, to] inclusive, with dates formatted as YYYY-MM-DD.
func reservationDateFilter(from, to time.Time) string {
	raw := fmt.Sprintf(
		"properties/usageDate ge %s AND properties/usageDate le %s",
		from.UTC().Format("2006-01-02"), to.UTC().Format("2006-01-02"),
	)
	return url.QueryEscape(raw)
}

// get performs a GET against rawURL, retrying on throttling (429) and transient
// 5xx with bounded backoff, and returns the raw response body. It mirrors
// CostClient's queryPage/doRequest split but for a bodyless GET.
func (c *ReservationClient) get(ctx context.Context, rawURL string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		raw, pause, err := c.doGet(ctx, rawURL)
		if err == nil {
			// A Cost Management response (benefitRecommendations) reporting a request
			// quota at 0 is waited out here, before the caller's next request. The
			// other APIs this client calls send no such counters, so pause is 0.
			// Limitation: also waits when this was the last request; a carried pause
			// like CostClient's would save that one wait.
			if pause > 0 {
				if err := c.wait(ctx, pause); err != nil {
					return nil, fmt.Errorf("context cancelled while pausing for quota: %w", err)
				}
			}
			return raw, nil
		}

		var throttled *retryableError
		if !asRetryable(err, &throttled) || attempt >= reservationMaxRetries {
			return nil, err
		}

		delay := backoff(attempt, throttled.retryAfter)
		c.logger.Warn().
			Int("attempt", attempt+1).
			Dur("wait", delay).
			Str("hint_header", throttled.hintHeader).
			Dur("hint", throttled.retryAfter).
			Err(err).
			Msg("reservation request throttled or transient; backing off")

		if err := c.wait(ctx, delay); err != nil {
			return nil, fmt.Errorf("context cancelled during backoff: %w", err)
		}
	}
}

// doGet performs a single GET and returns the raw body and the pause to take before
// the next request (quotaPause). A 429 or 5xx is wrapped in a retryableError
// carrying the larger of the server's back-off hint (retryHint) and the quota pause.
func (c *ReservationClient) doGet(ctx context.Context, rawURL string) ([]byte, time.Duration, error) {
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
		return nil, 0, fmt.Errorf("sending reservation request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("reading reservation response: %w", err)
	}

	pause, pauseHeader := quotaPause(resp.Header)
	switch {
	case resp.StatusCode == http.StatusOK:
		if pause > 0 {
			c.logger.Warn().Str("hint_header", pauseHeader).Dur("pause", pause).
				Msg("cost management request quota exhausted; pausing before the next request")
		}
		return raw, pause, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		rerr := retryableResponse(resp, raw, c.logger)
		if pause > rerr.retryAfter {
			rerr.retryAfter, rerr.hintHeader = pause, pauseHeader
		}
		return nil, 0, rerr
	default:
		return nil, 0, fmt.Errorf("reservation request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}
}
