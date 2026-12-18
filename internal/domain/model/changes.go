package model

import (
	"fmt"
	"time"
)

// FindingChange is one finding whose lifecycle moved in a sync: its key, kind and the
// saving it carried then. A new or reopened finding carries the value this run wrote; a
// resolved one the value last stored before the sweep staled it. Kept is KeptDeleteType
// of the finding (as written, or as last stored): kept delete-type findings are never in
// the headline, so the sums leave them out.
type FindingChange struct {
	Key      string
	Kind     string
	Savings  float64
	Currency string
	Kept     bool
}

// ChangeSet is what one findings upsert changed. New: written open with no prior node.
// Reopened: written open over a stale node. Resolved: an open node the sweep staled.
// A finding written open over an open node, and every evaluated-empty marker, is in
// none of the three.
type ChangeSet struct {
	New      []FindingChange
	Reopened []FindingChange
	Resolved []FindingChange
}

// PreviousRun is the baseline a run summary compares against: the newest earlier
// :SyncRun that carries a summary, and the headline it stored.
type PreviousRun struct {
	RunID          string
	HeadlineAmount float64
}

// RunSummary is the change summary a sync whose checks ran stores on its :SyncRun.
// Amounts are in Currency, the estate currency, rounded to its minor unit. NewAmount,
// ReopenedAmount and ResolvedAmount sum only the findings of each set that the headline
// could count (BucketCounted, not kept); foreign-currency and context findings are in
// the key lists but never summed. On a first run (no previous run with a summary)
// PreviousRunID is "" and HeadlineFrom is 0.
//
// NewForeign/ReopenedForeign/ResolvedForeign count each set's BucketForeign keys and
// NewContext/ReopenedContext/ResolvedContext its BucketContext keys; they are stored on
// :SyncRun, so the CLI line and GET /api/changes count from the same numbers. Currency
// is not stored: serve reads the estate currency from the tenant.
type RunSummary struct {
	FirstRun        bool
	PreviousRunID   string
	Currency        Currency
	HeadlineFrom    float64
	HeadlineTo      float64
	OpenCount       int
	NewKeys         []string
	ReopenedKeys    []string
	ResolvedKeys    []string
	NewAmount       float64
	ReopenedAmount  float64
	ResolvedAmount  float64
	NewForeign      int
	ReopenedForeign int
	ResolvedForeign int
	NewContext      int
	ReopenedContext int
	ResolvedContext int
}

// RunChanges is a stored run summary read back for serving (GET /api/changes): the run,
// its summary, and the new / reopened / resolved findings read by key as they are
// stored now (resolved ones stale, with their last saving). A key whose node no longer
// exists is left out of the lists.
type RunChanges struct {
	RunID     string
	Timestamp time.Time
	Summary   RunSummary
	New       []RecommendationRecord
	Reopened  []RecommendationRecord
	Resolved  []RecommendationRecord
}

// OtherAmount is the headline movement the three sets do not explain: changed amounts on
// findings that stayed open, overlap resolution and kept findings. It is defined so the
// four parts always add up: (HeadlineTo − HeadlineFrom) − (NewAmount + ReopenedAmount −
// ResolvedAmount), rounded to Currency's minor unit. Meaningless on a first run.
func (s RunSummary) OtherAmount() float64 {
	return RoundMinor((s.HeadlineTo-s.HeadlineFrom)-(s.NewAmount+s.ReopenedAmount-s.ResolvedAmount), s.Currency)
}

// BuildRunSummary builds a run's summary from the previous run (nil = first run), the
// upsert's change set, the open findings after the upsert and sweep, and the estate
// currency. The headline is model.Headline over open. A change with no valid currency
// fails. PURE.
func BuildRunSummary(prev *PreviousRun, changes ChangeSet, open []Recommendation, estate Currency) (RunSummary, error) {
	h, err := Headline(open, estate)
	if err != nil {
		return RunSummary{}, fmt.Errorf("computing run headline: %w", err)
	}
	s := RunSummary{
		FirstRun:     prev == nil,
		Currency:     estate,
		HeadlineTo:   RoundMinor(h.Total, estate),
		OpenCount:    len(open),
		NewKeys:      changeKeys(changes.New),
		ReopenedKeys: changeKeys(changes.Reopened),
		ResolvedKeys: changeKeys(changes.Resolved),
	}
	sets := []struct {
		cs               []FindingChange
		amount           *float64
		foreign, context *int
	}{
		{changes.New, &s.NewAmount, &s.NewForeign, &s.NewContext},
		{changes.Reopened, &s.ReopenedAmount, &s.ReopenedForeign, &s.ReopenedContext},
		{changes.Resolved, &s.ResolvedAmount, &s.ResolvedForeign, &s.ResolvedContext},
	}
	for _, set := range sets {
		var total float64
		for _, c := range set.cs {
			b, err := ClassifyFinding(Recommendation{Key: c.Key, Kind: c.Kind, Currency: c.Currency}, estate)
			if err != nil {
				return RunSummary{}, fmt.Errorf("classifying changed finding: %w", err)
			}
			switch {
			case b == BucketForeign:
				*set.foreign++
			case b == BucketContext:
				*set.context++
			case !c.Kept:
				total += c.Savings
			}
		}
		*set.amount = RoundMinor(total, estate)
	}
	if prev != nil {
		s.PreviousRunID, s.HeadlineFrom = prev.RunID, RoundMinor(prev.HeadlineAmount, estate)
	}
	return s, nil
}

// SummaryLine renders a run summary as the one-line "since last sync" text that the CLI
// prints and the webhook posts. The four headline parts always add up:
// other = (to − from) − (new + reopened − resolved). PURE.
func SummaryLine(s RunSummary) string {
	money := func(v float64) string { return FormatMoney(v, s.Currency) }
	if s.FirstRun {
		return fmt.Sprintf("First sync with checks: headline %s, %d open findings", money(s.HeadlineTo), s.OpenCount)
	}
	return fmt.Sprintf("Since last sync: %s, %s, %s, headline %s → %s (%s from changed amounts and overlaps)",
		changePart("new", len(s.NewKeys), s.NewForeign, s.NewContext, money(s.NewAmount)),
		changePart("reopened", len(s.ReopenedKeys), s.ReopenedForeign, s.ReopenedContext, money(s.ReopenedAmount)),
		changePart("resolved", len(s.ResolvedKeys), s.ResolvedForeign, s.ResolvedContext, money(s.ResolvedAmount)),
		money(s.HeadlineFrom), money(s.HeadlineTo), money(s.OtherAmount()))
}

// changePart renders one change set as "N label (X)", N counting the estate-currency
// findings of counted kinds only, with " (+M foreign-currency)" and " (+K context)"
// appended when the set has such findings (never summed into X).
func changePart(label string, keys, foreign, context int, sum string) string {
	part := fmt.Sprintf("%d %s (%s)", keys-foreign-context, label, sum)
	if foreign > 0 {
		part += fmt.Sprintf(" (+%d foreign-currency)", foreign)
	}
	if context > 0 {
		part += fmt.Sprintf(" (+%d context)", context)
	}
	return part
}

// changeKeys returns the keys of cs; never nil.
func changeKeys(cs []FindingChange) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Key)
	}
	return out
}
