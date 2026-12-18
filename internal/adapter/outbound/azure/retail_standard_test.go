package azure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const (
	standardSSDFixture = "testdata/retail/standard_ssd_westeurope_usd.json"
	standardHDDFixture = "testdata/retail/standard_hdd_westeurope_usd.json"
)

// serveStandard serves the SSD or HDD fixture body by the productName in $filter,
// with every row whose meterName is in drop removed.
func serveStandard(t *testing.T, drop ...string) *httptest.Server {
	t.Helper()
	bodies := map[string][]byte{}
	for product, path := range map[string]string{
		"Standard SSD Managed Disks": standardSSDFixture,
		"Standard HDD Managed Disks": standardHDDFixture,
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading fixture %s: %v", path, err)
		}
		var resp struct {
			Items        []map[string]any `json:"Items"`
			NextPageLink *string          `json:"NextPageLink"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decoding fixture %s: %v", path, err)
		}
		kept := resp.Items[:0]
		for _, it := range resp.Items {
			meter, _ := it["meterName"].(string)
			if !slices.Contains(drop, meter) {
				kept = append(kept, it)
			}
		}
		resp.Items = kept
		if bodies[product], err = json.Marshal(resp); err != nil {
			t.Fatalf("encoding fixture %s: %v", path, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("$filter")
		for product, body := range bodies {
			if strings.Contains(filter, "productName eq '"+product+"'") {
				if _, err := w.Write(body); err != nil {
					t.Errorf("writing fixture response: %v", err)
				}
				return
			}
		}
		t.Errorf("unexpected filter %q", filter)
		http.Error(w, "unexpected filter", http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchStandardDiskPriceSheet_SelectsExactLRSConsumptionMeters(t *testing.T) {
	t.Parallel()
	c := newTestRetailClient(t, serveStandard(t).URL)

	sheet, err := c.FetchStandardDiskPriceSheet(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchStandardDiskPriceSheet: %v", err)
	}

	// Every LRS tier of both families, plus a ZRS entry for every SSD tier.
	if got, want := len(sheet.MonthlyUSD), 2*len(model.StandardSSDTiers)+len(model.StandardHDDTiers); got != want {
		t.Errorf("tiers priced = %d, want %d", got, want)
	}
	cases := map[string]float64{
		"E1 LRS":  0.3,
		"E4 LRS":  2.4,  // not the 0.338 "E4 LRS Disk Mount" nor 0.002 "E4 LRS Disk Operations"
		"E10 LRS": 9.6,  // not the 14.4 "E10 ZRS Disk"
		"E30 LRS": 76.8, // verified against the Retail Prices API
		"E80 LRS": 2457.6,
		"S4 LRS":  1.536,
		"S30 LRS": 40.96,
		"S80 LRS": 1310.72,
		// Standard SSD ZRS: the "<Tier> ZRS Disk" rows, not their Mount or
		// Operations rows.
		"E1 ZRS":  0.45,
		"E10 ZRS": 14.4,
		"E30 ZRS": 115.2,
		"E80 ZRS": 3686.4,
	}
	for tier, want := range cases {
		if got := sheet.MonthlyUSD[tier]; got != want {
			t.Errorf("%s = %v, want %v", tier, got, want)
		}
	}
	// E4 / S4 Disk Operations, not the "Disk Transactions LRS" 0.0026 / 0.00065 rows.
	if sheet.SSDOpsUSDPer10K != 0.002 {
		t.Errorf("SSD ops = %v, want 0.002", sheet.SSDOpsUSDPer10K)
	}
	if sheet.HDDOpsUSDPer10K != 0.0005 {
		t.Errorf("HDD ops = %v, want 0.0005", sheet.HDDOpsUSDPer10K)
	}
	if sheet.Region != "westeurope" {
		t.Errorf("region = %q, want westeurope", sheet.Region)
	}
	if _, ok := sheet.MonthlyUSD["S4 ZRS"]; ok {
		t.Error("Standard HDD has no ZRS disk, yet S4 ZRS was priced")
	}
}

// TestFetchStandardDiskPriceSheet_MissingZRSIsNotFatal: a region that sells no Standard
// SSD ZRS disk still yields a sheet, with every LRS tier and no ZRS entry, so it never
// aborts a sync of LRS-only disks.
func TestFetchStandardDiskPriceSheet_MissingZRSIsNotFatal(t *testing.T) {
	t.Parallel()
	drop := make([]string, 0, len(model.StandardSSDTiers))
	for _, tier := range model.StandardSSDTiers {
		drop = append(drop, tier.Name+" ZRS Disk")
	}
	c := newTestRetailClient(t, serveStandard(t, drop...).URL)

	sheet, err := c.FetchStandardDiskPriceSheet(context.Background(), "westeurope")
	if err != nil {
		t.Fatalf("FetchStandardDiskPriceSheet: %v", err)
	}
	if got, want := len(sheet.MonthlyUSD), len(model.StandardSSDTiers)+len(model.StandardHDDTiers); got != want {
		t.Errorf("tiers priced = %d, want %d (LRS only)", got, want)
	}
	if _, ok := sheet.MonthlyUSD["E10 ZRS"]; ok {
		t.Error("E10 ZRS priced although its row was dropped")
	}
}

// Each dropped row leaves look-alike rows in place (ZRS, Mount, other tiers'
// Operations, Disk Transactions), so passing proves there is no fallback.
func TestFetchStandardDiskPriceSheet_FailsLoudOnMissingMeter(t *testing.T) {
	t.Parallel()
	for _, meter := range []string{
		"E10 LRS Disk",
		"S30 LRS Disk",
		"E4 LRS Disk Operations",
		"S4 LRS Disk Operations",
	} {
		t.Run(meter, func(t *testing.T) {
			t.Parallel()
			c := newTestRetailClient(t, serveStandard(t, meter).URL)
			_, err := c.FetchStandardDiskPriceSheet(context.Background(), "westeurope")
			if err == nil || !strings.Contains(err.Error(), meter) {
				t.Fatalf("err = %v, want fail-loud naming %q", err, meter)
			}
		})
	}
}

func TestFetchStandardDiskPriceSheet_RejectsAmbiguousOrReservationRows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name: "two consumption prices for one meter",
			body: `{"Items":[
			  {"unitPrice":9.6,"meterName":"E10 LRS Disk","type":"Consumption"},
			  {"unitPrice":9.9,"meterName":"E10 LRS Disk","type":"Consumption"}
			],"NextPageLink":null}`,
			wantErr: "two consumption prices",
		},
		{
			// A Reservation row sharing the exact meterName must not count as the price.
			name: "reservation row only",
			body: `{"Items":[
			  {"unitPrice":999,"meterName":"E1 LRS Disk","type":"Reservation"}
			],"NextPageLink":null}`,
			wantErr: `"E1 LRS Disk"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(tt.body)); err != nil {
					t.Errorf("writing response: %v", err)
				}
			}))
			t.Cleanup(srv.Close)
			c := newTestRetailClient(t, srv.URL)

			_, err := c.FetchStandardDiskPriceSheet(context.Background(), "westeurope")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}
