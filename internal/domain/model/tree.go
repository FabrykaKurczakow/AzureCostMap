package model

// Tree level constants name the fixed rollup tiers of the cost tree, root to leaf:
// tenant → environment → <hierarchy levels> → resource → category → meter. A
// hierarchy node's TreeNode.Level is its configured tag key (Classification.Keys), so a
// tag may not be one of these names.
const (
	LevelTenant      = "tenant"
	LevelEnvironment = "environment"
	LevelResource    = "resource"
	LevelCategory    = "category"
	LevelMeter       = "meter"
)

// FixedLevels returns the fixed tree level names, root to leaf.
func FixedLevels() []string {
	return []string{LevelTenant, LevelEnvironment, LevelResource, LevelCategory, LevelMeter}
}

// TreeTiers returns every tier of a tree with the given hierarchy keys, root to leaf:
// tenant, environment, keys…, resource, category, meter.
func TreeTiers(keys []string) []string {
	out := make([]string, 0, len(keys)+5)
	out = append(out, LevelTenant, LevelEnvironment)
	out = append(out, keys...)
	return append(out, LevelResource, LevelCategory, LevelMeter)
}

// Meter-node kinds (TreeNode.Kind on LevelMeter nodes).
const (
	// MeterKindMeter is an Azure meter as reported on the cost rows.
	MeterKindMeter = "meter"
	// MeterKindNoMeter is cost Azure reported with an empty meter name (e.g. a
	// savings-plan purchase); its name is MeterLabelNoMeter.
	MeterKindNoMeter = "no_meter"
	// MeterKindReservation is amortized reservation cost. It has no Azure meter; the
	// node is labelled from the reservation SKU and must not pose as a meter.
	MeterKindReservation = "reservation"
)

// MeterLabelNoMeter labels a meter node whose Azure meter name is empty.
const MeterLabelNoMeter = "(no meter reported)"

// Values of TreeNode.MeterDetail on the root.
const (
	MeterDetailSynced    = "synced"
	MeterDetailNotSynced = "not_synced"
)

// TenantName is the neutral root node name of the cost tree and the graph's tenant
// node. It is a fixed label, not the company name: ARM /tenants returns no
// displayName for the service principal.
const TenantName = "Tenant"

// EnvironmentUnknown is the fail-loud environment bucket for a resource whose
// environment tag is missing. It surfaces as a real node rather than being
// silently folded into another env.
const EnvironmentUnknown = "unknown"

// CostRollupRow is one aggregated row from the graph: a resource's amount for one cost
// category in a billing period, together with the keys the service needs to rebuild
// the tree. SubscriptionName is the :Subscription node's name (empty for the
// tenant-level m365 synthetic, which has no Subscription parent); it is the
// subscription identity only, not the env source. Hierarchy is the resource's stored
// hierarchy values, root to leaf (empty when none is stored); the tree service checks
// its length against the recorded hierarchy keys. Environment is the resource's stored
// environment (an env tag value or 'unknown'); the service uses it as the env tree tier.
// ResourceGroup is the resource's stored resource group (empty for RG-less /
// subscription-scoped resources and the m365 synthetic). Category is the coarse cost
// category (compute|storage|operations|network|other|reservation) — the tier under a
// resource; a resource with N categories produces N rows. The aggregation (sum over a
// resource's CostLines per category) happens in the query; this carries the result.
// SKU is display-only: the resource's ARM SKU name (VM size) when set, else the name
// from its stored SKU JSON, else "".
type CostRollupRow struct {
	SubscriptionName string
	SubscriptionID   string
	Hierarchy        []string
	Environment      string
	ResourceID       string
	ResourceName     string
	Type             string
	ResourceGroup    string
	SKU              string
	// Status is the resource's stored status ("live" | "archived"; "" if unset). With
	// Type and ResourceID it feeds ClassifyUntracked.
	Status   string
	Category string
	Amount   float64
	// Lines are the :CostLine nodes summed into Amount, carrying what the meter level of
	// the tree needs. They never change amount.
	Lines []RollupLine
}

// RollupLine is one :CostLine inside a CostRollupRow. Meters is nil when the stored
// line has no meter lists: always for an amortized line (no meter exists), and for an
// actual line synced before per-meter detail was stored.
type RollupLine struct {
	Metric string
	SKU    string
	Amount float64
	Meters []MeterAmount
}

// TreeNode is one node of the nested cost tree. Amount is the rolled-up total of the
// subtree (a leaf carries its own amount). PctOfParent is this node's share of its
// parent's amount (0 at the root, or when the parent total is 0). Type and ResourceGroup
// are meaningful only on resource nodes (the ARM type and the resource's resource
// group respectively); both are empty on aggregate nodes and on category nodes. A
// category node (Level=LevelCategory) carries its own amount and pct-of-parent (its share
// of the owning resource's amount); in a month with meter detail its children are meter
// nodes (Level=LevelMeter), the leaves, with Σ children = category amount. ID
// (the resource_id) and SKU are likewise set only on resource nodes; the resource tier
// is keyed by ID, so two resources with the same name stay two nodes.
//
// Kind is set only on meter nodes (MeterKind*). SubCategory is the Azure
// MeterSubCategory of a meter node of kind MeterKindMeter/MeterKindNoMeter; it is part
// of the node's identity, since Name carries it only when a meter name repeats within
// the category. Meter is the raw Azure meter name of a MeterKindMeter node (empty for
// the other kinds); (SubCategory, Meter, Kind) identifies a meter node across months,
// unlike Name. MeterDetail is set only on the root: MeterDetailNotSynced when the
// month's actual lines carry no meter lists (synced before per-meter detail was
// stored), so no category
// has meter children.
//
// Untracked (Untracked* class) and OriginalType (the ARM type parsed from the id,
// ParseARMID) are set only on resource nodes whose spend is not on a current resource;
// both are empty on live resources, synthetic owners and every other level.
type TreeNode struct {
	Name          string
	Level         string
	Amount        float64
	PctOfParent   float64
	Type          string
	ResourceGroup string
	ID            string
	SKU           string
	Kind          string
	SubCategory   string
	Meter         string
	MeterDetail   string
	Untracked     string
	OriginalType  string
	Children      []TreeNode
}

// GroupTotal is one group's flat amount total at one hierarchy level and its
// percentage of the grand total, used by the /api/groups view.
type GroupTotal struct {
	Name   string
	Amount float64
	Pct    float64
}
