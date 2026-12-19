package model

import (
	"slices"
	"testing"
)

// testClassification is the default hierarchy (solution with managed-RG inheritance,
// component with one by_type entry) under environment.
func testClassification() Classification {
	return Classification{
		EnvTagKey: "environment",
		Levels: []HierarchyLevel{
			{Tag: "solution", InheritFromManagedRG: true},
			{Tag: "component", ByType: map[string]string{"microsoft.compute/disks": "storage"}},
		},
	}
}

func TestClassifyEnvironment(t *testing.T) {
	t.Parallel()

	c := testClassification()
	tests := []struct {
		name     string
		tagValue string
		want     string
	}{
		// Any non-empty value passes through verbatim — no closed-set validation.
		{"verbatim prod", "prod", "prod"},
		{"verbatim messy production", "production", "production"},
		{"empty tag fails loud to unknown", "", EnvironmentUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.ClassifyEnvironment(tt.tagValue); got != tt.want {
				t.Errorf("ClassifyEnvironment(%q) = %q, want %q", tt.tagValue, got, tt.want)
			}
		})
	}
}

// TestClassifyNode_Levels covers each level's resolution without a managed-RG parent:
// own tag verbatim, else by_type on the lowercased ARM type, else unknown. An empty tag
// value counts as no tag.
func TestClassifyNode_Levels(t *testing.T) {
	t.Parallel()

	c := testClassification()
	tests := []struct {
		name    string
		tags    map[string]any
		armType string
		want    []string
		wantEnv string
	}{
		{"all tags verbatim, tag beats by_type", map[string]any{"solution": "media", "component": "cdn", "environment": "prod"},
			"microsoft.compute/disks", []string{"media", "cdn"}, "prod"},
		{"by_type fires", nil, "microsoft.compute/disks", []string{GroupUnknown, "storage"}, EnvironmentUnknown},
		{"by_type is case-insensitive on the type", nil, "Microsoft.Compute/Disks", []string{GroupUnknown, "storage"}, EnvironmentUnknown},
		{"no tag, no by_type match: unknown", nil, "microsoft.unknown/x", []string{GroupUnknown, GroupUnknown}, EnvironmentUnknown},
		{"empty tag values fall through", map[string]any{"solution": "", "component": ""}, "microsoft.compute/disks",
			[]string{GroupUnknown, "storage"}, EnvironmentUnknown},
		{"non-string tag value is no tag", map[string]any{"solution": 7}, "x/y", []string{GroupUnknown, GroupUnknown}, EnvironmentUnknown},
		{"tag keys match ignoring case", map[string]any{"Solution": "shop", "COMPONENT": "web", "Environment": "prod"}, "x/y",
			[]string{"shop", "web"}, "prod"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := ResourceNode{ResourceID: "/sub/a", SubscriptionID: "sub", ResourceGroup: "rg"}
			c.ClassifyNode(&row, tt.tags, tt.armType, nil)
			if !slices.Equal(row.Hierarchy, tt.want) || row.Environment != tt.wantEnv {
				t.Errorf("got hierarchy=%v env=%q, want %v / %q", row.Hierarchy, row.Environment, tt.want, tt.wantEnv)
			}
		})
	}
}

// TestTagStringFold: the configured key matches ignoring case; with several matching
// keys the exact-case one wins, else the lexically smallest, whatever the map order.
func TestTagStringFold(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		tags   map[string]any
		key    string
		want   string
		wantOK bool
	}{
		{"exact", map[string]any{"team": "a"}, "team", "a", true},
		{"other case", map[string]any{"Team": "a"}, "team", "a", true},
		{"configured key in other case", map[string]any{"team": "a"}, "TEAM", "a", true},
		{"exact case wins", map[string]any{"TEAM": "x", "team": "a", "Team": "y"}, "team", "a", true},
		{"no exact: lexically smallest", map[string]any{"tEAM": "z", "TEAM": "x", "Team": "y"}, "team", "x", true},
		{"missing", map[string]any{"teams": "a"}, "team", "", false},
		{"nil tags", nil, "team", "", false},
		{"non-string value", map[string]any{"Team": 3}, "team", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Repeat so a map-order dependence would show.
			for range 20 {
				if got, ok := tagStringFold(tt.tags, tt.key); got != tt.want || ok != tt.wantOK {
					t.Fatalf("tagStringFold(%v, %q) = %q, %v; want %q, %v", tt.tags, tt.key, got, ok, tt.want, tt.wantOK)
				}
			}
		})
	}
}

