// Package model holds azurecostmap's core domain types: the Azure inventory shapes,
// the normalized graph nodes, and the sync result/value objects. It has ZERO
// external imports (no neo4j, net/http, azidentity, or viper) — every type here
// is pure data that the application layer manipulates and the adapters map to
// and from their wire/persistence formats.
package model

import "strings"

// Resource is one row of the Azure Resource Graph resources firehose, with the
// ARM id preserved raw (IDRaw) and the projected fields decoded. SKU/Tags are
// the raw bags, serialized downstream to sku/tags_json with no projection. This
// is the source-shaped resource before key normalization (see ResourceNode).
type Resource struct {
	IDRaw          string
	Name           string
	Type           string
	Kind           string
	Location       string
	ResourceGroup  string
	SubscriptionID string
	SKU            map[string]any
	Tags           map[string]any

	// ManagedBy, DiskState, and LastOwnershipUpdateTime are DISK-ONLY fields
	// (Microsoft.Compute/disks): the ARM id of the VM a disk is attached to (empty
	// when unattached), the disk's lease state (e.g. Unattached, Attached,
	// ActiveSAS), and the RFC3339 timestamp of the last ownership change. They are
	// empty for every other resource type.
	ManagedBy               string
	DiskState               string
	LastOwnershipUpdateTime string

	// PublicIPUnassociated is true only for a public IP (microsoft.network/
	// publicipaddresses) that has no ipConfiguration AND no NAT gateway — false for
	// every other resource type. PublicIPSKUName is the IP's SKU name (Basic/
	// Standard); empty for every other resource type.
	PublicIPUnassociated bool
	PublicIPSKUName      string

	// LoadBalancerBackendPoolCount, LoadBalancerInboundRuleCount, and
	// LoadBalancerOutboundRuleCount are LOAD-BALANCER-ONLY counts (microsoft.network/
	// loadbalancers) of, respectively, the backend address POOLS, the inbound
	// load-balancing rules, and the outbound rules; 0 for every other resource type.
	// The backend POOL count is the number of pool objects, NOT their member
	// IP-configs (ARG cannot fold per-member counts without row fan-out).
	LoadBalancerBackendPoolCount  int64
	LoadBalancerInboundRuleCount  int64
	LoadBalancerOutboundRuleCount int64

	// SnapshotTimeCreated, SnapshotSKUTier, and SnapshotSourceDiskID are SNAPSHOT-ONLY
	// fields (microsoft.compute/snapshots): the RFC3339 creation timestamp, the SKU
	// tier (e.g. Premium / Standard), and the ARM id of the source disk the snapshot
	// was taken from. They are empty for every other resource type.
	SnapshotTimeCreated  string
	SnapshotSKUTier      string
	SnapshotSourceDiskID string

	// DiskSizeGB, DiskIOPSReadWrite, DiskMBpsReadWrite, DiskTier, and BurstingEnabled
	// are DISK-ONLY perf specs (microsoft.compute/disks), the right-sizing inputs:
	// provisioned capacity (GiB), provisioned IOPS / throughput (MBps),
	// the P-tier (e.g. "P30"), and whether disk bursting is enabled. Zero/"" for every
	// other resource type.
	DiskSizeGB        int64
	DiskIOPSReadWrite int64
	DiskMBpsReadWrite int64
	DiskTier          string
	BurstingEnabled   bool

	// DataDisks is VM/VMSS (microsoft.compute/virtualMachines and microsoft.compute/
	// virtualMachineScaleSets): the OS disk + each data disk attached, from the
	// storageProfile — the (lun, caching, disk id) the metric query and the right-sizing
	// caching exclusion need. For a VMSS this is sourced from the coalesced
	// virtualMachineProfile.storageProfile; an AKS node-pool VMSS has 0 data disks so it
	// yields no attachments. Empty for every other resource type. The OS disk is carried
	// with LUN -1.
	DataDisks []DiskAttachment

	// ARMSKUName is VM-ONLY (microsoft.compute/virtualMachines): the VM size /
	// armSkuName from properties.hardwareProfile.vmSize (e.g. Standard_D4s_v5), the
	// retail reservation lookup key. Empty for every other
	// resource type. Casing is significant — never lowercased.
	ARMSKUName string

	// NodeResourceGroup and ManagedResourceGroupID are the MANAGED-RG DECLARATION a
	// parent resource makes. Exactly one is populated for a provider
	// that owns a managed resource group; both are "" for the vast majority of types.
	//   - NodeResourceGroup is the bare RG NAME an AKS cluster
	//     (microsoft.containerservice/managedclusters) owns via
	//     properties.nodeResourceGroup, in the cluster's own subscription.
	//   - ManagedResourceGroupID is the FULL RG id a Databricks workspace
	//     (microsoft.databricks/workspaces) owns via properties.managedResourceGroupId.
	// Resources inside the declared RG inherit the parent's environment and every
	// hierarchy level with inherit_from_managed_rg (DeclaredManagedRGID /
	// BuildManagedRGInheritance).
	NodeResourceGroup      string
	ManagedResourceGroupID string

	// Relation targets, raw ARM ids as ARG returns them (mixed case; the
	// Collect* functions lowercase). Each is filled only for its owner type, nil
	// elsewhere:
	//   - NICIDs: a VM's networkProfile.networkInterfaces[].id.
	//   - PublicIPIDs: a NIC's ipConfigurations[].publicIPAddress.id.
	//   - LBPoolIDs: LB backend-pool ids from a NIC's ipConfigurations, or from a VMSS's
	//     virtualMachineProfile networkInterfaceConfigurations[].ipConfigurations.
	//   - PrivateLinkTargetIDs: a private endpoint's
	//     privateLinkServiceConnections[].privateLinkServiceId.
	NICIDs               []string
	PublicIPIDs          []string
	LBPoolIDs            []string
	PrivateLinkTargetIDs []string
}

