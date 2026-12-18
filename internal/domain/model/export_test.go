package model

import "testing"

func TestResolveExportOwner(t *testing.T) {
	const (
		vm   = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
		disk = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/os-disk"
		sp   = "/providers/microsoft.billingbenefits/savingsplanorders/11111111-2222-3333-4444-555555555555"
	)
	tests := []struct {
		desc                       string
		id, storedType, storedName string
		wantKind                   ExportOwnerKind
		wantType, wantName         string
	}{
		{"real resource", vm, "microsoft.compute/virtualmachines", "vm1",
			ExportOwnerResource, "microsoft.compute/virtualmachines", "vm1"},
		{"cost-only stub", disk, "cost-only", disk,
			ExportOwnerCostOnly, "microsoft.compute/disks", "os-disk"},
		{"cost-only stub without subscription", sp, "cost-only", sp,
			ExportOwnerCostOnly, "microsoft.billingbenefits/savingsplanorders", "Savings plan 11111111"},
		{"reservations lump", SyntheticReservationsID("s1"), "synthetic", "reservations (s1)",
			ExportOwnerReservations, "", "reservation purchases"},
		{"reservation waste", SyntheticReservationWasteID("o1"), "synthetic", "reservation-waste D2s (o1)",
			ExportOwnerReservationWaste, "", "reservation-waste D2s (o1)"},
		{"reservation unmatched", SyntheticReservationUnmatchedID("o1"), "synthetic", "reservation-unmatched (o1)",
			ExportOwnerReservationUnmatched, "", "reservation-unmatched (o1)"},
		{"unattributed", SyntheticUnattributedID("s1"), "synthetic", "unattributed (s1)",
			ExportOwnerUnattributed, "", "unattributed"},
		{"m365", SyntheticM365ID(), "synthetic", "Microsoft 365 (tenant-level)",
			ExportOwnerM365, "", "Microsoft 365"},
		{"unknown synthetic", "synthetic://something-new/x", "synthetic", "x",
			ExportOwnerUnknown, "synthetic", "x"},
	}
	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			kind, typ, name := ResolveExportOwner(tt.id, tt.storedType, tt.storedName)
			if kind != tt.wantKind || typ != tt.wantType || name != tt.wantName {
				t.Fatalf("ResolveExportOwner(%q) = (%v, %q, %q), want (%v, %q, %q)",
					tt.id, kind, typ, name, tt.wantKind, tt.wantType, tt.wantName)
			}
		})
	}
}
