package model

import (
	"errors"
	"fmt"
)

// HoursPerMonth is the conventional Azure monthly-estimate constant (365·24/12 =
// 730). Premium SSD v2 meters are billed per hour (unitOfMeasure "1/Hour"), so the
// v2-equivalent monthly cost multiplies the per-hour rate by this to land on the
// same MONTHLY basis as the v1 P-tier price (unitOfMeasure "1/Month"). Keeping both
// on the monthly basis is what lets disk right-sizing form an apples-to-apples cost
// ratio.
const HoursPerMonth = 730

// PremiumV2BaselineIOPS and PremiumV2BaselineMBps are the free baselines: the first
// 3000 provisioned IOPS and 125 MB/s of a Premium SSD v2 disk are not charged
// (verified against the retail price sheet — the chargeable IOPS/throughput meters
// carry these as their tierMinimumUnits). They default the free-baseline fields when
// the adapter builds rates, and document the billing rule the cost math applies.
const (
	PremiumV2BaselineIOPS = 3000.0
	PremiumV2BaselineMBps = 125.0
)

// ErrPriceTierNotFound is returned when a requested Premium SSD v1 P-tier has no
// entry in the price sheet — a missing price must fail loud (a silent zero would
// make a downstream saving ratio nonsensical).
var ErrPriceTierNotFound = errors.New("premium ssd v1 price tier not found")

// PremiumV2Rates holds the per-hour USD unit rates for a Premium SSD v2 SKU in one
// region, plus the free baselines above which IOPS/throughput are charged. All
// amounts are USD (the retail pricing currency; non-USD retail prices are
// 4-decimal-rounded references and unusable for these sub-cent rates). The billing
// currency never appears here: disk right-sizing turns a USD cost RATIO
// into a saving by scaling each disk's real billed `:CostLine` amount, so no FX
// conversion is needed.
type PremiumV2Rates struct {
	Region                   string
	CapacityUSDPerGiBHour    float64
	IOPSUSDPerHour           float64 // per provisioned IOPS above FreeIOPS
	ThroughputUSDPerMBpsHour float64 // per provisioned MB/s above FreeMBps
	FreeIOPS                 float64 // the IOPS meter's chargeable tierMinimumUnits (3000)
	FreeMBps                 float64 // the throughput meter's chargeable tierMinimumUnits (125)
}

// MonthlyCostUSD computes the monthly USD cost of a Premium SSD v2 disk configured at
// capacityGiB capacity, targetIOPS provisioned IOPS, and targetMBps provisioned
// throughput:
//
//	monthly = 730 · ( perGiB·GiB + perIOPS·max(0, IOPS−3000) + perMBps·max(0, MBps−125) )
//
// The three components are each built as a Money{USD} and combined with Sum — the
// cross-component addition goes through Money, never float64, so repeated float
// addition cannot drift. The per-component
// rate·quantity·hours is a single float multiply fed to NewMoney, which is the
// sanctioned construction path (NewMoney fails loud on a non-finite/over-range
// product). The free baselines are subtracted before charging IOPS/throughput.
func (r PremiumV2Rates) MonthlyCostUSD(capacityGiB, targetIOPS, targetMBps float64) (Money, error) {
	chargeableIOPS := targetIOPS - r.FreeIOPS
	if chargeableIOPS < 0 {
		chargeableIOPS = 0
	}
	chargeableMBps := targetMBps - r.FreeMBps
	if chargeableMBps < 0 {
		chargeableMBps = 0
	}

	capacity := NewMoney(r.CapacityUSDPerGiBHour*capacityGiB*HoursPerMonth, USD)
	iops := NewMoney(r.IOPSUSDPerHour*chargeableIOPS*HoursPerMonth, USD)
	throughput := NewMoney(r.ThroughputUSDPerMBpsHour*chargeableMBps*HoursPerMonth, USD)

	total, err := Sum(capacity, iops, throughput)
	if err != nil {
		// All three are USD by construction, so this is unreachable; surface it
		// rather than swallow a currency bug if the construction ever changes.
		return Money{}, fmt.Errorf("summing v2 cost components: %w", err)
	}
	return total, nil
}

// PremiumV1PriceSheet maps a Premium SSD v1 P-tier SKU name (e.g. "P30 LRS",
// "P20 ZRS") to its fixed monthly USD price for one region. P-tiers are billed at a
// flat per-disk monthly rate (unitOfMeasure "1/Month"), not per GiB. The adapter
// populates this from the retail sheet, keeping only Consumption (PAYG) prices —
// never the Reservation rows (which carry the same meterName at a ~11× higher
// price).
type PremiumV1PriceSheet struct {
	Region     string
	MonthlyUSD map[string]float64 // skuName -> monthly USD (Consumption)
}

// TierMonthlyCostUSD returns the monthly USD cost of a v1 P-tier as a Money{USD}, or
// ErrPriceTierNotFound if the tier is absent from the sheet (fail loud — never a
// silent zero).
func (s PremiumV1PriceSheet) TierMonthlyCostUSD(skuName string) (Money, error) {
	price, ok := s.MonthlyUSD[skuName]
	if !ok {
		return Money{}, fmt.Errorf("%w: %q in region %q", ErrPriceTierNotFound, skuName, s.Region)
	}
	return NewMoney(price, USD), nil
}
