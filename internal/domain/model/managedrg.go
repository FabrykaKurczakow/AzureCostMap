package model

import "strings"

// ManagedRGParent is what a resource inside a managed resource group can inherit from
// the parent resource that declares the RG: the parent's environment and, per
// hierarchy level, the parent's OWN tag value for that level ('unknown' when the
// parent has no such tag, which means no inheritance). Hierarchy has one entry per
// configured level; a level inherits only when its InheritFromManagedRG is set.
type ManagedRGParent struct {
	Environment string
	Hierarchy   []string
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
// way (see Classification.ClassifyNode).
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

// BuildManagedRGInheritance maps each managed-RG id declared in the crawl to what a
// resource inside it can inherit from the parent that declares it. Resources inside a
// managed RG cannot carry user tags.
//
// Only the parent's OWN tag values are read (c.EnvTagKey and each level's tag), never
// its fallbacks: a parent with no tag for a level contributes 'unknown', which
// Classification.ClassifyNode treats as no inheritance for that level. The node's RG
// id is rebuilt with resourceGroupIDLower at lookup, so it matches these keys
// regardless of field casing.
func BuildManagedRGInheritance(resources []Resource, c Classification) map[string]ManagedRGParent {
	out := make(map[string]ManagedRGParent)
	for _, r := range resources {
		id := r.DeclaredManagedRGID()
		if id == "" {
			continue
		}
		env, _ := tagStringFold(r.Tags, c.EnvTagKey)
		parent := ManagedRGParent{Environment: c.ClassifyEnvironment(env)}
		if len(c.Levels) > 0 {
			parent.Hierarchy = make([]string, len(c.Levels))
			for i, l := range c.Levels {
				parent.Hierarchy[i] = GroupUnknown
				if v, _ := tagStringFold(r.Tags, l.Tag); v != "" {
					parent.Hierarchy[i] = v
				}
			}
		}
		out[id] = parent
	}
	return out
}
