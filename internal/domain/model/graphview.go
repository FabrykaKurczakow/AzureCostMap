package model

import "time"

// Graph node kinds served by /api/graph. A node id is "<kind>:<key>", where key is the
// node's lowercased graph key: tenant_id, subscription_id, the RG's ARM id, or the
// resource_id. The kind list is the whitelist: nothing else ever reaches Cypher.
const (
	GraphKindTenant        = "tenant"
	GraphKindSubscription  = "subscription"
	GraphKindResourceGroup = "resource-group"
	GraphKindResource      = "resource"
)

// Graph edge types served by /api/graph.
const (
	GraphEdgeContains      = "contains"
	GraphEdgeAttachesDisk  = "attaches_disk"
	GraphEdgeHasNIC        = "has_nic"
	GraphEdgeUsesPublicIP  = "uses_public_ip"
	GraphEdgeInLBPool      = "in_lb_pool"
	GraphEdgeHasNodePool   = "has_node_pool"
	GraphEdgePrivateLinkTo = "private_link_to"
	GraphEdgeManagesRG     = "manages_rg"
)

// ARM types of the compute roots of cost with attachments (top-level compute only).
const (
	ARMTypeVirtualMachine = armTypeVirtualMachine
	ARMTypeScaleSet       = armTypeVirtualMachineScaleSet
	ARMTypeManagedCluster = armTypeManagedCluster
)

// AttachmentNode is one resource the attachment computation may touch: a root
// candidate, a relation-edge endpoint or a member of a managed RG, with its graph
// type and month amount.
type AttachmentNode struct {
	ID     string
	Type   string
	Amount float64
}

// AttachmentLink is one directed relation edge. Source and Target are resource_ids,
// except for manages_rg (Target is the RG id) and contains (Source is the RG id; only
// in Attachments.Edges, never read from the store). Pool is set on in_lb_pool, LUN
// and Caching on attaches_disk. UpdatedAt is the edge's write time (zero on contains,
// and on a relation edge stored without one).
type AttachmentLink struct {
	Source    string
	Target    string
	Type      string
	Pool      string
	LUN       int
	Caching   string
	UpdatedAt time.Time
}

// ManagedRG is one MANAGES_RG edge: the cluster, the resource group it targets, the
// resources that RG CONTAINS and the edge's write time.
type ManagedRG struct {
	ClusterID string
	RGID      string
	Members   []string
	UpdatedAt time.Time
}

// AttachmentInput is the raw estate-wide material of cost with attachments for one
// month, plus the adapter's independent aggregates from their own queries: the
// exclusive total per root (K1; a root absent from the map has total 0) and the
// estate-wide Σ amount over the union of all reach sets (K2).
type AttachmentInput struct {
	Nodes       []AttachmentNode
	Links       []AttachmentLink
	ManagedRGs  []ManagedRG
	Exclusive   map[string]float64
	UnionAmount float64
}

// ReachNode is one node of a root's reach: its month amount, its by_type bucket and the
// number of distinct roots whose reach contains it.
type ReachNode struct {
	ID       string
	Amount   float64
	Type     string
	SharedBy int
}

// Attachments is a root's cost with attachments for one month. ByType sums the
// exclusive reach (SharedBy = 1) per bucket, so WithAttachments - Own = Σ ByType;
// Shared lists the reach nodes with SharedBy ≥ 2, never summed. Reach is the whole
// reach, ordered by id. Edges are the relation edges on the reach paths plus, for a
// cluster, the RG → member contains edges of its MANAGES_RG reach. AsOf is the oldest
// UpdatedAt among the relation edges (contains never counts); nil when there is none,
// or when one of them has no UpdatedAt.
type Attachments struct {
	RootID                string
	OwnAmount             float64
	WithAttachmentsAmount float64
	ByType                map[string]float64
	Shared                []ReachNode
	Reach                 []ReachNode
	Edges                 []AttachmentLink
	AsOf                  *time.Time
}

