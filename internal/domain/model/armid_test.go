package model

import "testing"

func TestCostOnlyStubName(t *testing.T) {
	tests := []struct {
		desc, id, want string
	}{
		{"resource-scoped id takes its last segment",
			"/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm-abc123", "vm-abc123"},
		{"child resource takes its last segment",
			"/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachinescalesets/ss1/virtualmachines/3", "3"},
		{"savings plan order",
			"/providers/microsoft.billingbenefits/savingsplanorders/11111111-2222-3333-4444-555555555555", "Savings plan 11111111"},
		{"savings plan order matches case-insensitively",
			"/providers/Microsoft.BillingBenefits/savingsPlanOrders/AAAAAAAA-2222-3333-4444-555555555555", "Savings plan aaaaaaaa"},
		{"id beneath a savings plan order uses the order guid",
			"/providers/microsoft.billingbenefits/savingsplanorders/11111111-2222-3333-4444-555555555555/savingsplans/99999999-0000-0000-0000-000000000000",
			"Savings plan 11111111"},
		{"reservation order",
			"/providers/microsoft.capacity/reservationorders/22222222-3333-4444-5555-666666666666", "Reservation 22222222"},
		{"short order guid is kept whole",
			"/providers/microsoft.capacity/reservationorders/r1", "Reservation r1"},
		{"other tenant-scoped id takes its last segment",
			"/providers/microsoft.other/things/thing-1", "thing-1"},
	}
	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			if got := CostOnlyStubName(tt.id); got != tt.want {
				t.Fatalf("CostOnlyStubName(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}
