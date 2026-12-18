package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

const (
	// retailBaseURL is the public, UNAUTHENTICATED Azure Retail Prices endpoint. No
	// credential is sent (contrast ARG/cost/reservation, which carry a bearer token).
	retailBaseURL = "https://prices.azure.com"
	// retailMaxRetries bounds throttling retries on a single GET. The public endpoint
	// still rate-limits, so this mirrors the other clients' backoff generosity.
	retailMaxRetries = 8

	// premiumV2SKUName is the only Premium SSD v2 SKU we price. The same productName
	// ('Azure Premium SSD v2') also carries 'Confidential Compute Encryption LRS' and
	// 'Instant Access Snapshots LRS' SKUs whose meterNames ALSO contain
	// "Provisioned Capacity" — so we MUST gate on skuName in code, not rely solely on
	// the server-side $filter (a filter regression would otherwise let a foreign
	// capacity row silently overwrite the real rate).
	premiumV2SKUName = "Premium LRS"

	// Premium SSD v2 meter-name fragments (selected within skuName "Premium LRS").
	v2CapacityMeterFragment   = "Provisioned Capacity"
	v2IOPSMeterFragment       = "Provisioned IOPS"
	v2ThroughputMeterFragment = "Provisioned Throughput"

	// priceTypeConsumption is the PAYG price. The same disk meterName also returns a
	// priceType "Reservation" row at a ~11× higher price; we keep ONLY Consumption.
	priceTypeConsumption = "Consumption"
	// priceTypeReservation is the prepaid reservation price. For VMs the row's
	// retailPrice is the FULL term total (not hourly) — see VMReservation.
	priceTypeReservation = "Reservation"
	// reservationTerm1Year is the 1-Year reservation term the estimator prices. The
	// retail API also returns a "3 Years" row; only the 1-Year term is priced.
	reservationTerm1Year = "1 Year"
)

// RetailClient queries the Azure Retail Prices API for managed-disk price sheets. It
// holds only configuration and an *http.Client (safe for concurrent use); each call
// builds a fresh request. Unlike the other azure clients it carries no token — the
// endpoint is public.
type RetailClient struct {
	httpClient *http.Client
	baseURL    string
	logger     zerolog.Logger
	// wait is the backoff-wait seam: production uses realWait; tests inject an
	// instant, deterministic wait to exercise the retry loop without sleeping.
	wait func(ctx context.Context, d time.Duration) error
}

// RetailConfig configures a RetailClient.
type RetailConfig struct {
	Timeout time.Duration
	Logger  zerolog.Logger
}

// RetailClient is the disk pricing source for right-sizing.
var _ port.DiskPricingSource = (*RetailClient)(nil)

// RetailClient is also the reservation pricing source for the per-resource
// reservation-savings estimator — same public API, no token.
var _ port.ReservationPricingSource = (*RetailClient)(nil)

// NewRetailClient builds a RetailClient pointed at the public retail endpoint.
func NewRetailClient(cfg RetailConfig) *RetailClient {
	return &RetailClient{
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSHandshakeTimeout: 10 * time.Second,
				MaxIdleConns:        10,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		baseURL: retailBaseURL,
		logger:  cfg.Logger,
		wait:    realWait,
	}
}

// retailResponse is the Retail Prices API envelope. NOTE the CAPITALIZED keys
// (`Items`, `NextPageLink`) — unlike the Capacity catalogs API's value/nextLink.
type retailResponse struct {
	Items        []retailItem `json:"Items"`
	NextPageLink string       `json:"NextPageLink"`
}