// GraphRef names one containment-graph node by kind and key.
type GraphRef struct {
	Kind string
	Key  string
}

// ID is the wire id "<kind>:<key>", accepted verbatim back as node=.
func (r GraphRef) ID() string { return r.Kind + ":" + r.Key }

// GraphMeta is a node's display metadata. Containers carry only status/location (a
// subscription carries neither); resources carry all four. WithAttachments and
// AttachmentsAsOf are set only on a root (AsOf stays nil for a root with no relation
// edge, or with one lacking a write time); both are display-only and never part of any
// sum. Untracked is the resource's ClassifyUntracked class ("" on live resources,
// synthetic owners and containers).
type GraphMeta struct {
	Type                  string
	SKU                   string
	Status                string
	Location              string
	Untracked             string
	WithAttachmentsAmount *float64
	AttachmentsAsOf       *time.Time
}

// GraphNode is one node of a containment neighbourhood. ChildCount is, for a
// container, the number of children passing the resource filter (non-zero month amount, or
// live inventory) and, for a resource, its
// number of ATTACHES_DISK neighbours. A Stub node is shown for context only: its amount is
// never part of any sum. SharedBy is the estate-wide number of roots whose reach
// contains the node (0 when none), the same from any focus.
type GraphNode struct {
	ID         string
	Kind       string
	Name       string
	Amount     float64
	ParentID   string
	ParentName string
	ChildCount int
	Stub       bool
	SharedBy   int
	Meta       GraphMeta
}

// GraphEdge is a directed edge. LUN and Caching are set only on attaches_disk edges
// (LUN -1 is the OS disk), Pool only on in_lb_pool.
type GraphEdge struct {
	Source  string
	Target  string
	Type    string
	LUN     int
	Caching string
	Pool    string
}

// GraphRest is the remainder cut from a container focus's children: how many and
// their summed amount.
type GraphRest struct {
	Count  int
	Amount float64
}

// Graph is one containment neighbourhood for a month. Ancestors are ids from the root
// to the focus's parent. Rest is nil when nothing was cut and always nil for a
// resource focus. Attachments is set only for a resource focus on a root;
// AttachmentsRest is then the part of its reach cut from the listed nodes (nil when
// nothing was cut).
type Graph struct {
	Month           string
	Focus           GraphNode
	Ancestors       []string
	Nodes           []GraphNode
	Edges           []GraphEdge
	Rest            *GraphRest
	Attachments     *Attachments
	AttachmentsRest *GraphRest
}

// GraphFocusRow is the adapter's lookup of the focus node. Node.amount and
// Node.ChildCount are filled only for a resource focus (its own month amount and its
// ATTACHES_DISK neighbour count); the service computes them for containers.
// Ancestors run root → parent, each with ID, Kind and Name only.
type GraphFocusRow struct {
	Node      GraphNode
	Ancestors []GraphNode
}

// GraphResourceRow is one resource under a container focus, with the containers it
// sits in (empty when the resource is attached higher up: RG-less resources have no
// RG, the tenant-level synthetic has neither). DiskCount is its ATTACHES_DISK
// neighbour count.
type GraphResourceRow struct {
	ResourceID string
	Name       string
	Amount     float64
	DiskCount  int
	Meta       GraphMeta

	SubscriptionID        string
	SubscriptionName      string
	ResourceGroupID       string
	ResourceGroupName     string
	ResourceGroupStatus   string
	ResourceGroupLocation string
}

// GraphDiskLink is one ATTACHES_DISK edge seen from a queried resource: the edge
// (SourceID → TargetID, VM → disk, as resource_ids) and the neighbour at its other
// end, with the neighbour's month amount, disk count and direct parent.
type GraphDiskLink struct {
	SourceID  string
	TargetID  string
	LUN       int
	Caching   string
	Neighbour GraphNode
}
