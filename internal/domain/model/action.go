package model

import "strings"

// Action values name what an operator does about a finding. They are served as
// the `action` field of every recommendation; an empty action means the finding
// carries no single concrete action.
const (
	// ActionDelete means remove the resource (orphans).
	ActionDelete = "delete"
	// ActionReviewAKS means the orphan sits in an AKS cluster's node resource group:
	// check the owning Kubernetes object (e.g. the PersistentVolumeClaim) and delete
	// it there, never from the portal.
	ActionReviewAKS = "review-aks"
	// ActionRetier means move the disk to a cheaper tier or type.
	ActionRetier = "retier"
	// ActionReviewReservation means exchange, trade in or rescope an underused reservation.
	ActionReviewReservation = "review-reservation"
	// ActionBuyReservation means buy a reservation for steady on-demand usage.
	ActionBuyReservation = "buy-reservation"
	// ActionBuySavingsPlan means buy a savings plan for steady on-demand usage.
	ActionBuySavingsPlan = "buy-savings-plan"
)

// ActionFor returns the action for a finding of the given kind about the given
// target, or "" when there is no single action. aksManaged (the finding's AKSCluster
// is set) turns an orphan's delete into ActionReviewAKS; other kinds ignore it.
//
// Most kinds decide the action alone. KindUnderReserved has several producers,
// told apart by the provider segment of the target (matched case-insensitively,
// stored ids are mixed case): Consumption reservationRecommendations buy a
// reservation, CostManagement benefitRecommendations buy a savings plan, and
// Advisor recommendations act on the coverage category encoded in their target
// (see AdvisorRecommendationTargetID). Every other under-reserved target returns
// "", including the evaluated-empty `_scope` marker and the retained family
// target, which are not actionable findings. Reserved kinds
// that are never produced, retired kinds and unknown kinds also return "".
func ActionFor(kind, targetResourceID string, aksManaged bool) string {
	switch kind {
	case KindOrphan:
		if aksManaged {
			return ActionReviewAKS
		}
		return ActionDelete
	case KindDiskRetier:
		return ActionRetier
	case KindReservationWaste:
		return ActionReviewReservation
	case KindUnderReservedResource:
		return ActionBuyReservation
	case KindSavingsPlanContext:
		return ActionBuySavingsPlan
	case KindUnderReserved:
		target := strings.ToLower(targetResourceID)
		switch {
		case strings.Contains(target, "/providers/microsoft.consumption/reservationrecommendations/"):
			return ActionBuyReservation
		case strings.Contains(target, "/providers/microsoft.costmanagement/benefitrecommendations/"):
			return ActionBuySavingsPlan
		case strings.Contains(target, "/providers/microsoft.advisor/recommendations/"):
			switch advisorCategoryFromTarget(targetResourceID) {
			case CoverageCategoryReservation:
				return ActionBuyReservation
			case CoverageCategorySavingsPlan:
				return ActionBuySavingsPlan
			}
		}
	}
	return ""
}
