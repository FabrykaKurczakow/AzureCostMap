package model

import "strings"

// CostExportRow is one :CostLine of a billing period with its single owner, the
// owner's subscription, and whether the line counts in the amortized view. It is
// neutral (no export-format names): the export mapper decides how each field is
// emitted. OwnerType and OwnerName are already resolved per owner kind
// (ResolveExportOwner); OwnerID is the raw owner resource_id, so the mapper can
// classify the owner again with the same function.
type CostExportRow struct {
	Key              string
	BillingPeriod    string
	Metric           string
	ChargeType       string
	Category         string
	PricingCategory  string
	CommitmentID     string
	CommitmentType   string
	CommitmentStatus string
	Amount           float64
	Currency         string // the line's stored currency; the export requires the estate's
	OwnerID          string
	OwnerType        string
	OwnerName        string
	Location         string
	Environment      string
	Hierarchy        []string // the owner's stored hierarchy values, root to leaf; empty when none is stored
	SubscriptionID   string
	SubscriptionName string
	InAmortizedView  bool
	TagsJSON         string // the owner's stored tags_json; empty when none is stored
}

// ExportOwnerKind classifies the owner of a cost line for export.
type ExportOwnerKind string

// Owner kinds of a cost line.
const (
	ExportOwnerResource             ExportOwnerKind = "resource"
	ExportOwnerCostOnly             ExportOwnerKind = "cost-only"
	ExportOwnerReservations         ExportOwnerKind = "reservations"
	ExportOwnerReservationWaste     ExportOwnerKind = "reservation-waste"
	ExportOwnerReservationUnmatched ExportOwnerKind = "reservation-unmatched"
	ExportOwnerUnattributed         ExportOwnerKind = "unattributed"
	ExportOwnerM365                 ExportOwnerKind = "m365"
	ExportOwnerUnknown              ExportOwnerKind = "unknown"
)

// costOnlyType is the stored type of a minimal owner stub for a real ARM id that
// is absent from inventory.
const costOnlyType = "cost-only"

// syntheticPrefix starts every synthetic owner id.
const syntheticPrefix = "synthetic://"

// ResolveExportOwner classifies an owner by its id and stored type and returns
// the type and name it carries in an export row. A cost-only stub takes its type
// from its ARM id (not "cost-only") and its name from CostOnlyStubName;
// synthetic owners carry no type. An unrecognised synthetic id is
// ExportOwnerUnknown with its stored values, for the caller to reject.
func ResolveExportOwner(id, storedType, storedName string) (kind ExportOwnerKind, ownerType, ownerName string) {
	lower := strings.ToLower(id)
	switch {
	case strings.HasPrefix(lower, SyntheticReservationsID("")):
		return ExportOwnerReservations, "", "reservation purchases"
	case strings.HasPrefix(lower, SyntheticReservationWasteID("")):
		return ExportOwnerReservationWaste, "", storedName
	case strings.HasPrefix(lower, SyntheticReservationUnmatchedID("")):
		return ExportOwnerReservationUnmatched, "", storedName
	case strings.HasPrefix(lower, SyntheticUnattributedID("")):
		return ExportOwnerUnattributed, "", "unattributed"
	case lower == SyntheticM365ID():
		return ExportOwnerM365, "", "Microsoft 365"
	case strings.HasPrefix(lower, syntheticPrefix):
		return ExportOwnerUnknown, storedType, storedName
	case storedType == costOnlyType:
		return ExportOwnerCostOnly, ParseARMID(id).Type, CostOnlyStubName(id)
	default:
		return ExportOwnerResource, storedType, storedName
	}
}
