package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// fakeReservationPricing is a canned port.ReservationPricingSource. It returns a
// per-(sku|region) result from byKey, counts calls per key, and can be forced to error.
type fakeReservationPricing struct {
	byKey     map[string]port.VMReservationPricing
	byProduct map[string]port.DBReservationPricing
	byDisk    map[string]port.DiskReservationPricing
	err       error
	calls     map[string]int
	dbCalls   map[string]int
	diskCalls map[string]int
}

func (f *fakeReservationPricing) VMReservation(_ context.Context, sku, region string) (port.VMReservationPricing, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[sku+"|"+region]++
	if f.err != nil {
		return port.VMReservationPricing{}, f.err
	}
	return f.byKey[sku+"|"+region], nil
}

func (f *fakeReservationPricing) DBVCoreReservation(_ context.Context, productName, region string) (port.DBReservationPricing, error) {
	if f.dbCalls == nil {
		f.dbCalls = map[string]int{}
	}
	f.dbCalls[productName+"|"+region]++
	if f.err != nil {
		return port.DBReservationPricing{}, f.err
	}
	return f.byProduct[productName+"|"+region], nil
}

func (f *fakeReservationPricing) DiskReservation(_ context.Context, tier, storageType, region string) (port.DiskReservationPricing, error) {
	if f.diskCalls == nil {
		f.diskCalls = map[string]int{}
	}
	f.diskCalls[tier+"|"+storageType+"|"+region]++
	if f.err != nil {
		return port.DiskReservationPricing{}, f.err
	}
	return f.byDisk[tier+"|"+storageType+"|"+region], nil
}

func estateCurrencies(n int) []string {
	ccy := make([]string, n)
	for i := range ccy {
		ccy[i] = "EUR"
	}
	return ccy
}

func vmCand(id, region, sku string, amounts ...float64) model.ReservationEstimateCandidate {
	return model.ReservationEstimateCandidate{
		ResourceID:     id,
		Type:           "microsoft.compute/virtualmachines",
		Region:         region,
		ARMSKUName:     sku,
		CostAmounts:    amounts,
		CostCurrencies: estateCurrencies(len(amounts)),
	}
}

// vmssCand builds a VM Scale Set candidate: its armSkuName lives inside the top-level sku
// bag (skuJSON, sku.name), not on ARMSKUName — the service resolves it.
func vmssCand(id, region, skuJSON string, amounts ...float64) model.ReservationEstimateCandidate {
	return model.ReservationEstimateCandidate{
		ResourceID:     id,
		Type:           "microsoft.compute/virtualmachinescalesets",
		Region:         region,
		SKUJSON:        skuJSON,
		CostAmounts:    amounts,
		CostCurrencies: estateCurrencies(len(amounts)),
	}
}

// dbCand builds a PostgreSQL flexible-server candidate: its retail join key is the
// compute-line MeterSubCategory (the productName), and its CostAmounts is compute-only.
func dbCand(id, region, productName string, amounts ...float64) model.ReservationEstimateCandidate {
	return model.ReservationEstimateCandidate{
		ResourceID:       id,
		Type:             "microsoft.dbforpostgresql/flexibleservers",
		MeterSubCategory: productName,
		Region:           region,
		CostAmounts:      amounts,
		CostCurrencies:   estateCurrencies(len(amounts)),
	}
}

// diskCand builds a Premium SSD managed-disk candidate: its retail join key is
// tier|storageType|region, where tier comes from DiskTier and the storage type is resolved by
// the service from the sku bag (skuJSON, sku.name = Premium_LRS/Premium_ZRS).
func diskCand(id, region, tier, skuBagJSON string, amounts ...float64) model.ReservationEstimateCandidate {
	return model.ReservationEstimateCandidate{
		ResourceID:     id,
		Type:           "microsoft.compute/disks",
		Region:         region,
		DiskTier:       tier,
		SKUJSON:        skuBagJSON,
		CostAmounts:    amounts,
		CostCurrencies: estateCurrencies(len(amounts)),
	}
}

const dbProductName = "Azure Database for PostgreSQL Flexible Server General Purpose Dsv3 Series Compute"

