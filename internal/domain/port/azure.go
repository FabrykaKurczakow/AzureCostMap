// Package port declares the interfaces that bound azurecostmap's application core:
// the outbound ports the application drives (AzureSource, GraphStore, CostSource)
// and the inbound port it offers (Syncer). Ports live here, in the domain, so the
// application depends only on these contracts and the adapters implement them —
// dependencies point inward (adapter → app → domain).
package port

import (
	"context"
	"time"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// AzureSource is the outbound port for the Azure Resource Graph inventory crawl
// and the SP-visible subscription enumeration. The azure adapter implements it
// over the ARM REST APIs; tests substitute a fake.
type AzureSource interface {
	// FetchResources returns every resource visible under mgmtGroup, paged to
	// completion (the adapter owns the $skipToken loop and the fail-loud
	// truncation guard).
	FetchResources(ctx context.Context, mgmtGroup string) ([]model.Resource, error)
	// FetchVMSSInstances returns every VMSS instance (computeresources table) under
	// mgmtGroup with its storageProfile disks, paged to completion. The sync treats a
	// failure as fatal (no partial relation input under a green run).
	FetchVMSSInstances(ctx context.Context, mgmtGroup string) ([]model.VMSSInstance, error)
	// FetchContainers returns the subscriptions and resource groups under
	// mgmtGroup from the resourcecontainers firehose.
	FetchContainers(ctx context.Context, mgmtGroup string) (*model.Containers, error)
	// ListSubscriptions enumerates the subscriptions the service principal can
	// actually see — the input to the scope-coverage check.
	ListSubscriptions(ctx context.Context) ([]model.Subscription, error)
}

// CostSource is the outbound port for the cost subsystem: a per-subscription
// fan-out over the Cost Management Query API that returns the raw, source-shaped
// cost rows for a billing window. The azure adapter implements it; tests
// substitute a fake. Per-subscription failure isolation (one failed subscription
// logs and continues) is the adapter's responsibility.
type CostSource interface {
	// FetchCostLines queries actual-cost totals grouped by resource id and charge
	// type for each subscription over [from, to], and returns the aggregated rows.
	FetchCostLines(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.CostRow, error)
	// FetchDailyCosts queries actual cost per (day, charge type) — no resource
	// grouping — for each subscription over [from, to]. Any subscription failure
	// fails the whole call (no partial set).
	FetchDailyCosts(ctx context.Context, subscriptionIDs []string, from, to time.Time) ([]model.DailyCost, error)
}

// DiskPricingSource is the outbound port for the Azure Retail Prices disk price sheet:
// per-region Premium SSD v1 P-tier monthly USD prices and v2 per-unit USD rates, plus
// the Standard SSD / HDD sheet. The retail adapter implements it (unauthenticated
// public API); tests fake it. Used by right-sizing to form the USD cost ratio.
type DiskPricingSource interface {
	// FetchPremiumV1PriceSheet returns the v1 P-tier monthly USD prices for a region.
	FetchPremiumV1PriceSheet(ctx context.Context, region string) (model.PremiumV1PriceSheet, error)
	// FetchPremiumV2Rates returns the v2 per-unit USD rates for a region.
	FetchPremiumV2Rates(ctx context.Context, region string) (model.PremiumV2Rates, error)
	// FetchStandardDiskPriceSheet returns the Standard SSD / HDD LRS tier monthly USD
	// prices and the E4 / S4 Disk Operations per-10K USD for a region.
	FetchStandardDiskPriceSheet(ctx context.Context, region string) (model.StandardDiskPriceSheet, error)
}

// VMReservationPricing carries the retail rates for a VM SKU+region the estimator's
// no-FX ratio needs: the full 1-Year reserved term total and the Linux/base on-demand
// hourly rate, both USD. Reservable is false when the retail API returns no 1-Year
// reservation row for the SKU+region (the resource is then skipped, not an error).
type VMReservationPricing struct {
	ReservedAnnualUSD      float64 // the "1 Year" reservation retailPrice, AS-IS (full-term total, never ×8760)
	OndemandHourlyUSDLinux float64 // Linux/base Consumption retailPrice (NOT Windows/Spot/Low Priority)
	Reservable             bool
}

// DBReservationPricing carries the retail rates a managed-database vCore no-FX savings
// ratio needs: the full 1-Year reserved term total and the on-demand hourly rate, both
// USD and PER-vCORE (the vCore count cancels in the fraction, so per-vCore is exact and
// FX-free). Reservable is false when retail returns no 1-Year vCore reservation row for
// the productName+region (the resource is then skipped, not an error).
type DBReservationPricing struct {
	ReservedAnnualUSD float64 // the "1 Year" reservation retailPrice, AS-IS (full-term total, per vCore, never ×8760)
	OndemandHourlyUSD float64 // the on-demand vCore Consumption retailPrice (per vCore)
	Reservable        bool
}

// DiskReservationPricing carries the retail rates a managed-disk no-FX savings ratio needs:
// the full 1-Year reserved term total and the on-demand MONTHLY rate, both USD. The disk
// on-demand rate is per-MONTH (unit 1/Month), annualized ×12 (NOT ×8760 like the VM/DB hourly
// path). Reservable is false when retail returns no 1-Year reservation row for the
// tier+storageType+region (the resource is then skipped, not an error).
type DiskReservationPricing struct {
	ReservedAnnualUSD  float64 // the "1 Year" reservation retailPrice, AS-IS (full-term total, never ×12)
	OndemandMonthlyUSD float64 // the "<tier> LRS Disk" Consumption per-month rate (NOT the "... Disk Mount" attach fee)
	Reservable         bool
}

// ReservationPricingSource is the outbound port for the Azure Retail Prices reservation
// + on-demand rates a VM's no-FX savings ratio needs. The retail
// adapter implements it (unauthenticated public API); tests fake it.
type ReservationPricingSource interface {
	// VMReservation returns the 1-Year reserved annual USD, the Linux/base on-demand
	// hourly USD, and whether the SKU+region is reservable, for armSkuName in armRegion.
	// A SKU with no 1-Year reservation row → Reservable=false (skipped, NOT an error). A
	// reservation/on-demand row that EXISTS but has a missing/zero rate FAILS LOUD (a
	// silent zero makes a resource look free).
	VMReservation(ctx context.Context, armSkuName, armRegion string) (VMReservationPricing, error)
	// DBVCoreReservation returns the 1-Year reserved annual USD, the on-demand hourly USD,
	// and whether productName+armRegion is reservable, for a managed-database vCore series
	// (productName is the compute :CostLine's MeterSubCategory). Same fail-loud
	// contract as VMReservation: no 1-Year row → Reservable=false, nil error (skipped); a
	// 1-Year row that EXISTS with a non-positive rate FAILS LOUD; multiple DISTINCT 1-Year
	// rates for the same productName+region FAIL LOUD; reservable but no usable on-demand
	// vCore baseline, or a non-positive on-demand rate, FAILS LOUD.
	DBVCoreReservation(ctx context.Context, productName, armRegion string) (DBReservationPricing, error)
	// DiskReservation returns the 1-Year reserved annual USD, the on-demand MONTHLY USD, and
	// whether tier+storageType is reservable in armRegion, for a Premium SSD managed disk.
	// The retail capacity meter is keyed by EXACT meterName "<tier> <storageType>
	// Disk" (e.g. "P30 LRS Disk"), which excludes the "... Disk Mount" attach fee. Same
	// fail-loud contract as DBVCoreReservation: no 1-Year row → Reservable=false, nil error
	// (skipped); a 1-Year row that EXISTS with a non-positive rate FAILS LOUD; multiple DISTINCT
	// 1-Year rates for the same tier+storageType+region FAIL LOUD; reservable but no on-demand
	// capacity row, or a non-positive on-demand monthly rate, FAILS LOUD. The on-demand rate is
	// MONTHLY (unit 1/Month) — the caller annualizes it ×12, NOT ×8760.
	DiskReservation(ctx context.Context, tier, storageType, armRegion string) (DiskReservationPricing, error)
}
