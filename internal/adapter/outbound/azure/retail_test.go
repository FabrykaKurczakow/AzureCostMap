package azure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// newTestRetailClient builds a RetailClient pointed at srv with an instant backoff
// wait so retry paths run without sleeping.
func newTestRetailClient(t *testing.T, baseURL string) *RetailClient {
	t.Helper()
	c := NewRetailClient(RetailConfig{Timeout: 5 * time.Second, Logger: zerolog.Nop()})
	c.baseURL = baseURL
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

func serveFixture(t *testing.T, path string) *httptest.Server {
	t.Helper()
	fixture, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", path, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(fixture); err != nil {
			t.Errorf("writing fixture response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchPremiumV2Rates(t *testing.T) {
	srv := serveFixture(t, "testdata/retail/premium_ssd_v2_westeurope_usd.json")
	c := newTestRetailClient(t, srv.URL)

	rates, err := c.FetchPremiumV2Rates(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchPremiumV2Rates: %v", err)
	}

	// Capacity: the per-GiB·hour rate (single tier-0 row).
	if rates.CapacityUSDPerGiBHour != 0.00013 {
		t.Errorf("capacity = %v, want 0.00013", rates.CapacityUSDPerGiBHour)
	}
	// IOPS: the CHARGEABLE tier (3000), NOT the free 0-tier (price 0).
	if rates.IOPSUSDPerHour != 0.000008 || rates.FreeIOPS != 3000 {
		t.Errorf("iops rate/free = %v/%v, want 0.000008/3000 (chargeable tier, not the 0-tier)", rates.IOPSUSDPerHour, rates.FreeIOPS)
	}
	// Throughput: the chargeable tier (125), NOT the free 0-tier.
	if rates.ThroughputUSDPerMBpsHour != 0.000065 || rates.FreeMBps != 125 {
		t.Errorf("throughput rate/free = %v/%v, want 0.000065/125", rates.ThroughputUSDPerMBpsHour, rates.FreeMBps)
	}
}

func TestFetchPremiumV1PriceSheet_SelectsConsumptionNotReservation(t *testing.T) {
	// The fixture contains BOTH Consumption and Reservation rows for the same P-tier
	// meterName (e.g. P30 LRS Disk = 148.68 Consumption AND 1695.0 Reservation), so this
	// exercises the Consumption-only selection in the adapter.
	srv := serveFixture(t, "testdata/retail/premium_ssd_v1_ptiers_westeurope_usd.json")
	c := newTestRetailClient(t, srv.URL)

	sheet, err := c.FetchPremiumV1PriceSheet(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchPremiumV1PriceSheet: %v", err)
	}

	// These P-tiers each appear TWICE in the fixture (Consumption + a ~11× Reservation
	// row). Asserting the Consumption value proves the Reservation row was rejected.
	cases := map[string]float64{
		"P30 LRS": 148.68,   // NOT the 1695.0 Reservation row.
		"P40 LRS": 284.9371, // NOT 3248.0.
		"P50 LRS": 545.0971, // NOT 6214.0.
		"P20 LRS": 80.54,    // single-listed Consumption tier.
		"P10 LRS": 21.68,
		// ZRS tiers key by the same retail skuName, so a Premium_ZRS disk prices against
		// them via tierSKUKey (redundancy match).
		"P20 ZRS": 120.79,
		"P15 ZRS": 62.716,
	}
	for sku, want := range cases {
		got, ok := sheet.MonthlyUSD[sku]
		if !ok {
			t.Errorf("%s missing from sheet", sku)
			continue
		}
		if got != want {
			t.Errorf("%s = %v, want %v (Consumption price, not Reservation)", sku, got, want)
		}
	}
}

// TestFetchPremiumV2Rates_RejectsForeignSKUCapacity proves the in-code skuName guard:
// the 'Azure Premium SSD v2' product also carries 'Confidential Compute Encryption LRS'
// and 'Instant Access Snapshots LRS' SKUs whose meterNames ALSO contain
// "Provisioned Capacity". If a server-side filter regression let one through, it must
// NOT overwrite the real Premium LRS capacity rate. The test server ignores $filter
// (returns the body verbatim), so this exercises the code path, not the query string.
func TestFetchPremiumV2Rates_RejectsForeignSKUCapacity(t *testing.T) {
	// A foreign-SKU capacity row (price 0.00099) appears AFTER the real one (0.00013);
	// last-write-wins WITHOUT the guard would pick 0.00099.
	const body = `{"Items":[
	  {"currencyCode":"USD","unitPrice":0.00013,"tierMinimumUnits":0,"meterName":"Premium LRS Provisioned Capacity","skuName":"Premium LRS","type":"Consumption"},
	  {"currencyCode":"USD","unitPrice":0.000008,"tierMinimumUnits":3000,"meterName":"Premium LRS Provisioned IOPS","skuName":"Premium LRS","type":"Consumption"},
	  {"currencyCode":"USD","unitPrice":0.000065,"tierMinimumUnits":125,"meterName":"Premium LRS Provisioned Throughput (MBps)","skuName":"Premium LRS","type":"Consumption"},
	  {"currencyCode":"USD","unitPrice":0.00099,"tierMinimumUnits":0,"meterName":"Confidential Compute Encryption LRS Provisioned Capacity","skuName":"Confidential Compute Encryption LRS","type":"Consumption"}
	],"NextPageLink":null}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("writing response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestRetailClient(t, srv.URL)

	rates, err := c.FetchPremiumV2Rates(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchPremiumV2Rates: %v", err)
	}
	if rates.CapacityUSDPerGiBHour != 0.00013 {
		t.Fatalf("capacity = %v, want 0.00013 (foreign-SKU capacity row must be rejected, not overwrite)", rates.CapacityUSDPerGiBHour)
	}
}

func TestFetchPremiumV2Rates_MissingMeterFailsLoud(t *testing.T) {
	// A fixture with only the capacity meter (no IOPS/throughput) must fail loud, not
	// silently return a zero IOPS rate.
	const body = `{"Items":[
	  {"currencyCode":"USD","unitPrice":0.00013,"tierMinimumUnits":0,"armRegionName":"westeurope","meterName":"Premium LRS Provisioned Capacity","productName":"Azure Premium SSD v2","skuName":"Premium LRS","serviceName":"Storage","unitOfMeasure":"1 GiB/Hour","type":"Consumption"}
	],"NextPageLink":null}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("writing response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestRetailClient(t, srv.URL)

	if _, err := c.FetchPremiumV2Rates(context.Background(), "westeurope"); err == nil {
		t.Fatal("expected fail-loud error for missing IOPS/throughput meter, got nil")
	}
}

func TestRetailClient_PagesAndRetries(t *testing.T) {
	// Page 1 returns a 429 once (retry), then the IOPS chargeable row + a NextPageLink;
	// page 2 returns the capacity + throughput rows. Proves paging + 429 backoff.
	var srv *httptest.Server
	var calls int
	write := func(w http.ResponseWriter, body string) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("writing response: %v", err)
		}
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case calls == 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			write(w, `{}`)
		case r.URL.Query().Get("page") != "2":
			write(w, `{"Items":[
			  {"currencyCode":"USD","unitPrice":0.000008,"tierMinimumUnits":3000,"meterName":"Premium LRS Provisioned IOPS","skuName":"Premium LRS","type":"Consumption"},
			  {"currencyCode":"USD","unitPrice":0,"tierMinimumUnits":0,"meterName":"Premium LRS Provisioned IOPS","skuName":"Premium LRS","type":"Consumption"}
			],"NextPageLink":"`+srv.URL+`/api/retail/prices?page=2"}`)
		default:
			write(w, `{"Items":[
			  {"currencyCode":"USD","unitPrice":0.00013,"tierMinimumUnits":0,"meterName":"Premium LRS Provisioned Capacity","skuName":"Premium LRS","type":"Consumption"},
			  {"currencyCode":"USD","unitPrice":0.000065,"tierMinimumUnits":125,"meterName":"Premium LRS Provisioned Throughput (MBps)","skuName":"Premium LRS","type":"Consumption"}
			],"NextPageLink":null}`)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestRetailClient(t, srv.URL)

	rates, err := c.FetchPremiumV2Rates(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchPremiumV2Rates: %v", err)
	}
	if rates.CapacityUSDPerGiBHour != 0.00013 || rates.IOPSUSDPerHour != 0.000008 || rates.ThroughputUSDPerMBpsHour != 0.000065 {
		t.Fatalf("rates after paging = %+v, want capacity 0.00013 / iops 0.000008 / tput 0.000065", rates)
	}
	if calls < 3 {
		t.Fatalf("calls = %d, want >=3 (one 429 retry + two pages)", calls)
	}
}
