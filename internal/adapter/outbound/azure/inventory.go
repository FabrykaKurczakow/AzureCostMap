package azure

import (
	"context"
	"fmt"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// The inventory KQL queries. All carry `order by id asc`
// so the $skipToken walk is deterministic — this ordering is load-bearing for
// paging correctness, not cosmetic.
const (
	resourcesQuery = `resources
| extend managedBy = properties.managedBy, diskState = properties.diskState, lastOwnershipUpdateTime = properties.lastOwnershipUpdateTime
| extend pipUnassociated = iff(type =~ 'microsoft.network/publicipaddresses' and isnull(properties.ipConfiguration) and isnull(properties.natGateway), true, false), pipSkuName = tostring(sku.name), lbBackendPoolCount = iff(type =~ 'microsoft.network/loadbalancers', coalesce(array_length(properties.backendAddressPools),0), 0), lbInboundRuleCount = iff(type =~ 'microsoft.network/loadbalancers', coalesce(array_length(properties.loadBalancingRules),0), 0), lbOutboundRuleCount = iff(type =~ 'microsoft.network/loadbalancers', coalesce(array_length(properties.outboundRules),0), 0), snapshotTimeCreated = tostring(properties.timeCreated), snapshotSkuTier = tostring(sku.tier), snapshotSourceDiskId = tostring(properties.creationData.sourceResourceId)
| extend diskSizeGB = toint(properties.diskSizeGB), diskIOPSReadWrite = tolong(properties.diskIOPSReadWrite), diskMBpsReadWrite = tolong(properties.diskMBpsReadWrite), diskTier = tostring(properties.tier), burstingEnabled = iff(type =~ 'microsoft.compute/disks', coalesce(tobool(properties.burstingEnabled), false), false), storageProfile = coalesce(properties.storageProfile, properties.virtualMachineProfile.storageProfile), armSkuName = tostring(properties.hardwareProfile.vmSize)
| extend nodeResourceGroup = tostring(properties.nodeResourceGroup), managedResourceGroupId = tostring(properties.managedResourceGroupId)
| extend networkProfile = iff(type =~ 'microsoft.compute/virtualmachines', properties.networkProfile, dynamic(null)), ipConfigurations = iff(type =~ 'microsoft.network/networkinterfaces', properties.ipConfigurations, dynamic(null)), privateLinkServiceConnections = iff(type =~ 'microsoft.network/privateendpoints', properties.privateLinkServiceConnections, dynamic(null)), networkInterfaceConfigurations = iff(type =~ 'microsoft.compute/virtualmachinescalesets', properties.virtualMachineProfile.networkProfile.networkInterfaceConfigurations, dynamic(null))
| project id, name, type, kind, location, resourceGroup, subscriptionId, sku, tags, managedBy, diskState, lastOwnershipUpdateTime, pipUnassociated, pipSkuName, lbBackendPoolCount, lbInboundRuleCount, lbOutboundRuleCount, snapshotTimeCreated, snapshotSkuTier, snapshotSourceDiskId, diskSizeGB, diskIOPSReadWrite, diskMBpsReadWrite, diskTier, burstingEnabled, storageProfile, armSkuName, nodeResourceGroup, managedResourceGroupId, networkProfile, ipConfigurations, privateLinkServiceConnections, networkInterfaceConfigurations
| order by id asc`

	// computeResourcesQuery reads VMSS instances from the computeresources table (their
	// disks are not in resources). Verified against the real ARG API; must equal
	// testdata/arg-relations/computeresources.kql.
	computeResourcesQuery = `computeresources
| where type =~ 'microsoft.compute/virtualmachinescalesets/virtualmachines'
| project id, subscriptionId, storageProfile = properties.storageProfile
| order by id asc`

	containersQuery = `resourcecontainers
| where type in ('microsoft.resources/subscriptions', 'microsoft.resources/subscriptions/resourcegroups')
| project id, name, type, subscriptionId, location, tags
| order by id asc`
)

// Container type discriminators as ARG returns them (lowercased).
const (
	containerTypeSubscription  = "microsoft.resources/subscriptions"
	containerTypeResourceGroup = "microsoft.resources/subscriptions/resourcegroups"
)

// FetchResources runs the resources query across the management group and decodes
// each row into a model.Resource.
func (c *ARGClient) FetchResources(ctx context.Context, mgmtGroup string) ([]model.Resource, error) {
	rows, err := c.QueryAllPages(ctx, mgmtGroup, resourcesQuery)
	if err != nil {
		return nil, fmt.Errorf("fetching resources: %w", err)
	}

	out := make([]model.Resource, 0, len(rows))
	for i, row := range rows {
		r := model.Resource{
			IDRaw:          asStr(row["id"]),
			Name:           asStr(row["name"]),
			Type:           asStr(row["type"]),
			Kind:           asStr(row["kind"]),
			Location:       asStr(row["location"]),
			ResourceGroup:  asStr(row["resourceGroup"]),
			SubscriptionID: asStr(row["subscriptionId"]),
			SKU:            asMap(row["sku"]),
			Tags:           asMap(row["tags"]),
			// Disk-only properties; "" for non-disk resources (the projected
			// columns are null and asStr coerces them to "").
			ManagedBy:               asStr(row["managedBy"]),
			DiskState:               asStr(row["diskState"]),
			LastOwnershipUpdateTime: asStr(row["lastOwnershipUpdateTime"]),
			// Public-IP / load-balancer / snapshot signals; false/""/0 for resources
			// of other types (the projected columns are null/false/zero and the asBool /
			// asStr coercers yield the zero value, and the int64 LB counts coerced via
			// asInt64 yield 0 for non-LB types).
			PublicIPUnassociated:          asBool(row["pipUnassociated"]),
			PublicIPSKUName:               asStr(row["pipSkuName"]),
			LoadBalancerBackendPoolCount:  asInt64(row["lbBackendPoolCount"]),
			LoadBalancerInboundRuleCount:  asInt64(row["lbInboundRuleCount"]),
			LoadBalancerOutboundRuleCount: asInt64(row["lbOutboundRuleCount"]),
			SnapshotTimeCreated:           asStr(row["snapshotTimeCreated"]),
			SnapshotSKUTier:               asStr(row["snapshotSkuTier"]),
			SnapshotSourceDiskID:          asStr(row["snapshotSourceDiskId"]),
			// Disk perf specs (microsoft.compute/disks); 0/"" for non-disk types.
			DiskSizeGB:        asInt64(row["diskSizeGB"]),
			DiskIOPSReadWrite: asInt64(row["diskIOPSReadWrite"]),
			DiskMBpsReadWrite: asInt64(row["diskMBpsReadWrite"]),
			DiskTier:          asStr(row["diskTier"]),
			BurstingEnabled:   asBool(row["burstingEnabled"]),
			// VM/VMSS storageProfile → disk attachments (microsoft.compute/
			// virtualMachines and microsoft.compute/virtualMachineScaleSets — the latter
			// via virtualMachineProfile.storageProfile, coalesced into the storageProfile
			// column in the query); nil for every other type.
			DataDisks: decodeDiskAttachments(asMap(row["storageProfile"])),
			// ARMSKUName is VM-ONLY (microsoft.compute/virtualMachines): the VM size /
			// armSkuName from properties.hardwareProfile.vmSize (e.g. Standard_D4s_v5),
			// the retail reservation lookup key. "" for every non-VM type (the projected
			// column is null and asStr coerces it to "").
			ARMSKUName: asStr(row["armSkuName"]),
			// Managed-RG declaration: the RG NAME an AKS cluster owns
			// (nodeResourceGroup) / the full RG id a Databricks workspace owns
			// (managedResourceGroupId). "" for every other type (projected column null,
			// asStr coerces to "").
			NodeResourceGroup:      asStr(row["nodeResourceGroup"]),
			ManagedResourceGroupID: asStr(row["managedResourceGroupId"]),
			// Relation targets; the query type-gates each column, so
			// every other type decodes a null column to nil.
			NICIDs:               decodeNICIDs(row["networkProfile"]),
			PublicIPIDs:          decodePublicIPIDs(row["ipConfigurations"]),
			LBPoolIDs:            decodeLBPoolIDs(row["ipConfigurations"], row["networkInterfaceConfigurations"]),
			PrivateLinkTargetIDs: decodePrivateLinkTargetIDs(row["privateLinkServiceConnections"]),
		}
		if r.IDRaw == "" {
			return nil, fmt.Errorf("resources row %d has no id field", i)
		}
		out = append(out, r)
	}
	return out, nil
}

// FetchVMSSInstances runs the computeresources query across the management group and
// decodes each VMSS instance with its storageProfile disks (OS disk at LUN -1). Any
// failure is returned: the caller treats it as fatal (no partial relation input).
func (c *ARGClient) FetchVMSSInstances(ctx context.Context, mgmtGroup string) ([]model.VMSSInstance, error) {
	rows, err := c.QueryAllPages(ctx, mgmtGroup, computeResourcesQuery)
	if err != nil {
		return nil, fmt.Errorf("fetching vmss instances: %w", err)
	}
	out := make([]model.VMSSInstance, 0, len(rows))
	for i, row := range rows {
		inst := model.VMSSInstance{
			IDRaw:          asStr(row["id"]),
			SubscriptionID: asStr(row["subscriptionId"]),
			Disks:          decodeDiskAttachments(asMap(row["storageProfile"])),
		}
		if inst.IDRaw == "" {
			return nil, fmt.Errorf("computeresources row %d has no id field", i)
		}
		out = append(out, inst)
	}
	return out, nil
}

// FetchContainers runs the resourcecontainers query and partitions rows into
// subscriptions and resource groups by their type discriminator.
func (c *ARGClient) FetchContainers(ctx context.Context, mgmtGroup string) (*model.Containers, error) {
	rows, err := c.QueryAllPages(ctx, mgmtGroup, containersQuery)
	if err != nil {
		return nil, fmt.Errorf("fetching containers: %w", err)
	}

	result := &model.Containers{}
	for i, row := range rows {
		id := asStr(row["id"])
		if id == "" {
			return nil, fmt.Errorf("containers row %d has no id field", i)
		}
		switch asStr(row["type"]) {
		case containerTypeSubscription:
			result.Subscriptions = append(result.Subscriptions, model.SubscriptionContainer{
				IDRaw:          id,
				Name:           asStr(row["name"]),
				SubscriptionID: asStr(row["subscriptionId"]),
			})
		case containerTypeResourceGroup:
			result.ResourceGroups = append(result.ResourceGroups, model.ResourceGroup{
				IDRaw:          id,
				Name:           asStr(row["name"]),
				SubscriptionID: asStr(row["subscriptionId"]),
				Location:       asStr(row["location"]),
				Tags:           asMap(row["tags"]),
			})
		default:
			// The query restricts to the two known types; an unexpected type is a
			// query/contract drift worth surfacing, not silently dropping.
			c.logger.Warn().
				Str("id", id).
				Str("type", asStr(row["type"])).
				Msg("resourcecontainers returned an unexpected container type; skipping")
		}
	}
	return result, nil
}

// decodeDiskAttachments extracts a VM's or VMSS's storageProfile into disk attachments:
// the OS disk (LUN -1) and each data disk's (lun, caching, managedDisk.id). It is shape-
// agnostic across VM and VMSS — a VMSS reaches here via virtualMachineProfile.storageProfile,
// coalesced into the storageProfile column in the query, and decodes through this same path.
// An entry whose managedDisk.id is absent is skipped (an ephemeral/unmanaged disk has no node
// to link; AKS node-pool VMSS carry an empty osDisk / null dataDisks and so yield 0 edges).
// Returns nil for a resource with no storageProfile.
func decodeDiskAttachments(sp map[string]any) []model.DiskAttachment {
	if len(sp) == 0 {
		return nil
	}
	var out []model.DiskAttachment
	if os := asMap(sp["osDisk"]); len(os) > 0 {
		if id := asStr(asMap(os["managedDisk"])["id"]); id != "" {
			out = append(out, model.DiskAttachment{LUN: OSDiskLUN, Caching: asStr(os["caching"]), DiskID: id})
		}
	}
	if dds, ok := sp["dataDisks"].([]any); ok {
		for _, e := range dds {
			dd := asMap(e)
			id := asStr(asMap(dd["managedDisk"])["id"])
			if id == "" {
				continue
			}
			out = append(out, model.DiskAttachment{
				LUN:     int(asInt64(dd["lun"])),
				Caching: asStr(dd["caching"]),
				DiskID:  id,
			})
		}
	}
	return out
}

// decodeNICIDs reads a VM networkProfile's networkInterfaces[].id; nil for a null column.
func decodeNICIDs(networkProfile any) []string {
	var out []string
	for _, nic := range asSlice(asMap(networkProfile)["networkInterfaces"]) {
		out = appendNonBlank(out, asStr(asMap(nic)["id"]))
	}
	return out
}

// decodePublicIPIDs reads a NIC's ipConfigurations[].properties.publicIPAddress.id.
func decodePublicIPIDs(ipConfigurations any) []string {
	var out []string
	for _, ipc := range asSlice(ipConfigurations) {
		out = appendNonBlank(out, asStr(asMap(asMap(asMap(ipc)["properties"])["publicIPAddress"])["id"]))
	}
	return out
}

// decodeLBPoolIDs reads LB backend-pool ids from a NIC's ipConfigurations and from a
// VMSS's networkInterfaceConfigurations[].properties.ipConfigurations; at most one of the
// two columns is non-null on a row (the query type-gates them).
func decodeLBPoolIDs(nicIPConfigurations, vmssNICConfigurations any) []string {
	out := poolIDs(nil, nicIPConfigurations)
	for _, nc := range asSlice(vmssNICConfigurations) {
		out = poolIDs(out, asMap(asMap(nc)["properties"])["ipConfigurations"])
	}
	return out
}

func poolIDs(out []string, ipConfigurations any) []string {
	for _, ipc := range asSlice(ipConfigurations) {
		for _, p := range asSlice(asMap(asMap(ipc)["properties"])["loadBalancerBackendAddressPools"]) {
			out = appendNonBlank(out, asStr(asMap(p)["id"]))
		}
	}
	return out
}

// decodePrivateLinkTargetIDs reads a private endpoint's
// privateLinkServiceConnections[].properties.privateLinkServiceId.
func decodePrivateLinkTargetIDs(conns any) []string {
	var out []string
	for _, c := range asSlice(conns) {
		out = appendNonBlank(out, asStr(asMap(asMap(c)["properties"])["privateLinkServiceId"]))
	}
	return out
}

func appendNonBlank(out []string, s string) []string {
	if s == "" {
		return out
	}
	return append(out, s)
}

// asSlice coerces a decoded JSON value to a slice, returning nil for nil or
// non-array values.
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// asStr coerces a decoded JSON value to a string, returning "" for nil or
// non-string values (ARG may omit a projected column entirely).
func asStr(v any) string {
	s, _ := v.(string)
	return s
}

// asBool coerces a decoded JSON value to a bool: a JSON boolean as is, a non-zero
// number as true (ARG returns the query's iff(..., true, false) columns as 1/0), and
// false for nil or anything else (a projected column may be absent).
func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return asInt64(v) != 0
}

// asInt64 coerces a decoded JSON value to an int64, returning 0 for nil or
// unrecognized values. ARG returns JSON numbers as float64, so the float64 case
// is the common path; int and int64 are accepted for robustness.
func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}

// asMap coerces a decoded JSON value to a map, returning nil for nil or
// non-object values.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