// TestDetectUnderReservedResources_DiskReservableEmitsOneFinding proves a reservable P30 LRS
// disk emits exactly one under-reserved finding via the disk pricing path, with the no-FX saving
// anchored to its EUR on-demand spend and the MONTHLY ×12 annualization (NOT ×8760).
func TestDetectUnderReservedResources_DiskReservableEmitsOneFinding(t *testing.T) {
	const diskID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/d1"
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		diskCand(diskID, "westeurope", "P30", `{"name":"Premium_LRS"}`, 200.0),
	}}
	pricing := &fakeReservationPricing{byDisk: map[string]port.DiskReservationPricing{
		"P30|LRS|westeurope": {ReservedAnnualUSD: 1695.0, OndemandMonthlyUSD: 148.68, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Kind != model.KindUnderReservedResource || r.Source != model.SourceRetailEstimate {
		t.Errorf("kind/source = %q/%q, want %q/%q", r.Kind, r.Source, model.KindUnderReservedResource, model.SourceRetailEstimate)
	}
	if r.TargetResourceID != diskID {
		t.Errorf("target = %q, want the disk resource id", r.TargetResourceID)
	}
	// MONTHLY ×12 annualization: 200 × (1 − 1695/(148.68×12)) ≈ 9.994619 (micro-rounded).
	// A ×8760 (hourly) bug would give ≈ 199.74 (fraction ≈ 0.9987).
	want := model.NewMoney(200.0*(1-1695.0/(148.68*12)), "EUR").Amount()
	if math.Abs(r.Savings-want) > 1e-9 {
		t.Errorf("Savings = %v, want %v (no-FX ratio, MONTHLY ×12 — NOT ×8760)", r.Savings, want)
	}
}

// TestDetectUnderReservedResources_DiskNullTierDerivesP30 proves a disk whose ARG
// properties.tier is null (the common case — a disk at its size-default tier) is NO LONGER
// silently skipped: a 1023 GiB null-tier disk derives to P30 via model.EffectiveDiskTier,
// reaches DiskReservable, and emits exactly one under-reserved finding (a P30-keyed retail
// lookup). Before the fix, tier="" → DiskReservable("","LRS")==false → skipped.
func TestDetectUnderReservedResources_DiskNullTierDerivesP30(t *testing.T) {
	const diskID = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/vm-58"
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		{
			ResourceID:     diskID,
			Type:           "microsoft.compute/disks",
			Region:         "westeurope",
			DiskTier:       "", // ARG properties.tier = null
			SizeGiB:        1023,
			SKUJSON:        `{"name":"Premium_LRS"}`,
			CostAmounts:    []float64{200.0},
			CostCurrencies: estateCurrencies(1),
		},
	}}
	pricing := &fakeReservationPricing{byDisk: map[string]port.DiskReservationPricing{
		"P30|LRS|westeurope": {ReservedAnnualUSD: 1695.0, OndemandMonthlyUSD: 148.68, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1 (null-tier 1023 GiB derives to reservable P30): %+v", len(recs), recs)
	}
	if pricing.diskCalls["P30|LRS|westeurope"] != 1 {
		t.Errorf("disk retail lookup keys = %+v, want one P30|LRS|westeurope call (derived tier)", pricing.diskCalls)
	}
	if recs[0].TargetResourceID != diskID {
		t.Errorf("target = %q, want the disk resource id", recs[0].TargetResourceID)
	}
}

// TestDetectUnderReservedResources_DiskNonReservableSkipped proves a non-reservable disk (a
// sub-P30 tier and a ZRS disk) yields no finding AND is skipped BEFORE the retail fetch — the
// disk source is never consulted (the reservability predicate precedes the fetch).
func TestDetectUnderReservedResources_DiskNonReservableSkipped(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		diskCand("/subscriptions/s1/.../d-p15", "westeurope", "P15", `{"name":"Premium_LRS"}`, 100.0),
		diskCand("/subscriptions/s1/.../d-zrs", "westeurope", "P30", `{"name":"Premium_ZRS"}`, 100.0),
	}}
	pricing := &fakeReservationPricing{byDisk: map[string]port.DiskReservationPricing{}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (P15 + ZRS non-reservable): %+v", len(recs), recs)
	}
	if len(pricing.diskCalls) != 0 {
		t.Errorf("disk source consulted %d keys, want 0 (non-reservable skips before the fetch): %+v", len(pricing.diskCalls), pricing.diskCalls)
	}
}

