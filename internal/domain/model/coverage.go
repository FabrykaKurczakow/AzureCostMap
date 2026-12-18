package model

import (
	"fmt"
	"sort"
)

// Check ids: one per detector that reports a coverage record.
const (
	CheckOrphanDisk          = "orphan-disk"
	CheckOrphanPublicIP      = "orphan-public-ip"
	CheckOrphanLoadBalancer  = "orphan-load-balancer"
	CheckOrphanSnapshot      = "orphan-snapshot"
	CheckDiskRetier          = "disk-retier"
	CheckReservationEstimate = "reservation-estimate"
	CheckReservationWaste    = "reservation-waste"
	CheckSavingsPlanContext  = "savings-plan-context"
	CheckAdvisor             = "advisor"
)

// Skip reasons: why a check examined a resource (or row) but did not evaluate it. An
// evaluated resource is either flagged (a finding) or not flagged (it passed).
const (
	// SkipReservationCovered: a reservation line covers the resource in the period. A
	// covered disk gets no disk-retier finding (moving it off the reserved tier would
	// strand the reservation); a covered resource needs no reservation estimate.
	SkipReservationCovered = "reservation-covered"
	// SkipSavingsPlanCovered: a VM or VMSS with a savings-plan line gets no
	// reservation-estimate finding (it would be a second commitment on the same usage).
	SkipSavingsPlanCovered = "savings-plan-covered"

	// SkipOSDisk: an OS disk (LUN < 0). Re-tiering evaluates data disks only.
	SkipOSDisk = "os-disk"
	// SkipNoMetric: the disk has no :DiskMetric from this run.
	SkipNoMetric = "no-metric"
	// SkipNotPremiumV1: the disk is not Premium SSD v1, the only re-tier source.
	SkipNotPremiumV1 = "not-premium-v1"
	// SkipBursting: bursting is enabled (v2 has none, and a v1 downsize can cross the
	// 512 GiB bursting boundary).
	SkipBursting = "bursting"
	// SkipHostCache: ReadWrite host caching hides the load behind the cache.
	SkipHostCache = "host-cache"
	// SkipNoTier: no P-tier derivable (unknown size, or larger than P80 with no tier).
	SkipNoTier = "no-tier"
	// SkipUnknownIOPS: the provisioned IOPS are unknown, so the observed need is too.
	SkipUnknownIOPS = "unknown-iops"
	// SkipNoCost: the resource's cost lines in the period sum to 0 or less, so any
	// saving would be 0.
	SkipNoCost = "no-cost"
	// SkipNoRegion: the resource has no location, so no regional price can be read.
	SkipNoRegion = "no-region"
	// SkipNoRetailPrice: the retail sheet has no usable price (no reservation row for
	// the SKU and region, or a current tier priced at 0).
	SkipNoRetailPrice = "no-retail-price"
	// SkipUnsupportedSKU: the SKU cannot be reserved or priced by the check (no SKU or
	// series on the resource, a non-reservable disk tier or ZRS, an unknown type).
	SkipUnsupportedSKU = "unsupported-sku"
	// SkipDuplicate: a savings-plan API row that repeats a row already counted (a
	// Shared-scope recommendation is returned once per subscription; one finding).
	SkipDuplicate = "duplicate"
)

// Coverage is one check's record for a sync run: how many resources (or API rows) it
// examined, and how each landed. Every examined item lands in exactly one of Flagged
// (the check emitted a finding), NotFlagged (evaluated, no finding) or one Skipped
// reason (examined but not evaluated). Counts are per detector, before overlap
// resolution and Advisor precedence. A check that failed or did not run has no record.
type Coverage struct {
	Check      string
	Examined   int
	Flagged    int
	NotFlagged int
	Skipped    []CoverageSkip // sorted by Reason
}

// CoverageSkip is the number of examined items a check skipped for one reason.
type CoverageSkip struct {
	Reason string
	Count  int
}

// CoverageTally accumulates one check's outcomes while its detector runs.
type CoverageTally struct {
	check      string
	flagged    int
	notFlagged int
	skipped    map[string]int
}

// NewCoverageTally starts an empty tally for check.
func NewCoverageTally(check string) *CoverageTally {
	return &CoverageTally{check: check, skipped: make(map[string]int)}
}

// Flag records an examined item the check emitted a finding for.
func (t *CoverageTally) Flag() { t.flagged++ }

// Pass records an examined item the check evaluated without a finding.
func (t *CoverageTally) Pass() { t.notFlagged++ }

// Skip records an examined item the check did not evaluate, for reason.
func (t *CoverageTally) Skip(reason string) { t.skipped[reason]++ }

