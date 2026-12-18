package model

import (
	"strings"
	"time"
)

// IsPublicIPAddress reports whether resourceType is an Azure public IP address
// (microsoft.network/publicipaddresses), matched case-insensitively.
func IsPublicIPAddress(resourceType string) bool {
	return strings.EqualFold(resourceType, "microsoft.network/publicipaddresses")
}

// IsLoadBalancer reports whether resourceType is an Azure load balancer
// (microsoft.network/loadbalancers), matched case-insensitively.
func IsLoadBalancer(resourceType string) bool {
	return strings.EqualFold(resourceType, "microsoft.network/loadbalancers")
}

// IsSnapshot reports whether resourceType is an Azure managed-disk snapshot
// (microsoft.compute/snapshots), matched case-insensitively.
func IsSnapshot(resourceType string) bool {
	return strings.EqualFold(resourceType, "microsoft.compute/snapshots")
}

// IsUnassociatedPublicIP reports whether a resource is an unassociated public-IP
// orphan candidate: it is a public IP AND the unassociated signal is set (the IP
// has no ipConfiguration and no NAT gateway). The signal is computed in the ARG
// projection; this predicate re-gates it on the type so a non-IP can never leak in.
func IsUnassociatedPublicIP(resourceType string, unassociated bool) bool {
	return IsPublicIPAddress(resourceType) && unassociated
}

// IsEmptyLoadBalancer reports whether a resource is an empty-load-balancer orphan
// candidate: it IS a load balancer AND has zero backend pools AND zero inbound
// rules AND zero outbound rules. This is a conservative AND — a load balancer
// providing outbound NAT, or carrying any inbound rule, or holding any backend
// pool is NOT empty. The conservatism is deliberate: a false "delete" on an in-use
// load balancer is worse than missing one. The backend-pool count is the count of
// pool OBJECTS, not their member IP-configs, because ARG cannot fold per-member
// counts without row fan-out. This rule is not yet verified against real ARG data.
func IsEmptyLoadBalancer(resourceType string, backendPoolCount, inboundRuleCount, outboundRuleCount int64) bool {
	return IsLoadBalancer(resourceType) && backendPoolCount == 0 && inboundRuleCount == 0 && outboundRuleCount == 0
}

// IsStaleOrPremiumSnapshot reports whether a resource is a stale-or-premium snapshot
// orphan candidate: it is a snapshot AND either its SKU tier is Premium (flagged
// regardless of age, because a Premium snapshot is the costly tier) OR its age could
// be determined (ageOK) and is at least minDays. Matching of the tier is
// case-insensitive.
func IsStaleOrPremiumSnapshot(resourceType, skuTier string, ageDays float64, ageOK bool, minDays float64) bool {
	return IsSnapshot(resourceType) &&
		(strings.EqualFold(skuTier, "Premium") || (ageOK && ageDays >= minDays))
}

// SnapshotAgeDays returns how long a snapshot has existed, in days, and whether an
// age could be determined at all.
//
// Resolution order (mirrors UnattachedAgeDays):
//   - If timeCreated parses as RFC3339, the age is now minus that timestamp (the
//     authoritative signal: Azure stamps it at snapshot creation).
//   - Else, if firstSeen is non-zero, the age falls back to now minus firstSeen.
//     This is DELIBERATELY conservative: a snapshot first observed in this run has
//     an age near zero, so a brand-new-to-the-graph snapshot with no Azure timestamp
//     never clears a positive day threshold and is not prematurely flagged.
//   - Else (no timestamp AND a zero firstSeen), ok is false and days is 0: the age
//     is unknown and the caller must not flag the snapshot on age alone.
func SnapshotAgeDays(timeCreated string, firstSeen, now time.Time) (days float64, ok bool) {
	if parsed, err := time.Parse(time.RFC3339, timeCreated); err == nil {
		return now.Sub(parsed).Hours() / 24, true
	}
	if !firstSeen.IsZero() {
		return now.Sub(firstSeen).Hours() / 24, true
	}
	return 0, false
}

// PublicIPCandidate is one public IP returned by the store's orphan scan, carrying
// the scalar signals the detector needs plus the IP's per-line cost amounts and
// their currencies. CostAmounts and CostCurrencies are PARALLEL raw per-cost-line
// values (one entry per :CostLine the IP incurs in the billing period), NOT a
// pre-summed figure: the service sums them through model.Money so the sum is
// currency-checked and drift-free.
type PublicIPCandidate struct {
	ResourceID     string
	Name           string
	Unassociated   bool
	SKUName        string
	SubscriptionID string
	ResourceGroup  string
	FirstSeenAt    time.Time
	CostAmounts    []float64
	CostCurrencies []string
}

// LoadBalancerCandidate is one load balancer returned by the store's orphan scan,
// carrying the scalar backend-pool / inbound-rule / outbound-rule counts the detector
// needs plus the LB's per-line cost amounts and their currencies. CostAmounts and
// CostCurrencies are PARALLEL raw per-cost-line values (one entry per :CostLine the LB
// incurs in the billing period), NOT a pre-summed figure: the service sums them
// through model.Money so the sum is currency-checked and drift-free.
type LoadBalancerCandidate struct {
	ResourceID        string
	Name              string
	BackendPoolCount  int64
	InboundRuleCount  int64
	OutboundRuleCount int64
	SubscriptionID    string
	ResourceGroup     string
	FirstSeenAt       time.Time
	CostAmounts       []float64
	CostCurrencies    []string
}

// SnapshotCandidate is one managed-disk snapshot returned by the store's orphan
// scan, carrying the scalar signals the detector needs plus the snapshot's per-line
// cost amounts and their currencies. CostAmounts and CostCurrencies are PARALLEL
// raw per-cost-line values (one entry per :CostLine the snapshot incurs in the
// billing period), NOT a pre-summed figure: the service sums them through
// model.Money so the sum is currency-checked and drift-free.
type SnapshotCandidate struct {
	ResourceID  string
	Name        string
	TimeCreated string
	SKUTier     string
	// SourceDiskID is the ARM id of the disk the snapshot was taken from; it is only
	// copied into the finding detail. Detecting that a snapshot's source disk no
	// longer exists needs a graph join that is not built.
	SourceDiskID   string
	SubscriptionID string
	ResourceGroup  string
	FirstSeenAt    time.Time
	CostAmounts    []float64
	CostCurrencies []string
}
