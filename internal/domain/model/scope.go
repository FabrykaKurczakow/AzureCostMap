package model

import (
	"sort"
	"strings"
)

// ScopeCoverage is the result of comparing the subscriptions the SP can see
// against the configured expectation.
type ScopeCoverage struct {
	// Visible is the lowercased set of subscription ids the SP enumerated,
	// minus the denylist.
	Visible []string
	// Missing is expected-minus-visible: subscriptions we expected to crawl but
	// the SP cannot see (warn).
	Missing []string
	// Unexpected is visible-minus-expected: subscriptions visible but not in the
	// expected set (informational; only meaningful when an expected set is set).
	Unexpected []string
	// States maps each visible (non-denied) lowercased subscription id to its
	// authoritative state (Enabled/Disabled/…) from the SP enumeration, used to
	// enrich the :Subscription nodes.
	States map[string]string
}

// Empty reports whether the SP saw no subscriptions at all after denylist
// filtering — a fail-loud condition (the graph would be empty).
func (s ScopeCoverage) Empty() bool {
	return len(s.Visible) == 0
}

// ComputeScopeCoverage filters the SP-visible subscriptions by the denylist and
// diffs them against the expected set. All comparisons are on lowercased ids.
// An empty expected set means "no explicit expectation" — Missing/Unexpected
// stay empty and only the empty-visible check can fail.
func ComputeScopeCoverage(visible []Subscription, expected, deny []string) ScopeCoverage {
	denySet := lowerSet(deny)
	expectedSet := lowerSet(expected)

	visibleSet := make(map[string]struct{})
	states := make(map[string]string)
	for _, sub := range visible {
		id := strings.ToLower(sub.SubscriptionID)
		if id == "" {
			continue
		}
		if _, denied := denySet[id]; denied {
			continue
		}
		visibleSet[id] = struct{}{}
		states[id] = sub.State
	}

	cov := ScopeCoverage{Visible: keys(visibleSet), States: states}

	if len(expectedSet) > 0 {
		for id := range expectedSet {
			if _, denied := denySet[id]; denied {
				continue
			}
			if _, ok := visibleSet[id]; !ok {
				cov.Missing = append(cov.Missing, id)
			}
		}
		for id := range visibleSet {
			if _, ok := expectedSet[id]; !ok {
				cov.Unexpected = append(cov.Unexpected, id)
			}
		}
	}

	sort.Strings(cov.Visible)
	sort.Strings(cov.Missing)
	sort.Strings(cov.Unexpected)
	return cov
}

// lowerSet builds a set of lowercased, non-empty values.
func lowerSet(vals []string) map[string]struct{} {
	out := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}

// keys returns the keys of a set.
func keys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}
