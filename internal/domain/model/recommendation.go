package model

import (
	"crypto/sha1" // #nosec G505 -- not a security primitive: sha1 is used only to content-address a stable :Recommendation MERGE key, never for crypto.
	"encoding/hex"
	"time"
)

// Recommendation is one finding about one resource — an orphan, an
// under-reservation, a reservation-waste, or a disk rightsize/migration
// opportunity — ready to persist as a :Recommendation node and to serve back over
// the API.
//
// This struct is the PINNED response contract: the single source of truth for the
// finding's field names, the money representation, and the provenance fields
// (source / as_of_run / lookback). The serve endpoints reuse this exact shape rather
// than re-deriving a per-endpoint DTO, so changing a field here changes the served
// contract everywhere. Savings is the
// canonical money field — savings are always carried in Currency (the finding's own
// currency), never recomputed from another currency. The snake_case names in the
// trailing comments are the Cypher node property names this struct maps to.
type Recommendation struct {
	Key              string  // node prop: key
	Kind             string  // node prop: kind
	TargetResourceID string  // node prop: target_resource_id
	Savings          float64 // node prop: savings_amount, in Currency
	Currency         string  // node prop: currency
	Source           string  // node prop: source
	Lookback         string  // node prop: lookback
	Status           string  // node prop: status
	AsOfRun          string  // node prop: as_of_run
	DetailJSON       string  // node prop: detail_json
	// AKSCluster is the name of the AKS cluster whose node resource group holds the
	// target (orphans only; "" otherwise). Non-empty turns the action into
	// ActionReviewAKS. The writer SETs it on every upsert, so it clears when the
	// finding stops being AKS-managed.
	AKSCluster string // node prop: aks_cluster
	// KeptByTag is true when the target resource carries azurecostmap=keep. A
	// kept delete-type finding is shown but left out of the headline (Headline). The
	// writer SETs it on every upsert, so removing the tag clears it.
	KeptByTag bool // node prop: kept_by_tag
}

// RecommendationFilter narrows a recommendation listing by finding kind and by
// the subscription that owns the target resource. An empty Kind or Subscription
// means "no filter on that dimension". IncludeStale opts stale (superseded)
// findings into the result; by default only open findings are returned.
type RecommendationFilter struct {
	// Kind, when non-empty, restricts the listing to findings of that kind
	// (e.g. "orphan"). Empty means all kinds.
	Kind string
	// Subscription, when non-empty, restricts the listing to findings whose
	// target resource lives in that subscription id. Empty means all
	// subscriptions.
	Subscription string
	// IncludeStale, when true, includes stale findings alongside open ones.
	// When false (the default) only open findings are returned.
	IncludeStale bool
}

// RecommendationRecord is a Recommendation read back from the graph together with
// the wall-clock timestamp of the run that last wrote it (as_of_ts). It embeds the
// pinned Recommendation contract and adds only AsOfTS, which the serve layer uses
// to compute a finding's age. Status comes from the embedded Recommendation.
type RecommendationRecord struct {
	Recommendation
	// AsOfTS is the UTC wall-clock timestamp of the run that last upserted this
	// finding (the node's as_of_ts property). Used to compute finding age.
	AsOfTS time.Time
}

// RecommendationKey computes the stable :Recommendation key as sha1(kind |
// target_resource_id), hex-encoded. The 2-tuple is the natural identity of a
// finding: "this kind of problem about this resource". as_of_run is DELIBERATELY
// EXCLUDED from the key — it is a mutable PROPERTY set on every upsert, not part of
// identity. That exclusion is what makes supersede-by-run work: re-emitting the
// same finding in a later run MERGEs onto the SAME node (flipping status stale→open
// and refreshing as_of_run), exactly like the inventory last_seen_run pattern. Were
// as_of_run in the key, a re-emit in run N+1 would create a NEW node and orphan the
// old one as permanently stale.
func RecommendationKey(kind, targetResourceID string) string {
	h := sha1.New() // #nosec G401 -- content-addressing hash for the :Recommendation key, not a cryptographic use; collision resistance is not relied upon.
	h.Write([]byte(kind))
	h.Write([]byte("|"))
	h.Write([]byte(targetResourceID))
	return hex.EncodeToString(h.Sum(nil))
}

