package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// reservationRecommendationsAPIVersion pins the Consumption
// reservationRecommendations list endpoint.
const reservationRecommendationsAPIVersion = "2024-08-01"

// errIncompleteReservationRecsFetch marks a reservation-recommendations fetch that
// aborted because at least one subscription failed, leaving the returned rows a
// partial set. A caller can match it with errors.Is to distinguish an aborted
// partial fetch from other failures.
var errIncompleteReservationRecsFetch = errors.New("reservation recommendations fetch incomplete")

// reservationRecommendationsResponse is the reservationRecommendations list
// envelope.
type reservationRecommendationsResponse struct {
	Value    []reservationRecommendationItem `json:"value"`
	NextLink string                          `json:"nextLink"`
}

// reservationRecommendationItem is one reservationRecommendations list element.
type reservationRecommendationItem struct {
	Kind       string                         `json:"kind"`
	SKU        string                         `json:"sku"`
	Properties reservationRecommendationProps `json:"properties"`
}

// reservationRecommendationProps is the properties object of a
// reservationRecommendations element.
type reservationRecommendationProps struct {
	CostWithNoReservedInstances    float64 `json:"costWithNoReservedInstances"`
	FirstUsageDate                 string  `json:"firstUsageDate"`
	InstanceFlexibilityGroup       string  `json:"instanceFlexibilityGroup"`
	InstanceFlexibilityRatio       float64 `json:"instanceFlexibilityRatio"`
	LastUsageDate                  string  `json:"lastUsageDate"`
	LookBackPeriod                 string  `json:"lookBackPeriod"`
	MeterID                        string  `json:"meterId"`
	NetSavings                     float64 `json:"netSavings"`
	NormalizedSize                 string  `json:"normalizedSize"`
	RecommendedQuantity            int64   `json:"recommendedQuantity"`
	RecommendedQuantityNormalized  float64 `json:"recommendedQuantityNormalized"`
	ResourceType                   string  `json:"resourceType"`
	Scope                          string  `json:"scope"`
	SubscriptionID                 string  `json:"subscriptionId"`
	Term                           string  `json:"term"`
	TotalCostWithReservedInstances float64 `json:"totalCostWithReservedInstances"`
	TotalHours                     int64   `json:"totalHours"`
}

// FetchReservationRecommendations fans the Consumption reservationRecommendations
// API out across subscriptions and returns Azure's raw rows as typed domain values
// (the application layer maps them to Recommendations). It calls one endpoint per
// subscription WITHOUT a scope $filter and persists whatever properties.scope each
// row reports — the Shared path is covered by persisting whatever scope the row
// reports; a synthetic Shared fixture row proves the mapping. lookback is carried
// for symmetry with the cost ingest but does NOT filter the API and MUST NOT build
// a $filter; whatever properties.lookBackPeriod each row reports is persisted.
//
// A per-subscription failure is FATAL to the whole fetch: every subscription
// is still attempted (and each failure logged), but if any fails the call returns
// no rows and an error wrapping errIncompleteReservationRecsFetch. This is because
// UpsertRecommendations runs a GLOBAL stale-sweep — every :Recommendation whose
// as_of_run differs from the current run is flipped to stale. Returning a truncated
// set would stale prior real findings that simply belong to a subscription that
// happened to fail this run, so a partial fetch must abort rather than commit.
func (c *ReservationClient) FetchReservationRecommendations(ctx context.Context, subscriptionIDs []string, lookback string) ([]model.ReservationRecommendationRow, error) {
	_ = lookback // carried for symmetry with cost ingest; intentionally not used as a filter.

	var all []model.ReservationRecommendationRow
	var failed []string
	var firstErr error
	for _, subID := range subscriptionIDs {
		rows, err := c.fetchSubscriptionReservationRecommendations(ctx, subID)
		if err != nil {
			c.logger.Error().Err(err).Str("subscription_id", subID).
				Msg("reservation recommendations fetch failed for subscription; aborting the whole fetch to avoid a stale-sweep on a truncated set")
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
			fmt.Errorf("reservation recommendations fetch incomplete: %d of %d subscription(s) failed (%v); aborting to avoid staling prior findings on a truncated set: %w", len(failed), len(subscriptionIDs), failed, errIncompleteReservationRecsFetch),
			firstErr,
		)
	}
	return all, nil
}

// fetchSubscriptionReservationRecommendations fetches one subscription's
// reservationRecommendations, following nextLink until it is absent, and decodes
// each page into typed rows stamping the lowercased queried subscription id.
func (c *ReservationClient) fetchSubscriptionReservationRecommendations(ctx context.Context, subID string) ([]model.ReservationRecommendationRow, error) {
	queried := strings.ToLower(subID)
	url := fmt.Sprintf(
		"%s/subscriptions/%s/providers/Microsoft.Consumption/reservationRecommendations?api-version=%s",
		c.baseURL, subID, reservationRecommendationsAPIVersion,
	)

	var out []model.ReservationRecommendationRow
	page := 0
	for url != "" {
		page++
		raw, err := c.get(ctx, url)
		if err != nil {
			return nil, fmt.Errorf("subscription %s page %d: %w", subID, page, err)
		}

		var resp reservationRecommendationsResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding subscription %s page %d: %w", subID, page, err)
		}

		pageRows := make([]model.ReservationRecommendationRow, 0, len(resp.Value))
		for _, item := range resp.Value {
			p := item.Properties
			pageRows = append(pageRows, model.ReservationRecommendationRow{
				QueriedSubscriptionID:          queried,
				PropertySubscriptionID:         p.SubscriptionID,
				Scope:                          p.Scope,
				InstanceFlexibilityGroup:       p.InstanceFlexibilityGroup,
				Term:                           p.Term,
				LookBackPeriod:                 p.LookBackPeriod,
				NormalizedSize:                 p.NormalizedSize,
				SKU:                            item.SKU,
				ResourceType:                   p.ResourceType,
				MeterID:                        p.MeterID,
				FirstUsageDate:                 p.FirstUsageDate,
				LastUsageDate:                  p.LastUsageDate,
				InstanceFlexibilityRatio:       p.InstanceFlexibilityRatio,
				RecommendedQuantityNormalized:  p.RecommendedQuantityNormalized,
				NetSavings:                     p.NetSavings,
				CostWithNoReservedInstances:    p.CostWithNoReservedInstances,
				TotalCostWithReservedInstances: p.TotalCostWithReservedInstances,
				RecommendedQuantity:            p.RecommendedQuantity,
				TotalHours:                     p.TotalHours,
			})
		}
		out = append(out, pageRows...)

		if url, err = checkNextLink(resp.NextLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("subscription %s page %d: %w", subID, page, err)
		}
	}
	return out, nil
}
