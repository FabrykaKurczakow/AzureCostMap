package model

import (
	"fmt"
	"sort"
)

// kindRank maps each finding kind to its mutual-exclusion priority — LOWER rank
// wins when several kinds land on one target. It is the authoritative encoding of
// the priority order KindViolations' doc describes and ResolveMutualExclusion
// applies: orphan (rank 0) dominates the right-sizing kinds (rank 1), which dominate
// the reservation kinds (rank 2). A kind absent from this map is treated as
// unknownKindRank, so it never outranks a known kind and is never dropped.
var kindRank = map[string]int{
	KindOrphan:                0,
	KindDiskRetier:            1,
	KindDiskCapacityRightsize: 1,
	KindVMRightsize:           1,
	KindUnderReserved:         2,
	KindUnderReservedResource: 2,
	KindReservationWaste:      2,
}

// unknownKindRank is the rank assigned to any kind absent from kindRank. It is
// deliberately larger than every known rank so an unknown kind never outranks a
// known one, yet an unknown-only target still keeps its (single) survivor.
const unknownKindRank = 99

// rankOf returns the mutual-exclusion rank of a kind, falling back to
// unknownKindRank for any kind not in kindRank.
func rankOf(kind string) int {
	if r, ok := kindRank[kind]; ok {
		return r
	}
	return unknownKindRank
}

// ResolveMutualExclusion collapses recs to EXACTLY ONE survivor per
// TargetResourceID, implementing the priority resolution that KindViolations' doc
// describes (orphan > right-sizing kinds > reservation kinds, by kindRank — lower
// rank wins). It is the resolver KindViolations only DETECTS the need for: after
// this runs, KindViolations(survivors) is guaranteed empty.
//
// Tie-breaking within the winning rank:
//   - DIFFERENT kinds at equal rank (e.g. two disk kinds on one target): the larger
//     Savings wins; on equal savings, Kind ascending is the deterministic final
//     tiebreak.
//   - The SAME kind twice on one target (an anomaly — the MERGE key is
//     sha1(kind|target), so two nodes of one (kind,target) cannot normally coexist):
//     the larger Savings is kept; the savings are NOT summed (same identity).
//
// The function is PURE: no I/O, no logging, no mutation of the input. It returns a
// non-nil slice (empty for empty/nil input) SORTED by Savings descending, then
// TargetResourceID ascending.
func ResolveMutualExclusion(recs []Recommendation) []Recommendation {
	winners := make(map[string]Recommendation, len(recs))
	for _, r := range recs {
		current, ok := winners[r.TargetResourceID]
		if !ok {
			winners[r.TargetResourceID] = r
			continue
		}
		if betterSurvivor(r, current) {
			winners[r.TargetResourceID] = r
		}
	}

	out := make([]Recommendation, 0, len(winners))
	for _, r := range winners {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Savings != out[j].Savings {
			return out[i].Savings > out[j].Savings
		}
		return out[i].TargetResourceID < out[j].TargetResourceID
	})
	return out
}

// betterSurvivor reports whether candidate should replace incumbent as the survivor
// for a target. Lower kindRank wins first; at equal rank the larger Savings wins;
// at equal savings the lexicographically smaller Kind wins as the deterministic
// final tiebreak. When candidate and incumbent share a kind (the asserted anomaly
// path — same identity (kind|target), keep-larger is correct, savings are never
// summed; no logger in the domain), the savings comparison alone keeps the larger.
func betterSurvivor(candidate, incumbent Recommendation) bool {
	cr, ir := rankOf(candidate.Kind), rankOf(incumbent.Kind)
	if cr != ir {
		return cr < ir
	}
	if candidate.Savings != incumbent.Savings {
		return candidate.Savings > incumbent.Savings
	}
	return candidate.Kind < incumbent.Kind
}

