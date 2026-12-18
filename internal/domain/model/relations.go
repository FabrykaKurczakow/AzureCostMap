package model

import "strings"

const (
	armTypeManagedCluster = "microsoft.containerservice/managedclusters"

	lbPoolMarker       = "/backendaddresspools/"
	vmssInstanceMarker = "/virtualmachines/"
)

// ATTACHES_DISK source values: the edge's `source` property says which writer owns it,
// so each writer's supersede sweep deletes only its own edges.
const (
	DiskSourceVM           = "vm"
	DiskSourceVMSSInstance = "vmss-instance"
)

// EdgeWriteResult is one relation writer's accounting: Sent distinct edges, of which
// Written had both endpoints in the graph. The rest dangle and are counted, never created.
type EdgeWriteResult struct {
	Sent    int
	Written int
}

// Dangling is the number of sent edges with a missing endpoint.
func (r EdgeWriteResult) Dangling() int { return r.Sent - r.Written }

// RelationEdge is a resolved source → target relation between two resource-id keys,
// both lowercased to match the :AzureResource / :ResourceGroup node keys. It carries the
// property-less edge types (HAS_NIC, USES_PUBLIC_IP, PRIVATE_LINK_TO, HAS_NODE_POOL,
// MANAGES_RG); the edge type is fixed by the Collect* function that produced it.
type RelationEdge struct {
	SourceID string
	TargetID string
}

// LBPoolEdge is a resolved NIC/VMSS → load balancer membership (IN_LB_POOL): the
// lowercased source id, the LB id (the pool id truncated at /backendaddresspools/), and
// the pool name (last segment). The pool is part of the identity: a NIC in two pools of
// one LB yields two edges.
type LBPoolEdge struct {
	SourceID string
	LBID     string
	Pool     string
}

// CollectNICEdges returns the VM → NIC (HAS_NIC) and NIC → public IP (USES_PUBLIC_IP)
// edges of the crawl, ids lowercased. A blank target is skipped, never fabricated.
func CollectNICEdges(resources []Resource) (hasNIC, usesPublicIP []RelationEdge) {
	for _, r := range resources {
		hasNIC = appendRelations(hasNIC, r.IDRaw, r.NICIDs)
		usesPublicIP = appendRelations(usesPublicIP, r.IDRaw, r.PublicIPIDs)
	}
	return hasNIC, usesPublicIP
}

// CollectPrivateLinkEdges returns the private endpoint → target (PRIVATE_LINK_TO) edges
// of the crawl, ids lowercased; a blank target is skipped.
func CollectPrivateLinkEdges(resources []Resource) []RelationEdge {
	var out []RelationEdge
	for _, r := range resources {
		out = appendRelations(out, r.IDRaw, r.PrivateLinkTargetIDs)
	}
	return out
}

// CollectLBPoolEdges returns the NIC → LB and VMSS → LB (IN_LB_POOL) edges of the
// crawl. Each pool id is lowercased and truncated at /backendaddresspools/ to the LB id,
// with Pool = its last segment. A pool id that is blank or has no pool segment is
// skipped: an LB id is never guessed.
func CollectLBPoolEdges(resources []Resource) []LBPoolEdge {
	var out []LBPoolEdge
	for _, r := range resources {
		src := strings.ToLower(r.IDRaw)
		for _, raw := range r.LBPoolIDs {
			id := strings.ToLower(raw)
			i := strings.Index(id, lbPoolMarker)
			if i <= 0 {
				continue
			}
			pool := id[strings.LastIndex(id, "/")+1:]
			if pool == "" {
				continue
			}
			out = append(out, LBPoolEdge{SourceID: src, LBID: id[:i], Pool: pool})
		}
	}
	return out
}

// CollectNodePoolEdges returns the AKS cluster → VMSS (HAS_NODE_POOL) edges: a VMSS is
// a node pool of a cluster when it sits in the cluster's node resource group in the
// cluster's own subscription (a same-named RG in another subscription does not match).
// Only microsoft.containerservice/managedclusters declare node pools; a Databricks
// workspace's managed RG (DeclaredManagedRGID also fires for it) yields no edge.
func CollectNodePoolEdges(resources []Resource) []RelationEdge {
	vmssByRG := make(map[string][]string)
	for _, r := range resources {
		if strings.EqualFold(r.Type, armTypeVirtualMachineScaleSet) {
			rg := resourceGroupIDLower(r.SubscriptionID, r.ResourceGroup)
			vmssByRG[rg] = append(vmssByRG[rg], strings.ToLower(r.IDRaw))
		}
	}
	var out []RelationEdge
	for _, r := range resources {
		rg := clusterNodeRGID(r)
		if rg == "" {
			continue
		}
		for _, vmss := range vmssByRG[rg] {
			out = append(out, RelationEdge{SourceID: strings.ToLower(r.IDRaw), TargetID: vmss})
		}
	}
	return out
}

// CollectManagesRGEdges returns the AKS cluster → node resource group (MANAGES_RG)
// edges: target is the lowercased RG id in the cluster's subscription.
// Built for managed clusters only, never for a Databricks workspace.
func CollectManagesRGEdges(resources []Resource) []RelationEdge {
	var out []RelationEdge
	for _, r := range resources {
		if rg := clusterNodeRGID(r); rg != "" {
			out = append(out, RelationEdge{SourceID: strings.ToLower(r.IDRaw), TargetID: rg})
		}
	}
	return out
}

// CollectVMSSDiskAttachments collapses each VMSS instance's disks onto its VMSS (the
// instance id with /virtualmachines/<n> stripped), lowercased, keeping LUN and caching;
// the OS disk keeps LUN -1 as CollectDiskAttachments does. VMResourceID holds the VMSS
// id. A blank disk id, or an instance id without /virtualmachines/, is skipped.
func CollectVMSSDiskAttachments(instances []VMSSInstance) []DiskAttachmentEdge {
	var out []DiskAttachmentEdge
	for _, inst := range instances {
		id := strings.ToLower(inst.IDRaw)
		i := strings.LastIndex(id, vmssInstanceMarker)
		if i <= 0 {
			continue
		}
		vmss := id[:i]
		for _, d := range inst.Disks {
			if d.DiskID == "" {
				continue
			}
			out = append(out, DiskAttachmentEdge{
				VMResourceID:   vmss,
				DiskResourceID: strings.ToLower(d.DiskID),
				LUN:            d.LUN,
				Caching:        d.Caching,
			})
		}
	}
	return out
}

// clusterNodeRGID is the lowercased node-RG id an AKS cluster declares, or "" for any
// other type (the type gate keeps Databricks workspaces out).
func clusterNodeRGID(r Resource) string {
	if !strings.EqualFold(r.Type, armTypeManagedCluster) || r.NodeResourceGroup == "" {
		return ""
	}
	return r.DeclaredManagedRGID()
}

func appendRelations(out []RelationEdge, source string, targets []string) []RelationEdge {
	src := strings.ToLower(source)
	for _, t := range targets {
		if t == "" {
			continue
		}
		out = append(out, RelationEdge{SourceID: src, TargetID: strings.ToLower(t)})
	}
	return out
}
