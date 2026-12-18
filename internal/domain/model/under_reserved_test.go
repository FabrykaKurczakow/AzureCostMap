package model

import "testing"

func TestUnderReservedTargetID(t *testing.T) {
	t.Parallel()

	got := UnderReservedTargetID("11111111-2222-3333-4444-555555555555", "basv2-series")
	want := "/subscriptions/11111111-2222-3333-4444-555555555555/providers/AzureCostMap.Derived/underReserved/basv2-series"
	if got != want {
		t.Errorf("UnderReservedTargetID = %q, want %q", got, want)
	}
}
