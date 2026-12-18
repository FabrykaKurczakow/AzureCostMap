package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// NotificationItemLimit is how many new, reopened and resolved findings a sync
// notification lists each; the rest are counted as "+N more".
const NotificationItemLimit = 5

// Notification is what sync posts to the optional webhook: the
// run's summary sentence (SummaryLine) and up to NotificationItemLimit new, reopened and
// resolved findings each (estate currency first, then largest saving), rendered "kind ·
// name · amount". The More counts are the findings of each set not listed.
type Notification struct {
	Summary      string
	New          []string
	Reopened     []string
	Resolved     []string
	MoreNew      int
	MoreReopened int
	MoreResolved int
}

// Lines renders the notification as plain text lines: the summary, then a "New:",
// "Reopened:" and "Resolved:" block, each only when it has items or a remainder, of
// "• item" lines and a "+N more" line.
func (n Notification) Lines() []string {
	lines := []string{n.Summary}
	section := func(title string, items []string, more int) {
		if len(items) == 0 && more == 0 {
			return
		}
		lines = append(lines, title)
		for _, it := range items {
			lines = append(lines, "• "+it)
		}
		if more > 0 {
			lines = append(lines, fmt.Sprintf("+%d more", more))
		}
	}
	section("New:", n.New, n.MoreNew)
	section("Reopened:", n.Reopened, n.MoreReopened)
	section("Resolved:", n.Resolved, n.MoreResolved)
	return lines
}

// BuildNotification builds the webhook message of a run from its summary (as built in
// memory, so the currency and the foreign/context counts are set) and the new, reopened and resolved findings read
// back by key. The remainders count against the summary's key lists, so a finding the
// read-back missed is still counted. PURE.
func BuildNotification(s RunSummary, newRecs, reopenedRecs, resolvedRecs []RecommendationRecord) Notification {
	n := Notification{Summary: SummaryLine(s)}
	n.New, n.MoreNew = notificationItems(newRecs, len(s.NewKeys), s.Currency)
	n.Reopened, n.MoreReopened = notificationItems(reopenedRecs, len(s.ReopenedKeys), s.Currency)
	n.Resolved, n.MoreResolved = notificationItems(resolvedRecs, len(s.ResolvedKeys), s.Currency)
	return n
}

// notificationItems renders up to NotificationItemLimit of recs: estate-currency
// findings of counted kinds first (kept included), then foreign-currency findings (a
// foreign amount is native, not comparable), then context findings; within a group
// largest saving, then key. It returns how many of the set's total findings were left
// out.
func notificationItems(recs []RecommendationRecord, total int, estate Currency) (items []string, more int) {
	sorted := slices.Clone(recs)
	slices.SortFunc(sorted, func(a, b RecommendationRecord) int {
		if c := cmp.Compare(notificationRank(a, estate), notificationRank(b, estate)); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Savings, a.Savings); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	for _, r := range sorted[:min(len(sorted), NotificationItemLimit)] {
		items = append(items, fmt.Sprintf("%s · %s · %s", r.Kind, notificationName(r.TargetResourceID), FormatMoney(r.Savings, Currency(r.Currency))))
	}
	return items, max(0, max(total, len(sorted))-len(items))
}

// notificationRank orders a finding's bucket for listing: counted 0, foreign 1, context
// 2. A finding with no valid currency (impossible once ingest validates) ranks with the
// foreign ones rather than being hidden.
func notificationRank(r RecommendationRecord, estate Currency) int {
	b, err := ClassifyFinding(Recommendation{Key: r.Key, Kind: r.Kind, Currency: r.Currency}, estate)
	if err != nil {
		return int(BucketForeign)
	}
	return int(b)
}

// notificationName shortens a finding target: CostOnlyStubName (last segment, or
// "Reservation <guid8>" for a reservation order), except a savings-plan context target
// (BenefitContextTargetID), whose last segment is only the term, becomes
// "savings plan <sku> <term>". A target with an empty last segment is kept whole.
func notificationName(target string) string {
	if rest, ok := strings.CutPrefix(target, "synthetic://savings-plan/"); ok {
		if parts := strings.Split(rest, "/"); len(parts) >= 2 {
			return "savings plan " + parts[len(parts)-2] + " " + parts[len(parts)-1]
		}
	}
	if name := CostOnlyStubName(target); name != "" {
		return name
	}
	return target
}
