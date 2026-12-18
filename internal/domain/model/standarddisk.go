package model

import (
	"errors"
	"fmt"
)

// StandardDiskTier is one Standard SSD (E) or Standard HDD (S) performance tier: its
// size, base performance (performance plus off, burst ignored) and the hourly caps on
// billed transactions. None of these are in the Retail Prices API, so they are static
// constants with a source URL per block (verified 2026-12-10).
type StandardDiskTier struct {
	Name           string  // e.g. "E10", "S30"; the retail meter is "<Name> LRS Disk" / "<Name> ZRS Disk"
	SizeGiB        int     // provisioned size
	BaseIOPS       float64 // base IOPS limit
	BaseMBps       float64 // base throughput limit, MB/s
	HourlyTxCap    float64 // LRS cap on billed transactions per hour
	ZRSHourlyTxCap float64 // ZRS cap on billed transactions per hour; 0 where there is no ZRS disk (HDD)
}

// Transaction units (https://learn.microsoft.com/azure/virtual-machines/disks-types):
// Standard SSD counts each I/O up to 256 KiB as one transaction, Standard HDD up to
// 16 KiB; larger I/Os count as several.
const (
	StandardSSDTxUnitBytes = 256 * 1024
	StandardHDDTxUnitBytes = 16 * 1024
)

// StandardSSDTiers lists every Standard SSD tier, smallest first. A ZRS disk has the
// same size and base performance as its LRS namesake; only the cap differs (MS Learn
// disks-redundancy: "disks using ZRS are identical to disks using LRS, they have the
// same scale targets").
//
// Sizes and base IOPS / MB/s: https://learn.microsoft.com/azure/virtual-machines/disks-types
// Hourly transaction caps, LRS and ZRS columns: https://techcommunity.microsoft.com/t5/azure-storage-blog/cost-saving-with-standard-ssd-billing-caps/ba-p/3758792
var StandardSSDTiers = []StandardDiskTier{
	{"E1", 4, 500, 100, 13_600, 15_600},
	{"E2", 8, 500, 100, 26_800, 30_800},
	{"E3", 16, 500, 100, 53_200, 61_200},
	{"E4", 32, 500, 100, 86_800, 122_000},
	{"E6", 64, 500, 100, 162_400, 228_800},
	{"E10", 128, 500, 100, 294_400, 428_000},
	{"E15", 256, 500, 100, 548_000, 796_800},
	{"E20", 512, 500, 100, 1_004_000, 1_475_200},
	{"E30", 1_024, 500, 100, 1_658_400, 2_477_600},
	{"E40", 2_048, 500, 100, 1_786_000, 2_689_400},
	{"E50", 4_096, 500, 100, 3_156_800, 4_811_200},
	{"E60", 8_192, 2_000, 400, 5_555_000, 8_487_800},
	{"E70", 16_384, 4_000, 600, 8_758_600, 14_706_200},
	{"E80", 32_767, 6_000, 750, 18_956_800, 29_412_400},
}

// StandardHDDTiers lists every Standard HDD tier, smallest first. Sizes match the E
// namesakes from S4 up. Standard HDD has no ZRS disk (westeurope Retail API,
// 2026-12-11: only snapshot and confidential-compute ZRS rows), so no ZRS cap.
//
// Sizes and base IOPS / MB/s: https://learn.microsoft.com/azure/virtual-machines/disks-types
// Hourly transaction caps: https://techcommunity.microsoft.com/blog/azurestorageblog/understanding-the-standard-hdd-io-unit-size-update-and-what-it-means-for-your-wo/4499128
var StandardHDDTiers = []StandardDiskTier{
	{"S4", 32, 500, 60, 450_000, 0},
	{"S6", 64, 500, 60, 858_000, 0},
	{"S10", 128, 500, 60, 1_600_000, 0},
	{"S15", 256, 500, 60, 3_000_000, 0},
	{"S20", 512, 500, 60, 5_700_000, 0},
	{"S30", 1_024, 500, 60, 10_100_000, 0},
	{"S40", 2_048, 500, 60, 14_200_000, 0},
	{"S50", 4_096, 500, 60, 26_800_000, 0},
	{"S60", 8_192, 1_300, 300, 51_000_000, 0},
	{"S70", 16_384, 2_000, 500, 93_000_000, 0},
	{"S80", 32_767, 2_000, 500, 110_000_000, 0},
}

// StandardDiskPriceSheet holds the Standard SSD / HDD retail prices for one region, USD,
// Consumption only. Transactions bill on the E4 / S4 "Disk Operations" LRS meter
// whatever the tier and redundancy: MS Learn disks-understand-billing examples, and
// a real Cost Management bill for E1–E15 (ZRS included) and S4–S50. E20+ rests on
// the MS Learn example only.
type StandardDiskPriceSheet struct {
	Region string
	// MonthlyUSD maps "<Tier> <Redundancy>" ("E10 LRS", "E10 ZRS", "S30 LRS"), the key
	// tierSKUKey builds, to the "<Tier> <Redundancy> Disk" monthly USD. Every LRS tier
	// is present; ZRS tiers only where the region sells them.
	MonthlyUSD      map[string]float64
	SSDOpsUSDPer10K float64 // "E4 LRS Disk Operations"
	HDDOpsUSDPer10K float64 // "S4 LRS Disk Operations"
}

// ErrStandardTierNotFound is returned when a Standard SSD / HDD tier has no entry in
// the price sheet. A missing price must fail loud, never read as $0.
var ErrStandardTierNotFound = errors.New("standard disk price tier not found")

// TierMonthlyCostUSD returns the monthly USD cost of a Standard tier key ("E10 LRS",
// "E10 ZRS") as a Money{USD}. A missing tier or a non-positive price is an error, never
// a silent zero.
func (s StandardDiskPriceSheet) TierMonthlyCostUSD(tier string) (Money, error) {
	price, ok := s.MonthlyUSD[tier]
	if !ok {
		return Money{}, fmt.Errorf("%w: %q in region %q", ErrStandardTierNotFound, tier, s.Region)
	}
	if price <= 0 {
		return Money{}, fmt.Errorf("standard disk tier %q in region %q: non-positive price %v", tier, s.Region, price)
	}
	return NewMoney(price, USD), nil
}