// retailItem is one price row. Prices are USD (currencyCode='USD' query); unitPrice
// is the per-unit rate, tierMinimumUnits the tier floor (e.g. 3000 for the
// chargeable IOPS tier), unitOfMeasure e.g. "1/Hour" or "1/Month".
type retailItem struct {
	CurrencyCode     string  `json:"currencyCode"`
	UnitPrice        float64 `json:"unitPrice"`
	TierMinimumUnits float64 `json:"tierMinimumUnits"`
	ArmRegionName    string  `json:"armRegionName"`
	MeterName        string  `json:"meterName"`
	ProductName      string  `json:"productName"`
	SKUName          string  `json:"skuName"`
	ServiceName      string  `json:"serviceName"`
	UnitOfMeasure    string  `json:"unitOfMeasure"`
	Type             string  `json:"type"`
	// RetailPrice is the published retail rate (equal to UnitPrice for the rows we
	// price, but the captured fixtures speak in retailPrice). For a VM
	// reservation row this is the FULL 1-Year term total, not an hourly rate.
	RetailPrice float64 `json:"retailPrice"`
	// ReservationTerm is "1 Year" / "3 Years" on a Reservation row, empty otherwise —
	// the field that distinguishes a reservation price from a Consumption (on-demand) one.
	ReservationTerm string `json:"reservationTerm"`
}

// FetchPremiumV2Rates fetches the Premium SSD v2 (Premium LRS) per-hour USD rates for
// one region and reduces them to a model.PremiumV2Rates. It selects:
//   - capacity: the "Provisioned Capacity" Consumption row's unitPrice (per GiB·hour);
//   - IOPS / throughput: the HIGHEST non-zero tierMinimumUnits Consumption row as the
//     chargeable per-unit rate, treating that tier floor as the free baseline (3000 /
//     125). The 0-tier rows (price 0, the free baseline) are never selected as the rate.
//
// A missing meter, or an IOPS/throughput meter with no chargeable (tier > 0) row,
// FAILS LOUD — a silent zero rate would make a disk look free and corrupt the
// right-sizing saving ratio.
func (c *RetailClient) FetchPremiumV2Rates(ctx context.Context, region string) (model.PremiumV2Rates, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Storage' and armRegionName eq '%s' and productName eq 'Azure Premium SSD v2' and skuName eq 'Premium LRS' and priceType eq '%s'",
		region, priceTypeConsumption)
	items, err := c.fetchAll(ctx, region, filter)
	if err != nil {
		return model.PremiumV2Rates{}, err
	}

	var (
		capacityRate                   float64
		haveCapacity                   bool
		iopsRate, iopsTier             float64
		throughputRate, throughputTier float64
	)
	for _, it := range items {
		if it.Type != priceTypeConsumption {
			continue // defensive: the filter already restricts to Consumption.
		}
		if it.SKUName != premiumV2SKUName {
			continue // reject foreign SKUs (Confidential Compute / Snapshots) whose
			// capacity meterNames also contain "Provisioned Capacity".
		}
		switch {
		case strings.Contains(it.MeterName, v2CapacityMeterFragment):
			capacityRate = it.UnitPrice
			haveCapacity = true
		case strings.Contains(it.MeterName, v2IOPSMeterFragment):
			if it.TierMinimumUnits > iopsTier {
				iopsTier = it.TierMinimumUnits
				iopsRate = it.UnitPrice
			}
		case strings.Contains(it.MeterName, v2ThroughputMeterFragment):
			if it.TierMinimumUnits > throughputTier {
				throughputTier = it.TierMinimumUnits
				throughputRate = it.UnitPrice
			}
		}
	}

	if !haveCapacity {
		return model.PremiumV2Rates{}, fmt.Errorf("premium ssd v2 %s: no provisioned-capacity meter found", region)
	}
	if capacityRate <= 0 {
		// Capacity is always charged from GiB 0; a non-positive rate means a wrong/empty
		// row was selected — fail loud rather than let every disk look free.
		return model.PremiumV2Rates{}, fmt.Errorf("premium ssd v2 %s: provisioned-capacity meter has non-positive rate %v", region, capacityRate)
	}
	if iopsTier <= 0 {
		return model.PremiumV2Rates{}, fmt.Errorf("premium ssd v2 %s: no chargeable (tier>0) provisioned-IOPS meter found", region)
	}
	if throughputTier <= 0 {
		return model.PremiumV2Rates{}, fmt.Errorf("premium ssd v2 %s: no chargeable (tier>0) provisioned-throughput meter found", region)
	}

	return model.PremiumV2Rates{
		Region:                   region,
		CapacityUSDPerGiBHour:    capacityRate,
		IOPSUSDPerHour:           iopsRate,
		ThroughputUSDPerMBpsHour: throughputRate,
		FreeIOPS:                 iopsTier,
		FreeMBps:                 throughputTier,
	}, nil
}

