package azure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port/porttest"
)

// TestVMReservation_ContractOverFixture drives the REAL RetailClient through the shared
// porttest reservation-pricing contract: the server routes by armSkuName in the $filter so
// the reservable SKU (Standard_D4s_v5, served the golden fixture) and a non-reservable SKU
// (served a Consumption-only body) both go through the same client — so a fake-vs-real
// divergence cannot hide.
func TestVMReservation_ContractOverFixture(t *testing.T) {
	vmFixture, err := os.ReadFile("testdata/retail-reservation/vm.json")
	if err != nil {
		t.Fatalf("reading vm fixture: %v", err)
	}
	diskFixture, err := os.ReadFile("testdata/retail-reservation/managed-disk-p30-p40-westeurope.json")
	if err != nil {
		t.Fatalf("reading disk fixture: %v", err)
	}
	pgFixture, err := os.ReadFile("testdata/retail-reservation/postgres-flexible-gp-dsv3.json")
	if err != nil {
		t.Fatalf("reading postgres fixture: %v", err)
	}
	const consumptionOnly = `{"Items":[
	  {"retailPrice":0.30,"productName":"Virtual Machines NVv4 Series","skuName":"Standard_NV6","serviceName":"Virtual Machines","meterName":"NV6","type":"Consumption","armSkuName":"Standard_NV6","armRegionName":"polandcentral"}
	],"NextPageLink":null}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("$filter")
		var body []byte
		switch {
		case strings.Contains(filter, "Standard_D4s_v5"):
			body = vmFixture
		case strings.Contains(filter, "Premium SSD Managed Disks"):
			body = diskFixture
		case strings.Contains(filter, "Azure Database for PostgreSQL"):
			body = pgFixture
		default:
			body = []byte(consumptionOnly)
		}
		if _, err := w.Write(body); err != nil {
			t.Errorf("writing response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestRetailClient(t, srv.URL)

	// Reservable disk = P30/LRS/westeurope (the fixture has its 1-Year row + capacity row);
	// non-reservable = P15/LRS/westeurope (no reservation row for sub-P30 tiers).
	porttest.AssertReservationPricingContract(t, c, porttest.ReservationContractParams{
		ReservableSKU: "Standard_D4s_v5", ReservableRegion: "polandcentral",
		NonReservableSKU: "Standard_NV6", NonReservableRegion: "polandcentral",
		ReservableDiskTier: "P30", ReservableDiskStorageType: "LRS", ReservableDiskRegion: "westeurope",
		NonReservableDiskTier: "P15", NonReservableDiskStorageType: "LRS", NonReservableDiskRegion: "westeurope",
		ReservableDBProduct: gpProductName, ReservableDBRegion: "polandcentral",
		NonReservableDBProduct: "Azure Database for PostgreSQL Flexible Server Burstable BS Series Compute", NonReservableDBRegion: "polandcentral",
	})
}

// TestDiskReservation_SelectsReservationAndOndemand drives the full golden fixture
// (managed-disk-p30-p40-westeurope.json — verbatim live retail response for Premium SSD Managed
// Disks, westeurope) and asserts the adapter selects, for P30/P40 LRS: the 1-Year reservation
// retailPrice AS-IS (1695.0 / 3248.0 — NOT ×12) and the per-MONTH on-demand capacity rate
// (148.68 / 284.9371). The 148.68 assertion ALSO proves the "P30 LRS Disk Mount" attach fee
// (8.541) was excluded by the exact meterName equality.
func TestDiskReservation_SelectsReservationAndOndemand(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/managed-disk-p30-p40-westeurope.json")
	c := newTestRetailClient(t, srv.URL)

	cases := []struct {
		tier               string
		wantReservedAnnual float64
		wantOndemandMonth  float64
	}{
		{"P30", 1695.0, 148.68},   // ondemand 148.68 NOT the 8.541 "P30 LRS Disk Mount" fee; reserved 1695 AS-IS NOT ×12=20340.
		{"P40", 3248.0, 284.9371}, // ondemand 284.9371 NOT the 17.082 "P40 LRS Disk Mount" fee.
	}
	for _, tc := range cases {
		t.Run(tc.tier, func(t *testing.T) {
			got, err := c.DiskReservation(context.Background(), tc.tier, "LRS", "westeurope")
			if err != nil {
				t.Fatalf("DiskReservation: %v", err)
			}
			if !got.Reservable {
				t.Fatalf("Reservable = false, want true (the fixture has a 1-Year reservation row for %s LRS)", tc.tier)
			}
			if got.ReservedAnnualUSD != tc.wantReservedAnnual {
				t.Errorf("ReservedAnnualUSD = %v, want %v (the 1-Year row AS-IS, NOT ×12)", got.ReservedAnnualUSD, tc.wantReservedAnnual)
			}
			if got.OndemandMonthlyUSD != tc.wantOndemandMonth {
				t.Errorf("OndemandMonthlyUSD = %v, want %v (the capacity row, NOT the Disk Mount attach fee)", got.OndemandMonthlyUSD, tc.wantOndemandMonth)
			}
		})
	}
}

// TestDiskReservation_LowercaseTierStorageTypeStillFound guards the silent-skip footgun: the
// case-insensitive model.DiskReservable gate admits a lowercase/mixed-case tier+storageType, so
// DiskReservation MUST canonicalize them before the EXACT meterName match — otherwise a sku that
// passes the gate would miss the meter and be silently reported Reservable=false (money vanishes).
// Calling with lowercase "p30"/"lrs" must still resolve to the "P30 LRS Disk" meter.
func TestDiskReservation_LowercaseTierStorageTypeStillFound(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/managed-disk-p30-p40-westeurope.json")
	c := newTestRetailClient(t, srv.URL)

	got, err := c.DiskReservation(context.Background(), "p30", "lrs", "westeurope")
	if err != nil {
		t.Fatalf("DiskReservation: %v", err)
	}
	if !got.Reservable {
		t.Fatalf("Reservable = false, want true (lowercase tier/storageType must still match the meter)")
	}
	if got.ReservedAnnualUSD != 1695.0 {
		t.Errorf("ReservedAnnualUSD = %v, want 1695.0", got.ReservedAnnualUSD)
	}
	if got.OndemandMonthlyUSD != 148.68 {
		t.Errorf("OndemandMonthlyUSD = %v, want 148.68", got.OndemandMonthlyUSD)
	}
}

// TestDiskReservation_NonReservable proves a tier/storage type with NO 1-Year reservation row
// returns Reservable=false and a nil error — skipped, not an error. ZRS and sub-P30 tiers (P15)
// have no reservation row in the fixture.
func TestDiskReservation_NonReservable(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/managed-disk-p30-p40-westeurope.json")
	c := newTestRetailClient(t, srv.URL)

	cases := []struct {
		name        string
		tier        string
		storageType string
	}{
		{"zrs_has_no_reservation_row", "P30", "ZRS"},
		{"sub_p30_tier_has_no_reservation_row", "P15", "LRS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.DiskReservation(context.Background(), tc.tier, tc.storageType, "westeurope")
			if err != nil {
				t.Fatalf("DiskReservation: %v, want nil (non-reservable is not an error)", err)
			}
			if got.Reservable {
				t.Fatalf("Reservable = true, want false (no 1-Year reservation row for %s %s)", tc.tier, tc.storageType)
			}
		})
	}
}

// TestDiskReservation_ZeroReservedRateFailsLoud proves a 1-Year Reservation row whose
// retailPrice is 0 FAILS LOUD — a silent zero would make the disk look free.
func TestDiskReservation_ZeroReservedRateFailsLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":148.68,"productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Consumption","armRegionName":"westeurope"},
	  {"retailPrice":0,"reservationTerm":"1 Year","productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Reservation","armRegionName":"westeurope"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.DiskReservation(context.Background(), "P30", "LRS", "westeurope"); err == nil {
		t.Fatal("expected fail-loud error for a zero-rate 1-Year reservation row, got nil")
	}
}

// TestDiskReservation_TwoDistinctReservedRatesFailLoud proves that two 1-Year Reservation rows
// with DIFFERENT retailPrices for the same tier+storageType+region FAIL LOUD instead of
// silently last-write-wins picking one.
func TestDiskReservation_TwoDistinctReservedRatesFailLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":148.68,"productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Consumption","armRegionName":"westeurope"},
	  {"retailPrice":1695.0,"reservationTerm":"1 Year","productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Reservation","armRegionName":"westeurope"},
	  {"retailPrice":1700.0,"reservationTerm":"1 Year","productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Reservation","armRegionName":"westeurope"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.DiskReservation(context.Background(), "P30", "LRS", "westeurope"); err == nil {
		t.Fatal("expected fail-loud error for two distinct 1-year reservation rates, got nil")
	}
}

// TestDiskReservation_MissingOndemandFailsLoud proves a reservable disk (1-Year row present) with
// NO matching on-demand capacity row FAILS LOUD — a reservable disk with no baseline is a data
// anomaly, not a free resource. The only Consumption row here is the "Disk Mount" attach fee,
// which the exact meterName equality rejects, so no capacity baseline survives.
func TestDiskReservation_MissingOndemandFailsLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":8.541,"productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk Mount","type":"Consumption","armRegionName":"westeurope"},
	  {"retailPrice":1695.0,"reservationTerm":"1 Year","productName":"Premium SSD Managed Disks","skuName":"P30 LRS","serviceName":"Storage","meterName":"P30 LRS Disk","type":"Reservation","armRegionName":"westeurope"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.DiskReservation(context.Background(), "P30", "LRS", "westeurope"); err == nil {
		t.Fatal("expected fail-loud error for a reservable disk with no on-demand capacity row, got nil")
	}
}

// TestVMReservation_SelectsLinuxBaseAndReservation drives the full golden fixture
// (testdata/retail-reservation/vm.json — polandcentral / Standard_D4s_v5, verbatim live
// retail response) and asserts the adapter selects:
//   - the Linux/base on-demand row (0.23), NOT the Windows row (0.414), NOT Spot, NOT Low
//     Priority, NOT DevTestConsumption;
//   - the 1-Year reservation row (1243.0), NOT the 3-Years row.
func TestVMReservation_SelectsLinuxBaseAndReservation(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/vm.json")
	c := newTestRetailClient(t, srv.URL)

	got, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral")
	if err != nil {
		t.Fatalf("VMReservation: %v", err)
	}
	if !got.Reservable {
		t.Fatalf("Reservable = false, want true (the fixture has a 1-Year reservation row)")
	}
	if got.ReservedAnnualUSD != 1243.0 {
		t.Errorf("ReservedAnnualUSD = %v, want 1243.0 (the 1-Year row, NOT the 2388 3-Years row)", got.ReservedAnnualUSD)
	}
	if got.OndemandHourlyUSDLinux != 0.23 {
		t.Errorf("OndemandHourlyUSDLinux = %v, want 0.23 (Linux/base, NOT 0.414 Windows / NOT Spot / NOT Low Priority)", got.OndemandHourlyUSDLinux)
	}
}

// TestVMReservation_RejectsNonBaselineRows proves, row by row, that the on-demand baseline
// selection rejects every non-Linux/base on-demand variant present in the real retail
// response. Each case serves a body whose ONLY Consumption rows are the rejected variant
// plus a Reservation row — so if the adapter (wrongly) selected the variant it would
// surface its price as OndemandHourlyUSDLinux; instead it must FAIL LOUD (no Linux/base
// baseline found).
func TestVMReservation_RejectsNonBaselineRows(t *testing.T) {
	const reservationRow = `{"retailPrice":1243.0,"reservationTerm":"1 Year","productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Reservation","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}`

	cases := []struct {
		name      string
		rejectRow string // a Consumption-typed row that must NOT be chosen as the baseline
	}{
		{
			name:      "windows",
			rejectRow: `{"retailPrice":0.414,"productName":"Virtual Machines Dsv5 Series Windows","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}`,
		},
		{
			name:      "spot",
			rejectRow: `{"retailPrice":0.076756,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5 Spot","serviceName":"Virtual Machines","meterName":"D4s v5 Spot","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}`,
		},
		{
			name:      "low_priority",
			rejectRow: `{"retailPrice":0.046,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5 Low Priority","serviceName":"Virtual Machines","meterName":"D4s v5 Low Priority","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"Items":[` + tc.rejectRow + `,` + reservationRow + `],"NextPageLink":null}`
			c := newTestRetailClient(t, serveBody(t, body).URL)
			if _, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral"); err == nil {
				t.Fatalf("expected fail-loud (no Linux/base baseline) when the only on-demand row is %s, got nil error", tc.name)
			}
		})
	}
}