// VMSSInstance is one row of the ARG computeresources table of type
// microsoft.compute/virtualmachinescalesets/virtualmachines: an instance id and its
// storageProfile disks (OS disk at LUN -1). Instances are not graph nodes; their disks
// are collapsed onto the owning VMSS by CollectVMSSDiskAttachments.
type VMSSInstance struct {
	IDRaw          string
	SubscriptionID string
	Disks          []DiskAttachment
}

// DiskAttachment is one managed disk attached to a VM, from the VM's storageProfile.
// LUN is the data-disk LUN (>= 0) or -1 for the OS disk; Caching is the host-caching
// mode (e.g. None/ReadOnly/ReadWrite); DiskID is the attached disk's ARM id.
type DiskAttachment struct {
	LUN     int
	Caching string
	DiskID  string
}

// DiskAttachmentEdge is a resolved VM→disk attachment ready to persist as an
// ATTACHES_DISK edge: the (lowercased) VM and disk resource-id keys plus the LUN and
// caching. CollectDiskAttachments produces these from the crawl's VM resources.
type DiskAttachmentEdge struct {
	VMResourceID   string
	DiskResourceID string
	LUN            int
	Caching        string
}

// CollectDiskAttachments flattens every VM resource's DataDisks into resolved
// VM→disk edges, lowercasing both the VM id and the attached disk id to match the
// :AzureResource node keys (NormalizeResources lowercases resource_id). An attachment
// with a blank disk id is skipped — the edge would dangle, and a fabricated edge is
// worse than an absent one (mirrors the metric HAS_METRIC MATCH-don't-fabricate rule).
func CollectDiskAttachments(resources []Resource) []DiskAttachmentEdge {
	var edges []DiskAttachmentEdge
	for _, r := range resources {
		for _, a := range r.DataDisks {
			if a.DiskID == "" {
				continue
			}
			edges = append(edges, DiskAttachmentEdge{
				VMResourceID:   strings.ToLower(r.IDRaw),
				DiskResourceID: strings.ToLower(a.DiskID),
				LUN:            a.LUN,
				Caching:        a.Caching,
			})
		}
	}
	return edges
}

// CountEdgelessManagedDisks counts managed-disk resources (microsoft.compute/disks)
// in the crawl that NO attachment edge references — the legitimately edgeless disks
// in v1 (AKS pvc-* PV disks and VMSS-node disks have no VM storageProfile entry, so
// they get no :ATTACHES_DISK edge). It is surfaced, not silently dropped. Both the edge disk ids and the resource ids are compared
// lowercased on both sides here, so the count is correct regardless of caller casing
// (CollectDiskAttachments already lowercases, but the helper does not depend on that).
func CountEdgelessManagedDisks(resources []Resource, edges []DiskAttachmentEdge) int {
	attached := make(map[string]struct{}, len(edges))
	for _, e := range edges {
		attached[strings.ToLower(e.DiskResourceID)] = struct{}{}
	}
	count := 0
	for _, r := range resources {
		if !strings.EqualFold(r.Type, "microsoft.compute/disks") {
			continue
		}
		if _, ok := attached[strings.ToLower(r.IDRaw)]; !ok {
			count++
		}
	}
	return count
}

// ResourceGroup is one resourcecontainers row of type
// microsoft.resources/subscriptions/resourcegroups, source-shaped before
// normalization.
type ResourceGroup struct {
	IDRaw          string
	Name           string
	SubscriptionID string
	Location       string
	Tags           map[string]any
}

// SubscriptionContainer is one resourcecontainers row of type
// microsoft.resources/subscriptions. It carries only what the graph needs; the
// authoritative state/displayName come from the subscription enumeration.
type SubscriptionContainer struct {
	IDRaw          string
	Name           string
	SubscriptionID string
}

// Containers groups the two container kinds parsed from one resourcecontainers
// crawl.
type Containers struct {
	Subscriptions  []SubscriptionContainer
	ResourceGroups []ResourceGroup
}

// Subscription is the slice of a subscription record the scope-coverage check
// needs — the result of enumerating the subscriptions the service principal can
// actually see.
type Subscription struct {
	SubscriptionID string
	DisplayName    string
	State          string
	IDRaw          string
}