// FetchPremiumV1PriceSheet fetches the Premium SSD v1 P-tier (e.g. "P30 LRS") monthly
// USD prices for one region into a model.PremiumV1PriceSheet. It keeps ONLY the
// Consumption rows — the Reservation rows share the meterName at a ~11× higher price
// and would corrupt the sheet. An empty sheet FAILS LOUD.
func (c *RetailClient) FetchPremiumV1PriceSheet(ctx context.Context, region string) (model.PremiumV1PriceSheet, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Storage' and armRegionName eq '%s' and productName eq 'Premium SSD Managed Disks' and endswith(meterName, 'Disk') and priceType eq '%s'",
		region, priceTypeConsumption)
	items, err := c.fetchAll(ctx, region, filter)
	if err != nil {
		return model.PremiumV1PriceSheet{}, err
	}

	monthly := make(map[string]float64, len(items))
	for _, it := range items {
		if it.Type != priceTypeConsumption {
			continue // never let a Reservation row (same meterName, ~11× price) in.
		}
		monthly[it.SKUName] = it.UnitPrice
	}

	if len(monthly) == 0 {
		return model.PremiumV1PriceSheet{}, fmt.Errorf("premium ssd v1 %s: no consumption P-tier prices found", region)
	}
	return model.PremiumV1PriceSheet{Region: region, MonthlyUSD: monthly}, nil
}

// FetchStandardDiskPriceSheet fetches the Standard SSD (E) and Standard HDD (S) prices
// for one region: every tier in model.StandardSSDTiers / StandardHDDTiers by the EXACT
// meterName "<Tier> LRS Disk" (monthly USD), each Standard SSD "<Tier> ZRS Disk" the
// region sells, plus the per-10K USD of the "E4 LRS Disk Operations" / "S4 LRS Disk
// Operations" meters, on which transactions bill whatever the tier and redundancy (see
// model.StandardDiskPriceSheet). Exact matching excludes the "... Disk Mount", "... ZRS
// Disk Operations" and "Disk Transactions ... Disk Operations" rows; only Consumption
// rows count. Sheet keys are "<Tier> <Redundancy>", e.g. "E10 LRS".
//
// A missing or non-positive LRS tier price or Operations rate FAILS LOUD: a silent zero
// would make Standard look free. A missing ZRS tier is left out of
// the sheet, not an error, so a region without ZRS never aborts a sync; the detector
// then skips the Standard SSD candidate of a ZRS source (no retail price for the tier).
func (c *RetailClient) FetchStandardDiskPriceSheet(ctx context.Context, region string) (model.StandardDiskPriceSheet, error) {
	monthly := make(map[string]float64, 2*len(model.StandardSSDTiers)+len(model.StandardHDDTiers))
	ssdOps, err := c.fetchStandardFamily(ctx, region, "Standard SSD Managed Disks", model.StandardSSDTiers, "E4", true, monthly)
	if err != nil {
		return model.StandardDiskPriceSheet{}, err
	}
	hddOps, err := c.fetchStandardFamily(ctx, region, "Standard HDD Managed Disks", model.StandardHDDTiers, "S4", false, monthly)
	if err != nil {
		return model.StandardDiskPriceSheet{}, err
	}
	return model.StandardDiskPriceSheet{
		Region:          region,
		MonthlyUSD:      monthly,
		SSDOpsUSDPer10K: ssdOps,
		HDDOpsUSDPer10K: hddOps,
	}, nil
}

