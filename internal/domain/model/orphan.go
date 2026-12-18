package model

import (
	"strings"
	"time"
)

// IsManagedDisk reports whether resourceType is an Azure managed disk
// (microsoft.compute/disks), matched case-insensitively.
func IsManagedDisk(resourceType string) bool {
	return strings.EqualFold(resourceType, "microsoft.compute/disks")
}

// IsUnattachedDisk reports whether a managed disk is currently unattached, judged
// solely by its lease state: diskState == "Unattached" (case-insensitive) is
// Azure's authoritative "not attached to a VM" signal. Note that "Reserved" means
// the disk is attached to a stopped-deallocated VM (still in use, NOT an orphan),
// so only "Unattached" qualifies. The managedBy property is NOT used: it is empty
// at the ARG source for disks (verified against real ARG data), so it is not a
// usable attachment signal.
func IsUnattachedDisk(diskState string) bool {
	return strings.EqualFold(strings.TrimSpace(diskState), "Unattached")
}

// IsExcludedDiskState reports whether a disk's lease state means it is
// LEGITIMATELY temporarily detached rather than orphaned. ActiveSAS and
// ActiveUpload denote an in-flight export (SAS download) or upload: the disk is
// detached by design while the transfer runs, so it must NOT be flagged as an
// orphan. Matching is case-insensitive.
func IsExcludedDiskState(diskState string) bool {
	return strings.EqualFold(diskState, "ActiveSAS") || strings.EqualFold(diskState, "ActiveUpload")
}

// IsASRDisk reports whether a disk NAME matches the Azure Site Recovery
// replica/seed-disk naming convention. ASR replica and seed disks are detached by
// design (they back a replication target, not a running VM), so they must NOT be
// flagged as orphans. This is a NAME heuristic and may need
// tuning as ASR naming evolves; the markers are: contains "asr-replica", prefix
// "ms-asr-", or contains "-asrseeddisk" (all matched case-insensitively).
func IsASRDisk(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "asr-replica") ||
		strings.HasPrefix(n, "ms-asr-") ||
		strings.Contains(n, "-asrseeddisk")
}

// IsOrphanDiskCandidate reports whether a resource is an unattached managed-disk
// orphan candidate: it is a managed disk AND unattached AND not in an excluded
// (active-transfer) lease state AND not an ASR replica/seed disk. The excluded
// states and ASR names are carved out because those disks are legitimately
// detached and deleting them would be destructive.
func IsOrphanDiskCandidate(resourceType, diskState, name string) bool {
	return IsManagedDisk(resourceType) &&
		IsUnattachedDisk(diskState) &&
		!IsExcludedDiskState(diskState) &&
		!IsASRDisk(name)
}

// UnattachedAgeDays returns how long a disk has been unattached, in days, and
// whether an age could be determined at all.
//
// Resolution order:
//   - If lastOwnershipUpdateTime parses as RFC3339, the age is now minus that
//     timestamp (the authoritative signal: Azure stamps it on the last
//     attach/detach).
//   - Else, if firstSeen is non-zero, the age falls back to now minus firstSeen.
//     This is DELIBERATELY conservative: a disk first observed in this run has an
//     age near zero, so a brand-new-to-the-graph disk with no Azure timestamp
//     never clears a positive day threshold and is not prematurely flagged.
//   - Else (no timestamp AND a zero firstSeen), ok is false and days is 0: the age
//     is unknown and the caller must not flag the disk.
func UnattachedAgeDays(lastOwnershipUpdateTime string, firstSeen, now time.Time) (days float64, ok bool) {
	if parsed, err := time.Parse(time.RFC3339, lastOwnershipUpdateTime); err == nil {
		return now.Sub(parsed).Hours() / 24, true
	}
	if !firstSeen.IsZero() {
		return now.Sub(firstSeen).Hours() / 24, true
	}
	return 0, false
}

// OrphanDiskCandidate is one managed disk returned by the store's orphan scan,
// carrying the scalar signals the detector needs plus the disk's per-line cost
// amounts and their currencies. CostAmounts and CostCurrencies are PARALLEL
// raw per-cost-line values (one entry per :CostLine the disk incurs in the billing
// period), NOT a pre-summed figure: the service sums them through model.Money so
// the sum is currency-checked and drift-free.
type OrphanDiskCandidate struct {
	ResourceID              string
	Name                    string
	ManagedBy               string
	DiskState               string
	LastOwnershipUpdateTime string
	SubscriptionID          string
	ResourceGroup           string
	FirstSeenAt             time.Time
	CostAmounts             []float64
	CostCurrencies          []string
}
