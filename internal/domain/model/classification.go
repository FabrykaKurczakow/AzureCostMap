package model

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// GroupUnknown is the fail-loud value of a hierarchy level (and of environment, see
// EnvironmentUnknown) when a resource has no tag for it and no fallback applies. It
// surfaces as a real tree node rather than being folded into another group.
const GroupUnknown = "unknown"

// GroupShared is the value cost-conservation synthetic owners (reservations,
// unattributed, m365, reservation-waste, reservation-unmatched) carry on every
// hierarchy level above the deepest one. They are accounting buckets, not tagged
// resources, so they group under 'shared' and stay out of the real 'unknown' groups.
const GroupShared = "shared"

// HierarchyLevel is one configured tag level between environment and resource.
// Tag is the tag key; a resource's tag matches it ignoring case. ByType (lowercased ARM type → value) and
// InheritFromManagedRG are the level's optional fallbacks for a resource with no tag
// of its own; both are off by default.
type HierarchyLevel struct {
	Tag                  string
	ByType               map[string]string
	InheritFromManagedRG bool
}

// Classification is the classification config loaded from component-map.yaml. Tags
// are the source of truth; the config only names the tag keys and their fallbacks.
// EnvTagKey names the environment tag (level 1 of the tree, fixed). Levels is the
// ordered list, root to leaf, of the tag levels between environment and resource; an
// empty list gives environment → resource.
type Classification struct {
	EnvTagKey string
	Levels    []HierarchyLevel
}

// Keys returns the level tags in order, root to leaf; never nil.
func (c Classification) Keys() []string {
	keys := make([]string, 0, len(c.Levels))
	for _, l := range c.Levels {
		keys = append(keys, l.Tag)
	}
	return keys
}

// Signature returns what a graph built with this config records: the environment tag
// key and the ordered level keys.
func (c Classification) Signature() HierarchySignature {
	return HierarchySignature{EnvTagKey: c.EnvTagKey, Keys: c.Keys()}
}

// HierarchySignature is the hierarchy a graph was built with: the environment tag key
// and the level keys, root to leaf. Keys is never nil once recorded (empty for 0
// levels). Two signatures are the same only when both match exactly (case included:
// the keys name the tree levels and the export columns).
type HierarchySignature struct {
	EnvTagKey string
	Keys      []string
}

// Equal reports whether s and o record the same env tag key and the same keys in the
// same order.
func (s HierarchySignature) Equal(o HierarchySignature) bool {
	return s.EnvTagKey == o.EnvTagKey && slices.Equal(s.Keys, o.Keys)
}

// HierarchyState is what the sync's hierarchy guard reads before writing: the recorded
// signature (Found false when none is recorded) and whether the graph already holds
// any resource.
type HierarchyState struct {
	Recorded     HierarchySignature
	Found        bool
	HasResources bool
}

// Validate checks the config: env_tag_key is set and every level has a tag that is
// unique (case-insensitive: Azure tag names are case-insensitive), is not the
// environment tag, is not a fixed tree level name (the UI and MCP branch on those), and
// whose export column (FOCUSLevelColumn) collides with no other column. Neither
// env_tag_key nor a tag may have leading or trailing whitespace (it would never match a
// tag), and no by_type value may be empty or whitespace-only (a nameless group). An
// error names the offending level by index and tag.
func (c Classification) Validate() error {
	if strings.TrimSpace(c.EnvTagKey) == "" {
		return errors.New("env_tag_key is required")
	}
	if c.EnvTagKey != strings.TrimSpace(c.EnvTagKey) {
		return fmt.Errorf("env_tag_key %q has leading or trailing whitespace", c.EnvTagKey)
	}
	fixed := FixedLevels()
	columns := focusFixedColumns()
	seen := make(map[string]int, len(c.Levels))
	for i, l := range c.Levels {
		lower := strings.ToLower(l.Tag)
		switch {
		case strings.TrimSpace(l.Tag) == "":
			return fmt.Errorf("hierarchy[%d]: tag is empty", i)
		case l.Tag != strings.TrimSpace(l.Tag):
			return fmt.Errorf("hierarchy[%d] (tag %q): tag has leading or trailing whitespace", i, l.Tag)
		case strings.EqualFold(l.Tag, c.EnvTagKey):
			return fmt.Errorf("hierarchy[%d] (tag %q): equals env_tag_key %q", i, l.Tag, c.EnvTagKey)
		case slices.Contains(fixed, lower):
			return fmt.Errorf("hierarchy[%d] (tag %q): %q is a fixed tree level name (%s)", i, l.Tag, lower, strings.Join(fixed, ", "))
		}
		if j, dup := seen[lower]; dup {
			return fmt.Errorf("hierarchy[%d] (tag %q): duplicates hierarchy[%d] %q (tag names are case-insensitive)", i, l.Tag, j, c.Levels[j].Tag)
		}
		seen[lower] = i
		for _, armType := range slices.Sorted(maps.Keys(l.ByType)) {
			if strings.TrimSpace(l.ByType[armType]) == "" {
				return fmt.Errorf("hierarchy[%d] (tag %q): by_type value for %q is empty", i, l.Tag, armType)
			}
		}
		col := FOCUSLevelColumn(l.Tag)
		for _, existing := range columns {
			if strings.EqualFold(existing, col) {
				return fmt.Errorf("hierarchy[%d] (tag %q): export column %s collides with column %s", i, l.Tag, col, existing)
			}
		}
		columns = append(columns, col)
	}
	return nil
}