// TestDetectUnderReservedResources_DBReservableEmitsOneFinding proves a reservable
// PostgreSQL flexible server emits exactly one under-reserved finding via the DB pricing path,
// with the no-FX saving anchored to its compute EUR and the per-vCore retail rates.
func TestDetectUnderReservedResources_DBReservableEmitsOneFinding(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		dbCand("/subscriptions/s1/.../pg1", "polandcentral", dbProductName, 213.42),
	}}
	pricing := &fakeReservationPricing{byProduct: map[string]port.DBReservationPricing{
		dbProductName + "|polandcentral": {ReservedAnnualUSD: 449.0, OndemandHourlyUSD: 0.1015, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Kind != model.KindUnderReservedResource || r.Source != model.SourceRetailEstimate {
		t.Errorf("kind/source = %q/%q, want %q/%q", r.Kind, r.Source, model.KindUnderReservedResource, model.SourceRetailEstimate)
	}
	if r.TargetResourceID != "/subscriptions/s1/.../pg1" {
		t.Errorf("target = %q, want the pg resource id", r.TargetResourceID)
	}
	want := model.NewMoney(213.42*(1-449.0/(0.1015*8760)), "EUR").Amount()
	if math.Abs(r.Savings-want) > 1e-9 {
		t.Errorf("Savings = %v, want %v (no-FX ratio on compute EUR)", r.Savings, want)
	}
}

// TestDetectUnderReservedResources_DBFanOutAnchorsComputeOnly proves the DB saving is
// anchored to the COMPUTE-only on-demand EUR. The candidate's CostAmounts is compute-only
// (213.42) — the STORE guarantees this via the Cypher category='compute' gate (proven by the
// integration test); here the candidate already carries the gated amount, so the saving is the
// SAME as the reservable-DB case (213.42), NOT 260.65 (compute+storage).
func TestDetectUnderReservedResources_DBFanOutAnchorsComputeOnly(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		dbCand("/subscriptions/s1/.../pg1", "polandcentral", dbProductName, 213.42),
	}}
	pricing := &fakeReservationPricing{byProduct: map[string]port.DBReservationPricing{
		dbProductName + "|polandcentral": {ReservedAnnualUSD: 449.0, OndemandHourlyUSD: 0.1015, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}
	want := model.NewMoney(213.42*(1-449.0/(0.1015*8760)), "EUR").Amount()
	notWant := model.NewMoney(260.65*(1-449.0/(0.1015*8760)), "EUR").Amount()
	if math.Abs(recs[0].Savings-want) > 1e-9 {
		t.Errorf("Savings = %v, want %v (compute-only 213.42, NOT 260.65→%v)", recs[0].Savings, want, notWant)
	}
}

// TestDetectUnderReservedResources_DBBurstableSkipped proves a non-reservable DB series
// (Burstable — no 1-Year row) yields no finding, a clean skip.
func TestDetectUnderReservedResources_DBBurstableSkipped(t *testing.T) {
	const burstable = "Azure Database for PostgreSQL Flexible Server Burstable BS Series Compute"
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		dbCand("/subscriptions/s1/.../pg-burst", "polandcentral", burstable, 100.0),
	}}
	pricing := &fakeReservationPricing{byProduct: map[string]port.DBReservationPricing{
		burstable + "|polandcentral": {Reservable: false},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (non-reservable Burstable): %+v", len(recs), recs)
	}
}

// TestDetectUnderReservedResources_DBNoComputeLineOrNoSeriesSkipped proves a DB candidate with
// an empty MeterSubCategory (no compute series) is skipped BEFORE the retail fetch — the DB
// source is never consulted.
func TestDetectUnderReservedResources_DBNoComputeLineOrNoSeriesSkipped(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		dbCand("/subscriptions/s1/.../pg-no-series", "polandcentral", "", 100.0),
	}}
	pricing := &fakeReservationPricing{byProduct: map[string]port.DBReservationPricing{}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (no compute series): %+v", len(recs), recs)
	}
	if len(pricing.dbCalls) != 0 {
		t.Errorf("db source consulted %d keys, want 0 (empty series skips before the fetch): %+v", len(pricing.dbCalls), pricing.dbCalls)
	}
}