// fetchStandardFamily prices one Standard product: it writes each tier's
// "<Tier> LRS Disk" monthly USD into monthly under "<Tier> LRS" (and, when withZRS,
// any "<Tier> ZRS Disk" under "<Tier> ZRS") and returns the opsTier's
// "<opsTier> LRS Disk Operations" per-10K USD.
func (c *RetailClient) fetchStandardFamily(ctx context.Context, region, product string, tiers []model.StandardDiskTier, opsTier string, withZRS bool, monthly map[string]float64) (float64, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Storage' and armRegionName eq '%s' and productName eq '%s' and priceType eq '%s'",
		region, product, priceTypeConsumption)
	items, err := c.fetchAll(ctx, region, filter)
	if err != nil {
		return 0, err
	}

	opsMeter := opsTier + " LRS Disk Operations"
	wanted := map[string]bool{opsMeter: true}
	for _, t := range tiers {
		wanted[t.Name+" LRS Disk"] = true
		if withZRS {
			wanted[t.Name+" ZRS Disk"] = true
		}
	}

	prices := make(map[string]float64, len(wanted))
	for _, it := range items {
		if it.Type != priceTypeConsumption || !wanted[it.MeterName] {
			continue // never a Reservation row; never a Mount / ZRS Operations / Disk Transactions row.
		}
		if prev, ok := prices[it.MeterName]; ok && prev != it.UnitPrice {
			// Two rates for one meter is ambiguous; last-write-wins would drop money.
			return 0, fmt.Errorf("%s %s: meter %q has two consumption prices (%v and %v)", product, region, it.MeterName, prev, it.UnitPrice)
		}
		prices[it.MeterName] = it.UnitPrice
	}

	for _, t := range tiers {
		meter := t.Name + " LRS Disk"
		if prices[meter] <= 0 {
			return 0, fmt.Errorf("%s %s: no positive consumption price for meter %q", product, region, meter)
		}
		monthly[t.Name+" LRS"] = prices[meter]
		zrsMeter := t.Name + " ZRS Disk"
		if zrsPrice, ok := prices[zrsMeter]; ok {
			if zrsPrice <= 0 {
				return 0, fmt.Errorf("%s %s: non-positive consumption price for meter %q", product, region, zrsMeter)
			}
			monthly[t.Name+" ZRS"] = zrsPrice
		}
	}
	if prices[opsMeter] <= 0 {
		return 0, fmt.Errorf("%s %s: no positive consumption price for meter %q", product, region, opsMeter)
	}
	return prices[opsMeter], nil
}

