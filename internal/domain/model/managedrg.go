package model

import "strings"

// ManagedRGParent is the pair of dimensions a managed resource group inherits from
// the parent resource that declares it: the parent's classified
// Solution and Environment. Component is deliberately absent — component is never
// inherited (it stays tag → component_by_type[armType] → unassigned).
type ManagedRGParent struct {
	Solution    string
	Environment string
}

// DeclaredManagedRGID returns the lowercased FULL ARM id of the managed resource
// group this resource declares it owns, or "" when it declares none (the vast
// majority of types). It is type-AGNOSTIC — keyed purely on which property ARG
// populated, so a future provider using either property needs no code change:
//   - ManagedResourceGroupID (e.g. Databricks properties.managedResourceGroupId) is
//     already a full RG id → lowercased as-is.
//   - NodeResourceGroup (e.g. AKS properties.nodeResourceGroup) is a bare RG NAME in
//     the resource's own subscription → reconstructed into a full lowercased RG id.
//
// The reconstructed form matches the neo4j adapter's resourceGroupID convention
// (/subscriptions/<sub>/resourcegroups/<name>, lowercased) byte-for-byte so a managed
// RG's own resources resolve to the same id string when their RG id is built the same
// way (see ApplyManagedRGInheritance).
func (r Resource) DeclaredManagedRGID() string {
	if r.ManagedResourceGroupID != "" {
		return strings.ToLower(r.ManagedResourceGroupID)
	}
	if r.NodeResourceGroup != "" {
		return resourceGroupIDLower(r.SubscriptionID, r.NodeResourceGroup)
	}
	return ""
}

// resourceGroupIDLower reconstructs the lowercased ARM id of a resource group from a
// subscription id and RG name, lowercasing both parts. This is the canonical RG-id
// form ARG returns for RG containers and the neo4j adapter's resourceGroupID builds,
// so ids produced here match a resource's own RG id for map lookups.
func resourceGroupIDLower(subscriptionID, resourceGroup string) string {
	return "/subscriptions/" + strings.ToLower(subscriptionID) + "/resourcegroups/" + strings.ToLower(resourceGroup)
}

// BuildManagedRGInheritance maps each managed-RG id declared in the crawl to the
// classified Solution/Environment of the parent resource that declares it. Resources inside a managed RG cannot carry user tags, so they inherit
// these two dimensions from their parent; component is never inherited.
//
// The parent's OWN solution/environment tag values are read (by cm.SolutionTagKey /
// cm.EnvTagKey) and classified — a parent with no such tag contributes 'unknown',
// which ApplyManagedRGInheritance treats as no inheritance for that dimension.
func BuildManagedRGInheritance(resources []Resource, cm ComponentMap) map[string]ManagedRGParent {
	out := make(map[string]ManagedRGParent)
	for _, r := range resources {
		id := r.DeclaredManagedRGID()
		if id == "" {
			continue
		}
		sol, _ := tagString(r.Tags, cm.SolutionTagKey)
		env, _ := tagString(r.Tags, cm.EnvTagKey)
		out[id] = ManagedRGParent{
			Solution:    cm.ClassifySolution(sol),
			Environment: cm.ClassifyEnvironment(env),
		}
	}
	return out
}

// ApplyManagedRGInheritance overwrites a resource node's Solution/Environment from
// the parent of its managed RG when (and only when) the node's own value is still
// the fail-loud 'unknown' — the resource's OWN tag always wins; inheritance only
// fills a gap. Component is untouched. A nil map or a node whose RG is not a managed
// RG is a no-op.
//
// The node's RG id is rebuilt with resourceGroupIDLower so it matches the keys
// BuildManagedRGInheritance produced regardless of the node's field casing.
func ApplyManagedRGInheritance(row *ResourceNode, inh map[string]ManagedRGParent) {
	if len(inh) == 0 {
		return
	}
	if row.Solution != SolutionUnknown && row.Environment != EnvironmentUnknown {
		return
	}
	parent, ok := inh[resourceGroupIDLower(row.SubscriptionID, row.ResourceGroup)]
	if !ok {
		return
	}
	if row.Solution == SolutionUnknown {
		row.Solution = parent.Solution
	}
	if row.Environment == EnvironmentUnknown {
		row.Environment = parent.Environment
	}
}
