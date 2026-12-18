package model

import (
	"testing"
	"time"
)

func TestIsManagedDisk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		want         bool
	}{
		{"lowercase disk", "microsoft.compute/disks", true},
		{"mixed case disk", "Microsoft.Compute/Disks", true},
		{"vm is not a disk", "microsoft.compute/virtualmachines", false},
		{"snapshot is not a disk", "microsoft.compute/snapshots", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsManagedDisk(tt.resourceType); got != tt.want {
				t.Errorf("IsManagedDisk(%q) = %v, want %v", tt.resourceType, got, tt.want)
			}
		})
	}
}

func TestIsUnattachedDisk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		diskState string
		want      bool
	}{
		{"unattached state", "Unattached", true},
		{"unattached state lowercase", "unattached", true},
		{"unattached with padding", "  Unattached  ", true},
		{"attached is not unattached", "Attached", false},
		{"reserved is not unattached", "Reserved", false},
		{"empty is not unattached", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsUnattachedDisk(tt.diskState); got != tt.want {
				t.Errorf("IsUnattachedDisk(%q) = %v, want %v", tt.diskState, got, tt.want)
			}
		})
	}
}

func TestIsExcludedDiskState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		diskState string
		want      bool
	}{
		{"active sas", "ActiveSAS", true},
		{"active sas lowercase", "activesas", true},
		{"active upload", "ActiveUpload", true},
		{"active upload mixed", "activeUpload", true},
		{"unattached not excluded", "Unattached", false},
		{"attached not excluded", "Attached", false},
		{"empty not excluded", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsExcludedDiskState(tt.diskState); got != tt.want {
				t.Errorf("IsExcludedDiskState(%q) = %v, want %v", tt.diskState, got, tt.want)
			}
		})
	}
}

func TestIsASRDisk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		diskName string
		want     bool
	}{
		{"asr-replica marker", "vm1-asr-replica-disk", true},
		{"ms-asr- prefix", "ms-asr-foo", true},
		{"asrseeddisk marker", "vm1-asrseeddisk", true},
		{"mixed case asr-replica", "VM1-ASR-Replica", true},
		{"normal disk", "mydata-disk", false},
		{"contains asr but not a marker", "disaster-recovery-disk", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsASRDisk(tt.diskName); got != tt.want {
				t.Errorf("IsASRDisk(%q) = %v, want %v", tt.diskName, got, tt.want)
			}
		})
	}
}

func TestIsOrphanDiskCandidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		resourceType string
		diskState    string
		diskName     string
		want         bool
	}{
		{"qualifying unattached disk", "microsoft.compute/disks", "Unattached", "data-disk", true},
		{"attached disk is not an orphan", "microsoft.compute/disks", "Attached", "data-disk", false},
		{"reserved disk is not an orphan", "microsoft.compute/disks", "Reserved", "data-disk", false},
		{"not a disk", "microsoft.compute/virtualmachines", "Unattached", "vm", false},
		{"active sas excluded", "microsoft.compute/disks", "ActiveSAS", "data-disk", false},
		{"active upload excluded", "microsoft.compute/disks", "ActiveUpload", "data-disk", false},
		{"asr disk excluded", "microsoft.compute/disks", "Unattached", "ms-asr-foo", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IsOrphanDiskCandidate(tt.resourceType, tt.diskState, tt.diskName)
			if got != tt.want {
				t.Errorf("IsOrphanDiskCandidate(%q,%q,%q) = %v, want %v",
					tt.resourceType, tt.diskState, tt.diskName, got, tt.want)
			}
		})
	}
}

func TestUnattachedAgeDays(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		lastOwn   string
		firstSeen time.Time
		wantOK    bool
		wantDays  float64
	}{
		{
			name:     "rfc3339 timestamp drives age",
			lastOwn:  now.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
			wantOK:   true,
			wantDays: 30,
		},
		{
			name:      "fallback to firstSeen when timestamp unparseable",
			lastOwn:   "",
			firstSeen: now.Add(-10 * 24 * time.Hour),
			wantOK:    true,
			wantDays:  10,
		},
		{
			name:      "fallback to firstSeen this run gives age near zero",
			lastOwn:   "not-a-timestamp",
			firstSeen: now,
			wantOK:    true,
			wantDays:  0,
		},
		{
			name:      "no timestamp and zero firstSeen is not-ok",
			lastOwn:   "",
			firstSeen: time.Time{},
			wantOK:    false,
			wantDays:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			days, ok := UnattachedAgeDays(tt.lastOwn, tt.firstSeen, now)
			if ok != tt.wantOK {
				t.Fatalf("UnattachedAgeDays ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && days != tt.wantDays {
				t.Errorf("UnattachedAgeDays days = %v, want %v", days, tt.wantDays)
			}
		})
	}
}