// VMReservation returns the 1-Year reserved annual USD, the Linux/base on-demand hourly
// USD, and whether armSkuName is reservable in armRegion, for the per-resource
// reservation-savings estimator.
//
// It fetches ALL rows for the SKU+region in ONE query (no priceType over-constraint, the
// robust shape — the fixture has 11 rows for one query) and SELECTs in Go:
//
//   - On-demand baseline: the Linux/base Consumption row — Type=="Consumption" (rejecting
//     the Spot/Low-Priority/DevTestConsumption variants) AND ReservationTerm=="" AND a
//     meterName WITHOUT "Spot"/"Low Priority" AND a productName WITHOUT "Windows". VM
//     reservations are OS-AGNOSTIC: they cover compute irrespective of OS, so
//     the baseline MUST be the Linux/base rate, never the Windows-licensed row (whose price
//     bundles a license the reservation does not cover and would inflate the saving). When
//     >1 base row survives, the LOWEST retailPrice is chosen, so arrival order
//     cannot pick an arbitrary higher variant.
//   - Reservation: Type=="Reservation" AND ReservationTerm=="1 Year" AND a productName
//     WITHOUT "Windows". Its RetailPrice is the FULL 1-Year term total, used AS-IS (never
//     ×8760). The first such row is taken; a SECOND row with a DIFFERENT rate
//     for the same SKU+region FAILS LOUD (a silent pick would drop money).
//
// No 1-Year reservation row → Reservable=false, nil error (the SKU is simply skipped, not
// an error). A reservation row that EXISTS but has a non-positive rate, OR no usable
// on-demand Linux/base baseline at all, FAILS LOUD — a silent zero would make a reservable
// resource look free and corrupt the saving ratio.
func (c *RetailClient) VMReservation(ctx context.Context, armSkuName, armRegion string) (port.VMReservationPricing, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Virtual Machines' and armRegionName eq '%s' and armSkuName eq '%s'",
		armRegion, armSkuName)
	items, err := c.fetchAll(ctx, armRegion, filter)
	if err != nil {
		return port.VMReservationPricing{}, err
	}

	var (
		ondemandHourly float64
		haveOndemand   bool
		reservedAnnual float64
		haveReserved   bool
	)
	for _, it := range items {
		switch {
		case it.Type == priceTypeConsumption && it.ReservationTerm == "" &&
			!strings.Contains(it.MeterName, "Spot") &&
			!strings.Contains(it.MeterName, "Low Priority") &&
			!strings.Contains(it.ProductName, "Windows"):
			// Linux/base on-demand baseline (the LOWEST-OS-license base row).
			// Identical rows may repeat (same 0.23) across meter ids, and the surviving
			// base set may contain >1 distinct rate; take the MINIMUM so arrival order
			// cannot pick an arbitrary (higher) variant and understate the saving.
			if !haveOndemand || it.RetailPrice < ondemandHourly {
				ondemandHourly = it.RetailPrice
				haveOndemand = true
			}
		case it.Type == priceTypeReservation && it.ReservationTerm == reservationTerm1Year &&
			!strings.Contains(it.ProductName, "Windows"):
			// Take the FIRST 1-Year reservation row (symmetry with the on-demand guard).
			// Identical rows may repeat, but a SECOND row with a DIFFERENT retailPrice for
			// the same SKU+region is ambiguous — a silent last-write-wins pick would drop
			// money. Fail loud instead.
			if haveReserved && it.RetailPrice != reservedAnnual {
				return port.VMReservationPricing{}, fmt.Errorf(
					"vm reservation %s %s: multiple distinct 1-year reservation rates (%v and %v) for the same sku+region",
					armSkuName, armRegion, reservedAnnual, it.RetailPrice)
			}
			if !haveReserved {
				reservedAnnual = it.RetailPrice
				haveReserved = true
			}
		}
	}

	if !haveReserved {
		// Not reservable for the 1-Year term — skip, not an error.
		return port.VMReservationPricing{Reservable: false}, nil
	}
	if reservedAnnual <= 0 {
		return port.VMReservationPricing{}, fmt.Errorf("vm reservation %s %s: 1-year reservation row has non-positive rate %v", armSkuName, armRegion, reservedAnnual)
	}
	if !haveOndemand {
		// A reservable SKU with no on-demand Linux/base baseline is a data anomaly, not a
		// free resource — fail loud rather than emit a fraction against a missing baseline.
		return port.VMReservationPricing{}, fmt.Errorf("vm reservation %s %s: reservable but no on-demand Linux/base consumption row found", armSkuName, armRegion)
	}
	if ondemandHourly <= 0 {
		return port.VMReservationPricing{}, fmt.Errorf("vm reservation %s %s: on-demand Linux/base row has non-positive rate %v", armSkuName, armRegion, ondemandHourly)
	}

	return port.VMReservationPricing{
		ReservedAnnualUSD:      reservedAnnual,
		OndemandHourlyUSDLinux: ondemandHourly,
		Reservable:             true,
	}, nil
}

