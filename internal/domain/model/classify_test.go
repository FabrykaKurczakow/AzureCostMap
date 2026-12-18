package model

import "testing"

// testClassifyMap is a ComponentMap covering the three tag keys plus one
// component_by_type override.
func testClassifyMap() ComponentMap {
	return ComponentMap{
		SolutionTagKey:  "solution",
		ComponentTagKey: "component",
		EnvTagKey:       "environment",
		ComponentByType: map[string]string{"microsoft.compute/disks": "storage"},
	}
}

func TestClassifyEnvironment(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()
	tests := []struct {
		name     string
		tagValue string
		want     string
	}{
		// Any non-empty value passes through verbatim — no closed-set validation.
		{"verbatim prod", "prod", "prod"},
		{"verbatim messy production", "production", "production"},
		{"verbatim arbitrary", "whatever", "whatever"},
		{"empty tag fails loud to unknown", "", EnvironmentUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cm.ClassifyEnvironment(tt.tagValue); got != tt.want {
				t.Errorf("ClassifyEnvironment(%q) = %q, want %q", tt.tagValue, got, tt.want)
			}
		})
	}
}

func TestClassifySolution(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()
	tests := []struct {
		name     string
		tagValue string
		want     string
	}{
		{"verbatim media", "media", "media"},
		{"verbatim arbitrary", "some-solution", "some-solution"},
		{"empty tag fails loud to unknown", "", SolutionUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cm.ClassifySolution(tt.tagValue); got != tt.want {
				t.Errorf("ClassifySolution(%q) = %q, want %q", tt.tagValue, got, tt.want)
			}
		})
	}
}

func TestClassifyComponent(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()
	tests := []struct {
		name    string
		tagVal  string
		armType string
		want    string
	}{
		// (1) component tag value wins verbatim over the type override.
		{"tag wins over type override", "cdn", "microsoft.compute/disks", "cdn"},
		{"tag verbatim arbitrary", "anything", "microsoft.unknown/x", "anything"},
		// (2) no tag → component_by_type override on the ARM type (case-insensitive).
		{"type override fires", "", "microsoft.compute/disks", "storage"},
		{"type override case-insensitive", "", "Microsoft.Compute/Disks", "storage"},
		// (3) no tag, type not in override → unassigned.
		{"catch-all unassigned", "", "microsoft.unknown/x", ComponentUnassigned},
		{"empty everything unassigned", "", "", ComponentUnassigned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cm.Classify(tt.tagVal, tt.armType); got != tt.want {
				t.Errorf("Classify(%q, %q) = %q, want %q", tt.tagVal, tt.armType, got, tt.want)
			}
		})
	}
}

// TestClassifyResources exercises the end-to-end per-resource assignment of all three
// independent dimensions from their own tags, including the component type-override
// fallback keyed on the ResourceNode's ARM Type.
func TestClassifyResources(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()
	rows := []ResourceNode{
		// a: all three tags present → all verbatim.
		{ResourceID: "/sub/a", Type: "microsoft.compute/virtualmachines"},
		// b: no component tag but a type in the override → component from type; no
		// solution/env tags → both unknown.
		{ResourceID: "/sub/b", Type: "microsoft.compute/disks"},
		// c: no tags, type not in override → component unassigned, solution/env unknown.
		{ResourceID: "/sub/c", Type: "microsoft.unknown/x"},
	}
	resources := []Resource{
		{IDRaw: "/sub/a", Tags: map[string]any{
			"solution": "media", "component": "cdn", "environment": "prod",
		}},
		{IDRaw: "/sub/b"},
		{IDRaw: "/sub/c"},
	}

	ClassifyResources(rows, resources, cm, nil)

	// a: verbatim across all three.
	if rows[0].Solution != "media" || rows[0].Component != "cdn" || rows[0].Environment != "prod" {
		t.Errorf("a: got solution=%q component=%q env=%q, want media/cdn/prod",
			rows[0].Solution, rows[0].Component, rows[0].Environment)
	}
	// b: component via type override; solution/env unknown.
	if rows[1].Component != "storage" {
		t.Errorf("b: Component = %q, want storage (type override)", rows[1].Component)
	}
	if rows[1].Solution != SolutionUnknown {
		t.Errorf("b: Solution = %q, want unknown", rows[1].Solution)
	}
	if rows[1].Environment != EnvironmentUnknown {
		t.Errorf("b: Environment = %q, want unknown", rows[1].Environment)
	}
	// c: component unassigned; solution/env unknown.
	if rows[2].Component != ComponentUnassigned {
		t.Errorf("c: Component = %q, want unassigned", rows[2].Component)
	}
	if rows[2].Solution != SolutionUnknown {
		t.Errorf("c: Solution = %q, want unknown", rows[2].Solution)
	}
	if rows[2].Environment != EnvironmentUnknown {
		t.Errorf("c: Environment = %q, want unknown", rows[2].Environment)
	}
}
