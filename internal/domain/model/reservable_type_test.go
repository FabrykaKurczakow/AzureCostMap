package model

import "testing"

// TestReservableTypeFor_KnownAndUnknown proves the registry returns a handler for each
// covered ARM type and (zero, false) for an unknown type.
func TestReservableTypeFor_KnownAndUnknown(t *testing.T) {
	cases := []struct {
		name    string
		armType string
		wantOK  bool
	}{
		{name: "vm", armType: "microsoft.compute/virtualmachines", wantOK: true},
		{name: "vmss", armType: "microsoft.compute/virtualmachinescalesets", wantOK: true},
		{name: "db_flexible_postgres", armType: "microsoft.dbforpostgresql/flexibleservers", wantOK: true},
		{name: "managed_disk", armType: "microsoft.compute/disks", wantOK: true},
		{name: "unknown", armType: "microsoft.network/loadbalancers", wantOK: false},
		{name: "empty", armType: "", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, ok := ReservableTypeFor(tc.armType)
			if ok != tc.wantOK {
				t.Fatalf("ReservableTypeFor(%q) ok = %v, want %v", tc.armType, ok, tc.wantOK)
			}
			if ok && rt.ARMType != tc.armType {
				t.Errorf("handler ARMType = %q, want %q", rt.ARMType, tc.armType)
			}
		})
	}
}

// TestReservableType_ResolveARMSKUName proves the per-type SKU-source resolution: a VM
// returns its ARMSKUName directly; a VMSS parses sku.name out of the top-level sku bag, and
// any empty/name-less/malformed bag resolves to "" (a clean skip, never an error).
func TestReservableType_ResolveARMSKUName(t *testing.T) {
	cases := []struct {
		name    string
		armType string
		cand    ReservationEstimateCandidate
		want    string
	}{
		{
			name:    "vm_direct",
			armType: "microsoft.compute/virtualmachines",
			cand:    ReservationEstimateCandidate{ARMSKUName: "Standard_D4s_v5"},
			want:    "Standard_D4s_v5",
		},
		{
			name:    "vm_empty",
			armType: "microsoft.compute/virtualmachines",
			cand:    ReservationEstimateCandidate{ARMSKUName: ""},
			want:    "",
		},
		{
			name:    "vmss_full_bag",
			armType: "microsoft.compute/virtualmachinescalesets",
			cand:    ReservationEstimateCandidate{SKUJSON: `{"name":"Standard_B4als_v2","tier":"Standard","capacity":3}`},
			want:    "Standard_B4als_v2",
		},
		{
			name:    "vmss_empty_object",
			armType: "microsoft.compute/virtualmachinescalesets",
			cand:    ReservationEstimateCandidate{SKUJSON: "{}"},
			want:    "",
		},
		{
			name:    "vmss_no_name",
			armType: "microsoft.compute/virtualmachinescalesets",
			cand:    ReservationEstimateCandidate{SKUJSON: `{"tier":"Standard"}`},
			want:    "",
		},
		{
			name:    "vmss_empty_string",
			armType: "microsoft.compute/virtualmachinescalesets",
			cand:    ReservationEstimateCandidate{SKUJSON: ""},
			want:    "",
		},
		{
			name:    "vmss_malformed",
			armType: "microsoft.compute/virtualmachinescalesets",
			cand:    ReservationEstimateCandidate{SKUJSON: "{not json"},
			want:    "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, ok := ReservableTypeFor(tc.armType)
			if !ok {
				t.Fatalf("ReservableTypeFor(%q) ok = false, want a handler", tc.armType)
			}
			if got := rt.ResolveARMSKUName(tc.cand); got != tc.want {
				t.Errorf("ResolveARMSKUName = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestResolveDiskStorageType proves the storage type is the suffix after "Premium_" of the sku
// bag's sku.name; an empty, malformed, or non-Premium bag resolves to "" (a clean skip).
func TestResolveDiskStorageType(t *testing.T) {
	cases := []struct {
		name    string
		skuJSON string
		want    string
	}{
		{name: "premium_lrs", skuJSON: `{"name":"Premium_LRS"}`, want: "LRS"},
		{name: "premium_zrs", skuJSON: `{"name":"Premium_ZRS"}`, want: "ZRS"},
		{name: "premium_lrs_full_bag", skuJSON: `{"name":"Premium_LRS","tier":"Premium"}`, want: "LRS"},
		{name: "non_premium", skuJSON: `{"name":"StandardSSD_LRS"}`, want: ""},
		{name: "empty_object", skuJSON: "{}", want: ""},
		{name: "empty_string", skuJSON: "", want: ""},
		{name: "malformed", skuJSON: "{not json", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveDiskStorageType(tc.skuJSON); got != tc.want {
				t.Errorf("ResolveDiskStorageType(%q) = %q, want %q", tc.skuJSON, got, tc.want)
			}
		})
	}
}

// TestDiskReservable proves reservability: LRS P30+ is reservable (case-insensitive on both
// tier and storage type); ZRS and sub-P30 tiers are not.
func TestDiskReservable(t *testing.T) {
	cases := []struct {
		name        string
		tier        string
		storageType string
		want        bool
	}{
		{name: "p30_lrs", tier: "P30", storageType: "LRS", want: true},
		{name: "p80_lrs", tier: "P80", storageType: "LRS", want: true},
		{name: "lowercase_tier", tier: "p40", storageType: "lrs", want: true},
		{name: "p20_lrs_not_reservable", tier: "P20", storageType: "LRS", want: false},
		{name: "p15_lrs_not_reservable", tier: "P15", storageType: "LRS", want: false},
		{name: "p30_zrs_not_reservable", tier: "P30", storageType: "ZRS", want: false},
		{name: "empty_tier", tier: "", storageType: "LRS", want: false},
		{name: "empty_storage", tier: "P30", storageType: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DiskReservable(tc.tier, tc.storageType); got != tc.want {
				t.Errorf("DiskReservable(%q,%q) = %v, want %v", tc.tier, tc.storageType, got, tc.want)
			}
		})
	}
}
