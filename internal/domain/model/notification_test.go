package model

import (
	"fmt"
	"slices"
	"testing"
)

func rec(key, kind, target string, savings float64, ccy string) RecommendationRecord {
	return RecommendationRecord{Recommendation: Recommendation{Key: key, Kind: kind, TargetResourceID: target, Savings: savings, Currency: ccy}}
}

// TestBuildNotification_TopItemsAndLines: estate-currency findings before context, then
// largest saving (ties by key), at most five per list with the rest counted, every
// amount in its own currency, short target names, and a reopened block.
func TestBuildNotification_TopItemsAndLines(t *testing.T) {
	t.Parallel()
	var newRecs []RecommendationRecord
	for i := range 7 {
		newRecs = append(newRecs, rec(fmt.Sprintf("k%d", i), KindOrphan,
			fmt.Sprintf("/subscriptions/s/resourceGroups/rg/providers/Microsoft.Compute/disks/disk-%d", i), float64(i), "EUR"))
	}
	newRecs = append(newRecs, rec("ka", KindOrphan, "/subscriptions/s/providers/x/disks/tie", 6, "EUR"),
		rec("ku", KindSavingsPlanContext, BenefitContextTargetID("", "Shared", "standard_d2s_v5", "P1Y"), 50, "USD"))
	reopened := []RecommendationRecord{rec("ro", KindDiskRetier, "/subscriptions/s/providers/x/disks/data-01", 4.5, "EUR")}
	resolved := []RecommendationRecord{rec("r1", KindSavingsPlanContext, BenefitContextTargetID("", "Shared", "standard_d4s_v5", "P1Y"), 9.5, "USD")}
	s := RunSummary{PreviousRunID: "r0", Currency: "EUR", HeadlineFrom: 10, HeadlineTo: 20, NewKeys: make([]string, 9), ReopenedKeys: []string{"ro"},
		ResolvedKeys: []string{"r1"}, NewContext: 1, ResolvedContext: 1, NewAmount: 21, ReopenedAmount: 4.5}

	got := BuildNotification(s, newRecs, reopened, resolved).Lines()
	want := []string{
		"Since last sync: 8 new (21.00 EUR) (+1 context), 1 reopened (4.50 EUR), 0 resolved (0.00 EUR) (+1 context), headline 10.00 EUR → 20.00 EUR (-15.50 EUR from changed amounts and overlaps)",
		"New:",
		"• orphan · disk-6 · 6.00 EUR",
		"• orphan · tie · 6.00 EUR",
		"• orphan · disk-5 · 5.00 EUR",
		"• orphan · disk-4 · 4.00 EUR",
		"• orphan · disk-3 · 3.00 EUR",
		"+4 more",
		"Reopened:",
		"• disk-retier · data-01 · 4.50 EUR",
		"Resolved:",
		"• savings-plan-context · savings plan standard_d4s_v5 P1Y · 9.50 USD",
	}
	if !slices.Equal(got, want) {
		t.Errorf("lines:\n%q\nwant:\n%q", got, want)
	}
}

// TestNotificationItems_Order: estate-currency findings first (by saving), then
// foreign-currency ones, then context, whatever their amounts.
func TestNotificationItems_Order(t *testing.T) {
	t.Parallel()
	recs := []RecommendationRecord{
		rec("c", KindSavingsPlanContext, BenefitContextTargetID("", "Shared", "sku", "P1Y"), 900, "PLN"),
		rec("f", KindUnderReserved, AdvisorRecommendationTargetID("s", "Cost", "buy"), 500, "USD"),
		rec("a", KindOrphan, "/x/disks/a", 1, "PLN"),
		rec("b", KindOrphan, "/x/disks/b", 2, "PLN"),
	}
	items, more := notificationItems(recs, len(recs), "PLN")
	want := []string{
		"orphan · b · 2.00 PLN",
		"orphan · a · 1.00 PLN",
		"under-reserved · cost_buy · 500.00 USD",
		"savings-plan-context · savings plan sku P1Y · 900.00 PLN",
	}
	if !slices.Equal(items, want) || more != 0 {
		t.Errorf("items = %q more %d, want %q more 0", items, more, want)
	}
}

// TestBuildNotification_RemainderFromKeys: when the read-back finds fewer findings than
// the summary's keys (or none), the missing ones are still counted as "+N more".
func TestBuildNotification_RemainderFromKeys(t *testing.T) {
	t.Parallel()
	s := RunSummary{PreviousRunID: "r0", Currency: "EUR", NewKeys: []string{"a", "b", "c"}, ResolvedKeys: []string{"d", "e"}}
	got := BuildNotification(s, []RecommendationRecord{rec("a", KindOrphan, "/x/disks/a", 1, "EUR")}, nil, nil).Lines()
	want := []string{SummaryLine(s), "New:", "• orphan · a · 1.00 EUR", "+2 more", "Resolved:", "+2 more"}
	if !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

// TestBuildNotification_NoItems: a run without changes is the summary line alone.
func TestBuildNotification_NoItems(t *testing.T) {
	t.Parallel()
	got := BuildNotification(RunSummary{FirstRun: true, Currency: "EUR", HeadlineTo: 1, OpenCount: 2}, nil, nil, nil).Lines()
	if want := []string{"First sync with checks: headline 1.00 EUR, 2 open findings"}; !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

// TestNotificationName covers the target shapes the producers actually write.
func TestNotificationName(t *testing.T) {
	t.Parallel()
	tests := []struct{ target, want string }{
		{"/subscriptions/s/resourceGroups/rg/providers/Microsoft.Compute/disks/Disk-A", "disk-a"},
		{"/providers/Microsoft.Capacity/reservationOrders/0a1b2c3d-1111-2222-3333-444455556666", "Reservation 0a1b2c3d"},
		{AdvisorRecommendationTargetID("s", "Cost", "buy-vm-ri"), "cost_buy-vm-ri"},
		{BenefitContextTargetID("sub-1", "Single", "standard_e8s_v5", "P3Y"), "savings plan standard_e8s_v5 P3Y"},
		{"/odd/trailing/", "/odd/trailing/"},
	}
	for _, tt := range tests {
		if got := notificationName(tt.target); got != tt.want {
			t.Errorf("notificationName(%q) = %q, want %q", tt.target, got, tt.want)
		}
	}
}
