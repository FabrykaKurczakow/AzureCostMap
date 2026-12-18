package model

import "strings"

// ClassifyResources sets the Solution, Component, and Environment fields on every
// ResourceNode (classification runs during inventory sync). The
// three INDEPENDENT tag values are read from the source-shaped resources by the
// node's lowercased ARM id (tag keys matched exactly: cm.SolutionTagKey /
// cm.ComponentTagKey / cm.EnvTagKey), then resolved verbatim by ComponentMap:
//   - Solution: tag value → 'unknown' (no fallback).
//   - Component: tag value → component_by_type override (keyed on the ARM type) →
//     'unassigned'.
//   - Environment: tag value → 'unknown' (no fallback).
//
// After the own-tag pass, managed-RG inheritance fills any node
// whose Solution/Environment is still 'unknown' from the parent of its managed
// resource group (inh, built by BuildManagedRGInheritance): a resource in an
// AKS/Databricks-managed RG cannot carry user tags, so it inherits those two
// dimensions from the parent that declares the RG. The own tag always wins;
// component is never inherited. A nil inh disables inheritance.
//
// rows is mutated in place and returned for convenience.
func ClassifyResources(rows []ResourceNode, resources []Resource, cm ComponentMap, inh map[string]ManagedRGParent) []ResourceNode {
	solByID := make(map[string]string, len(resources))
	compByID := make(map[string]string, len(resources))
	envByID := make(map[string]string, len(resources))
	for _, r := range resources {
		if v, ok := tagString(r.Tags, cm.SolutionTagKey); ok {
			solByID[strings.ToLower(r.IDRaw)] = v
		}
		if v, ok := tagString(r.Tags, cm.ComponentTagKey); ok {
			compByID[strings.ToLower(r.IDRaw)] = v
		}
		if v, ok := tagString(r.Tags, cm.EnvTagKey); ok {
			envByID[strings.ToLower(r.IDRaw)] = v
		}
	}
	for i := range rows {
		rows[i].Solution = cm.ClassifySolution(solByID[rows[i].ResourceID])
		rows[i].Component = cm.Classify(compByID[rows[i].ResourceID], rows[i].Type)
		rows[i].Environment = cm.ClassifyEnvironment(envByID[rows[i].ResourceID])
		ApplyManagedRGInheritance(&rows[i], inh)
	}
	return rows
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
