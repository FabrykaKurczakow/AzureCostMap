package model

import "testing"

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
// and stores the parent's CLASSIFIED solution/environment (untagged dimensions
// collapse to 'unknown'); non-declaring resources contribute no entry.
func TestBuildManagedRGInheritance(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()
	resources := []Resource{
		// AKS cluster: env tag present, no solution tag.
		{
			SubscriptionID:    "sub",
			NodeResourceGroup: "rg-51",
			Tags:              map[string]any{"environment": "production"},
		},
		// Databricks workspace: both tags present, full managed id.
		{
			ManagedResourceGroupID: "/subscriptions/sub/resourceGroups/databricks-rg-x",
			Tags:                   map[string]any{"solution": "res-54", "environment": "operations"},
		},
		// Ordinary resource: declares no managed RG → not in the map.
		{SubscriptionID: "sub", ResourceGroup: "rg-52"},
	}

	got := BuildManagedRGInheritance(resources, cm)
	if len(got) != 2 {
		t.Fatalf("map size = %d, want 2", len(got))
	}

	aks := got["/subscriptions/sub/resourcegroups/rg-51"]
	if aks.Environment != "production" || aks.Solution != SolutionUnknown {
		t.Errorf("aks parent = %+v, want {Solution:unknown Environment:production}", aks)
	}
	dbx := got["/subscriptions/sub/resourcegroups/databricks-rg-x"]
	if dbx.Solution != "res-54" || dbx.Environment != "operations" {
		t.Errorf("databricks parent = %+v, want {Solution:res-54 Environment:operations}", dbx)
	}
}

// TestClassifyResourcesManagedRGInheritance exercises inheritance end-to-end through
// ClassifyResources: an untagged managed-RG resource inherits both dimensions; a
// managed-RG resource WITH its own environment tag keeps it while still inheriting
// solution; component is never inherited (stays type-override/unassigned).
func TestClassifyResourcesManagedRGInheritance(t *testing.T) {
	t.Parallel()

	cm := testClassifyMap()

	// Parent AKS cluster in rg-52, tagged solution=media environment=production,
	// declaring managed RG rg-51.
	parent := Resource{
		IDRaw:             "/subscriptions/sub/resourcegroups/rg-52/providers/microsoft.containerservice/managedclusters/c1",
		SubscriptionID:    "sub",
		ResourceGroup:     "rg-52",
		NodeResourceGroup: "rg-51",
		Tags:              map[string]any{"solution": "media", "environment": "production"},
	}
	// Untagged node disk inside the managed RG.
	disk := Resource{
		IDRaw:          "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.compute/disks/d1",
		SubscriptionID: "sub",
		ResourceGroup:  "rg-51",
	}
	// A managed-RG resource carrying its OWN environment tag (operations) but no solution.
	nic := Resource{
		IDRaw:          "/subscriptions/sub/resourcegroups/rg-51/providers/microsoft.network/networkinterfaces/n1",
		SubscriptionID: "sub",
		ResourceGroup:  "rg-51",
		Tags:           map[string]any{"environment": "operations"},
	}
	resources := []Resource{parent, disk, nic}

	rows := []ResourceNode{
		{ResourceID: parent.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-52", Type: "microsoft.containerservice/managedclusters"},
		{ResourceID: disk.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-51", Type: "microsoft.compute/disks"},
		{ResourceID: nic.IDRaw, SubscriptionID: "sub", ResourceGroup: "rg-51", Type: "microsoft.network/networkinterfaces"},
	}

	inh := BuildManagedRGInheritance(resources, cm)
	ClassifyResources(rows, resources, cm, inh)

	// Parent keeps its own tags (its RG is not a managed RG).
	if rows[0].Solution != "media" || rows[0].Environment != "production" {
		t.Errorf("parent: got solution=%q env=%q, want media/production", rows[0].Solution, rows[0].Environment)
	}
	// Disk inherits both; component from the type override (never inherited).
	if rows[1].Solution != "media" || rows[1].Environment != "production" {
		t.Errorf("disk: got solution=%q env=%q, want media/production (inherited)", rows[1].Solution, rows[1].Environment)
	}
	if rows[1].Component != "storage" {
		t.Errorf("disk: Component = %q, want storage (type override, not inherited)", rows[1].Component)
	}
	// NIC keeps its own env, inherits solution.
	if rows[2].Environment != "operations" {
		t.Errorf("nic: Environment = %q, want operations (own tag wins)", rows[2].Environment)
	}
	if rows[2].Solution != "media" {
		t.Errorf("nic: Solution = %q, want media (inherited)", rows[2].Solution)
	}
	if rows[2].Component != ComponentUnassigned {
		t.Errorf("nic: Component = %q, want unassigned (not inherited)", rows[2].Component)
	}
}
