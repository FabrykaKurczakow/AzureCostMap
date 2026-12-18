package model

import (
	"encoding/json"
	"sort"
	"strings"
)

// NormalizeResources lowercases the join keys on every Azure resource, preserves
// id_raw, serializes sku/tags to JSON, and detects lowercase-key collisions. The
// first raw id seen for a key wins the node; subsequent distinct raw ids on the
// same key are reported as collisions (and skipped, so they don't overwrite the
// winner). Identical raw ids appearing twice are deduped silently.
func NormalizeResources(resources []Resource) ([]ResourceNode, []Collision) {
	rows := make([]ResourceNode, 0, len(resources))
	seen := make(map[string]string, len(resources)) // key -> first raw id
	var collisions []Collision

	for _, r := range resources {
		key := strings.ToLower(r.IDRaw)
		if firstRaw, ok := seen[key]; ok {
			if firstRaw != r.IDRaw {
				collisions = append(collisions, Collision{
					Key:      key,
					FirstRaw: firstRaw,
					OtherRaw: r.IDRaw,
				})
			}
			// Same raw id duplicated, or a genuine collision: in both cases the
			// already-recorded row stands; we don't emit a second node.
			continue
		}
		seen[key] = r.IDRaw

		rows = append(rows, ResourceNode{
			ResourceID:     key,
			IDRaw:          r.IDRaw,
			Name:           r.Name,
			Type:           strings.ToLower(r.Type),
			Kind:           r.Kind,
			Location:       r.Location,
			SubscriptionID: strings.ToLower(r.SubscriptionID),
			ResourceGroup:  strings.ToLower(r.ResourceGroup),
			SKUJSON:        TagsJSON(r.SKU),
			TagsJSON:       TagsJSON(r.Tags),
			// Disk-only fields are carried AS-IS (not lowercased): ManagedBy is a
			// raw ARM id and DiskState/LastOwnershipUpdateTime are matched
			// case-insensitively downstream.
			ManagedBy:               r.ManagedBy,
			DiskState:               r.DiskState,
			LastOwnershipUpdateTime: r.LastOwnershipUpdateTime,
			// Public-IP / LB / snapshot signals carried AS-IS (booleans and raw ARM
			// ids/timestamps are never lowercased; matched case-insensitively
			// downstream).
			PublicIPUnassociated:          r.PublicIPUnassociated,
			PublicIPSKUName:               r.PublicIPSKUName,
			LoadBalancerBackendPoolCount:  r.LoadBalancerBackendPoolCount,
			LoadBalancerInboundRuleCount:  r.LoadBalancerInboundRuleCount,
			LoadBalancerOutboundRuleCount: r.LoadBalancerOutboundRuleCount,
			SnapshotTimeCreated:           r.SnapshotTimeCreated,
			SnapshotSKUTier:               r.SnapshotSKUTier,
			SnapshotSourceDiskID:          r.SnapshotSourceDiskID,
			// Disk-only perf specs carried as-is (DiskTier matched case-insensitively
			// downstream; the numerics are 0 for non-disk resources).
			DiskSizeGB:        r.DiskSizeGB,
			DiskIOPSReadWrite: r.DiskIOPSReadWrite,
			DiskMBpsReadWrite: r.DiskMBpsReadWrite,
			DiskTier:          r.DiskTier,
			BurstingEnabled:   r.BurstingEnabled,
			// VM armSkuName carried AS-IS (never lowercased — casing is significant for
			// the retail reservation lookup; empty for non-VM resources).
			ARMSKUName: r.ARMSKUName,
		})
	}
	return rows, collisions
}

// NormalizeResourceGroups lowercases the RG keys and detects collisions, with the
// same first-wins semantics as resources.
func NormalizeResourceGroups(groups []ResourceGroup) ([]ResourceGroupNode, []Collision) {
	rows := make([]ResourceGroupNode, 0, len(groups))
	seen := make(map[string]string, len(groups))
	var collisions []Collision

	for _, g := range groups {
		key := strings.ToLower(g.IDRaw)
		if firstRaw, ok := seen[key]; ok {
			if firstRaw != g.IDRaw {
				collisions = append(collisions, Collision{Key: key, FirstRaw: firstRaw, OtherRaw: g.IDRaw})
			}
			continue
		}
		seen[key] = g.IDRaw

		rows = append(rows, ResourceGroupNode{
			ID:             key,
			Name:           g.Name,
			IDRaw:          g.IDRaw,
			SubscriptionID: strings.ToLower(g.SubscriptionID),
			ResourceGroup:  strings.ToLower(g.Name),
			Location:       g.Location,
		})
	}
	return rows, collisions
}

// UniqueLowerSubscriptionIDs returns the sorted, de-duplicated set of lowercased
// subscription ids present across the supplied resource and RG rows — the set of
// subscriptions actually populated by a crawl, used to scope archive-stale.
func UniqueLowerSubscriptionIDs(resources []ResourceNode, groups []ResourceGroupNode) []string {
	set := make(map[string]struct{})
	for _, r := range resources {
		if r.SubscriptionID != "" {
			set[r.SubscriptionID] = struct{}{}
		}
	}
	for _, g := range groups {
		if g.SubscriptionID != "" {
			set[g.SubscriptionID] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// TagsJSON serializes a raw tag/sku bag to a compact JSON string for storage as
// tags_json / sku. A nil/empty bag serializes to "{}". Marshal of a map of
// JSON-decoded values cannot fail, so the error path returns "{}".
func TagsJSON(tags map[string]any) string {
	if len(tags) == 0 {
		return "{}"
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return "{}"
	}
	return string(b)
}
