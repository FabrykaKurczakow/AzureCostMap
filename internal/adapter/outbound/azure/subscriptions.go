package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// subscriptionsAPIVersion pins the Resource Manager subscriptions list endpoint
// (verified against the rest-resources-2022-12-01 reference).
const subscriptionsAPIVersion = "2022-12-01"

// SubscriptionsClient enumerates the subscriptions the service principal can
// actually see — the input to the scope-coverage check.
type SubscriptionsClient struct {
	tokenProvider TokenProvider
	httpClient    *http.Client
	baseURL       string
	logger        zerolog.Logger
}

// SubscriptionsConfig configures a SubscriptionsClient.
type SubscriptionsConfig struct {
	TokenProvider TokenProvider
	Timeout       time.Duration
	Logger        zerolog.Logger
}

// NewSubscriptionsClient builds a SubscriptionsClient.
func NewSubscriptionsClient(cfg SubscriptionsConfig) *SubscriptionsClient {
	return &SubscriptionsClient{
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
		baseURL: "https://management.azure.com",
		logger:  cfg.Logger,
	}
}

// subscriptionListResult mirrors the ARM SubscriptionListResult envelope, which
// pages via an absolute nextLink URL rather than a skip token.
type subscriptionListResult struct {
	Value    []subscriptionRecord `json:"value"`
	NextLink string               `json:"nextLink"`
}

type subscriptionRecord struct {
	ID             string `json:"id"`
	SubscriptionID string `json:"subscriptionId"`
	DisplayName    string `json:"displayName"`
	State          string `json:"state"`
}

// List returns every subscription visible to the SP, following nextLink to
// completion. The result drives the scope-coverage comparison, so a partial list
// would defeat the control — any page failure aborts the call.
func (c *SubscriptionsClient) List(ctx context.Context) ([]model.Subscription, error) {
	next := c.baseURL + "/subscriptions?api-version=" + subscriptionsAPIVersion
	var out []model.Subscription

	for next != "" {
		page, err := c.listPage(ctx, next)
		if err != nil {
			return nil, fmt.Errorf("listing subscriptions: %w", err)
		}
		for _, rec := range page.Value {
			out = append(out, model.Subscription{
				SubscriptionID: rec.SubscriptionID,
				DisplayName:    rec.DisplayName,
				State:          rec.State,
				IDRaw:          rec.ID,
			})
		}
		if next, err = checkNextLink(page.NextLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("listing subscriptions: %w", err)
		}
	}

	return out, nil
}

// listPage fetches one subscriptions page from an absolute URL (the initial
// endpoint or a server-supplied nextLink).
func (c *SubscriptionsClient) listPage(ctx context.Context, url string) (*subscriptionListResult, error) {
	token, err := bearerToken(ctx, c.tokenProvider)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sending subscriptions request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("reading subscriptions response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("subscriptions request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}

	var decoded subscriptionListResult
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("decoding subscriptions response: %w", err)
	}
	return &decoded, nil
}
