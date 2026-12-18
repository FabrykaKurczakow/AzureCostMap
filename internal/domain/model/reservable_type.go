package model

import (
	"encoding/json"
	"strings"
)

// armTypeVirtualMachine and armTypeVirtualMachineScaleSet are the ARM type strings
// of the reservable resource types the per-resource estimator covers today. They are
// the registry keys (model.ReservableTypeFor) and the store candidate filter.
const (
	armTypeVirtualMachine         = "microsoft.compute/virtualmachines"
	armTypeVirtualMachineScaleSet = "microsoft.compute/virtualmachinescalesets"
	armTypeDBFlexiblePostgres     = "microsoft.dbforpostgresql/flexibleservers"
	armTypeManagedDisk            = "microsoft.compute/disks"
)

// PricingPath discriminates how the estimator prices a reservable type: the OS-agnostic
// VM "Virtual Machines" reservation meter (VMs + VMSS), the per-vCore managed-database
// reservation meter, or the per-disk Premium SSD P-tier reservation meter
// (MONTHLY-annualized — see PricingPathDiskReservation). The service branches
// its retail lookup + recommendation builder on this.
type PricingPath int

const (
	PricingPathVMReservation PricingPath = iota
	PricingPathDBVCore
	// PricingPathDiskReservation prices a managed disk against the Premium SSD P-tier
	// reservation meter. Its on-demand rate is a MONTHLY price (unit 1/Month) annualized
	// ×12 — NOT ×8760 like the VM/DB hourly path — so it uses the monthly fraction fn
	// (model.ReservationEstimateRecommendationDisk). The reservation row's retailPrice is
	// still the full 1-Year term total, used AS-IS.
	PricingPathDiskReservation
)

// ReservableType is the per-ARM-type strategy the reservation-savings estimator routes
// each candidate through. ResolveARMSKUName captures where the armSkuName the VM retail
// lookup keys on comes from (VMs carry it on the dedicated arm_sku_name property; VM Scale
// Sets carry it inside the top-level sku bag, sku.name). PricingPath discriminates which
// retail lookup + recommendation builder the service uses — the VM "Virtual Machines"
// reservation meter (VMs/VMSS) vs the per-vCore managed-database meter.
type ReservableType struct {
	// ARMType is the resource type this strategy applies to (the registry key).
	ARMType string
	// ResolveARMSKUName extracts the armSkuName the retail reservation lookup keys on
	// from the candidate's type-specific SKU source. It returns "" when the SKU cannot
	// be determined (a missing arm_sku_name, or an empty/malformed sku bag) — a clean
	// skip in the service, NEVER an error. Unused for the DB pricing path.
	ResolveARMSKUName func(c ReservationEstimateCandidate) string
	// PricingPath selects the retail lookup + recommendation builder the service uses for
	// this type (the VM reservation meter vs the per-vCore DB meter).
	PricingPath PricingPath
}

