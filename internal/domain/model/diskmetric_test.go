package model

import "testing"

func TestDiskMetricKey_StableAndIdentitySensitive(t *testing.T) {
	const (
		diskA  = "/subscriptions/s1/resourcegroups/rg1/providers/p/disks/a"
		diskB  = "/subscriptions/s1/resourcegroups/rg1/providers/p/disks/b"
		win14d = "P14D"
		win28d = "P28D"
	)

	tests := []struct {
		name      string
		rid1      string
		lun1      int
		win1      string
		rid2      string
		lun2      int
		win2      string
		wantEqual bool
	}{
		{
			// Re-measuring the SAME (disk, lun, window) must produce the SAME key —
			// there is no as_of_run input — so a later run MERGEs onto the same node
			// and overwrites the percentiles in place.
			name: "re-measure same disk/lun/window yields same key (merge in place)",
			rid1: diskA, lun1: 0, win1: win14d,
			rid2: diskA, lun2: 0, win2: win14d,
			wantEqual: true,
		},
		{
			name: "different resource_id yields different key",
			rid1: diskA, lun1: 0, win1: win14d,
			rid2: diskB, lun2: 0, win2: win14d,
			wantEqual: false,
		},
		{
			name: "different lun yields different key",
			rid1: diskA, lun1: 0, win1: win14d,
			rid2: diskA, lun2: 1, win2: win14d,
			wantEqual: false,
		},
		{
			name: "different window yields different key",
			rid1: diskA, lun1: 0, win1: win14d,
			rid2: diskA, lun2: 0, win2: win28d,
			wantEqual: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got1 := DiskMetricKey(tc.rid1, tc.lun1, tc.win1)
			got2 := DiskMetricKey(tc.rid2, tc.lun2, tc.win2)
			if (got1 == got2) != tc.wantEqual {
				t.Fatalf("DiskMetricKey(%q,%d,%q)=%q vs DiskMetricKey(%q,%d,%q)=%q: equal=%v, want %v",
					tc.rid1, tc.lun1, tc.win1, got1, tc.rid2, tc.lun2, tc.win2, got2, got1 == got2, tc.wantEqual)
			}
		})
	}

	t.Run("deterministic across repeated calls", func(t *testing.T) {
		first := DiskMetricKey(diskA, 0, win14d)
		for i := 0; i < 5; i++ {
			if got := DiskMetricKey(diskA, 0, win14d); got != first {
				t.Fatalf("call %d = %q, want stable %q", i, got, first)
			}
		}
	})

	t.Run("key is non-empty 40-char hex sha1", func(t *testing.T) {
		key := DiskMetricKey(diskA, 0, win14d)
		if len(key) != 40 {
			t.Fatalf("key length = %d, want 40 (hex of sha1)", len(key))
		}
		for _, c := range key {
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
			if !isHex {
				t.Fatalf("key contains non-hex char %q: %s", c, key)
			}
		}
	})
}
