package model

import (
	"testing"
	"time"
)

func TestIsPublicIPAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		want         bool
	}{
		{"lowercase public ip", "microsoft.network/publicipaddresses", true},
		{"mixed case public ip", "Microsoft.Network/PublicIPAddresses", true},
		{"load balancer is not a public ip", "microsoft.network/loadbalancers", false},
		{"nic is not a public ip", "microsoft.network/networkinterfaces", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsPublicIPAddress(tt.resourceType); got != tt.want {
				t.Errorf("IsPublicIPAddress(%q) = %v, want %v", tt.resourceType, got, tt.want)
			}
		})
	}
}

func TestIsLoadBalancer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		want         bool
	}{
		{"lowercase load balancer", "microsoft.network/loadbalancers", true},
		{"mixed case load balancer", "Microsoft.Network/LoadBalancers", true},
		{"public ip is not a load balancer", "microsoft.network/publicipaddresses", false},
		{"nic is not a load balancer", "microsoft.network/networkinterfaces", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsLoadBalancer(tt.resourceType); got != tt.want {
				t.Errorf("IsLoadBalancer(%q) = %v, want %v", tt.resourceType, got, tt.want)
			}
		})
	}
}

func TestIsSnapshot(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		want         bool
	}{
		{"lowercase snapshot", "microsoft.compute/snapshots", true},
		{"mixed case snapshot", "Microsoft.Compute/Snapshots", true},
		{"disk is not a snapshot", "microsoft.compute/disks", false},
		{"nic is not a snapshot", "microsoft.network/networkinterfaces", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsSnapshot(tt.resourceType); got != tt.want {
				t.Errorf("IsSnapshot(%q) = %v, want %v", tt.resourceType, got, tt.want)
			}
		})
	}
}

func TestIsUnassociatedPublicIP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		unassociated bool
		want         bool
	}{
		{"unassociated public ip", "microsoft.network/publicipaddresses", true, true},
		{"associated public ip", "microsoft.network/publicipaddresses", false, false},
		{"unassociated but wrong type", "microsoft.network/networkinterfaces", true, false},
		{"unassociated load balancer type", "microsoft.network/loadbalancers", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsUnassociatedPublicIP(tt.resourceType, tt.unassociated); got != tt.want {
				t.Errorf("IsUnassociatedPublicIP(%q,%v) = %v, want %v", tt.resourceType, tt.unassociated, got, tt.want)
			}
		})
	}
}

func TestIsEmptyLoadBalancer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		resourceType      string
		backendPoolCount  int64
		inboundRuleCount  int64
		outboundRuleCount int64
		want              bool
	}{
		{"truly empty load balancer", "microsoft.network/loadbalancers", 0, 0, 0, true},
		{"outbound-only load balancer is not empty", "microsoft.network/loadbalancers", 2, 0, 1, false},
		{"outbound rules only no pools is not empty", "microsoft.network/loadbalancers", 0, 0, 1, false},
		{"inbound rules present is not empty", "microsoft.network/loadbalancers", 0, 2, 0, false},
		{"backend pool present is not empty", "microsoft.network/loadbalancers", 1, 0, 0, false},
		{"wrong type with all zero counts is not empty", "microsoft.network/networkinterfaces", 0, 0, 0, false},
		{"wrong type that looks empty is not empty", "microsoft.network/publicipaddresses", 0, 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IsEmptyLoadBalancer(tt.resourceType, tt.backendPoolCount, tt.inboundRuleCount, tt.outboundRuleCount)
			if got != tt.want {
				t.Errorf("IsEmptyLoadBalancer(%q,%d,%d,%d) = %v, want %v",
					tt.resourceType, tt.backendPoolCount, tt.inboundRuleCount, tt.outboundRuleCount, got, tt.want)
			}
		})
	}
}

func TestIsStaleOrPremiumSnapshot(t *testing.T) {
	t.Parallel()

	const minDays = 30

	tests := []struct {
		name         string
		resourceType string
		skuTier      string
		ageDays      float64
		ageOK        bool
		want         bool
	}{
		{"premium fresh snapshot", "microsoft.compute/snapshots", "Premium", 1, true, true},
		{"premium fresh snapshot lowercase tier", "microsoft.compute/snapshots", "premium", 1, true, true},
		{"premium with unknown age", "microsoft.compute/snapshots", "Premium", 0, false, true},
		{"stale standard snapshot", "microsoft.compute/snapshots", "Standard", 45, true, true},
		{"fresh non-premium snapshot", "microsoft.compute/snapshots", "Standard", 5, true, false},
		{"standard with unknown age", "microsoft.compute/snapshots", "Standard", 0, false, false},
		{"premium but wrong type", "microsoft.compute/disks", "Premium", 1, true, false},
		{"stale but wrong type", "microsoft.compute/disks", "Standard", 45, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IsStaleOrPremiumSnapshot(tt.resourceType, tt.skuTier, tt.ageDays, tt.ageOK, minDays)
			if got != tt.want {
				t.Errorf("IsStaleOrPremiumSnapshot(%q,%q,%v,%v,%v) = %v, want %v",
					tt.resourceType, tt.skuTier, tt.ageDays, tt.ageOK, minDays, got, tt.want)
			}
		})
	}
}

func TestSnapshotAgeDays(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name        string
		timeCreated string
		firstSeen   time.Time
		wantOK      bool
		wantDays    float64
	}{
		{
			name:        "rfc3339 timestamp drives age",
			timeCreated: now.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			wantOK:      true,
			wantDays:    30,
		},
		{
			name:        "fallback to firstSeen when timestamp unparseable",
			timeCreated: "",
			firstSeen:   now.Add(-10 * 24 * time.Hour),
			wantOK:      true,
			wantDays:    10,
		},
		{
			name:        "fallback to firstSeen this run gives age near zero",
			timeCreated: "not-a-timestamp",
			firstSeen:   now,
			wantOK:      true,
			wantDays:    0,
		},
		{
			name:        "no timestamp and zero firstSeen is not-ok",
			timeCreated: "",
			firstSeen:   time.Time{},
			wantOK:      false,
			wantDays:    0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			days, ok := SnapshotAgeDays(tt.timeCreated, tt.firstSeen, now)
			if ok != tt.wantOK {
				t.Fatalf("SnapshotAgeDays ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && days != tt.wantDays {
				t.Errorf("SnapshotAgeDays days = %v, want %v", days, tt.wantDays)
			}
		})
	}
}