// DBVCoreReservation returns the 1-Year reserved annual USD, the on-demand hourly USD,
// and whether productName is reservable in armRegion, for a managed-database vCore
// series. productName is the compute :CostLine's MeterSubCategory — an EXACT match to
// the retail productName, so the join keys on it (no sku.name→series parsing).
//
// PostgreSQL is HARD-SCOPED in the filter (serviceName eq 'Azure Database for PostgreSQL').
// It fetches ALL rows for the productName+region in ONE query and SELECTs in Go, mirroring
// VMReservation's discipline:
//
//   - On-demand baseline: Type=="Consumption" AND ReservationTerm=="" AND a meterName
//     containing "vCore" AND productName==productName. The vCore meter is the per-vCore
//     compute rate; the productName guard rejects a foreign series' rows that share the
//     query (defense-in-depth — the server-side $filter does this too, but the test server
//     ignores it and serves every row). When >1 vCore row survives the MINIMUM retailPrice
//     is chosen, so arrival order cannot pick an arbitrary higher variant.
//   - Reservation: Type=="Reservation" AND ReservationTerm=="1 Year" AND
//     productName==productName. Its RetailPrice is the FULL 1-Year term total per vCore,
//     used AS-IS (never ×8760). The first such row is taken; a SECOND row with a DIFFERENT
//     rate for the same productName+region FAILS LOUD (a silent pick would drop money). The
//     "3 Years" row is ignored (its ReservationTerm != "1 Year").
//
// No 1-Year reservation row → Reservable=false, nil error (the series is simply skipped, not
// an error). A reservation row that EXISTS but has a non-positive rate, OR no usable on-demand
// vCore baseline, OR a non-positive on-demand rate, FAILS LOUD — a silent zero would make a
// reservable resource look free and corrupt the saving ratio.
func (c *RetailClient) DBVCoreReservation(ctx context.Context, productName, armRegion string) (port.DBReservationPricing, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Azure Database for PostgreSQL' and armRegionName eq '%s' and productName eq '%s'",
		armRegion, productName)
	items, err := c.fetchAll(ctx, armRegion, filter)
	if err != nil {
		return port.DBReservationPricing{}, err
	}

	var (
		ondemandHourly float64
		haveOndemand   bool
		reservedAnnual float64
		haveReserved   bool
	)
	for _, it := range items {
		switch {
		case it.Type == priceTypeConsumption && it.ReservationTerm == "" &&
			strings.Contains(it.MeterName, "vCore") &&
			it.ProductName == productName:
			// Per-vCore on-demand baseline. Identical rows may repeat across meter ids and
			// the surviving set may carry >1 distinct rate; take the MINIMUM so arrival order
			// cannot pick an arbitrary (higher) variant and understate the saving.
			if !haveOndemand || it.RetailPrice < ondemandHourly {
				ondemandHourly = it.RetailPrice
				haveOndemand = true
			}
		case it.Type == priceTypeReservation && it.ReservationTerm == reservationTerm1Year &&
			it.ProductName == productName:
			// Take the FIRST 1-Year reservation row; a SECOND row with a DIFFERENT retailPrice
			// for the same productName+region is ambiguous — a silent last-write-wins pick would
			// drop money. Fail loud instead.
			if haveReserved && it.RetailPrice != reservedAnnual {
				return port.DBReservationPricing{}, fmt.Errorf(
					"db reservation %s %s: multiple distinct 1-year reservation rates (%v and %v) for the same product+region",
					productName, armRegion, reservedAnnual, it.RetailPrice)
			}
			if !haveReserved {
				reservedAnnual = it.RetailPrice
				haveReserved = true
			}
		}
	}

	if !haveReserved {
		// Not reservable for the 1-Year term — skip, not an error.
		return port.DBReservationPricing{Reservable: false}, nil
	}
	if reservedAnnual <= 0 {
		return port.DBReservationPricing{}, fmt.Errorf("db reservation %s %s: 1-year reservation row has non-positive rate %v", productName, armRegion, reservedAnnual)
	}
	if !haveOndemand {
		return port.DBReservationPricing{}, fmt.Errorf("db reservation %s %s: reservable but no on-demand vCore consumption row found", productName, armRegion)
	}
	if ondemandHourly <= 0 {
		return port.DBReservationPricing{}, fmt.Errorf("db reservation %s %s: on-demand vCore row has non-positive rate %v", productName, armRegion, ondemandHourly)
	}

	return port.DBReservationPricing{
		ReservedAnnualUSD: reservedAnnual,
		OndemandHourlyUSD: ondemandHourly,
		Reservable:        true,
	}, nil
}