// reservableTypes is the READ-ONLY registry of the reservable resource types the
// per-resource estimator covers today, keyed by ARM type. It is immutable lookup data
// (mirroring the kindRank package-var idiom) — never mutated after init.
//
// The VM and VMSS entries route to the SAME retail "Virtual Machines" reservation meter
// (PricingPathVMReservation, port.ReservationPricingSource.VMReservation) with the SAME
// no-FX savings math, differing only in their SKU-source resolver. The DB flexible-server
// entry takes PricingPathDBVCore — the per-vCore managed-database reservation meter
// (port.ReservationPricingSource.DBVCoreReservation). The managed-disk entry takes
// PricingPathDiskReservation — the Premium SSD P-tier reservation meter
// (port.ReservationPricingSource.DiskReservation) — whose on-demand rate is MONTHLY (unit
// 1/Month, annualized ×12, NOT ×8760); the service branches on PricingPath. Adding a type on
// an existing pricing path is a one-row change here.
//
// The disk path does NOT key on an armSkuName — it keys on tier|storageType|region (the
// service resolves storageType from the sku bag via ResolveDiskStorageType and reads the tier
// from disk_tier), so its ResolveARMSKUName is unused and returns "".
var reservableTypes = map[string]ReservableType{
	armTypeVirtualMachine: {
		ARMType:     armTypeVirtualMachine,
		PricingPath: PricingPathVMReservation,
		// VMs carry the armSkuName directly on the dedicated arm_sku_name property
		// (ARG properties.hardwareProfile.vmSize); the top-level sku bag is not populated.
		ResolveARMSKUName: func(c ReservationEstimateCandidate) string {
			return c.ARMSKUName
		},
	},
	armTypeVirtualMachineScaleSet: {
		ARMType:     armTypeVirtualMachineScaleSet,
		PricingPath: PricingPathVMReservation,
		// VM Scale Sets populate the top-level sku bag; the armSkuName is sku.name (e.g.
		// Standard_B4als_v2). A malformed or empty bag yields "" — a clean skip.
		ResolveARMSKUName: func(c ReservationEstimateCandidate) string {
			return skuNameFromBag(c.SKUJSON)
		},
	},
	armTypeDBFlexiblePostgres: {
		ARMType:     armTypeDBFlexiblePostgres,
		PricingPath: PricingPathDBVCore,
		// unused for DB — the DB pricing path joins retail on the compute-line
		// MeterSubCategory (productName), not armSkuName; the service branches on PricingPath.
		ResolveARMSKUName: func(_ ReservationEstimateCandidate) string { return "" },
	},
	armTypeManagedDisk: {
		ARMType:     armTypeManagedDisk,
		PricingPath: PricingPathDiskReservation,
		// unused for disks — the disk pricing path keys retail on tier|storageType|region
		// (DiskTier + ResolveDiskStorageType(sku bag)), not armSkuName; the service branches
		// on PricingPath.
		ResolveARMSKUName: func(_ ReservationEstimateCandidate) string { return "" },
	},
}

// diskReservableTiers is the set of Premium SSD P-tiers that carry a 1-Year reservation
// row (LRS only — verified against the public retail response for Premium SSD Managed Disks,
// westeurope). P15-and-below and ZRS have no reservation row and are non-reservable.
var diskReservableTiers = map[string]struct{}{
	"P30": {}, "P40": {}, "P50": {}, "P60": {}, "P70": {}, "P80": {},
}

// ResolveDiskStorageType extracts the Premium SSD storage type (the suffix after "Premium_")
// from a managed disk's top-level ARG sku bag JSON (e.g. {"name":"Premium_LRS"} → "LRS",
// {"name":"Premium_ZRS"} → "ZRS"). A bag whose sku.name is empty, malformed, or not a
// Premium_* name yields "" — a clean skip in the service (no retail lookup). It is PURE
// (no I/O): the service calls it before the disk retail fetch.
func ResolveDiskStorageType(skuBagJSON string) string {
	name := skuNameFromBag(skuBagJSON)
	if suffix, ok := strings.CutPrefix(name, "Premium_"); ok {
		return suffix
	}
	return ""
}

// DiskReservable reports whether a managed disk is reservable for the 1-Year term: true iff
// the storage type is LRS (case-insensitive) AND the tier is one of the reservable P-tiers
// (P30/P40/P50/P60/P70/P80, case-insensitive). ZRS and P15-and-below are non-reservable — a
// clean skip in the service, NEVER an error (the retail source is not consulted). It is PURE.
func DiskReservable(tier, storageType string) bool {
	if !strings.EqualFold(storageType, "LRS") {
		return false
	}
	_, ok := diskReservableTiers[strings.ToUpper(tier)]
	return ok
}

// skuNameFromBag parses sku.name out of a top-level ARG sku bag JSON string (e.g.
// {"name":"Standard_B4als_v2","tier":"Standard","capacity":3} → "Standard_B4als_v2").
// An empty, "{}", name-less, or unparseable bag returns "" — a malformed sku bag is a
// CLEAN SKIP, not a fail-loud (the error is intentionally swallowed).
func skuNameFromBag(skuJSON string) string {
	var bag struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(skuJSON), &bag); err != nil {
		return ""
	}
	return bag.Name
}

// ReservableTypeFor returns the strategy for an ARM type and whether it is a reservable
// type the per-resource estimator covers. A type absent from the registry returns
// (zero, false) — the service skips the candidate defensively.
func ReservableTypeFor(armType string) (ReservableType, bool) {
	rt, ok := reservableTypes[armType]
	return rt, ok
}
