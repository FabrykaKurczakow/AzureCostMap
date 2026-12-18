package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// RecommendationReader is the outbound port the RecommendationService depends on to
// read :Recommendation findings from the graph. The neo4j Store implements it;
// tests substitute a fake. Kept narrow (one method) so the service's dependency
// surface is exactly what it needs.
type RecommendationReader interface {
	// ListRecommendations returns the findings matching filter, ordered by amount
	// savings descending. By default only open findings are returned;
	// filter.IncludeStale opts stale findings in.
	//
	// evaluated is true iff at least one :Recommendation node exists matching the
	// (kind, subscription) scope IGNORING status AND carrying a non-empty
	// as_of_run. It distinguishes "the pipeline never ran for this scope"
	// (evaluated=false, records empty) from "the pipeline ran and produced zero
	// open findings" (evaluated=true, records empty).
	ListRecommendations(
		ctx context.Context,
		filter model.RecommendationFilter,
	) (records []model.RecommendationRecord, evaluated bool, err error)

	// UnifiedSavingsRollup returns the cross-kind flat findings in scope, each
	// joined to its containment parents (subscription id/name + resource group),
	// PLUS the set of kinds evaluated in scope. Containment is derived by joining a
	// rec's target_resource_id to an :AzureResource by resource_id; the
	// subscription/RG are blank when no resource node matches (the caller recovers
	// the subscription from the ARM id so amount never vanishes). evaluatedKinds is the
	// DISTINCT set of kinds carried by ≥1 node with a non-empty as_of_run, IGNORING
	// status — so a kind that ran and produced nothing still reports as evaluated.
	//
	// It honors filter.Subscription and filter.IncludeStale; an empty filter.Kind
	// means all kinds (the unified view is cross-kind by design). It returns exactly
	// one row per finding (kind,target), path-count-independent, so a resource
	// reachable via multiple containment paths does not duplicate its amount. The list
	// and the evaluated-kinds query run in ONE read transaction for a consistent
	// snapshot.
	UnifiedSavingsRollup(
		ctx context.Context,
		filter model.RecommendationFilter,
	) (rows []model.RecommendationContainmentRow, evaluatedKinds []string, err error)
}