// excludedKinds are the advisory-context kinds: shown, never counted in a
// headline or a subtotal, in any currency. A savings-plan datapoint is a
// tenant-wide figure, not a per-resource saving.
var excludedKinds = map[string]bool{
	KindSavingsPlanContext: true,
}

// Bucket is where a finding lands for headline purposes.
type Bucket int

// The finding buckets ClassifyFinding assigns.
const (
	// BucketCounted is a counted kind in the estate currency: summed.
	BucketCounted Bucket = iota
	// BucketForeign is a counted kind in another currency: listed, never summed.
	BucketForeign
	// BucketContext is an excluded kind in any currency: listed, never summed.
	BucketContext
)

// ClassifyFinding places r in a bucket against the estate currency. Context is
// decided by kind alone; Foreign and Counted by comparing r.Currency with
// estate. A finding with no valid currency fails with ErrNoCurrency: it is
// never classified by default. PURE.
func ClassifyFinding(r Recommendation, estate Currency) (Bucket, error) {
	if excludedKinds[r.Kind] {
		return BucketContext, nil
	}
	ccy, err := ParseCurrency(r.Currency)
	if err != nil {
		return 0, fmt.Errorf("finding %s: %w", r.Key, err)
	}
	if ccy != estate {
		return BucketForeign, nil
	}
	return BucketCounted, nil
}

// KindViolations returns the sorted, de-duplicated set of TargetResourceIDs that
// appear under MORE THAN ONE distinct Kind across recs. It enforces "at most one
// kind per resource": a single resource must surface as exactly one finding, never
// simultaneously as (say) an orphan AND a disk-retier.
//
// PRIORITY ORDER. A multi-kind resource is collapsed to one finding by this
// precedence: orphan (KindOrphan) wins over disk-retier (KindDiskRetier), which wins
// over the reservation kinds (KindUnderReserved / KindReservationWaste). A resource
// that is an orphan needs no rightsize or reservation advice — deleting it dominates.
// ResolveMutualExclusion is the resolver that APPLIES this order (encoded in
// kindRank); this function only DETECTS which resources still need it.
//
// THIS FUNCTION ONLY DETECTS. It reports which resources are in violation; it does
// not pick a winner or drop the losers. Callers resolve with ResolveMutualExclusion
// and use this function to check that the survivors hold the rule.
//
// The result is always non-nil: a clean input returns an empty slice, never nil.
func KindViolations(recs []Recommendation) []string {
	kindsByTarget := make(map[string]map[string]struct{}, len(recs))
	for _, r := range recs {
		kinds, ok := kindsByTarget[r.TargetResourceID]
		if !ok {
			kinds = make(map[string]struct{}, 1)
			kindsByTarget[r.TargetResourceID] = kinds
		}
		kinds[r.Kind] = struct{}{}
	}

	violations := make([]string, 0)
	for target, kinds := range kindsByTarget {
		if len(kinds) > 1 {
			violations = append(violations, target)
		}
	}
	sort.Strings(violations)
	return violations
}

// TotalSavings returns the sum of every recommendation's Savings in the estate
// currency. Each rec is summed through Money starting from an estate-currency zero,
// so the total is currency-checked: a rec in another currency fails with a wrapped
// ErrCurrencyMismatch, and a rec with no valid currency fails with ErrNoCurrency.
// Nothing defaults. An empty input returns (0, nil).
func TotalSavings(recs []Recommendation, estate Currency) (float64, error) {
	moneys := make([]Money, 0, len(recs)+1)
	moneys = append(moneys, NewMoney(0, estate))
	for _, r := range recs {
		ccy, err := ParseCurrency(r.Currency)
		if err != nil {
			return 0, fmt.Errorf("totalling recommendation savings: finding %s: %w", r.Key, err)
		}
		moneys = append(moneys, NewMoney(r.Savings, ccy))
	}

	total, err := Sum(moneys...)
	if err != nil {
		return 0, fmt.Errorf("totalling recommendation savings: %w", err)
	}
	return total.Amount(), nil
}
