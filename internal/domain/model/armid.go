package model

import "strings"

// ARMID is the parsed shape of an ARM resource id, lowercased. SubscriptionID,
// ResourceGroup, and Type are empty when their segment is absent (tenant-level ids,
// or ids that do not follow the /subscriptions/<id>/resourcegroups/<name>/providers/
// <namespace>/<type>/... form). Type is the two-segment ARM resource type
// (<namespace>/<type>, e.g. "microsoft.compute/disks") — the key of a hierarchy
// level's by_type fallback.
type ARMID struct {
	SubscriptionID string
	ResourceGroup  string
	Type           string
}

// ParseARMID extracts the subscription id, resource-group name, and ARM resource type
// from an ARM resource id, lowercased. It tolerates the canonical
// /subscriptions/<sub>/resourceGroups/<rg>/providers/<namespace>/<type>/<name> shape
// (case-insensitive segment names) and returns empty fields for any segment absent.
//
// Cost rows carry only a resourceId; for a real resource missing from inventory
// (deleted mid-month) this is how the service derives the RG and type to classify it
// so the amount is not lost. The type is the provider namespace plus the first type
// segment following "providers" (e.g. "microsoft.compute/disks"), matching the
// by_type fallback keys.
func ParseARMID(id string) ARMID {
	lower := strings.ToLower(id)
	segments := strings.Split(strings.TrimPrefix(lower, "/"), "/")
	var out ARMID
	for i := 0; i+1 < len(segments); i += 2 {
		switch segments[i] {
		case "subscriptions":
			out.SubscriptionID = segments[i+1]
		case "resourcegroups":
			out.ResourceGroup = segments[i+1]
		case "providers":
			if i+2 < len(segments) {
				out.Type = segments[i+1] + "/" + segments[i+2]
			}
		}
	}
	return out
}

// commitmentOrderLabels name the tenant-scoped commitment orders a cost-only stub can
// be keyed on: the order guid alone reads as noise, so the name says what it is.
var commitmentOrderLabels = []struct{ prefix, label string }{
	{"/providers/microsoft.billingbenefits/savingsplanorders/", "Savings plan"},
	{"/providers/microsoft.capacity/reservationorders/", "Reservation"},
}

// CostOnlyStubName is the display name of a cost-only stub, derived from its ARM id
// alone (inventory never saw the resource, so no real name exists). A savings plan or
// reservation order (or any id beneath one) becomes "<label> <first 8 chars of the
// order guid>"; every other id takes its last segment, lowercased. The sync stub
// writer and the export both call it, so the tree, the graph and the export agree.
func CostOnlyStubName(id string) string {
	lower := strings.ToLower(id)
	for _, o := range commitmentOrderLabels {
		if rest, ok := strings.CutPrefix(lower, o.prefix); ok {
			guid, _, _ := strings.Cut(rest, "/")
			return o.label + " " + guid[:min(8, len(guid))]
		}
	}
	return lower[strings.LastIndex(lower, "/")+1:]
}
