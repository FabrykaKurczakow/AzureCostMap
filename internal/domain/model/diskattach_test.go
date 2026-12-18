package model

import (
	"strings"
	"testing"
)

func TestCollectDiskAttachments(t *testing.T) {
	resources := []Resource{
		{
			IDRaw: "/subscriptions/S1/resourceGroups/RG/providers/Microsoft.Compute/virtualMachines/VM1",
			Type:  "microsoft.compute/virtualMachines",
			DataDisks: []DiskAttachment{
				{LUN: -1, Caching: "ReadWrite", DiskID: "/subscriptions/S1/.../disks/OSDISK"},
				{LUN: 0, Caching: "None", DiskID: "/subscriptions/S1/.../disks/D0"},
				{LUN: 1, Caching: "None", DiskID: ""}, // blank id → skipped (no node to link)
			},
		},
		{IDRaw: "/subscriptions/S1/.../disks/D0", Type: "microsoft.compute/disks"}, // non-VM: no attachments
	}

	edges := CollectDiskAttachments(resources)
	if len(edges) != 2 {
		t.Fatalf("got %d edges, want 2 (os + d0; blank-id skipped): %+v", len(edges), edges)
	}
	// Both VM and disk ids are lowercased to match the :AzureResource node keys.
	for _, e := range edges {
		if e.VMResourceID != "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1" {
			t.Errorf("vm id not lowercased: %q", e.VMResourceID)
		}
		if e.DiskResourceID != "/subscriptions/s1/.../disks/osdisk" && e.DiskResourceID != "/subscriptions/s1/.../disks/d0" {
			t.Errorf("disk id not lowercased or unexpected: %q", e.DiskResourceID)
		}
	}
}

func TestCountEdgelessManagedDisks(t *testing.T) {
	const (
		attachedDiskID = "/subscriptions/S1/resourceGroups/RG/providers/Microsoft.Compute/disks/D0"
		pvcDiskID      = "/subscriptions/S1/resourceGroups/MC_AKS/providers/Microsoft.Compute/disks/pvc-abc123"
		vmID           = "/subscriptions/S1/resourceGroups/RG/providers/Microsoft.Compute/virtualMachines/VM1"
		vmssID         = "/subscriptions/S1/resourceGroups/MC_AKS/providers/Microsoft.Compute/virtualMachineScaleSets/aks-np"
	)

	resources := []Resource{
		// A VM that attaches D0 — so D0 gets an edge and is NOT edgeless.
		{
			IDRaw: vmID,
			Type:  "microsoft.compute/virtualMachines",
			DataDisks: []DiskAttachment{
				{LUN: 0, Caching: "None", DiskID: attachedDiskID},
			},
		},
		// The attached disk node (referenced by the VM above).
		{IDRaw: attachedDiskID, Type: "microsoft.compute/disks"},
		// An AKS pvc-* PV disk with no VM referencing it → edgeless.
		{IDRaw: pvcDiskID, Type: "Microsoft.Compute/disks"},
		// A VMSS node-pool: never a disk, never counted.
		{IDRaw: vmssID, Type: "microsoft.compute/virtualMachineScaleSets"},
	}

	// Exercise both together so the cross-check is real: the edge set fed to
	// CountEdgelessManagedDisks is exactly what CollectDiskAttachments produces.
	edges := CollectDiskAttachments(resources)
	if len(edges) != 1 {
		t.Fatalf("got %d edges, want 1 (only the VM's D0 attachment; pvc disk has no VM SP entry): %+v", len(edges), edges)
	}
	if edges[0].DiskResourceID != strings.ToLower(attachedDiskID) {
		t.Fatalf("edge disk id = %q, want lowercased D0", edges[0].DiskResourceID)
	}

	got := CountEdgelessManagedDisks(resources, edges)
	// Edgeless = the pvc-* disk only. The attached D0 disk is referenced by an edge; the
	// VM and VMSS are not microsoft.compute/disks.
	if got != 1 {
		t.Fatalf("edgeless count = %d, want 1 (only the pvc-* PV disk; D0 has an edge, VM/VMSS are not disks)", got)
	}
}
