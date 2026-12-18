package porttest

import (
	"context"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// brokenReservationPricing violates the contract: it claims a reservable SKU is NOT
// reservable and returns non-positive rates, and reports a non-reservable SKU as
// reservable. It exists only to prove CheckReservationPricingContract fires on a
// non-conforming impl — a testkit that never sees a violator has no teeth.
type brokenReservationPricing struct{}

func (brokenReservationPricing) VMReservation(_ context.Context, _, _ string) (port.VMReservationPricing, error) {
	// Always reports the WRONG thing: reservable=true with zero rates (so the reservable
	// case sees Reservable but non-positive rates, and the non-reservable case sees
	// Reservable=true when it should be false).
	return port.VMReservationPricing{Reservable: true, ReservedAnnualUSD: 0, OndemandHourlyUSDLinux: 0}, nil
}

func (brokenReservationPricing) DBVCoreReservation(_ context.Context, _, _ string) (port.DBReservationPricing, error) {
	return port.DBReservationPricing{Reservable: true, ReservedAnnualUSD: 0, OndemandHourlyUSD: 0}, nil
}

func (brokenReservationPricing) DiskReservation(_ context.Context, _, _, _ string) (port.DiskReservationPricing, error) {
	// Always reports the WRONG thing: reservable=true with zero rates (so the reservable disk
	// case sees Reservable but non-positive rates, and the non-reservable disk case sees
	// Reservable=true when it should be false).
	return port.DiskReservationPricing{Reservable: true, ReservedAnnualUSD: 0, OndemandMonthlyUSD: 0}, nil
}

// reservableParams is a conforming set of contract inputs: a reservable VM SKU + disk and a
// non-reservable VM SKU + disk.
var reservableParams = ReservationContractParams{
	ReservableSKU: "Standard_D4s_v5", ReservableRegion: "polandcentral",
	NonReservableSKU: "Standard_NV6", NonReservableRegion: "polandcentral",
	ReservableDiskTier: "P30", ReservableDiskStorageType: "LRS", ReservableDiskRegion: "westeurope",
	NonReservableDiskTier: "P15", NonReservableDiskStorageType: "LRS", NonReservableDiskRegion: "westeurope",
	ReservableDBProduct: "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute", ReservableDBRegion: "polandcentral",
	NonReservableDBProduct: "Azure Database for PostgreSQL Flexible Server Burstable BS Series Compute", NonReservableDBRegion: "polandcentral",
}

func TestCheckReservationPricingContract_CatchesViolations(t *testing.T) {
	violations := CheckReservationPricingContract(brokenReservationPricing{}, reservableParams)
	if len(violations) == 0 {
		t.Fatal("CheckReservationPricingContract returned no violations for a broken impl — the testkit has no teeth")
	}
	var sawVMZeroRate, sawDiskZeroRate, sawDBZeroRate, sawWrongReservable bool
	for _, v := range violations {
		msg := v.Error()
		if strings.Contains(msg, "ReservedAnnualUSD") || strings.Contains(msg, "OndemandHourlyUSDLinux") {
			sawVMZeroRate = true
		}
		if strings.Contains(msg, "OndemandMonthlyUSD") {
			sawDiskZeroRate = true
		}
		if strings.Contains(msg, "DBVCoreReservation") && strings.Contains(msg, "OndemandHourlyUSD") {
			sawDBZeroRate = true
		}
		if strings.Contains(msg, "want false") {
			sawWrongReservable = true
		}
	}
	if !sawVMZeroRate || !sawDiskZeroRate || !sawDBZeroRate || !sawWrongReservable {
		t.Fatalf("expected VM zero-rate + disk zero-rate + DB zero-rate + wrong-reservable violations; got %v", violations)
	}
}

// goodReservationPricing honors the contract: reservable for one (sku,region), not for
// another. Proves the testkit passes a conforming impl (no false positives).
type goodReservationPricing struct{}

func (goodReservationPricing) VMReservation(_ context.Context, sku, _ string) (port.VMReservationPricing, error) {
	if sku == "Standard_D4s_v5" {
		return port.VMReservationPricing{Reservable: true, ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23}, nil
	}
	return port.VMReservationPricing{Reservable: false}, nil
}

func (goodReservationPricing) DBVCoreReservation(_ context.Context, productName, _ string) (port.DBReservationPricing, error) {
	if productName == "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute" {
		return port.DBReservationPricing{Reservable: true, ReservedAnnualUSD: 449.0, OndemandHourlyUSD: 0.1015}, nil
	}
	return port.DBReservationPricing{Reservable: false}, nil
}

func (goodReservationPricing) DiskReservation(_ context.Context, tier, storageType, _ string) (port.DiskReservationPricing, error) {
	if tier == "P30" && storageType == "LRS" {
		return port.DiskReservationPricing{Reservable: true, ReservedAnnualUSD: 1695.0, OndemandMonthlyUSD: 148.68}, nil
	}
	return port.DiskReservationPricing{Reservable: false}, nil
}

func TestCheckReservationPricingContract_PassesConformingImpl(t *testing.T) {
	violations := CheckReservationPricingContract(goodReservationPricing{}, reservableParams)
	if len(violations) != 0 {
		t.Fatalf("conforming impl reported violations: %v", violations)
	}
}