// TestDetectUnderReservedResources_DBDetailJSONFields proves the DB finding's detail_json
// carries the DB-specific anchors: series, the 1-Year term, the per-vCore rates, the fraction,
// the compute_ondemand_amount, and arm_sku_name == series; and that os_agnostic_baseline is false.
func TestDetectUnderReservedResources_DBDetailJSONFields(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		dbCand("/subscriptions/s1/.../pg1", "polandcentral", dbProductName, 213.42),
	}}
	pricing := &fakeReservationPricing{byProduct: map[string]port.DBReservationPricing{
		dbProductName + "|polandcentral": {ReservedAnnualUSD: 449.0, OndemandHourlyUSD: 0.1015, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}

	var detail map[string]any
	if err := json.Unmarshal([]byte(recs[0].DetailJSON), &detail); err != nil {
		t.Fatalf("unmarshaling detail_json: %v", err)
	}
	if detail["series"] != dbProductName {
		t.Errorf("series = %v, want %q", detail["series"], dbProductName)
	}
	if detail["arm_sku_name"] != dbProductName {
		t.Errorf("arm_sku_name = %v, want %q (the series is the honest join value)", detail["arm_sku_name"], dbProductName)
	}
	if detail["term"] != "1 Year" {
		t.Errorf("term = %v, want \"1 Year\"", detail["term"])
	}
	if got := detail["reserved_annual_usd"].(float64); got != 449.0 {
		t.Errorf("reserved_annual_usd = %v, want 449", got)
	}
	if got := detail["ondemand_hourly_usd"].(float64); got != 0.1015 {
		t.Errorf("ondemand_hourly_usd = %v, want 0.1015", got)
	}
	wantFraction := 1 - 449.0/(0.1015*8760)
	if got := detail["fraction"].(float64); math.Abs(got-wantFraction) > 1e-9 {
		t.Errorf("fraction = %v, want %v", got, wantFraction)
	}
	if got := detail["compute_ondemand_amount"].(float64); math.Abs(got-213.42) > 1e-9 {
		t.Errorf("compute_ondemand_amount = %v, want 213.42", got)
	}
	// os_agnostic_baseline has no omitempty, so it serializes for DB — as false (the DB path
	// never sets it). The test only requires it not be true.
	if v, ok := detail["os_agnostic_baseline"]; ok && v == true {
		t.Errorf("os_agnostic_baseline = true, want false/absent for the DB path")
	}
}

func TestDetectUnderReservedResources_ReservableEmitsOneFinding(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 60.0, 40.0), // sums to 100
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_D4s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Kind != model.KindUnderReservedResource || r.Source != model.SourceRetailEstimate {
		t.Errorf("kind/source = %q/%q, want %q/%q", r.Kind, r.Source, model.KindUnderReservedResource, model.SourceRetailEstimate)
	}
	// cost 100 × (1 − 1243/2014.80) = 38.30653..., micro-rounded by model.Money → 38.306532.
	if math.Abs(r.Savings-38.306532) > 1e-9 {
		t.Errorf("Savings = %v, want 38.306532 (micro-rounded)", r.Savings)
	}
}

// TestDetectUnderReservedResources_SkipsSavingsPlanCovered: a VM and a VMSS
// billed partly on demand and partly under a savings plan get no finding and are counted
// as savings-plan-covered, before any retail lookup; an uncovered VM still gets its
// finding. The rule is VM/VMSS only: a disk carrying a savings-plan line is still priced.
func TestDetectUnderReservedResources_SkipsSavingsPlanCovered(t *testing.T) {
	partlyVM := vmCand("/subscriptions/s1/.../vm-sp", "polandcentral", "Standard_E8s_v5", 204.38, 0.12)
	partlyVM.SavingsPlanLines = 1
	partlyVMSS := vmssCand("/subscriptions/s1/.../vmss-sp", "polandcentral", `{"name":"Standard_E8s_v5"}`, 80.0)
	partlyVMSS.SavingsPlanLines = 2
	disk := diskCand("/subscriptions/s1/.../disks/d-sp", "westeurope", "P30", `{"name":"Premium_LRS"}`, 200.0)
	disk.SavingsPlanLines = 1
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		partlyVM, partlyVMSS, disk,
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 60.0, 40.0),
	}}
	pricing := &fakeReservationPricing{
		byKey: map[string]port.VMReservationPricing{
			"Standard_D4s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
			"Standard_E8s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
		},
		byDisk: map[string]port.DiskReservationPricing{
			"P30|LRS|westeurope": {ReservedAnnualUSD: 1695.0, OndemandMonthlyUSD: 148.68, Reservable: true},
		},
	}
	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, cov, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	got := map[string]bool{}
	for _, r := range recs {
		got[r.TargetResourceID] = true
	}
	if len(recs) != 2 || !got["/subscriptions/s1/.../vm1"] || !got["/subscriptions/s1/.../disks/d-sp"] {
		t.Fatalf("recs = %+v, want the uncovered VM and the disk only", recs)
	}
	if n := pricing.calls["Standard_E8s_v5|polandcentral"]; n != 0 {
		t.Errorf("covered SKU priced %d times, want 0", n)
	}
	if n := cov.SkippedCount(model.SkipSavingsPlanCovered); n != 2 {
		t.Errorf("savings-plan-covered count = %d, want 2", n)
	}
}