// TestVMReservation_NotReservable proves a SKU+region with ONLY Consumption rows (no
// 1-Year Reservation row) returns Reservable=false and a nil error — skipped, not an
// error. It serves a trimmed body (the Linux/base row only).
func TestVMReservation_NotReservable(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.23,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	got, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral")
	if err != nil {
		t.Fatalf("VMReservation: %v, want nil (non-reservable is not an error)", err)
	}
	if got.Reservable {
		t.Fatalf("Reservable = true, want false (no 1-Year reservation row in the body)")
	}
}

// TestVMReservation_ZeroReservedRateFailsLoud proves a body with a 1-Year Reservation row
// whose retailPrice is 0 FAILS LOUD — a silent zero would make the resource look free.
func TestVMReservation_ZeroReservedRateFailsLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.23,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"},
	  {"retailPrice":0,"reservationTerm":"1 Year","productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Reservation","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral"); err == nil {
		t.Fatal("expected fail-loud error for a zero-rate 1-Year reservation row, got nil")
	}
}

// TestVMReservation_TwoDistinctReservedRatesFailLoud proves that two 1-Year Reservation
// rows with DIFFERENT retailPrices for the same SKU+region FAIL LOUD instead of silently
// last-write-wins picking one (a silent collapse would drop money).
func TestVMReservation_TwoDistinctReservedRatesFailLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.23,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"},
	  {"retailPrice":1243.0,"reservationTerm":"1 Year","productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Reservation","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"},
	  {"retailPrice":1300.0,"reservationTerm":"1 Year","productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Reservation","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral"); err == nil {
		t.Fatal("expected fail-loud error for two distinct 1-year reservation rates, got nil")
	}
}

