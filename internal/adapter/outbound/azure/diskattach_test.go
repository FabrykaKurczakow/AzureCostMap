package azure

import "testing"

func TestDecodeDiskAttachments(t *testing.T) {
	t.Run("os disk + data disks, missing-id skipped", func(t *testing.T) {
		sp := map[string]any{
			"osDisk": map[string]any{
				"caching":     "ReadWrite",
				"managedDisk": map[string]any{"id": "/sub/rg/providers/m.c/disks/osdisk"},
			},
			"dataDisks": []any{
				map[string]any{"lun": float64(0), "caching": "None", "managedDisk": map[string]any{"id": "/sub/rg/providers/m.c/disks/d0"}},
				map[string]any{"lun": float64(1), "caching": "ReadOnly", "managedDisk": map[string]any{"id": "/sub/rg/providers/m.c/disks/d1"}},
				map[string]any{"lun": float64(2), "caching": "None", "managedDisk": map[string]any{}}, // no id → skipped
			},
		}
		got := decodeDiskAttachments(sp)
		if len(got) != 3 {
			t.Fatalf("got %d attachments, want 3 (os + 2 data; the no-id data disk skipped): %+v", len(got), got)
		}
		// OS disk first, lun -1.
		if got[0].LUN != -1 || got[0].Caching != "ReadWrite" || got[0].DiskID != "/sub/rg/providers/m.c/disks/osdisk" {
			t.Errorf("os disk = %+v, want lun -1 / ReadWrite / osdisk", got[0])
		}
		if got[1].LUN != 0 || got[1].DiskID != "/sub/rg/providers/m.c/disks/d0" {
			t.Errorf("data disk 0 = %+v", got[1])
		}
		if got[2].LUN != 1 || got[2].Caching != "ReadOnly" {
			t.Errorf("data disk 1 = %+v", got[2])
		}
	})

	t.Run("no storageProfile → nil", func(t *testing.T) {
		if got := decodeDiskAttachments(nil); got != nil {
			t.Fatalf("got %+v, want nil for empty storageProfile", got)
		}
	})

	t.Run("os disk without managed disk id is skipped", func(t *testing.T) {
		sp := map[string]any{"osDisk": map[string]any{"caching": "ReadWrite", "managedDisk": map[string]any{}}}
		if got := decodeDiskAttachments(sp); len(got) != 0 {
			t.Fatalf("got %+v, want 0 (os disk has no managed disk id)", got)
		}
	})

	t.Run("vm with only an os disk", func(t *testing.T) {
		sp := map[string]any{"osDisk": map[string]any{"caching": "ReadOnly", "managedDisk": map[string]any{"id": "/d/os"}}}
		got := decodeDiskAttachments(sp)
		if len(got) != 1 || got[0].LUN != -1 {
			t.Fatalf("got %+v, want one OS-disk attachment at lun -1", got)
		}
	})

	t.Run("vmss virtualMachineProfile storageProfile decodes via same path", func(t *testing.T) {
		// A VMSS storageProfile (coalesced from virtualMachineProfile.storageProfile in
		// the query) has the SAME shape as a VM's, so it decodes through the same call.
		// A VMSS whose SP is empty yields 0 edges; this proves the
		// decode path is shape-agnostic — IF a VMSS-profile SP carried managed disks they
		// would decode identically.
		sp := map[string]any{
			"osDisk": map[string]any{
				"caching":     "ReadWrite",
				"managedDisk": map[string]any{"id": "/sub/rg/providers/m.c/virtualMachineScaleSets/vmss/disks/vmss-osdisk"},
			},
			"dataDisks": []any{
				map[string]any{"lun": float64(0), "caching": "None", "managedDisk": map[string]any{"id": "/sub/rg/providers/m.c/virtualMachineScaleSets/vmss/disks/vmss-d0"}},
			},
		}
		got := decodeDiskAttachments(sp)
		if len(got) != 2 {
			t.Fatalf("got %d attachments, want 2 (vmss os + data via same path): %+v", len(got), got)
		}
		if got[0].LUN != -1 || got[0].Caching != "ReadWrite" || got[0].DiskID != "/sub/rg/providers/m.c/virtualMachineScaleSets/vmss/disks/vmss-osdisk" {
			t.Errorf("vmss os disk = %+v, want lun -1 / ReadWrite / vmss-osdisk", got[0])
		}
		if got[1].LUN != 0 || got[1].Caching != "None" || got[1].DiskID != "/sub/rg/providers/m.c/virtualMachineScaleSets/vmss/disks/vmss-d0" {
			t.Errorf("vmss data disk = %+v, want lun 0 / None / vmss-d0", got[1])
		}
	})

	t.Run("empty aks vmss storageProfile yields nil", func(t *testing.T) {
		// An AKS node-pool VMSS carries an osDisk with no managedDisk id and no dataDisks,
		// so it yields no attachments.
		sp := map[string]any{"osDisk": map[string]any{"caching": "ReadWrite", "managedDisk": map[string]any{}}}
		if got := decodeDiskAttachments(sp); got != nil {
			t.Fatalf("got %+v, want nil (aks node-pool vmss has no managed disks)", got)
		}
	})
}
