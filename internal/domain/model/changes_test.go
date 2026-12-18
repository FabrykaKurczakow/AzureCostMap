package model

import (
	"math"
	"slices"
	"testing"
)

// TestBuildRunSummary_HandComputed checks every summary field against values worked out
// by hand: the headline drops the overlapped re-tier (the orphan on the same disk wins)
// and the savings-plan context; the change sums count the counted bucket only.
func TestBuildRunSummary_HandComputed(t *testing.T) {
	t.Parallel()
	const disk = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/x"
	open := []Recommendation{
		{Key: "a", Kind: KindOrphan, TargetResourceID: "/subscriptions/s1/resourcegroups/rg/providers/p/a", Savings: 10, Currency: "EUR"},
		{Key: "c", Kind: KindDiskRetier, TargetResourceID: "/subscriptions/s1/resourcegroups/rg/providers/p/c", Savings: 3.5, Currency: "EUR"},
		{Key: "e", Kind: KindOrphan, TargetResourceID: disk, Savings: 80, Currency: "EUR"},
		{Key: "f", Kind: KindDiskRetier, TargetResourceID: disk, Savings: 20, Currency: "EUR"},
		{Key: "b", Kind: KindSavingsPlanContext, TargetResourceID: "synthetic://savings-plan/Shared/x", Savings: 5, Currency: "USD"},
	}
	changes := ChangeSet{
		New:      []FindingChange{{Key: "a", Kind: KindOrphan, Savings: 10, Currency: "EUR"}, {Key: "b", Kind: KindSavingsPlanContext, Savings: 5, Currency: "USD"}},
		Reopened: []FindingChange{{Key: "c", Kind: KindDiskRetier, Savings: 3.5, Currency: "EUR"}},
		Resolved: []FindingChange{{Key: "d", Kind: KindOrphan, Savings: 7.25, Currency: "EUR"}},
	}

	got, err := BuildRunSummary(&PreviousRun{RunID: "run-1", HeadlineAmount: 100}, changes, open, "EUR")
	if err != nil {
		t.Fatalf("BuildRunSummary: %v", err)
	}
	// Headline: 10 + 3.5 + 80 = 93.50 (f loses to e, b is context).
	if got.FirstRun || got.PreviousRunID != "run-1" || got.HeadlineFrom != 100 || got.HeadlineTo != 93.5 || got.OpenCount != 5 {
		t.Errorf("summary = %+v, want first_run false, previous run-1, 100 -> 93.5, 5 open", got)
	}
	if got.NewAmount != 10 || got.ReopenedAmount != 3.5 || got.ResolvedAmount != 7.25 {
		t.Errorf("sums = new %v reopened %v resolved %v, want 10 / 3.5 / 7.25", got.NewAmount, got.ReopenedAmount, got.ResolvedAmount)
	}
	if got.NewContext != 1 || got.NewForeign != 0 {
		t.Errorf("new context/foreign = %d/%d, want 1/0", got.NewContext, got.NewForeign)
	}
	// (93.5 − 100) − (10 + 3.5 − 7.25) = −6.5 − 6.25 = −12.75.
	if other := got.OtherAmount(); other != -12.75 {
		t.Errorf("OtherAmount = %v, want -12.75", other)
	}
	if !slices.Equal(got.NewKeys, []string{"a", "b"}) || !slices.Equal(got.ReopenedKeys, []string{"c"}) || !slices.Equal(got.ResolvedKeys, []string{"d"}) {
		t.Errorf("keys = %v / %v / %v", got.NewKeys, got.ReopenedKeys, got.ResolvedKeys)
	}
}

// TestBuildRunSummary_FirstRun: no previous run gives first_run and no baseline.
func TestBuildRunSummary_FirstRun(t *testing.T) {
	t.Parallel()
	open := []Recommendation{{Key: "a", Kind: KindOrphan, TargetResourceID: "t", Savings: 12.34, Currency: "EUR"}}
	got, err := BuildRunSummary(nil, ChangeSet{New: []FindingChange{{Key: "a", Kind: KindOrphan, Savings: 12.34, Currency: "EUR"}}}, open, "EUR")
	if err != nil {
		t.Fatalf("BuildRunSummary: %v", err)
	}
	if !got.FirstRun || got.PreviousRunID != "" || got.HeadlineFrom != 0 || got.HeadlineTo != 12.34 || got.OpenCount != 1 || got.Currency != "EUR" {
		t.Errorf("summary = %+v, want first run, headline 12.34 EUR, 1 open", got)
	}
	if got.ResolvedKeys == nil || got.ReopenedKeys == nil {
		t.Error("key lists must be non-nil")
	}
}

