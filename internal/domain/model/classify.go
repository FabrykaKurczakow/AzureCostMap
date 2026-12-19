package model

import "strings"

// ClassifyResources sets Environment and Hierarchy on every ResourceNode
// (classification runs during inventory sync). Each node's own tags are found in the
// source-shaped resources by the node's lowercased ARM id (tag keys matched ignoring
// case, see tagStringFold) and resolved by Classification.ClassifyNode, with the node's ARM type as the by_type
// key and inh (built by BuildManagedRGInheritance) as the managed-RG parents. A nil
// inh disables inheritance.
//
// rows is mutated in place and returned for convenience.
func ClassifyResources(rows []ResourceNode, resources []Resource, c Classification, inh map[string]ManagedRGParent) []ResourceNode {
	tagsByID := make(map[string]map[string]any, len(resources))
	for _, r := range resources {
		tagsByID[strings.ToLower(r.IDRaw)] = r.Tags
	}
	for i := range rows {
		c.ClassifyNode(&rows[i], tagsByID[rows[i].ResourceID], rows[i].Type, inh)
	}
	return rows
}

// tagStringFold reads a tag value by key, ignoring case (Azure tag names are
// case-insensitive), coercing the decoded JSON value to a string. When several keys
// match, the exact-case key wins, else the lexically smallest one, so the choice never
// depends on map order. A missing key or non-string value reports ok=false. The
// classification (environment, hierarchy levels, managed-RG parents) reads tags with it.
func tagStringFold(tags map[string]any, key string) (string, bool) {
	if _, ok := tags[key]; ok {
		return tagString(tags, key)
	}
	match, found := "", false
	for k := range tags {
		if strings.EqualFold(k, key) && (!found || k < match) {
			match, found = k, true
		}
	}
	if !found {
		return "", false
	}
	return tagString(tags, match)
}

// tagString reads a tag value by exact key, coercing the decoded JSON value to a
// string. A missing key or non-string value reports ok=false.
func tagString(tags map[string]any, key string) (string, bool) {
	if tags == nil {
		return "", false
	}
	v, ok := tags[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}