// TestDetectUnderReservedResources_Coverage: one candidate per coverage
// bucket. A reservation-covered resource (its Cypher exclusion is now counted) is skipped
// before any retail lookup. The expected record is written out by hand from the fixture.
func TestDetectUnderReservedResources_Coverage(t *testing.T) {
	covered := vmCand("/subscriptions/s1/.../vm-reserved", "polandcentral", "Standard_F2s_v2", 50.0)
	covered.ReservationLines = 1
	spCovered := vmCand("/subscriptions/s1/.../vm-sp", "polandcentral", "Standard_D4s_v5", 50.0)
	spCovered.SavingsPlanLines = 1
	unknownType := vmCand("/subscriptions/s1/.../sites/app", "polandcentral", "", 10.0)
	unknownType.Type = "microsoft.web/sites"
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		unknownType,
		covered,
		spCovered,
		vmCand("/subscriptions/s1/.../vm-no-region", "", "Standard_D4s_v5", 100.0),
		vmCand("/subscriptions/s1/.../vm-no-sku", "polandcentral", "", 100.0),
		dbCand("/subscriptions/s1/.../pg-no-series", "polandcentral", "", 100.0),
		diskCand("/subscriptions/s1/.../disks/p10", "westeurope", "P10", `{"name":"Premium_LRS"}`, 20.0),
		vmCand("/subscriptions/s1/.../vm-zero-cost", "polandcentral", "Standard_D4s_v5", 0.0),
		vmCand("/subscriptions/s1/.../vm-no-reservation", "polandcentral", "Standard_X1", 100.0),
		vmCand("/subscriptions/s1/.../vm-no-saving", "polandcentral", "Standard_X2", 100.0),
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 100.0),
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_D4s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
		"Standard_X1|polandcentral":     {Reservable: false},
		// Reserved costs more than a year on demand (0.23 × 8760 = 2014.80): no saving.
		"Standard_X2|polandcentral": {ReservedAnnualUSD: 2100.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
	}}
	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())

	recs, _, cov, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 || recs[0].TargetResourceID != "/subscriptions/s1/.../vm1" {
		t.Fatalf("recs = %+v, want only vm1", recs)
	}
	if n := pricing.calls["Standard_F2s_v2|polandcentral"]; n != 0 {
		t.Errorf("reservation-covered SKU priced %d times, want 0", n)
	}
	want := model.Coverage{
		Check: model.CheckReservationEstimate, Examined: 11, Flagged: 1, NotFlagged: 1,
		Skipped: []model.CoverageSkip{
			{Reason: model.SkipNoCost, Count: 1},
			{Reason: model.SkipNoRegion, Count: 1},
			{Reason: model.SkipNoRetailPrice, Count: 1},
			{Reason: model.SkipReservationCovered, Count: 1},
			{Reason: model.SkipSavingsPlanCovered, Count: 1},
			{Reason: model.SkipUnsupportedSKU, Count: 4},
		},
	}
	if !reflect.DeepEqual(cov, want) {
		t.Errorf("coverage =\n %+v\nwant\n %+v", cov, want)
	}
}

func TestDetectUnderReservedResources_NonReservableEmitsNone(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 100.0),
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_D4s_v5|polandcentral": {Reservable: false},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (non-reservable): %+v", len(recs), recs)
	}
}

func TestDetectUnderReservedResources_RetailErrorFailsLoud(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 100.0),
	}}
	pricing := &fakeReservationPricing{err: errors.New("retail boom")}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err == nil {
		t.Fatalf("expected fail-loud error on retail fetch failure, got nil (recs=%+v)", recs)
	}
	if recs != nil {
		t.Errorf("recs = %+v, want nil on error (no partial emit)", recs)
	}
}