// TestBuildRunSummary_Unchanged: an empty change set over the same open findings moves
// nothing, and float noise (0.1 + 0.2 vs 0.3) does not leak into a "-0.00".
func TestBuildRunSummary_Unchanged(t *testing.T) {
	t.Parallel()
	open := []Recommendation{
		{Key: "a", Kind: KindOrphan, TargetResourceID: "t1", Savings: 0.1, Currency: "EUR"},
		{Key: "b", Kind: KindOrphan, TargetResourceID: "t2", Savings: 0.2, Currency: "EUR"},
	}
	got, err := BuildRunSummary(&PreviousRun{RunID: "run-1", HeadlineAmount: 0.3}, ChangeSet{}, open, "EUR")
	if err != nil {
		t.Fatalf("BuildRunSummary: %v", err)
	}
	other := got.OtherAmount()
	if got.HeadlineTo != 0.3 || other != 0 || math.Signbit(other) || got.NewAmount != 0 || got.ResolvedAmount != 0 {
		t.Errorf("summary = %+v other %v, want 0.3 -> 0.3 and other exactly 0", got, other)
	}
}

// TestBuildRunSummary_ForeignAndContextCounts: one counted, one foreign, one context and
// one kept new finding. Only the counted one is summed; foreign and context are counted
// in their own fields; the kept one is in the keys only.
func TestBuildRunSummary_ForeignAndContextCounts(t *testing.T) {
	t.Parallel()
	open := []Recommendation{
		{Key: "k", Kind: KindOrphan, TargetResourceID: "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/keep",
			Savings: 50, Currency: "PLN", KeptByTag: true},
		{Key: "c", Kind: KindOrphan, TargetResourceID: "t-c", Savings: 20, Currency: "PLN"},
		{Key: "f", Kind: KindUnderReserved, TargetResourceID: "t-f", Savings: 9, Currency: "USD"},
		{Key: "x", Kind: KindSavingsPlanContext, TargetResourceID: "synthetic://savings-plan/Shared/x", Savings: 7, Currency: "PLN"},
	}
	changes := ChangeSet{New: []FindingChange{
		{Key: "k", Kind: KindOrphan, Savings: 50, Currency: "PLN", Kept: true},
		{Key: "c", Kind: KindOrphan, Savings: 20, Currency: "PLN"},
		{Key: "f", Kind: KindUnderReserved, Savings: 9, Currency: "USD"},
		{Key: "x", Kind: KindSavingsPlanContext, Savings: 7, Currency: "PLN"},
	}}
	got, err := BuildRunSummary(&PreviousRun{RunID: "run-1", HeadlineAmount: 0}, changes, open, "PLN")
	if err != nil {
		t.Fatalf("BuildRunSummary: %v", err)
	}
	if got.HeadlineTo != 20 || got.NewAmount != 20 || got.NewForeign != 1 || got.NewContext != 1 || len(got.NewKeys) != 4 {
		t.Errorf("summary = %+v, want headline 20, new 20, 1 foreign, 1 context, 4 keys", got)
	}
	// *_count = keys − foreign − context: the counted one and the kept one.
	if n := len(got.NewKeys) - got.NewForeign - got.NewContext; n != 2 {
		t.Errorf("new count = %d, want 2", n)
	}
	if got.OtherAmount() != 0 {
		t.Errorf("other = %v, want 0", got.OtherAmount())
	}
}

// TestBuildRunSummary_BlankCurrencyFails: a changed finding with no currency fails, it is
// never defaulted.
func TestBuildRunSummary_BlankCurrencyFails(t *testing.T) {
	t.Parallel()
	changes := ChangeSet{New: []FindingChange{{Key: "a", Kind: KindOrphan, Savings: 1}}}
	if _, err := BuildRunSummary(nil, changes, nil, "EUR"); err == nil {
		t.Fatal("BuildRunSummary with a blank-currency change: want error, got nil")
	}
}

// TestSummaryLine_JPY: a 0-digit currency prints whole amounts with the code, and the
// context count is appended.
func TestSummaryLine_JPY(t *testing.T) {
	t.Parallel()
	s := RunSummary{
		PreviousRunID: "run-1", Currency: "JPY", HeadlineFrom: 1000, HeadlineTo: 3150,
		NewKeys: []string{"a", "b"}, NewAmount: 2150, NewContext: 1,
		ReopenedKeys: []string{}, ResolvedKeys: []string{},
	}
	want := "Since last sync: 1 new (2150 JPY) (+1 context), 0 reopened (0 JPY), 0 resolved (0 JPY), headline 1000 JPY → 3150 JPY (0 JPY from changed amounts and overlaps)"
	if got := SummaryLine(s); got != want {
		t.Errorf("SummaryLine =\n %q\nwant\n %q", got, want)
	}
}
