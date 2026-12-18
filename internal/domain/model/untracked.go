package model

import "strings"

// Untracked classes of a cost-tree resource whose spend is not on a current resource.
// A live resource from inventory and a synthetic owner have none ("").
const (
	// UntrackedDeleted is a real resource inventory once saw and has since archived.
	UntrackedDeleted = "deleted"
	// UntrackedBillOnly is a cost-only stub: seen in the bill, never in Resource Graph.
	UntrackedBillOnly = "bill-only"
	// UntrackedPurchase is a commitment-order purchase (e.g. a savings-plan order), not
	// a resource.
	UntrackedPurchase = "purchase"
)

// statusArchived is the status the inventory archive sweep gives a resource that left
// Resource Graph.
const statusArchived = "archived"

// ClassifyUntracked returns the untracked class of a billed owner from its id, stored
// type and status, or "" for a current resource or a synthetic owner. A commitment
// order wins over cost-only, because a savings-plan purchase is stored as a cost-only
// stub. Reservation orders are in the prefix list but never reach the tree: cost
// routing sends them to the synthetic reservations owner (costroute.go).
func ClassifyUntracked(id, storedType, status string) string {
	lower := strings.ToLower(id)
	if strings.HasPrefix(lower, syntheticPrefix) {
		return ""
	}
	for _, o := range commitmentOrderLabels {
		if strings.HasPrefix(lower, o.prefix) {
			return UntrackedPurchase
		}
	}
	if storedType == costOnlyType {
		return UntrackedBillOnly
	}
	if status == statusArchived {
		return UntrackedDeleted
	}
	return ""
}

// UntrackedOriginalType is the lowercase ARM type (<namespace>/<type>) of the FIRST
// providers segment of id, so an extension child id (…/disks/d1/providers/
// microsoft.insights/diagnosticsettings/x) keeps its parent's type; "" when id has no
// providers segment. It walks key positions like ParseARMID, which keeps the LAST
// providers segment for its own callers and is left unchanged.
func UntrackedOriginalType(id string) string {
	segments := strings.Split(strings.TrimPrefix(strings.ToLower(id), "/"), "/")
	for i := 0; i+2 < len(segments); i += 2 {
		if segments[i] == "providers" {
			return segments[i+1] + "/" + segments[i+2]
		}
	}
	return ""
}
