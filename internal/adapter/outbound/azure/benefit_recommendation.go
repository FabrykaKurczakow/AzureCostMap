package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// benefitRecommendationsAPIVersion pins the CostManagement benefitRecommendations
// list endpoint (verified against the live API before this client was written).
const benefitRecommendationsAPIVersion = "2024-08-01"

// errIncompleteBenefitRecsFetch marks a benefit-recommendations fetch that aborted
// because at least one subscription failed, leaving the returned rows a partial
// set. A caller can match it with errors.Is to distinguish an aborted partial
// fetch from other failures.
var errIncompleteBenefitRecsFetch = errors.New("benefit recommendations fetch incomplete")

// benefitRecommendationsResponse is the benefitRecommendations list envelope.
type benefitRecommendationsResponse struct {
	Value    []benefitRecommendationItem `json:"value"`
	NextLink string                      `json:"nextLink"`
}

// benefitRecommendationItem is one benefitRecommendations list element.
type benefitRecommendationItem struct {
	Kind       string                     `json:"kind"`
	Properties benefitRecommendationProps `json:"properties"`
}

// benefitRecommendationProps is the properties object of a benefitRecommendations
// element. recommendationDetails is a single object in the observed API shape (a
// per-grain array would be fixture drift for the tests to catch, not
// something speculatively handled here).
type benefitRecommendationProps struct {
	ArmSkuName            string                       `json:"armSkuName"`
	CommitmentGranularity string                       `json:"commitmentGranularity"`
	CostWithoutBenefit    float64                      `json:"costWithoutBenefit"`
	CurrencyCode          string                       `json:"currencyCode"`
	FirstConsumptionDate  string                       `json:"firstConsumptionDate"`
	LastConsumptionDate   string                       `json:"lastConsumptionDate"`
	LookBackPeriod        string                       `json:"lookBackPeriod"`
	RecommendationDetails benefitRecommendationDetails `json:"recommendationDetails"`
	Scope                 string                       `json:"scope"`
	Term                  string                       `json:"term"`
	TotalHours            int64                        `json:"totalHours"`
}

// benefitRecommendationDetails is the recommendationDetails object: the
// savings-plan economics Azure precomputed over its own lookBackPeriod.
type benefitRecommendationDetails struct {
	AverageUtilizationPercentage float64 `json:"averageUtilizationPercentage"`
	BenefitCost                  float64 `json:"benefitCost"`
	CommitmentAmount             float64 `json:"commitmentAmount"`
	CoveragePercentage           float64 `json:"coveragePercentage"`
	OverageCost                  float64 `json:"overageCost"`
	SavingsAmount                float64 `json:"savingsAmount"`
	SavingsPercentage            float64 `json:"savingsPercentage"`
	TotalCost                    float64 `json:"totalCost"`
	WastageCost                  float64 `json:"wastageCost"`
}

// FetchBenefitRecommendations fans the CostManagement benefitRecommendations API
// out across subscriptions and returns Azure's raw rows as typed domain values
// (the application layer maps them to Recommendations). It calls one endpoint per
// subscription WITHOUT a scope $filter and persists whatever properties.scope each
// row reports, covering both Single and Shared. lookback is carried for symmetry
// with the cost/reservation ingest but does NOT filter the API and MUST NOT build a
// $filter; whatever properties.lookBackPeriod each row reports is persisted.
//
// A per-subscription failure is FATAL to the whole fetch: every subscription
// is still attempted (and each failure logged), but if any fails the call returns
// no rows and an error wrapping errIncompleteBenefitRecsFetch. This is because
// UpsertRecommendations runs a GLOBAL stale-sweep — every :Recommendation whose
// as_of_run differs from the current run is flipped to stale. Returning a truncated
// set would stale prior real findings that simply belong to a subscription that
// happened to fail this run, so a partial fetch must abort rather than commit.
func (c *ReservationClient) FetchBenefitRecommendations(ctx context.Context, subscriptionIDs []string, lookback string) ([]model.BenefitRecommendationRow, error) {
	_ = lookback // carried for symmetry with cost ingest; intentionally not used as a filter.

	var all []model.BenefitRecommendationRow
	var failed []string
	var firstErr error
	for _, subID := range subscriptionIDs {
		rows, err := c.fetchSubscriptionBenefitRecommendations(ctx, subID)
		if err != nil {
			c.logger.Error().Err(err).Str("subscription_id", subID).
				Msg("benefit recommendations fetch failed for subscription; aborting the whole fetch to avoid a stale-sweep on a truncated set")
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
			fmt.Errorf("benefit recommendations fetch incomplete: %d of %d subscription(s) failed (%v); aborting to avoid staling prior findings on a truncated set: %w", len(failed), len(subscriptionIDs), failed, errIncompleteBenefitRecsFetch),
			firstErr,
		)
	}
	return all, nil
}

// fetchSubscriptionBenefitRecommendations fetches one subscription's
// benefitRecommendations, following nextLink until it is absent, and decodes each
// page into typed rows stamping the lowercased queried subscription id.
func (c *ReservationClient) fetchSubscriptionBenefitRecommendations(ctx context.Context, subID string) ([]model.BenefitRecommendationRow, error) {
	queried := strings.ToLower(subID)
	url := fmt.Sprintf(
		"%s/subscriptions/%s/providers/Microsoft.CostManagement/benefitRecommendations?api-version=%s",
		c.baseURL, subID, benefitRecommendationsAPIVersion,
	)

	var out []model.BenefitRecommendationRow
	page := 0
	for url != "" {
		page++
		raw, err := c.get(ctx, url)
		if err != nil {
			return nil, fmt.Errorf("subscription %s page %d: %w", subID, page, err)
		}

		var resp benefitRecommendationsResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding subscription %s page %d: %w", subID, page, err)
		}

		pageRows := make([]model.BenefitRecommendationRow, 0, len(resp.Value))
		for _, item := range resp.Value {
			p := item.Properties
			d := p.RecommendationDetails
			pageRows = append(pageRows, model.BenefitRecommendationRow{
				QueriedSubscriptionID:        queried,
				ArmSkuName:                   p.ArmSkuName,
				Term:                         p.Term,
				LookBackPeriod:               p.LookBackPeriod,
				Scope:                        p.Scope,
				CurrencyCode:                 p.CurrencyCode,
				CommitmentGranularity:        p.CommitmentGranularity,
				CostWithoutBenefit:           p.CostWithoutBenefit,
				FirstConsumptionDate:         p.FirstConsumptionDate,
				LastConsumptionDate:          p.LastConsumptionDate,
				TotalHours:                   p.TotalHours,
				SavingsAmount:                d.SavingsAmount,
				BenefitCost:                  d.BenefitCost,
				CommitmentAmount:             d.CommitmentAmount,
				CoveragePercentage:           d.CoveragePercentage,
				AverageUtilizationPercentage: d.AverageUtilizationPercentage,
				OverageCost:                  d.OverageCost,
				SavingsPercentage:            d.SavingsPercentage,
				TotalCost:                    d.TotalCost,
				WastageCost:                  d.WastageCost,
			})
		}
		out = append(out, pageRows...)

		if url, err = checkNextLink(resp.NextLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("subscription %s page %d: %w", subID, page, err)
		}
	}
	return out, nil
}
