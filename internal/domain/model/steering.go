package model

import (
	"fmt"
	"slices"
	"strings"
)

// SteeringTagKey is the Azure tag key a resource owner uses to steer AzureCostMap's
// advice for a resource. It is matched case-insensitively. The value
// is a comma-separated flag list.
const SteeringTagKey = "azurecostmap"

// SteeringFlagKeep marks a resource as deliberately kept: its delete-type findings are
// shown as kept and left out of the headline (see Headline).
const SteeringFlagKeep = "keep"

// SteeringFlags parses the azurecostmap tag in tags. Each comma-separated flag is trimmed
// and lowercased; empty items are skipped. keep reports whether "keep" is present;
// unknown lists every other flag once, in first-seen order, for the caller to warn
// about. A tag whose key matches case-insensitively counts (keys are visited in sorted
// order so the result is deterministic); a non-string value carries no flags.
func SteeringFlags(tags map[string]any) (keep bool, unknown []string) {
	keys := make([]string, 0, 1)
	for k := range tags {
		if strings.EqualFold(k, SteeringTagKey) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		value, ok := tags[k].(string)
		if !ok {
			continue
		}
		for item := range strings.SplitSeq(value, ",") {
			flag := strings.ToLower(strings.TrimSpace(item))
			switch {
			case flag == "":
			case flag == SteeringFlagKeep:
				keep = true
			case !slices.Contains(unknown, flag):
				unknown = append(unknown, flag)
			}
		}
	}
	return keep, unknown
}

// SteeringWarning is one unknown flag on one resource's azurecostmap tag; sync logs one
// warning per (resource, flag).
type SteeringWarning struct {
	ResourceID string
	Flag       string
}

// KeptDeleteType reports whether r is set aside as kept: its resource carries
// azurecostmap=keep and its action is delete-type (an orphan whose action is delete or
// review-aks). Other advice on a kept resource still competes and counts.
func KeptDeleteType(r Recommendation) bool {
	if !r.KeptByTag {
		return false
	}
	action := ActionFor(r.Kind, r.TargetResourceID, r.AKSCluster != "")
	return action == ActionDelete || action == ActionReviewAKS
}

// HeadlineResult is the outcome of Headline.
type HeadlineResult struct {
	// Counted is the counted-kind survivors in the estate currency, ranked by
	// Savings descending.
	Counted []Recommendation
	// Foreign is the counted-kind survivors in another currency; never summed.
	Foreign []Recommendation
	// Context is the excluded-kind findings (any currency), in input order; never summed.
	Context []Recommendation
	// Kept is the kept delete-type findings, in input order; never counted, any currency.
	Kept []Recommendation
	// Total is the headline: the sum of Counted's Savings, in the estate currency.
	Total float64
}

// Headline is the one definition of the savings headline: set aside the kept
// delete-type findings (KeptDeleteType), then the context kinds, resolve overlaps
// among the rest (ResolveMutualExclusion), split the survivors into the estate
// currency and foreign currencies (ClassifyFinding), and total the former
// (TotalSavings). The kept set-aside runs first, so a kept disk's re-tier finding
// competes without the orphan it would otherwise lose to. A finding with no valid
// currency fails. All slices are non-nil. PURE.
func Headline(recs []Recommendation, estate Currency) (HeadlineResult, error) {
	out := HeadlineResult{
		Counted: make([]Recommendation, 0, len(recs)),
		Foreign: make([]Recommendation, 0),
		Context: make([]Recommendation, 0),
		Kept:    make([]Recommendation, 0),
	}
	competing := make([]Recommendation, 0, len(recs))
	for _, r := range recs {
		switch {
		case KeptDeleteType(r):
			out.Kept = append(out.Kept, r)
		case excludedKinds[r.Kind]:
			out.Context = append(out.Context, r)
		default:
			if _, err := ParseCurrency(r.Currency); err != nil {
				return HeadlineResult{}, fmt.Errorf("headline finding %s: %w", r.Key, err)
			}
			competing = append(competing, r)
		}
	}
	for _, r := range ResolveMutualExclusion(competing) {
		b, err := ClassifyFinding(r, estate)
		if err != nil {
			return HeadlineResult{}, fmt.Errorf("classifying headline finding: %w", err)
		}
		if b == BucketForeign {
			out.Foreign = append(out.Foreign, r)
			continue
		}
		out.Counted = append(out.Counted, r)
	}
	total, err := TotalSavings(out.Counted, estate)
	if err != nil {
		return HeadlineResult{}, fmt.Errorf("totalling headline: %w", err)
	}
	out.Total = total
	return out, nil
}