// DiskReservation returns the 1-Year reserved annual USD, the on-demand MONTHLY USD, and
// whether tier+storageType is reservable in armRegion, for a Premium SSD managed disk.
//
// It fetches ALL rows for the Premium SSD Managed Disks product in the region in ONE query
// (no priceType over-constraint, the robust shape) and SELECTs in Go by an EXACT meterName
// equal to "<tier> <storageType> Disk" (e.g. "P30 LRS Disk"), mirroring VMReservation's
// discipline:
//
//   - On-demand baseline: Type=="Consumption" AND ReservationTerm=="" AND meterName ==
//     "<tier> <storageType> Disk". The EXACT equality is what EXCLUDES the "<tier> <storageType>
//     Disk Mount" attach-fee row (a different meterName), so the capacity rate is never
//     contaminated by the mount fee. When >1 such row survives the MINIMUM retailPrice is
//     chosen, so arrival order cannot pick an arbitrary higher variant.
//   - Reservation: Type=="Reservation" AND ReservationTerm=="1 Year" AND the same exact
//     meterName. Its RetailPrice is the FULL 1-Year term total, used AS-IS (never ×12 — the
//     reservation row IS the annual total despite unitOfMeasure '1/Month'). The first such row
//     is taken; a SECOND row with a DIFFERENT rate for the same tier+storageType+region FAILS
//     LOUD (a silent pick would drop money). The "3 Years" row is ignored.
//
// No 1-Year reservation row → Reservable=false, nil error (the tier/storageType is simply
// skipped — e.g. ZRS or P15-and-below have no reservation row). A reservation row that EXISTS
// but has a non-positive rate, OR no usable on-demand capacity row, OR a non-positive on-demand
// monthly rate, FAILS LOUD — a silent zero would make a reservable disk look free and corrupt
// the saving ratio. The on-demand rate returned is MONTHLY — the caller
// annualizes it ×12, NOT ×8760.
func (c *RetailClient) DiskReservation(ctx context.Context, tier, storageType, armRegion string) (port.DiskReservationPricing, error) {
	filter := fmt.Sprintf(
		"serviceName eq 'Storage' and armRegionName eq '%s' and productName eq 'Premium SSD Managed Disks'",
		armRegion)
	items, err := c.fetchAll(ctx, armRegion, filter)
	if err != nil {
		return port.DiskReservationPricing{}, err
	}

	// Uppercase both tier and storageType so the EXACT meterName match stays consistent
	// with the case-insensitive model.DiskReservable gate: a lowercase/mixed-case sku that
	// passes the gate must NOT then be silently dropped here by an exact-match miss (the
	// silent-skip / money-vanishes shape).
	wantMeter := fmt.Sprintf("%s %s Disk", strings.ToUpper(tier), strings.ToUpper(storageType)) // e.g. "P30 LRS Disk" — EXACT, excludes "... Disk Mount".

	var (
		ondemandMonthly float64
		haveOndemand    bool
		reservedAnnual  float64
		haveReserved    bool
	)
	for _, it := range items {
		switch {
		case it.Type == priceTypeConsumption && it.ReservationTerm == "" &&
			it.MeterName == wantMeter:
			// Per-month capacity baseline. The EXACT meterName equality excludes the
			// "<tier> <storageType> Disk Mount" attach fee. Identical rows may repeat and the
			// surviving set may carry >1 distinct rate; take the MINIMUM so arrival order cannot
			// pick an arbitrary (higher) variant and understate the saving.
			if !haveOndemand || it.RetailPrice < ondemandMonthly {
				ondemandMonthly = it.RetailPrice
				haveOndemand = true
			}
		case it.Type == priceTypeReservation && it.ReservationTerm == reservationTerm1Year &&
			it.MeterName == wantMeter:
			// Take the FIRST 1-Year reservation row; a SECOND row with a DIFFERENT retailPrice
			// for the same tier+storageType+region is ambiguous — a silent last-write-wins pick
			// would drop money. Fail loud instead.
			if haveReserved && it.RetailPrice != reservedAnnual {
				return port.DiskReservationPricing{}, fmt.Errorf(
					"disk reservation %s/%s %s: multiple distinct 1-year reservation rates (%v and %v) for the same tier+region",
					tier, storageType, armRegion, reservedAnnual, it.RetailPrice)
			}
			if !haveReserved {
				reservedAnnual = it.RetailPrice
				haveReserved = true
			}
		}
	}

	if !haveReserved {
		// Not reservable for the 1-Year term — skip, not an error (ZRS / P15-and-below).
		return port.DiskReservationPricing{Reservable: false}, nil
	}
	if reservedAnnual <= 0 {
		return port.DiskReservationPricing{}, fmt.Errorf("disk reservation %s/%s %s: 1-year reservation row has non-positive rate %v", tier, storageType, armRegion, reservedAnnual)
	}
	if !haveOndemand {
		return port.DiskReservationPricing{}, fmt.Errorf("disk reservation %s/%s %s: reservable but no on-demand capacity row found", tier, storageType, armRegion)
	}
	if ondemandMonthly <= 0 {
		return port.DiskReservationPricing{}, fmt.Errorf("disk reservation %s/%s %s: on-demand capacity row has non-positive rate %v", tier, storageType, armRegion, ondemandMonthly)
	}

	return port.DiskReservationPricing{
		ReservedAnnualUSD:  reservedAnnual,
		OndemandMonthlyUSD: ondemandMonthly,
		Reservable:         true,
	}, nil
}

