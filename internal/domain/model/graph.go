package model

// TenantNode is the :Tenant root. TenantID is the lowercased tenant GUID.
type TenantNode struct {
	TenantID string
	Name     string
}

// SubscriptionNode is a :Subscription node plus its Tenant linkage. All keys are
// already lowercased.
type SubscriptionNode struct {
	SubscriptionID string
	Name           string
	State          string
	IDRaw          string
}

// ResourceGroupNode is a :ResourceGroup node. ID is the lowercased ARM id and
// the node key; ResourceGroup is the lowercased RG name used to attach
// resources.
type ResourceGroupNode struct {
	ID             string
	Name           string
	IDRaw          string
	SubscriptionID string
	ResourceGroup  string
	Location       string
}

// ResourceNode is an :AzureResource node. ResourceID is the lowercased ARM id
// (the key); ResourceGroup is the lowercased RG name (empty for RG-less,
// subscription-scoped resources). Solution, Component, and Environment are the three
// INDEPENDENT FinOps dimensions assigned during inventory sync,
// each read verbatim from its own tag: Solution is a solution tag value or 'unknown';
// Component is a component tag value, else the component_by_type override, else
// 'unassigned'; Environment is an environment tag value or 'unknown' (no fallback).
type ResourceNode struct {
	ResourceID     string
	IDRaw          string
	Name           string
	Type           string
	Kind           string
	Location       string
	SubscriptionID string
	ResourceGroup  string
	SKUJSON        string
	TagsJSON       string
	Solution       string
	Component      string
	Environment    string

	// ManagedBy, DiskState, and LastOwnershipUpdateTime are DISK-ONLY fields
	// (Microsoft.Compute/disks), carried from Resource as-is (never lowercased):
	// the ARM id of the attached VM (empty when unattached), the disk lease state
	// (e.g. Unattached, Attached, ActiveSAS), and the RFC3339 timestamp of the last
	// ownership change. They are empty for every other resource type.
	ManagedBy               string
	DiskState               string
	LastOwnershipUpdateTime string

	// PublicIPUnassociated and PublicIPSKUName are PUBLIC-IP-ONLY fields
	// (microsoft.network/publicipaddresses), carried from Resource as-is:
	// PublicIPUnassociated is true when the IP has no ipConfiguration AND no NAT
	// gateway, and PublicIPSKUName is the IP's SKU name (Basic/Standard). They are
	// false or empty for every other resource type.
	PublicIPUnassociated bool
	PublicIPSKUName      string

	// LoadBalancerBackendPoolCount, LoadBalancerInboundRuleCount, and
	// LoadBalancerOutboundRuleCount are LOAD-BALANCER-ONLY counts
	// (microsoft.network/loadbalancers), carried from Resource as-is: the number of,
	// respectively, backend address POOLS, inbound load-balancing rules, and outbound
	// rules. The backend POOL count is the number of pool objects, NOT their member
	// IP-configs. They are 0 for every other resource type.
	LoadBalancerBackendPoolCount  int64
	LoadBalancerInboundRuleCount  int64
	LoadBalancerOutboundRuleCount int64

	// SnapshotTimeCreated, SnapshotSKUTier, and SnapshotSourceDiskID are SNAPSHOT-ONLY
	// fields (microsoft.compute/snapshots), carried from Resource as-is: the RFC3339
	// creation timestamp, the SKU tier (e.g. Premium / Standard), and the ARM id of
	// the source disk the snapshot was taken from. They are empty for every other
	// resource type.
	SnapshotTimeCreated  string
	SnapshotSKUTier      string
	SnapshotSourceDiskID string

	// DiskSizeGB, DiskIOPSReadWrite, DiskMBpsReadWrite, DiskTier, and BurstingEnabled
	// are DISK-ONLY perf specs (microsoft.compute/disks), carried from Resource as-is —
	// the right-sizing inputs. Zero/"" for every other resource type.
	DiskSizeGB        int64
	DiskIOPSReadWrite int64
	DiskMBpsReadWrite int64
	DiskTier          string
	BurstingEnabled   bool

	// ARMSKUName is VM-ONLY (microsoft.compute/virtualMachines), carried from Resource
	// as-is (never lowercased — armSkuName casing is significant for the retail lookup):
	// the VM size / armSkuName from properties.hardwareProfile.vmSize (e.g.
	// Standard_D4s_v5), the reservation-savings retail key. Empty
	// for every other resource type.
	ARMSKUName string
}

// Collision records two distinct raw ARM ids that lowercase to the same key. It
// is surfaced as a warning by the application layer, never silently merged.
type Collision struct {
	Key      string
	FirstRaw string
	OtherRaw string
}