// Recommendation kind values name the finding type. Kind is part of the identity
// tuple, so each kind about a resource is its own node.
const (
	// KindOrphan flags a resource that no longer has a purpose and can be deleted: an
	// unattached disk, an unassociated public IP, an empty load balancer, or a stale or
	// Premium-tier snapshot.
	KindOrphan = "orphan"
	// KindUnderReserved flags steady-state usage that would be cheaper under a
	// reservation than on demand.
	KindUnderReserved = "under-reserved"
	// KindSavingsPlanContext is a TENANT-LEVEL savings-plan coverage datapoint in the
	// currency Azure reports — a single deduped node per (scope,
	// sku, term, currency), NOT a per-resource saving. It is excluded from every headline
	// and subtotal BY KIND, in any currency (ClassifyFinding), and never participates in
	// the per-resource mutual-exclusion resolver: Headline sets it aside BEFORE
	// ResolveMutualExclusion, so it is deliberately absent from kindRank. It exists so
	// the savings-plan signal survives as context beside the per-resource estimator
	// without the per-subscription fan-out that copied one number N times.
	KindSavingsPlanContext = "savings-plan-context"
	// KindUnderReservedResource flags a SINGLE resource with sustained on-demand spend
	// that a 1-Year reservation would cut. Unlike the aggregate KindUnderReserved
	// (synthetic subscription/family targets), this carries the REAL resource_id and a
	// saving derived from the resource's own on-demand spend via a no-FX USD ratio.
	KindUnderReservedResource = "under-reserved-resource"
	// KindReservationWaste flags purchased reservation capacity that is going unused.
	KindReservationWaste = "reservation-waste"
	// KindDiskRetier flags a Premium SSD v1 data disk whose cheapest covering target
	// (smaller v1 tier, v2, Standard SSD or Standard HDD) costs less than today.
	// It replaced the disk-rightsize and disk-v1-to-v2 kinds.
	KindDiskRetier = "disk-retier"
	// KindDiskCapacityRightsize flags a disk over-provisioned on CAPACITY (free space).
	// RESERVED — emitted only once the GuestMetrics port is wired; nothing produces it
	// yet (capacity is a guest-OS signal platform metrics cannot see).
	KindDiskCapacityRightsize = "disk-capacity-rightsize"
	// KindVMRightsize flags an over-provisioned VM. RESERVED — honest VM right-sizing
	// needs guest CPU + memory (platform CPU alone is insufficient); nothing produces
	// it yet.
	KindVMRightsize = "vm-rightsize"
)

// Recommendation status values drive the supersede-by-run lifecycle: a finding
// emitted in the current run is 'open'; one not re-emitted is swept to 'stale'
// (retained, never deleted) and flips back to 'open' if it reappears.
const (
	// StatusOpen marks a finding seen in the current run.
	StatusOpen = "open"
	// StatusStale marks a previously-open finding not re-emitted in the current run.
	StatusStale = "stale"
	// StatusEvaluatedEmpty marks a per-subscription under-reserved evaluated marker:
	// a zero-savings :Recommendation emitted for every in-scope subscription each run
	// so the serve `evaluated` flag reports true ("checked, nothing to reserve") for a
	// fully-reserved subscription that produced no real under-reserved finding —
	// distinguishing it from "detection never ran" (no marker). It is NOT a finding:
	// the serve List query filters it out so a zero-saving marker never appears as a result.
	StatusEvaluatedEmpty = "evaluated-empty"
)

// Recommendation source values record the provenance of a finding — which Azure
// signal or local derivation produced it.
const (
	// SourceReservationAPI marks a finding derived from the Azure reservation
	// recommendations/utilization API.
	SourceReservationAPI = "reservation-api"
	// SourceBenefitAPI marks a finding derived from the Azure benefit (savings plan)
	// utilization API.
	SourceBenefitAPI = "benefit-api"
	// SourceAdvisor marks a finding sourced from Azure Advisor.
	SourceAdvisor = "advisor"
	// SourceGraph marks a finding derived locally from the inventory graph (e.g. an
	// orphan detected by structure).
	SourceGraph = "graph"
	// SourceAzureMonitor marks a finding derived from Azure Monitor metrics.
	SourceAzureMonitor = "azure-monitor"
	// SourceRetailEstimate marks a per-resource reservation-savings finding estimated
	// locally from the public Azure Retail Prices API (the 1-Year reserved vs Linux/base
	// on-demand USD ratio) applied to the resource's real billed on-demand spend.
	SourceRetailEstimate = "retail-estimate"
)
