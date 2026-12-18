package model

import "testing"

func TestClassifyUntracked(t *testing.T) {
	const disk = "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d1"
	const sp = "/providers/Microsoft.BillingBenefits/savingsPlanOrders/c0ffee01-0000"
	const ro = "/providers/microsoft.capacity/reservationorders/o1"
	tests := []struct {
		name, id, typ, status, want string
	}{
		{"live resource", disk, "microsoft.compute/disks", "live", ""},
		{"archived resource", disk, "microsoft.compute/disks", "archived", UntrackedDeleted},
		{"cost-only stub", disk, "cost-only", "live", UntrackedBillOnly},
		{"archived cost-only stub stays bill-only", disk, "cost-only", "archived", UntrackedBillOnly},
		{"savings-plan order stored as cost-only", sp, "cost-only", "live", UntrackedPurchase},
		{"reservation order", ro, "cost-only", "live", UntrackedPurchase},
		{"synthetic owner", SyntheticReservationsID("s1"), "synthetic", "live", ""},
		{"archived synthetic owner", SyntheticM365ID(), "synthetic", "archived", ""},
		{"status missing", disk, "microsoft.compute/disks", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClassifyUntracked(tt.id, tt.typ, tt.status); got != tt.want {
				t.Fatalf("ClassifyUntracked(%q, %q, %q) = %q, want %q", tt.id, tt.typ, tt.status, got, tt.want)
			}
		})
	}
}

func TestUntrackedOriginalType(t *testing.T) {
	tests := []struct{ name, id, want string }{
		{"resource", "/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d1", "microsoft.compute/disks"},
		{"extension child keeps the parent type",
			"/subscriptions/s1/resourceGroups/rg/providers/Microsoft.Compute/disks/d1/providers/Microsoft.Insights/diagnosticSettings/x",
			"microsoft.compute/disks"},
		{"rg named providers", "/subscriptions/s1/resourceGroups/providers/providers/Microsoft.Network/publicIPAddresses/ip",
			"microsoft.network/publicipaddresses"},
		{"tenant-scoped order", "/providers/microsoft.billingbenefits/savingsplanorders/x", "microsoft.billingbenefits/savingsplanorders"},
		{"no providers segment", "/subscriptions/s1/resourceGroups/rg", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UntrackedOriginalType(tt.id); got != tt.want {
				t.Fatalf("UntrackedOriginalType(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}
