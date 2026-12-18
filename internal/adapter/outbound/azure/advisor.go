package azure

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// advisorQuery selects Azure Advisor's active, subscription-scoped COST
// recommendations and flat-projects the fields the decoder reads. The shape is
// verified against the Microsoft Learn advisorresources samples:
//   - microsoft.advisor/recommendations with properties.category == 'Cost'
//   - properties.extendedProperties.savingsAmount decodes as a STRING (the
//     extendedProperties bag stringifies its values), hence tostring + ParseFloat.
//   - the resourceType filter keeps ONLY subscription-scoped recs (reservation +
//     savings-plan coverage advice), excluding per-resource rightsize/shutdown
//     recs (handled by the right-sizing detectors). =~ is case-insensitive.
//   - the active filter is recommendationStatus in ('New','InProgress').
//
// The trailing `order by id asc` is load-bearing: QueryAllPages requires a stable
// ordering for deterministic $skipToken paging.
const advisorQuery = `advisorresources
| where type =~ 'microsoft.advisor/recommendations'
| where properties.category == 'Cost'
| where properties.recommendationStatus in ('New','InProgress')
| extend resourceId = tostring(properties.resourceMetadata.resourceId), resourceType = tostring(properties.resourceMetadata.resourceType), savingsAmount = tostring(properties.extendedProperties.savingsAmount), savingsCurrency = tostring(properties.extendedProperties.savingsCurrency), problem = tostring(properties.shortDescription.problem), solution = tostring(properties.shortDescription.solution), impact = tostring(properties.impact), recommendationStatus = tostring(properties.recommendationStatus)
| where resourceType =~ 'microsoft.subscriptions/subscriptions'
| project id, resourceId, savingsAmount, savingsCurrency, problem, solution, impact, recommendationStatus
| order by id asc`

// FetchAdvisorRecommendations runs the advisor cost-recommendation query across
// the management group and decodes each row into a model.AdvisorRecommendationRow,
// classifying its coverage category. A row whose problem+solution text classifies
// to neither reservation nor savings-plan (a rec that slipped the type filter) is
// logged and SKIPPED — it is not a coverage finding, so dropping it loses nothing.
// An unparseable savingsAmount, by contrast, FAILS LOUD: silently zeroing a saving
// would make money vanish.
func (c *ARGClient) FetchAdvisorRecommendations(ctx context.Context, mgmtGroup string) ([]model.AdvisorRecommendationRow, error) {
	rows, err := c.QueryAllPages(ctx, mgmtGroup, advisorQuery)
	if err != nil {
		return nil, fmt.Errorf("fetching advisor recommendations: %w", err)
	}

	out := make([]model.AdvisorRecommendationRow, 0, len(rows))
	for i, row := range rows {
		resourceID := asStr(row["resourceId"])
		recID := asStr(row["id"])
		savingsCurrency := asStr(row["savingsCurrency"])
		problem := asStr(row["problem"])
		solution := asStr(row["solution"])
		impact := asStr(row["impact"])
		status := asStr(row["recommendationStatus"])

		// The ARG id is the only guaranteed-unique discriminator per rec within a
		// subscription; without it distinct same-category recs collapse onto one
		// node. Fail loud rather than emit a colliding finding.
		if recID == "" {
			return nil, fmt.Errorf("advisor row %d (%s) has no id field", i, resourceID)
		}

		// savingsAmount arrives as a string (extendedProperties stringifies values).
		// A parse error FAILS LOUD — a silently dropped saving is exactly the
		// money-vanishes-while-green failure mode this tool exists to catch.
		var savingsAmount float64
		if raw := asStr(row["savingsAmount"]); raw != "" {
			parsed, perr := strconv.ParseFloat(raw, 64)
			if perr != nil {
				return nil, fmt.Errorf("advisor row %d (%s) has unparseable savingsAmount %q: %w", i, resourceID, raw, perr)
			}
			savingsAmount = parsed
			if math.IsInf(parsed, 0) || math.IsNaN(parsed) {
				return nil, fmt.Errorf("advisor row %d (%s) has non-finite savingsAmount %q", i, resourceID, raw)
			}
		}

		category, ok := model.ClassifyAdvisorCoverageCategory(problem + " " + solution)
		if !ok {
			// Not a reservation or savings-plan coverage rec (slipped the type
			// filter). Skipping it drops no money — it is not a coverage finding.
			c.logger.Warn().
				Str("resource_id", resourceID).
				Str("problem", problem).
				Str("solution", solution).
				Msg("advisor cost rec classifies to neither reservation nor savings-plan; skipping (not a coverage finding)")
			continue
		}

		out = append(out, model.AdvisorRecommendationRow{
			ResourceID:           resourceID,
			RecommendationID:     recID,
			SavingsAmount:        savingsAmount,
			SavingsCurrency:      savingsCurrency,
			Problem:              problem,
			Solution:             solution,
			Impact:               impact,
			RecommendationStatus: status,
			Category:             category,
		})
	}
	return out, nil
}
