package model

import "testing"

func subs(ids ...string) []Subscription {
	out := make([]Subscription, 0, len(ids))
	for _, id := range ids {
		out = append(out, Subscription{SubscriptionID: id, State: "Enabled"})
	}
	return out
}

func TestComputeScopeCoverage_AllVisible(t *testing.T) {
	t.Parallel()

	cov := ComputeScopeCoverage(subs("A", "B", "C"), []string{"a", "b", "c"}, nil)
	if cov.Empty() {
		t.Fatal("scope should not be empty")
	}
	if len(cov.Missing) != 0 {
		t.Errorf("unexpected missing: %v", cov.Missing)
	}
	if len(cov.Unexpected) != 0 {
		t.Errorf("unexpected unexpected: %v", cov.Unexpected)
	}
	if len(cov.Visible) != 3 {
		t.Errorf("got %d visible, want 3", len(cov.Visible))
	}
}

func TestComputeScopeCoverage_MissingExpected(t *testing.T) {
	t.Parallel()

	// Expected a,b,c but SP only sees a,b → c is missing (warn).
	cov := ComputeScopeCoverage(subs("A", "B"), []string{"a", "b", "c"}, nil)
	if len(cov.Missing) != 1 || cov.Missing[0] != "c" {
		t.Fatalf("missing = %v, want [c]", cov.Missing)
	}
}

func TestComputeScopeCoverage_DenylistExcludes(t *testing.T) {
	t.Parallel()

	// SP sees a,b,c; c is denied → c neither visible nor flagged missing.
	cov := ComputeScopeCoverage(subs("a", "b", "c"), []string{"a", "b", "c"}, []string{"c"})
	for _, v := range cov.Visible {
		if v == "c" {
			t.Fatal("denied subscription c must not be visible")
		}
	}
	for _, m := range cov.Missing {
		if m == "c" {
			t.Fatal("denied subscription c must not be reported missing")
		}
	}
	if len(cov.Visible) != 2 {
		t.Errorf("got %d visible, want 2", len(cov.Visible))
	}
}

func TestComputeScopeCoverage_EmptyVisibleFailsLoud(t *testing.T) {
	t.Parallel()

	cov := ComputeScopeCoverage(nil, []string{"a"}, nil)
	if !cov.Empty() {
		t.Fatal("expected empty scope")
	}

	// Even with subs, if all are denied the scope is empty.
	cov = ComputeScopeCoverage(subs("a"), []string{"a"}, []string{"a"})
	if !cov.Empty() {
		t.Fatal("expected empty scope when the only visible sub is denied")
	}
}

func TestComputeScopeCoverage_UnexpectedVisible(t *testing.T) {
	t.Parallel()

	// SP sees a,b,z; expected a,b → z is unexpected (info).
	cov := ComputeScopeCoverage(subs("a", "b", "z"), []string{"a", "b"}, nil)
	if len(cov.Unexpected) != 1 || cov.Unexpected[0] != "z" {
		t.Fatalf("unexpected = %v, want [z]", cov.Unexpected)
	}
}

func TestComputeScopeCoverage_StatesPopulated(t *testing.T) {
	t.Parallel()

	cov := ComputeScopeCoverage(subs("a"), nil, nil)
	if cov.States["a"] != "Enabled" {
		t.Errorf("state for a = %q, want Enabled", cov.States["a"])
	}
}
