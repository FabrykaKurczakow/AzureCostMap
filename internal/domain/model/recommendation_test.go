package model

import "testing"

func TestRecommendationKey_StableAndIdentitySensitive(t *testing.T) {
	const (
		kindA   = KindOrphan
		kindB   = KindReservationWaste
		targetA = "/subscriptions/s1/resourcegroups/rg1/providers/p/disks/a"
		targetB = "/subscriptions/s1/resourcegroups/rg1/providers/p/disks/b"
	)

	tests := []struct {
		name      string
		kind1     string
		target1   string
		kind2     string
		target2   string
		wantEqual bool
	}{
		{
			// Re-emitting the SAME finding (same kind + target) must produce the SAME
			// key — there is no as_of_run input — so a later run MERGEs onto the same
			// node and supersede-by-run can flip it open again.
			name:  "re-emit same kind and target yields same key (supersede works)",
			kind1: kindA, target1: targetA,
			kind2: kindA, target2: targetA,
			wantEqual: true,
		},
		{
			name:  "different kind yields different key",
			kind1: kindA, target1: targetA,
			kind2: kindB, target2: targetA,
			wantEqual: false,
		},
		{
			name:  "different target yields different key",
			kind1: kindA, target1: targetA,
			kind2: kindA, target2: targetB,
			wantEqual: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got1 := RecommendationKey(tc.kind1, tc.target1)
			got2 := RecommendationKey(tc.kind2, tc.target2)
			if (got1 == got2) != tc.wantEqual {
				t.Fatalf("RecommendationKey(%q,%q)=%q vs RecommendationKey(%q,%q)=%q: equal=%v, want %v",
					tc.kind1, tc.target1, got1, tc.kind2, tc.target2, got2, got1 == got2, tc.wantEqual)
			}
		})
	}

	t.Run("deterministic across repeated calls", func(t *testing.T) {
		first := RecommendationKey(kindA, targetA)
		for i := 0; i < 5; i++ {
			if got := RecommendationKey(kindA, targetA); got != first {
				t.Fatalf("call %d = %q, want stable %q", i, got, first)
			}
		}
	})

	t.Run("key is non-empty 40-char hex sha1", func(t *testing.T) {
		key := RecommendationKey(kindA, targetA)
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