// TestVMReservation_SelectsLowestBaseOndemand proves that when >1 base (non-Windows/Spot/
// Low-Priority) Consumption row survives at DIFFERENT prices, the adapter selects the
// MINIMUM rather than the first by arrival order. The higher-priced base row
// is listed FIRST so a first-survivor bug would surface 0.30 instead of 0.23.
func TestVMReservation_SelectsLowestBaseOndemand(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.30,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"},
	  {"retailPrice":0.23,"productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Consumption","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"},
	  {"retailPrice":1243.0,"reservationTerm":"1 Year","productName":"Virtual Machines Dsv5 Series","skuName":"Standard_D4s_v5","serviceName":"Virtual Machines","meterName":"D4s v5","type":"Reservation","armSkuName":"Standard_D4s_v5","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	got, err := c.VMReservation(context.Background(), "Standard_D4s_v5", "polandcentral")
	if err != nil {
		t.Fatalf("VMReservation: %v", err)
	}
	if got.OndemandHourlyUSDLinux != 0.23 {
		t.Errorf("OndemandHourlyUSDLinux = %v, want 0.23 (lowest base, NOT the first-listed 0.30)", got.OndemandHourlyUSDLinux)
	}
}

const gpProductName = "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute"

// TestDBVCoreReservation_SelectsReservationAndOndemand drives the full golden fixture
// (postgres-flexible-gp-dsv3.json) and asserts the adapter selects, for the GP Dsv3 series:
// the 1-Year reservation row (449.0, NOT the 899.0 3-Years row) and the per-vCore on-demand
// Consumption row (0.1015).
func TestDBVCoreReservation_SelectsReservationAndOndemand(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/postgres-flexible-gp-dsv3.json")
	c := newTestRetailClient(t, srv.URL)

	got, err := c.DBVCoreReservation(context.Background(), gpProductName, "polandcentral")
	if err != nil {
		t.Fatalf("DBVCoreReservation: %v", err)
	}
	if !got.Reservable {
		t.Fatalf("Reservable = false, want true (the fixture has a 1-Year reservation row)")
	}
	if got.ReservedAnnualUSD != 449.0 {
		t.Errorf("ReservedAnnualUSD = %v, want 449.0 (the 1-Year row, NOT the 899.0 3-Years row)", got.ReservedAnnualUSD)
	}
	if got.OndemandHourlyUSD != 0.1015 {
		t.Errorf("OndemandHourlyUSD = %v, want 0.1015 (the per-vCore Consumption row)", got.OndemandHourlyUSD)
	}
}

// TestDBVCoreReservation_BurstableNotReservable proves the productName guard: the same
// fixture (served whole — the test server ignores the $filter) carries Burstable rows with NO
// 1-Year reservation row, and the GP series' reservation row must NOT leak across the
// productName boundary. The Burstable query returns Reservable=false, nil error.
func TestDBVCoreReservation_BurstableNotReservable(t *testing.T) {
	srv := serveFixture(t, "testdata/retail-reservation/postgres-flexible-gp-dsv3.json")
	c := newTestRetailClient(t, srv.URL)

	got, err := c.DBVCoreReservation(context.Background(),
		"Azure Database for PostgreSQL Flexible Server Burstable BS Series Compute", "polandcentral")
	if err != nil {
		t.Fatalf("DBVCoreReservation: %v, want nil (non-reservable is not an error)", err)
	}
	if got.Reservable {
		t.Fatalf("Reservable = true, want false (Burstable has no 1-Year row; the GP reservation row must not leak)")
	}
}

// TestDBVCoreReservation_ZeroReservedRateFailsLoud proves a 1-Year Reservation row whose
// retailPrice is 0 FAILS LOUD — a silent zero would make the resource look free.
func TestDBVCoreReservation_ZeroReservedRateFailsLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.10,"productName":"P","serviceName":"Azure Database for PostgreSQL","meterName":"vCore","type":"Consumption","armRegionName":"polandcentral"},
	  {"retailPrice":0,"reservationTerm":"1 Year","productName":"P","serviceName":"Azure Database for PostgreSQL","meterName":"vCore","type":"Reservation","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.DBVCoreReservation(context.Background(), "P", "polandcentral"); err == nil {
		t.Fatal("expected fail-loud error for a zero-rate 1-Year reservation row, got nil")
	}
}

