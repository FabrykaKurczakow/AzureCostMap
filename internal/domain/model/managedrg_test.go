package model

import (
	"slices"
	"testing"
)

// TestDeclaredManagedRGID covers the three declaration shapes: an AKS bare RG name
// reconstructed into a full lowercased id, a Databricks full id passed through
// (lowercased), and a resource declaring neither → "".
func TestDeclaredManagedRGID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		r    Resource
		want string
	}{
		{
			name: "aks node resource group name → built full id (lowercased)",
			r:    Resource{SubscriptionID: "SUB-A", NodeResourceGroup: "RG-51"},
			want: "/subscriptions/sub-a/resourcegroups/rg-51",
		},
		{
			name: "databricks full managed rg id → passthrough (lowercased)",
			r:    Resource{ManagedResourceGroupID: "/subscriptions/SUB-DBX/resourceGroups/RG-60"},
			want: "/subscriptions/sub-dbx/resourcegroups/rg-60",
		},
		{
			name: "managed rg id wins when both are set",
			r:    Resource{SubscriptionID: "s", NodeResourceGroup: "nodes", ManagedResourceGroupID: "/subscriptions/s/resourceGroups/DB"},
			want: "/subscriptions/s/resourcegroups/db",
		},
		{
			name: "declares neither → empty",
			r:    Resource{SubscriptionID: "s", ResourceGroup: "rg"},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.r.DeclaredManagedRGID(); got != tt.want {
				t.Errorf("DeclaredManagedRGID() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBuildManagedRGInheritance verifies the map keys on the declared managed-RG id
// and stores the parent's OWN environment and per-level tag values (untagged levels
// collapse to 'unknown'); non-declaring resources contribute no entry.
func TestBuildManagedRGInheritance(t *testing.T) {
	t.Parallel()

	resources := []Resource{
		// AKS cluster: env tag present, no solution tag; its type would match no by_type.
		{SubscriptionID: "sub", NodeResourceGroup: "rg-51", Tags: map[string]any{"environment": "production"}},
		// Databricks workspace: both tags present (keys in another case: read ignoring
		// case), full managed id.
		{
			ManagedResourceGroupID: "/subscriptions/sub/resourceGroups/databricks-rg-x",
			Tags:                   map[string]any{"Solution": "res-54", "ENVIRONMENT": "operations"},
		},
		// Ordinary resource: declares no managed RG → not in the map.
		{SubscriptionID: "sub", ResourceGroup: "rg-52"},
	}

	got := BuildManagedRGInheritance(resources, testClassification())
	if len(got) != 2 {
		t.Fatalf("map size = %d, want 2", len(got))
	}
	aks := got["/subscriptions/sub/resourcegroups/rg-51"]
	if aks.Environment != "production" || !slices.Equal(aks.Hierarchy, []string{GroupUnknown, GroupUnknown}) {
		t.Errorf("aks parent = %+v, want env production, hierarchy [unknown unknown]", aks)
	}
	dbx := got["/subscriptions/sub/resourcegroups/databricks-rg-x"]
	if dbx.Environment != "operations" || !slices.Equal(dbx.Hierarchy, []string{"res-54", GroupUnknown}) {
		t.Errorf("databricks parent = %+v, want env operations, hierarchy [res-54 unknown]", dbx)
	}
}

// managedRGFixture is an AKS cluster in rg-52 declaring managed RG rg-51, plus three
// resources inside rg-51: an untagged disk, a NIC with its own environment tag, and an
// untagged VMSS (a type no by_type covers).
func managedRGFixture(parentTags map[string]any) (resources []Resource, rows []ResourceNode) {
	parent := Resource{
		IDRaw:             "/subscriptions/sub/resourcegroups/rg-52/providers/microsoft.containerservice/managedclusters/c1",
		SubscriptionID:    "sub",
		ResourceGroup:     "rg-52",
		NodeResourceGroup: "rg-51",
		Tags:              parentTags,
	}
	disk := Resource{IDRaw: "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.compute/disks/d1", SubscriptionID: "sub", ResourceGroup: "rg-51"}
	nic := Resource{
		IDRaw: "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.network/networkinterfaces/n1", SubscriptionID: "sub", ResourceGroup: "rg-51",
		Tags: map[string]any{"environment": "operations"},
	}
	vmss := Resource{IDRaw: "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.compute/virtualmachinescalesets/v1", SubscriptionID: "sub", ResourceGroup: "rg-51"}
	resources = []Resource{parent, disk, nic, vmss}
	rows = []ResourceNode{
		{ResourceID: parent.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-52", Type: "microsoft.containerservice/managedclusters"},
		{ResourceID: disk.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-51", Type: "microsoft.compute/disks"},
		{ResourceID: nic.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-51", Type: "microsoft.network/networkinterfaces"},
		{ResourceID: vmss.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-51", Type: "microsoft.compute/virtualmachinescalesets"},
	}
	return resources, rows
}

// TestClassify_DefaultConfigMatchesPreviousRules pins, for the default hierarchy
// (solution: inherit; component: by_type), the results the fixed solution/component
// classifier produced before levels became configurable, with 'unassigned' now read as
// 'unknown': solution = tag → parent's solution → unknown; component = tag → by_type →
// unknown (never inherited); environment = tag → parent's environment → unknown. The
// expected values are written out, not computed by a second implementation.
func TestClassify_DefaultConfigMatchesPreviousRules(t *testing.T) {
	t.Parallel()

	c := testClassification()
	resources, rows := managedRGFixture(map[string]any{"solution": "media", "environment": "production"})
	ClassifyResources(rows, resources, c, BuildManagedRGInheritance(resources, c))

	want := []struct {
		hierarchy []string
		env       string
	}{
		{[]string{"media", GroupUnknown}, "production"}, // parent: own tags; RG is not managed
		{[]string{"media", "storage"}, "production"},    // disk: inherits solution+env, component by_type
		{[]string{"media", GroupUnknown}, "operations"}, // nic: own env wins, solution inherited, component not inherited
		{[]string{"media", GroupUnknown}, "production"}, // vmss: no by_type entry → unknown component
	}
	for i, w := range want {
		if !slices.Equal(rows[i].Hierarchy, w.hierarchy) || rows[i].Environment != w.env {
			t.Errorf("%s: got %v / %q, want %v / %q", rows[i].ResourceID, rows[i].Hierarchy, rows[i].Environment, w.hierarchy, w.env)
		}
	}

	// A cost-only stub in the managed RG (no tags, by_type keyed on the type parsed
	// from its id) resolves the same way.
	stub := ResourceNode{ResourceID: "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.compute/disks/gone", Type: "cost-only", SubscriptionID: "sub", ResourceGroup: "rg-51"}
	c.ClassifyNode(&stub, nil, ParseARMID(stub.ResourceID).Type, BuildManagedRGInheritance(resources, c))
	if !slices.Equal(stub.Hierarchy, []string{"media", "storage"}) || stub.Environment != "production" {
		t.Errorf("stub: got %v / %q, want [media storage] / production", stub.Hierarchy, stub.Environment)
	}
}

// TestClassify_ParentWithoutTagGivesNoInheritance: a parent with no tag for a level
// passes nothing down; the child gets its own by_type value or 'unknown', never the
// parent's by_type value.
func TestClassify_ParentWithoutTagGivesNoInheritance(t *testing.T) {
	t.Parallel()

	// Both levels inherit; component also has by_type. The parent carries neither tag,
	// and its own type matches a by_type entry, which must not leak to the children.
	c := Classification{EnvTagKey: "environment", Levels: []HierarchyLevel{
		{Tag: "solution", InheritFromManagedRG: true},
		{Tag: "component", InheritFromManagedRG: true, ByType: map[string]string{
			"microsoft.containerservice/managedclusters": "k8s",
			"microsoft.compute/disks":                    "storage",
		}},
	}}
	resources, rows := managedRGFixture(map[string]any{"environment": "production"})
	ClassifyResources(rows, resources, c, BuildManagedRGInheritance(resources, c))

	if got := rows[0].Hierarchy; !slices.Equal(got, []string{GroupUnknown, "k8s"}) {
		t.Errorf("parent = %v, want [unknown k8s] (its own by_type)", got)
	}
	if got := rows[1].Hierarchy; !slices.Equal(got, []string{GroupUnknown, "storage"}) {
		t.Errorf("disk = %v, want [unknown storage] (own by_type, not the parent's k8s)", got)
	}
	if got := rows[3].Hierarchy; !slices.Equal(got, []string{GroupUnknown, GroupUnknown}) {
		t.Errorf("vmss = %v, want [unknown unknown]", got)
	}
}

// TestClassify_InheritBeforeByType: on a level with both fallbacks, a resource in a
// managed RG takes the parent's value, while a standalone resource of the same type
// takes by_type.
func TestClassify_InheritBeforeByType(t *testing.T) {
	t.Parallel()

	c := Classification{EnvTagKey: "environment", Levels: []HierarchyLevel{
		{Tag: "component", InheritFromManagedRG: true, ByType: map[string]string{"microsoft.compute/disks": "storage"}},
	}}
	resources, rows := managedRGFixture(map[string]any{"component": "aks-platform"})
	standalone := Resource{IDRaw: "/subscriptions/sub/resourcegroups/rg-9/providers/microsoft.compute/disks/d9", SubscriptionID: "sub", ResourceGroup: "rg-9"}
	resources = append(resources, standalone)
	rows = append(rows, ResourceNode{ResourceID: standalone.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-9", Type: "microsoft.compute/disks"})

	ClassifyResources(rows, resources, c, BuildManagedRGInheritance(resources, c))

	if got := rows[1].Hierarchy; !slices.Equal(got, []string{"aks-platform"}) {
		t.Errorf("AKS node disk = %v, want [aks-platform] (inherited before by_type)", got)
	}
	if got := rows[4].Hierarchy; !slices.Equal(got, []string{"storage"}) {
		t.Errorf("standalone disk = %v, want [storage] (by_type)", got)
	}
}