// TestDetectUnderReservedResources_SkipsMissingRegionOrSKUAndZeroCost proves the data-gap
// and zero-cost skips: a VM with no region, a VM with no SKU, and a VM with zero on-demand
// cost all yield no finding, and the retail source is NOT consulted for the data-gap ones.
func TestDetectUnderReservedResources_SkipsMissingRegionOrSKUAndZeroCost(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmCand("/subscriptions/s1/.../no-region", "", "Standard_D4s_v5", 100.0),
		vmCand("/subscriptions/s1/.../no-sku", "polandcentral", "", 100.0),
		vmCand("/subscriptions/s1/.../zero-cost", "polandcentral", "Standard_D4s_v5", 0.0),
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_D4s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (all skipped): %+v", len(recs), recs)
	}
	// The zero-cost VM is skipped BEFORE the retail lookup (cost guard precedes fetch), and
	// the data-gap VMs never reach it either — so the source is consulted zero times.
	if n := pricing.calls["Standard_D4s_v5|polandcentral"]; n != 0 {
		t.Errorf("retail consulted %d times, want 0 (skips precede the fetch)", n)
	}
}

// TestDetectUnderReservedResources_CachesPerSKURegion proves two VMs sharing (sku,region)
// consult the retail source exactly once (per-(sku|region) cache).
func TestDetectUnderReservedResources_CachesPerSKURegion(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmCand("/subscriptions/s1/.../vm1", "polandcentral", "Standard_D4s_v5", 100.0),
		vmCand("/subscriptions/s1/.../vm2", "polandcentral", "Standard_D4s_v5", 200.0),
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_D4s_v5|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d recs, want 2: %+v", len(recs), recs)
	}
	if n := pricing.calls["Standard_D4s_v5|polandcentral"]; n != 1 {
		t.Errorf("retail consulted %d times for two VMs sharing sku+region, want 1 (cached)", n)
	}
}

// TestDetectUnderReservedResources_VMSSEmitsOneFinding proves a VM Scale Set routes through
// the SAME shared VM reservation strategy: its armSkuName is resolved from the top-level sku
// bag (sku.name) and the retail source is keyed on that resolved name.
func TestDetectUnderReservedResources_VMSSEmitsOneFinding(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmssCand("/subscriptions/s1/.../vmss1", "polandcentral", `{"name":"Standard_B4als_v2","tier":"Standard","capacity":3}`, 60.0, 40.0), // sums to 100
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{
		"Standard_B4als_v2|polandcentral": {ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true},
	}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recs, want 1: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Kind != model.KindUnderReservedResource || r.Source != model.SourceRetailEstimate {
		t.Errorf("kind/source = %q/%q, want %q/%q", r.Kind, r.Source, model.KindUnderReservedResource, model.SourceRetailEstimate)
	}
	// Same per-unit savings fraction as a VM (scale-invariant): 100 × (1 − 1243/2014.80) → 38.306532.
	if math.Abs(r.Savings-38.306532) > 1e-9 {
		t.Errorf("Savings = %v, want 38.306532 (micro-rounded)", r.Savings)
	}
	if n := pricing.calls["Standard_B4als_v2|polandcentral"]; n != 1 {
		t.Errorf("retail consulted %d times on the resolved vmss sku, want 1", n)
	}
}

// TestDetectUnderReservedResources_VMSSEmptySKUNameSkipped proves a VM Scale Set whose sku
// bag carries no sku.name resolves to "" and is SKIPPED — no finding, and the retail source
// is NOT consulted for it (the skip precedes the fetch).
func TestDetectUnderReservedResources_VMSSEmptySKUNameSkipped(t *testing.T) {
	st := &fakeStore{reservationEstimateCands: []model.ReservationEstimateCandidate{
		vmssCand("/subscriptions/s1/.../vmss-no-sku", "polandcentral", "{}", 100.0),
	}}
	pricing := &fakeReservationPricing{byKey: map[string]port.VMReservationPricing{}}

	svc := NewReservationEstimateService(st, pricing, "EUR", zerolog.Nop())
	recs, _, _, err := svc.DetectUnderReservedResources(context.Background(), model.SyncRun{ID: "run-1"}, "2026-05")
	if err != nil {
		t.Fatalf("DetectUnderReservedResources: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recs, want 0 (vmss with empty sku.name skipped): %+v", len(recs), recs)
	}
	if len(pricing.calls) != 0 {
		t.Errorf("retail consulted %d keys, want 0 (empty sku.name skips before the fetch): %+v", len(pricing.calls), pricing.calls)
	}
}