// TestDBVCoreReservation_TwoDistinctReservedRatesFailLoud proves that two 1-Year Reservation
// rows with DIFFERENT retailPrices for the same productName+region FAIL LOUD instead of
// silently last-write-wins picking one.
func TestDBVCoreReservation_TwoDistinctReservedRatesFailLoud(t *testing.T) {
	const body = `{"Items":[
	  {"retailPrice":0.10,"productName":"P","serviceName":"Azure Database for PostgreSQL","meterName":"vCore","type":"Consumption","armRegionName":"polandcentral"},
	  {"retailPrice":449.0,"reservationTerm":"1 Year","productName":"P","serviceName":"Azure Database for PostgreSQL","meterName":"vCore","type":"Reservation","armRegionName":"polandcentral"},
	  {"retailPrice":500.0,"reservationTerm":"1 Year","productName":"P","serviceName":"Azure Database for PostgreSQL","meterName":"vCore","type":"Reservation","armRegionName":"polandcentral"}
	],"NextPageLink":null}`
	c := newTestRetailClient(t, serveBody(t, body).URL)

	if _, err := c.DBVCoreReservation(context.Background(), "P", "polandcentral"); err == nil {
		t.Fatal("expected fail-loud error for two distinct 1-year reservation rates, got nil")
	}
}

// serveBody serves body verbatim on every request, mirroring serveFixture but for an
// inline JSON body.
func serveBody(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("writing response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}
