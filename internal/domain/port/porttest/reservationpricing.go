package porttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// ReservationContractParams names the reservable and non-reservable inputs the contract
// driver feeds each method of a ReservationPricingSource. The VM fields drive VMReservation;
// the disk fields drive DiskReservation (a Premium SSD P-tier disk keyed tier|storageType|
// region); the DB fields drive DBVCoreReservation (a managed-database vCore series keyed
// productName|region). All three port methods are driven here.
type ReservationContractParams struct {
	ReservableSKU, ReservableRegion       string
	NonReservableSKU, NonReservableRegion string

	ReservableDiskTier, ReservableDiskStorageType, ReservableDiskRegion          string
	NonReservableDiskTier, NonReservableDiskStorageType, NonReservableDiskRegion string

	ReservableDBProduct, ReservableDBRegion       string
	NonReservableDBProduct, NonReservableDBRegion string
}

// AssertReservationPricingContract drives impl for a reservable input and a non-reservable one
// (per method), failing t for any violation of the ReservationPricingSource success-path
// contract:
//   - a reservable SKU/disk returns Reservable=true with a POSITIVE reserved annual USD and a
//     POSITIVE on-demand rate (a silent zero would make a resource look free);
//   - a non-reservable SKU/disk returns Reservable=false with NO error (skipped, not an error);
//   - the non-reservable result carries no usable rates (its fields are not surfaced as a
//     finding by the estimator).
//
// The error path (a reservation row that exists but has a zero rate FAILS LOUD) is
// asserted per-implementation, since a generic driver cannot force an arbitrary impl to
// error on demand.
func AssertReservationPricingContract(t *testing.T, impl port.ReservationPricingSource, p ReservationContractParams) {
	t.Helper()
	for _, v := range CheckReservationPricingContract(impl, p) {
		t.Error(v)
	}
}

// CheckReservationPricingContract runs the success-path contract checks and RETURNS the
// violations (empty when the impl honors the contract) instead of failing a *testing.T.
// AssertReservationPricingContract wraps it for the common case; returning the slice lets
// porttest's own tests prove the checks fire against a violating impl (a contract testkit
// with no negative test has no teeth).
func CheckReservationPricingContract(impl port.ReservationPricingSource, p ReservationContractParams) []error {
	ctx := context.Background()
	var violations []error

	got, err := impl.VMReservation(ctx, p.ReservableSKU, p.ReservableRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("VMReservation(%q,%q) error = %v, want nil", p.ReservableSKU, p.ReservableRegion, err))
	} else {
		if !got.Reservable {
			violations = append(violations, fmt.Errorf("VMReservation(%q,%q) Reservable = false, want true", p.ReservableSKU, p.ReservableRegion))
		}
		if got.ReservedAnnualUSD <= 0 {
			violations = append(violations, fmt.Errorf("VMReservation(%q,%q) ReservedAnnualUSD = %v, want > 0", p.ReservableSKU, p.ReservableRegion, got.ReservedAnnualUSD))
		}
		if got.OndemandHourlyUSDLinux <= 0 {
			violations = append(violations, fmt.Errorf("VMReservation(%q,%q) OndemandHourlyUSDLinux = %v, want > 0", p.ReservableSKU, p.ReservableRegion, got.OndemandHourlyUSDLinux))
		}
	}

	none, err := impl.VMReservation(ctx, p.NonReservableSKU, p.NonReservableRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("VMReservation(%q,%q) error = %v, want nil (non-reservable is skipped, not an error)", p.NonReservableSKU, p.NonReservableRegion, err))
	} else if none.Reservable {
		violations = append(violations, fmt.Errorf("VMReservation(%q,%q) Reservable = true, want false (no 1-year row)", p.NonReservableSKU, p.NonReservableRegion))
	}

	disk, err := impl.DiskReservation(ctx, p.ReservableDiskTier, p.ReservableDiskStorageType, p.ReservableDiskRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) error = %v, want nil", p.ReservableDiskTier, p.ReservableDiskStorageType, p.ReservableDiskRegion, err))
	} else {
		if !disk.Reservable {
			violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) Reservable = false, want true", p.ReservableDiskTier, p.ReservableDiskStorageType, p.ReservableDiskRegion))
		}
		if disk.ReservedAnnualUSD <= 0 {
			violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) ReservedAnnualUSD = %v, want > 0", p.ReservableDiskTier, p.ReservableDiskStorageType, p.ReservableDiskRegion, disk.ReservedAnnualUSD))
		}
		if disk.OndemandMonthlyUSD <= 0 {
			violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) OndemandMonthlyUSD = %v, want > 0", p.ReservableDiskTier, p.ReservableDiskStorageType, p.ReservableDiskRegion, disk.OndemandMonthlyUSD))
		}
	}

	noDisk, err := impl.DiskReservation(ctx, p.NonReservableDiskTier, p.NonReservableDiskStorageType, p.NonReservableDiskRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) error = %v, want nil (non-reservable is skipped, not an error)", p.NonReservableDiskTier, p.NonReservableDiskStorageType, p.NonReservableDiskRegion, err))
	} else if noDisk.Reservable {
		violations = append(violations, fmt.Errorf("DiskReservation(%q,%q,%q) Reservable = true, want false (no 1-year row)", p.NonReservableDiskTier, p.NonReservableDiskStorageType, p.NonReservableDiskRegion))
	}

	db, err := impl.DBVCoreReservation(ctx, p.ReservableDBProduct, p.ReservableDBRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) error = %v, want nil", p.ReservableDBProduct, p.ReservableDBRegion, err))
	} else {
		if !db.Reservable {
			violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) Reservable = false, want true", p.ReservableDBProduct, p.ReservableDBRegion))
		}
		if db.ReservedAnnualUSD <= 0 {
			violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) ReservedAnnualUSD = %v, want > 0", p.ReservableDBProduct, p.ReservableDBRegion, db.ReservedAnnualUSD))
		}
		if db.OndemandHourlyUSD <= 0 {
			violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) OndemandHourlyUSD = %v, want > 0", p.ReservableDBProduct, p.ReservableDBRegion, db.OndemandHourlyUSD))
		}
	}

	noDB, err := impl.DBVCoreReservation(ctx, p.NonReservableDBProduct, p.NonReservableDBRegion)
	if err != nil {
		violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) error = %v, want nil (non-reservable is skipped, not an error)", p.NonReservableDBProduct, p.NonReservableDBRegion, err))
	} else if noDB.Reservable {
		violations = append(violations, fmt.Errorf("DBVCoreReservation(%q,%q) Reservable = true, want false (no 1-year row)", p.NonReservableDBProduct, p.NonReservableDBRegion))
	}

	return violations
}