// ClassifyEnvironment resolves a resource's environment: the environment tag value
// verbatim when present, else 'unknown' (fail-loud). There is no structural fallback;
// managed-RG inheritance is applied by ClassifyNode.
func (c Classification) ClassifyEnvironment(tagValue string) string {
	if tagValue != "" {
		return tagValue
	}
	return EnvironmentUnknown
}

// ClassifyNode sets row.Environment and row.Hierarchy. tags are the resource's own
// tags (nil for a cost-only stub, which has none to read); armType keys the by_type
// fallback (for a stub, the type parsed from its id, not its stored type). parent is
// looked up in inh by the row's resource group, so a resource inside an AKS/Databricks
// managed RG can inherit from the resource that declares the RG.
//
// Environment: own tag → the parent's environment → 'unknown'.
// Each level, in order: own tag → the parent's value when the level has
// InheritFromManagedRG and the parent's value is not 'unknown' → ByType[lower(armType)]
// → 'unknown'. Inheritance comes before by_type because belonging to a managed RG is
// better evidence of ownership than the resource type. An empty tag value counts as no
// tag.
func (c Classification) ClassifyNode(row *ResourceNode, tags map[string]any, armType string, inh map[string]ManagedRGParent) {
	parent, hasParent := inh[resourceGroupIDLower(row.SubscriptionID, row.ResourceGroup)]

	env, _ := tagStringFold(tags, c.EnvTagKey)
	row.Environment = c.ClassifyEnvironment(env)
	if row.Environment == EnvironmentUnknown && hasParent {
		row.Environment = parent.Environment
	}

	if len(c.Levels) == 0 {
		row.Hierarchy = nil
		return
	}
	lowerType := strings.ToLower(armType)
	out := make([]string, len(c.Levels))
	for i, l := range c.Levels {
		if v, _ := tagStringFold(tags, l.Tag); v != "" {
			out[i] = v
			continue
		}
		if l.InheritFromManagedRG && hasParent && i < len(parent.Hierarchy) && parent.Hierarchy[i] != GroupUnknown {
			out[i] = parent.Hierarchy[i]
			continue
		}
		if v, ok := l.ByType[lowerType]; ok {
			out[i] = v
			continue
		}
		out[i] = GroupUnknown
	}
	row.Hierarchy = out
}

// SyntheticHierarchy is the hierarchy of a cost-conservation synthetic owner in a
// tree of depth levels: nil for 0 levels; [bucket] for 1 level (the bucket wins the
// single slot, so synthetics stay distinguishable); otherwise 'shared' on every level
// above the deepest and bucket on the deepest.
func SyntheticHierarchy(depth int, bucket string) []string {
	if depth <= 0 {
		return nil
	}
	out := make([]string, depth)
	for i := range depth - 1 {
		out[i] = GroupShared
	}
	out[depth-1] = bucket
	return out
}