// Coverage returns the record. examined is the size of the population the detector
// read, counted independently of the outcomes; Balanced reports whether it equals the
// outcomes' sum, so a code path that drops an item without recording it is caught.
func (t *CoverageTally) Coverage(examined int) Coverage {
	c := Coverage{Check: t.check, Examined: examined, Flagged: t.flagged, NotFlagged: t.notFlagged}
	for reason, n := range t.skipped {
		c.Skipped = append(c.Skipped, CoverageSkip{Reason: reason, Count: n})
	}
	sort.Slice(c.Skipped, func(i, j int) bool { return c.Skipped[i].Reason < c.Skipped[j].Reason })
	return c
}

// Balanced returns an error when the record's outcomes (flagged + not flagged + every
// skip) do not sum to Examined. Sync drops an unbalanced record and logs the error: a
// counting bug must not block the findings, and a check without a record leaves its
// prior findings untouched.
func (c Coverage) Balanced() error {
	sum := c.Flagged + c.NotFlagged
	for _, s := range c.Skipped {
		sum += s.Count
	}
	if sum != c.Examined {
		return fmt.Errorf("coverage for %s: %d examined but %d recorded", c.Check, c.Examined, sum)
	}
	return nil
}

// UI kinds: the web Optimization view's kind ids (web/src/lib/optimization.ts KINDS). A
// check whose findings have no per-kind view shows only in the unified view, UIKindAll.
const (
	UIKindAll                 = "all"
	UIKindOrphan              = "orphan"
	UIKindDiskRetier          = "disk-retier"
	UIKindReservationResource = "reservation-resource"
	UIKindReservationWaste    = "reservation-waste"
)

// checkKinds maps each check to the recommendation kind it emits (the sweep and the
// per-kind envelopes use it) and the UI kind that shows its coverage.
var checkKinds = map[string]struct{ kind, ui string }{
	CheckOrphanDisk:          {KindOrphan, UIKindOrphan},
	CheckOrphanPublicIP:      {KindOrphan, UIKindOrphan},
	CheckOrphanLoadBalancer:  {KindOrphan, UIKindOrphan},
	CheckOrphanSnapshot:      {KindOrphan, UIKindOrphan},
	CheckDiskRetier:          {KindDiskRetier, UIKindDiskRetier},
	CheckReservationEstimate: {KindUnderReservedResource, UIKindReservationResource},
	CheckReservationWaste:    {KindReservationWaste, UIKindReservationWaste},
	CheckSavingsPlanContext:  {KindSavingsPlanContext, UIKindAll},
	CheckAdvisor:             {KindUnderReserved, UIKindAll},
}

// CheckKind returns the recommendation kind check emits ("" for an unknown check).
func CheckKind(check string) string { return checkKinds[check].kind }

// CheckUIKind returns the UI kind that shows check's coverage ("" for an unknown check).
func CheckUIKind(check string) string { return checkKinds[check].ui }

// SweepKinds returns the sorted recommendation kinds the stale sweep may touch this run:
// a kind qualifies only when every check that emits it has
// a record in coverage. A check that failed, did not run or whose record was dropped
// keeps its kind out, so none of its findings are falsely resolved; four orphan checks
// share one kind, so one missing orphan record protects all orphan findings.
func SweepKinds(coverage []Coverage) []string {
	have := make(map[string]bool, len(coverage))
	for _, c := range coverage {
		have[c.Check] = true
	}
	complete := map[string]bool{}
	for check, k := range checkKinds {
		if ok, seen := complete[k.kind]; seen && !ok {
			continue
		}
		complete[k.kind] = have[check]
	}
	kinds := make([]string, 0, len(complete))
	for kind, ok := range complete {
		if ok {
			kinds = append(kinds, kind)
		}
	}
	sort.Strings(kinds)
	return kinds
}

// MappedKinds returns the sorted recommendation kinds some check emits.
func MappedKinds() []string {
	seen := map[string]bool{}
	kinds := make([]string, 0, len(checkKinds))
	for _, k := range checkKinds {
		if !seen[k.kind] {
			seen[k.kind] = true
			kinds = append(kinds, k.kind)
		}
	}
	sort.Strings(kinds)
	return kinds
}

// SweepsUnmapped reports whether sweepKinds holds every mapped kind, i.e. every check
// has a record this run. Only then does the sweep also stale open findings of kinds no
// check emits (retired or unknown kinds): with every check evaluated, nothing
// still running could re-emit them.
func SweepsUnmapped(sweepKinds []string) bool {
	have := make(map[string]bool, len(sweepKinds))
	for _, k := range sweepKinds {
		have[k] = true
	}
	for _, k := range MappedKinds() {
		if !have[k] {
			return false
		}
	}
	return true
}

// SkippedCount returns the count recorded under reason (0 when absent).
func (c Coverage) SkippedCount(reason string) int {
	for _, s := range c.Skipped {
		if s.Reason == reason {
			return s.Count
		}
	}
	return 0
}