// fetchAll runs the USD retail query for filter and follows NextPageLink to
// completion, returning every row.
func (c *RetailClient) fetchAll(ctx context.Context, region, filter string) ([]retailItem, error) {
	u := fmt.Sprintf("%s/api/retail/prices?currencyCode='USD'&$filter=%s",
		c.baseURL, url.QueryEscape(filter))

	var out []retailItem
	page := 0
	for u != "" {
		page++
		raw, err := c.get(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("retail prices %s page %d: %w", region, page, err)
		}
		var resp retailResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding retail prices %s page %d: %w", region, page, err)
		}
		out = append(out, resp.Items...)
		if u, err = checkNextLink(resp.NextPageLink, c.baseURL); err != nil {
			return nil, fmt.Errorf("retail prices %s page %d: %w", region, page, err)
		}
	}
	return out, nil
}

// get performs a GET against rawURL, retrying on throttling (429) and transient 5xx
// with bounded backoff, and returns the raw response body. Mirrors ReservationClient.get
// but sends no Authorization header (the endpoint is public).
func (c *RetailClient) get(ctx context.Context, rawURL string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		raw, retryAfter, err := c.doGet(ctx, rawURL)
		if err == nil {
			return raw, nil
		}

		var throttled *retryableError
		if !asRetryable(err, &throttled) || attempt >= retailMaxRetries {
			return nil, err
		}

		delay := backoff(attempt, retryAfter)
		c.logger.Warn().
			Int("attempt", attempt+1).
			Dur("wait", delay).
			Err(err).
			Msg("retail request throttled or transient; backing off")

		if err := c.wait(ctx, delay); err != nil {
			return nil, fmt.Errorf("context cancelled during backoff: %w", err)
		}
	}
}

// doGet performs a single unauthenticated GET and returns the raw body. A 429 or 5xx
// is wrapped in a retryableError carrying any Retry-After hint.
func (c *RetailClient) doGet(ctx context.Context, rawURL string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, 0, fmt.Errorf("creating request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("sending retail request: %w", err)
	}
	defer closeBody(resp.Body, c.logger)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("reading retail response: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		return raw, 0, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, ra, &retryableError{status: resp.StatusCode, body: snippet(raw)}
	default:
		return nil, 0, fmt.Errorf("retail request failed: status %d: %s", resp.StatusCode, snippet(raw))
	}
}