// TestClassifyNode_ZeroLevels: with no hierarchy levels a node gets a nil hierarchy and
// still resolves its environment.
func TestClassifyNode_ZeroLevels(t *testing.T) {
	t.Parallel()

	c := Classification{EnvTagKey: "environment"}
	row := ResourceNode{ResourceID: "/sub/a"}
	c.ClassifyNode(&row, map[string]any{"environment": "prod", "solution": "media"}, "x/y", nil)
	if row.Hierarchy != nil || row.Environment != "prod" {
		t.Errorf("got hierarchy=%v env=%q, want nil / prod", row.Hierarchy, row.Environment)
	}
}

// TestClassifyResources exercises the end-to-end per-resource assignment from each
// node's own tags, keyed by the lowercased ARM id, with the node's ARM type as the
// by_type key.
func TestClassifyResources(t *testing.T) {
	t.Parallel()

	rows := []ResourceNode{
		{ResourceID: "/sub/a", Type: "microsoft.compute/virtualmachines"},
		{ResourceID: "/sub/b", Type: "microsoft.compute/disks"},
		{ResourceID: "/sub/c", Type: "microsoft.unknown/x"},
	}
	resources := []Resource{
		{IDRaw: "/SUB/A", Tags: map[string]any{"solution": "media", "component": "cdn", "environment": "prod"}},
		{IDRaw: "/sub/b"},
		{IDRaw: "/sub/c"},
	}

	ClassifyResources(rows, resources, testClassification(), nil)

	want := []struct {
		hierarchy []string
		env       string
	}{
		{[]string{"media", "cdn"}, "prod"},
		{[]string{GroupUnknown, "storage"}, EnvironmentUnknown},
		{[]string{GroupUnknown, GroupUnknown}, EnvironmentUnknown},
	}
	for i, w := range want {
		if !slices.Equal(rows[i].Hierarchy, w.hierarchy) || rows[i].Environment != w.env {
			t.Errorf("%s: got hierarchy=%v env=%q, want %v / %q", rows[i].ResourceID, rows[i].Hierarchy, rows[i].Environment, w.hierarchy, w.env)
		}
	}
}

// TestSyntheticHierarchy pins the synthetic-owner rule at depths 0, 1, 2 and 4.
func TestSyntheticHierarchy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		depth int
		want  []string
	}{
		{0, nil},
		{1, []string{BucketReservations}},
		{2, []string{GroupShared, BucketReservations}},
		{4, []string{GroupShared, GroupShared, GroupShared, BucketReservations}},
	}
	for _, tt := range tests {
		got := SyntheticHierarchy(tt.depth, BucketReservations)
		if !slices.Equal(got, tt.want) || (tt.want == nil) != (got == nil) {
			t.Errorf("SyntheticHierarchy(%d) = %#v, want %#v", tt.depth, got, tt.want)
		}
	}
}

// TestSynthetics_FollowDepth: every synthetic constructor sizes its hierarchy from the
// depth it is given.
func TestSynthetics_FollowDepth(t *testing.T) {
	t.Parallel()

	rows := []CostRow{
		{ResourceID: "/providers/microsoft.capacity/reservationorders/o1", SubscriptionID: "s1", ChargeType: "Purchase", Amount: 1, Currency: "EUR"},
		{ResourceID: "", SubscriptionID: "s1", ChargeType: "Usage", Amount: 2, Currency: "EUR"},
		{ResourceID: "", SubscriptionID: "", ChargeType: "Usage", Amount: 3, Currency: "EUR"},
	}
	for _, depth := range []int{0, 1, 4} {
		for _, syn := range RouteCostRows(rows, "2026-05", depth).Synthetics {
			if len(syn.Hierarchy) != depth {
				t.Errorf("depth %d: %s hierarchy = %v", depth, syn.ResourceID, syn.Hierarchy)
			}
		}
		orders := []ReservationOrder{{OrderID: "o1", SubscriptionID: "s1", Purchase: 10, AvgUtilizationPercentage: 50,
			Weights: map[string]float64{"/sub/gone": 1}}}
		res := Amortize(orders, "2026-05", map[string]struct{}{}, "EUR", depth)
		for _, o := range append(res.WasteOwners, res.UnmatchedOwners...) {
			if len(o.Hierarchy) != depth {
				t.Errorf("depth %d: %s hierarchy = %v", depth, o.ResourceID, o.Hierarchy)
			}
		}
		if len(res.WasteOwners) != 1 || len(res.UnmatchedOwners) != 1 {
			t.Fatalf("depth %d: want one waste and one unmatched owner, got %d / %d", depth, len(res.WasteOwners), len(res.UnmatchedOwners))
		}
	}
}

// TestClassification_Keys returns the level tags in order, non-nil when empty.
func TestClassification_Keys(t *testing.T) {
	t.Parallel()

	if got := testClassification().Keys(); !slices.Equal(got, []string{"solution", "component"}) {
		t.Errorf("Keys = %v", got)
	}
	if got := (Classification{}).Keys(); got == nil || len(got) != 0 {
		t.Errorf("Keys of no levels = %#v, want empty non-nil", got)
	}
}
