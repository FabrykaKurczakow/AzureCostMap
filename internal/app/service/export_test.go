package service

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// fakeExportReader implements port.CostExportReader with canned rows and
// reference totals; rowCalls counts CostExportRows calls.
type fakeExportReader struct {
	rows     []model.CostExportRow
	actual   float64
	view     float64
	rowCalls int
}

func (f *fakeExportReader) CostExportRows(_ context.Context, _ string) ([]model.CostExportRow, error) {
	f.rowCalls++
	return f.rows, nil
}

func (f *fakeExportReader) SumCost(_ context.Context, _ string) (total float64, byKey map[string]float64, err error) {
	return f.actual, nil, nil
}

func (f *fakeExportReader) SumAmortizedView(_ context.Context, _ string) (total float64, byCategory, byKey map[string]float64, err error) {
	return f.view, nil, nil, nil
}

// fakeFOCUSWriter implements port.FOCUSWriter and records what it was handed.
type fakeFOCUSWriter struct {
	calls int
	keys  []string
	rows  []model.FOCUSRow
}

func (f *fakeFOCUSWriter) WriteFOCUS(_ context.Context, keys []string, rows []model.FOCUSRow) error {
	f.calls++
	f.keys = keys
	f.rows = rows
	return nil
}

const (
	testVMID    = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1"
	testOrderA  = "order-a"
	testOrderB  = "order-b"
	testSPStub  = "/providers/microsoft.billingbenefits/savingsplanorders/sp1"
	exportMonth = "2026-11"
)

// usageRow is an on-demand compute Usage line on a real VM, in the amortized view.
func usageRow(key string, amount float64) model.CostExportRow {
	return model.CostExportRow{
		Key: key, BillingPeriod: exportMonth, Metric: model.MetricActual, ChargeType: "Usage",
		Category: model.CategoryCompute, PricingCategory: model.PricingOnDemand, Amount: amount, Currency: "EUR",
		OwnerID: testVMID, OwnerType: "microsoft.compute/virtualmachines", OwnerName: "vm1",
		Location: "westeurope", Environment: "prod", Hierarchy: []string{"shop", "web"},
		SubscriptionID: "s1", SubscriptionName: "sub one", InAmortizedView: true,
	}
}

// rowKind is one row kind of the plan's row-rule table with its expected mapping.
type rowKind struct {
	name                                    string
	in                                      model.CostExportRow
	billed, effective                       float64
	category, class, status, ctype, pricing string
}

// rowKinds returns one line of every row kind. Σ billed = Σ effective = 127: the
// reservation purchase (100) and refund (−20) are re-expressed by the consumer
// (60), waste (15) and unmatched (5) lines.
func rowKinds() []rowKind {
	covered := usageRow("covered", 0)
	covered.PricingCategory = model.PricingReservation

	purchase := usageRow("purchase", 100)
	purchase.ChargeType, purchase.Category, purchase.PricingCategory = "Purchase", model.CategoryReservation, model.PricingReservation
	purchase.OwnerID, purchase.OwnerType, purchase.OwnerName = model.SyntheticReservationsID("s1"), "", "reservation purchases"
	purchase.InAmortizedView = false

	refund := purchase
	refund.Key, refund.ChargeType, refund.Amount = "refund", "Refund", -20

	consumer := usageRow("consumer", 60)
	consumer.Metric, consumer.ChargeType, consumer.Category, consumer.PricingCategory = model.MetricAmortized, "Reservation", model.CategoryReservation, model.PricingReservation
	consumer.CommitmentID, consumer.CommitmentType, consumer.CommitmentStatus = testOrderA, model.CommitmentTypeReservation, model.CommitmentStatusUsed

	waste := consumer
	waste.Key, waste.ChargeType, waste.Amount, waste.CommitmentStatus = "waste", "UnusedReservation", 15, model.CommitmentStatusUnused
	waste.OwnerID, waste.OwnerType, waste.OwnerName = model.SyntheticReservationWasteID(testOrderA), "", "reservation-waste D2s (order-a)"

	unmatched := consumer
	unmatched.Key, unmatched.Amount, unmatched.CommitmentID = "unmatched", 5, testOrderB
	unmatched.OwnerID, unmatched.OwnerType, unmatched.OwnerName = model.SyntheticReservationUnmatchedID(testOrderB), "", "reservation-unmatched (order-b)"

	sp := usageRow("savings-plan", 30)
	sp.ChargeType, sp.Category, sp.PricingCategory = "Purchase", model.CategoryOther, model.PricingSavingsPlan
	sp.OwnerID, sp.OwnerType, sp.OwnerName, sp.Location = testSPStub, "microsoft.billingbenefits/savingsplanorders", "sp1", ""
	sp.SubscriptionID, sp.SubscriptionName = "", ""

	m365 := usageRow("m365", 7)
	m365.Category, m365.PricingCategory = model.CategoryOther, model.PricingUnknown
	m365.OwnerID, m365.OwnerType, m365.OwnerName, m365.Location = model.SyntheticM365ID(), "", "Microsoft 365", ""
	m365.SubscriptionID, m365.SubscriptionName = "", ""

	return []rowKind{
		{"on-demand usage", usageRow("usage", 10), 10, 10, "Usage", "", "", "", "Standard"},
		{"reservation-covered usage", covered, 0, 0, "Usage", "", "", "", "Committed"},
		{"purchase lump", purchase, 100, 0, "Purchase", "", "", "", "Standard"},
		{"refund lump", refund, -20, 0, "Purchase", "Correction", "", "", "Standard"},
		{"amortized consumer", consumer, 0, 60, "Usage", "", "Used", "Reservation", "Committed"},
		{"waste", waste, 0, 15, "Usage", "", "Unused", "Reservation", "Committed"},
		{"unmatched", unmatched, 0, 5, "Usage", "", "Used", "Reservation", "Committed"},
		{"savings-plan purchase", sp, 30, 30, "Purchase", "", "", "", "Standard"},
		{"m365", m365, 7, 7, "Usage", "", "", "", "Other"},
	}
}

func rowKindInputs() []model.CostExportRow {
	kinds := rowKinds()
	in := make([]model.CostExportRow, 0, len(kinds))
	for _, k := range kinds {
		in = append(in, k.in)
	}
	return in
}

func mapOne(t *testing.T, in model.CostExportRow) model.FOCUSRow {
	t.Helper()
	out, err := mapFOCUSRows(exportMonth, []model.CostExportRow{in}, "EUR", defaultKeys)
	if err != nil {
		t.Fatalf("mapFOCUSRows: %v", err)
	}
	return out[0]
}

func TestFOCUSMapper_RowKinds(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, k := range rowKinds() {
		t.Run(k.name, func(t *testing.T) {
			got := mapOne(t, k.in)
			if got.BilledCost != k.billed || got.EffectiveCost != k.effective {
				t.Errorf("BilledCost, EffectiveCost = %v, %v; want %v, %v", got.BilledCost, got.EffectiveCost, k.billed, k.effective)
			}
			if got.ChargeCategory != k.category || got.ChargeClass != k.class {
				t.Errorf("ChargeCategory, ChargeClass = %q, %q; want %q, %q", got.ChargeCategory, got.ChargeClass, k.category, k.class)
			}
			if got.CommitmentDiscountStatus != k.status || got.CommitmentDiscountType != k.ctype {
				t.Errorf("CommitmentDiscountStatus, Type = %q, %q; want %q, %q", got.CommitmentDiscountStatus, got.CommitmentDiscountType, k.status, k.ctype)
			}
			if got.CommitmentDiscountID != k.in.CommitmentID {
				t.Errorf("CommitmentDiscountId = %q, want %q", got.CommitmentDiscountID, k.in.CommitmentID)
			}
			wantCat := "" // §3.1.22: null exactly when the id is null; reservations are Usage
			if k.in.CommitmentID != "" {
				wantCat = "Usage"
			}
			if got.CommitmentDiscountCategory != wantCat {
				t.Errorf("CommitmentDiscountCategory = %q, want %q", got.CommitmentDiscountCategory, wantCat)
			}
			if got.PricingCategory != k.pricing {
				t.Errorf("PricingCategory = %q, want %q", got.PricingCategory, k.pricing)
			}
			if !got.BillingPeriodStart.Equal(start) || !got.ChargePeriodStart.Equal(start) ||
				!got.BillingPeriodEnd.Equal(end) || !got.ChargePeriodEnd.Equal(end) {
				t.Errorf("periods = %v..%v / %v..%v, want %v..%v", got.BillingPeriodStart, got.BillingPeriodEnd, got.ChargePeriodStart, got.ChargePeriodEnd, start, end)
			}
			if got.BillingCurrency != "EUR" || got.Key != k.in.Key {
				t.Errorf("BillingCurrency, Key = %q, %q", got.BillingCurrency, got.Key)
			}
			if got.Environment != k.in.Environment || !slices.Equal(got.Hierarchy, k.in.Hierarchy) {
				t.Errorf("x_ columns = %q/%q", got.Environment, got.Hierarchy)
			}
		})
	}
}

func TestFOCUSMapper_BlendedConsumerHasNoCommitmentColumns(t *testing.T) {
	in := rowKinds()[4].in // amortized consumer
	in.CommitmentID = ""   // fed by more than one order
	got := mapOne(t, in)
	if got.CommitmentDiscountID != "" || got.CommitmentDiscountStatus != "" || got.CommitmentDiscountType != "" ||
		got.CommitmentDiscountCategory != "" {
		t.Errorf("commitment columns = %q/%q/%q/%q, want all null (FOCUS 1.4 §3.1.22, §3.1.26, §3.1.27)",
			got.CommitmentDiscountID, got.CommitmentDiscountStatus, got.CommitmentDiscountType, got.CommitmentDiscountCategory)
	}
	if got.EffectiveCost != in.Amount {
		t.Errorf("EffectiveCost = %v, want %v", got.EffectiveCost, in.Amount)
	}
}

func TestFOCUSMapper_OwnerKinds(t *testing.T) {
	withOwner := func(id, typ, name, location, commitment string) model.CostExportRow {
		r := usageRow("k", 1)
		r.OwnerID, r.OwnerType, r.OwnerName, r.Location, r.CommitmentID = id, typ, name, location, commitment
		if commitment != "" {
			r.CommitmentType, r.CommitmentStatus = model.CommitmentTypeReservation, model.CommitmentStatusUnused
		}
		return r
	}
	cases := []struct {
		name                     string
		in                       model.CostExportRow
		resID, resType, regionID string
	}{
		{"resource", withOwner(testVMID, "microsoft.compute/virtualmachines", "vm1", "West Europe", ""),
			testVMID, "microsoft.compute/virtualmachines", "westeurope"},
		{"cost-only stub", withOwner("/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/d1", "microsoft.compute/disks", "d1", "", ""),
			"/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/d1", "microsoft.compute/disks", ""},
		{"reservations lump", withOwner(model.SyntheticReservationsID("s1"), "", "reservation purchases", "westeurope", ""), "", "", ""},
		{"reservation waste", withOwner(model.SyntheticReservationWasteID(testOrderA), "", "reservation-waste x", "westeurope", testOrderA),
			testOrderA, "microsoft.capacity/reservationorders", ""},
		{"reservation unmatched", withOwner(model.SyntheticReservationUnmatchedID(testOrderB), "", "reservation-unmatched x", "westeurope", testOrderB), "", "", ""},
		{"unattributed", withOwner(model.SyntheticUnattributedID("s1"), "", "unattributed", "westeurope", ""), "", "", ""},
		{"m365", withOwner(model.SyntheticM365ID(), "", "Microsoft 365", "westeurope", ""), "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mapOne(t, tc.in)
			if got.ResourceID != tc.resID || got.ResourceType != tc.resType || got.RegionID != tc.regionID {
				t.Errorf("ResourceId, ResourceType, RegionId = %q, %q, %q; want %q, %q, %q",
					got.ResourceID, got.ResourceType, got.RegionID, tc.resID, tc.resType, tc.regionID)
			}
			if got.ResourceName != tc.in.OwnerName {
				t.Errorf("ResourceName = %q, want %q", got.ResourceName, tc.in.OwnerName)
			}
			if got.SubAccountID != tc.in.SubscriptionID || got.SubAccountName != tc.in.SubscriptionName {
				t.Errorf("SubAccount = %q/%q, want %q/%q", got.SubAccountID, got.SubAccountName, tc.in.SubscriptionID, tc.in.SubscriptionName)
			}
		})
	}
}

func TestFOCUSMapper_ServiceCategory(t *testing.T) {
	want := map[string]string{
		model.CategoryCompute:     "Compute",
		model.CategoryStorage:     "Storage",
		model.CategoryOperations:  "Storage",
		model.CategoryNetwork:     "Networking",
		model.CategoryOther:       "Other",
		model.CategoryReservation: "Management and Governance",
	}
	for category, sc := range want {
		in := usageRow("k", 1)
		in.Category = category
		if got := mapOne(t, in).ServiceCategory; got != sc {
			t.Errorf("category %q: ServiceCategory = %q, want %q", category, got, sc)
		}
	}
}

func TestFOCUSMapper_PricingCategory(t *testing.T) {
	cases := []struct{ chargeType, pricing, want string }{
		{"Usage", model.PricingOnDemand, "Standard"},
		{"Usage", model.PricingSpot, "Dynamic"},
		{"Usage", model.PricingReservation, "Committed"},
		{"Usage", model.PricingSavingsPlan, "Committed"},
		{"Usage", model.PricingUnknown, "Other"},
		{"Purchase", model.PricingReservation, "Standard"},
		{"Purchase", model.PricingSavingsPlan, "Standard"},
		{"Refund", model.PricingReservation, "Standard"},
	}
	for _, tc := range cases {
		in := usageRow("k", 1)
		in.ChargeType, in.PricingCategory = tc.chargeType, tc.pricing
		if got := mapOne(t, in).PricingCategory; got != tc.want {
			t.Errorf("%s/%s: PricingCategory = %q, want %q", tc.chargeType, tc.pricing, got, tc.want)
		}
	}
}

func TestFOCUSMapper_UnmappableRowsFail(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*model.CostExportRow)
		want   string // the error must name this
	}{
		{"unknown charge type", func(r *model.CostExportRow) { r.ChargeType = "Tax" }, "Tax"},
		{"unknown synthetic owner", func(r *model.CostExportRow) { r.OwnerID = "synthetic://mystery/x" }, "synthetic://mystery/x"},
		{"empty owner id", func(r *model.CostExportRow) { r.OwnerID = "" }, "owner"},
		{"unknown category", func(r *model.CostExportRow) { r.Category = "gpu" }, "gpu"},
		{"unknown pricing category", func(r *model.CostExportRow) { r.PricingCategory = "barter" }, "barter"},
		{"unknown commitment type", func(r *model.CostExportRow) { r.CommitmentID, r.CommitmentType = "o", "loyalty" }, "loyalty"},
		{"unknown commitment status", func(r *model.CostExportRow) {
			r.CommitmentID, r.CommitmentType, r.CommitmentStatus = "o", model.CommitmentTypeReservation, "Partial"
		}, "Partial"},
		{"non-finite amount", func(r *model.CostExportRow) { r.Amount = posInf() }, "amount"},
		{"unknown metric", func(r *model.CostExportRow) { r.Metric = "forecast" }, "forecast"},
		{"empty metric", func(r *model.CostExportRow) { r.Metric = "" }, "metric"},
		{"tags not a JSON object", func(r *model.CostExportRow) { r.TagsJSON = `["a"]` }, "not a JSON object"},
		{"tag with a non-scalar value", func(r *model.CostExportRow) { r.TagsJSON = `{"nested":{"k":"v"}}` }, "nested"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := usageRow("the-key", 1)
			tc.mutate(&in)
			_, err := mapFOCUSRows(exportMonth, []model.CostExportRow{in}, "EUR", defaultKeys)
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "the-key") {
				t.Errorf("error %q must name %q and the line key", err, tc.want)
			}
		})
	}
}

// FOCUS 1.4 §3.1.54 / §3.1.36: the provider of every row is Microsoft and the
// host matches it.
func TestFOCUSMapper_ServiceAndHostProviderName(t *testing.T) {
	for _, k := range rowKinds() {
		got := mapOne(t, k.in)
		if got.ServiceProviderName != "Microsoft" || got.HostProviderName != "Microsoft" {
			t.Errorf("%s: ServiceProviderName, HostProviderName = %q, %q; want Microsoft, Microsoft",
				k.name, got.ServiceProviderName, got.HostProviderName)
		}
	}
}

// FOCUS 1.4 §3.1.64: SubAccountType is null exactly when SubAccountId is.
func TestFOCUSMapper_SubAccountType(t *testing.T) {
	for _, k := range rowKinds() {
		got := mapOne(t, k.in)
		want := ""
		if got.SubAccountID != "" {
			want = "Subscription"
		}
		if got.SubAccountType != want {
			t.Errorf("%s: SubAccountType = %q, want %q (SubAccountId %q)", k.name, got.SubAccountType, want, got.SubAccountID)
		}
	}
}

// FOCUS 1.4 §3.1.50: RegionName is the display name, null exactly when RegionId is.
func TestFOCUSMapper_RegionName(t *testing.T) {
	cases := []struct{ location, wantID, wantName string }{
		{"westeurope", "westeurope", "West Europe"},
		{"West Europe", "westeurope", "West Europe"},
		{"polandcentral", "polandcentral", "Poland Central"},
		{"swedencentral", "swedencentral", "Sweden Central"},
		{"westus2", "westus2", "West US 2"},
		{"global", "global", "Global"},
		{"eastus2", "eastus2", "East US 2"},
		{"brazilsouth", "brazilsouth", "Brazil South"},
		// A region missing from the table still exports: RegionName falls back to
		// the id, since §3.1.50 forbids a null name next to a non-null RegionId.
		{"atlantisnorth", "atlantisnorth", "atlantisnorth"},
		{"", "", ""},
	}
	for _, tc := range cases {
		in := usageRow("k", 1)
		in.Location = tc.location
		got := mapOne(t, in)
		if got.RegionID != tc.wantID || got.RegionName != tc.wantName {
			t.Errorf("location %q: RegionId, RegionName = %q, %q; want %q, %q", tc.location, got.RegionID, got.RegionName, tc.wantID, tc.wantName)
		}
	}
	m365 := rowKinds()[8].in // synthetic owner: no RegionId, so no RegionName
	if got := mapOne(t, m365); got.RegionID != "" || got.RegionName != "" {
		t.Errorf("m365: RegionId, RegionName = %q, %q; want both null", got.RegionID, got.RegionName)
	}
}

// FOCUS 1.4 §3.1.18: ChargeDescription summarises the charge type and service.
func TestFOCUSMapper_ChargeDescription(t *testing.T) {
	want := map[string]string{
		"on-demand usage":       "Usage (Compute)",
		"purchase lump":         "Purchase (Management and Governance)",
		"refund lump":           "Refund of a purchase (Management and Governance)",
		"amortized consumer":    "Reservation usage, amortized from the reservation purchase (Management and Governance)",
		"waste":                 "Unused reservation, amortized from the reservation purchase (Management and Governance)",
		"savings-plan purchase": "Purchase (Other)",
	}
	for _, k := range rowKinds() {
		w, ok := want[k.name]
		if !ok {
			continue
		}
		if got := mapOne(t, k.in).ChargeDescription; got != w {
			t.Errorf("%s: ChargeDescription = %q, want %q", k.name, got, w)
		}
	}
	for _, k := range rowKinds() {
		if mapOne(t, k.in).ChargeDescription == "" {
			t.Errorf("%s: ChargeDescription is empty", k.name)
		}
	}
}

// FOCUS 1.4 §3.1.65: an owner's stored tags are emitted unchanged; owners with
// none stored (cost-only stubs, synthetic owners) get a null Tags, never "{}".
func TestFOCUSMapper_Tags(t *testing.T) {
	const tags = `{"env":"prod","Cost Center":"42","flag":true,"none":null}`
	kinds := rowKinds()
	cases := []struct {
		name string
		in   model.CostExportRow
		want string
	}{
		{"real resource with tags", usageRow("r", 1), tags},
		{"real resource with no tags", usageRow("r", 1), "{}"},
		{"none stored", usageRow("r", 1), ""},
		{"reservation waste", kinds[5].in, ""},
		{"m365", kinds[8].in, ""},
	}
	cases[0].in.TagsJSON = tags
	cases[1].in.TagsJSON = "{}"
	for _, tc := range cases {
		if got := mapOne(t, tc.in).Tags; got != tc.want {
			t.Errorf("%s: Tags = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func posInf() float64 {
	zero := 0.0
	return 1 / zero
}

func TestFOCUSColumns_EqualVerifiedList(t *testing.T) {
	want := []string{
		"BillingPeriodStart", "BillingPeriodEnd", "ChargePeriodStart", "ChargePeriodEnd",
		"BilledCost", "EffectiveCost", "BillingCurrency", "ChargeCategory", "ChargeClass",
		"ResourceId", "ResourceName", "ResourceType", "SubAccountId", "SubAccountName", "RegionId",
		"CommitmentDiscountCategory", "CommitmentDiscountId", "CommitmentDiscountStatus", "CommitmentDiscountType",
		"PricingCategory", "ServiceCategory",
		"ChargeDescription", "HostProviderName", "RegionName", "ServiceProviderName", "SubAccountType", "Tags",
		"x_Environment",
	}
	if got := model.FOCUSColumns(nil); !slices.Equal(got, want) {
		t.Errorf("FOCUSColumns(nil) = %v, want %v", got, want)
	}
	want = append(want, "x_Solution", "x_Component")
	if got := model.FOCUSColumns(defaultKeys); !slices.Equal(got, want) {
		t.Errorf("FOCUSColumns(default) = %v, want %v", got, want)
	}
}

// TestFOCUSMapper_StaleHierarchyFails: a line whose owner's hierarchy length differs
// from the recorded keys fails the export, naming the owner; it is never padded.
func TestFOCUSMapper_StaleHierarchyFails(t *testing.T) {
	in := usageRow("the-key", 1)
	in.Hierarchy = []string{"shop"}
	_, err := mapFOCUSRows(exportMonth, []model.CostExportRow{in}, "EUR", defaultKeys)
	if !errors.Is(err, ErrHierarchyMismatch) || !strings.Contains(err.Error(), testVMID) {
		t.Fatalf("err = %v, want ErrHierarchyMismatch naming %s", err, testVMID)
	}
}

// TestFOCUSMapper_OneRowPerInputRow guards against a mapper that drops or
// duplicates a row: a drop below the runtime self-check tolerance would pass them, so
// the sums are compared exactly in Money micros here.
func TestFOCUSMapper_OneRowPerInputRow(t *testing.T) {
	in := rowKindInputs()
	twinA, twinB := usageRow("twin-a", 3.25), usageRow("twin-b", 3.25)
	in = append(in, usageRow("forty-cents", 0.40), usageRow("minus-thirty", -0.30), usageRow("zero", 0), twinA, twinB)

	out, err := mapFOCUSRows(exportMonth, in, "EUR", defaultKeys)
	if err != nil {
		t.Fatalf("mapFOCUSRows: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("got %d rows, want %d", len(out), len(in))
	}
	seen := make(map[string]int, len(out))
	for _, r := range out {
		seen[r.Key]++
	}
	for _, r := range in {
		if seen[r.Key] != 1 {
			t.Errorf("input key %q appears %d times in the output, want 1", r.Key, seen[r.Key])
		}
	}

	var inBilled, inEffective, outBilled, outEffective int64
	for _, r := range in {
		m := model.NewMoney(r.Amount, "EUR").Micros()
		if r.Metric == model.MetricActual {
			inBilled += m
		}
		if r.InAmortizedView {
			inEffective += m
		}
	}
	for _, r := range out {
		outBilled += model.NewMoney(r.BilledCost, "EUR").Micros()
		outEffective += model.NewMoney(r.EffectiveCost, "EUR").Micros()
	}
	if outBilled != inBilled || outEffective != inEffective {
		t.Errorf("Σ BilledCost, Σ EffectiveCost = %d, %d micros; want %d, %d", outBilled, outEffective, inBilled, inEffective)
	}
}

// newExportServiceForTest builds an ExportService whose complete-month clock is
// fixedNow (2026-12-06): 2026-11 is complete, 2026-12 is the current month.
func newExportServiceForTest(reader *fakeExportReader, logger zerolog.Logger) *ExportService {
	tree := &fakeTreeReader{periods: []string{"2026-09", "2026-11", "2026-12"},
		forecasts: map[string]*model.MonthForecast{"2026-09": {BillingPeriod: "2026-09"}}}
	svc := NewExportService(tree, reader, logger)
	svc.months.now = func() time.Time { return fixedNow }
	return svc
}

func TestExportFOCUS_RefusesIncompleteMonths(t *testing.T) {
	cases := []struct{ name, month, clause string }{
		{"current UTC month synced with no forecast", "2026-12", "current UTC month"},
		{"past month never synced", "2026-10", "not synced"},
		{"past month with a forecast", "2026-09", "in-progress estimate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeExportReader{rows: rowKindInputs(), actual: 127, view: 127}
			w := &fakeFOCUSWriter{}
			err := newExportServiceForTest(reader, zerolog.Nop()).ExportFOCUS(context.Background(), tc.month, w)
			if !errors.Is(err, ErrMonthNotComplete) {
				t.Fatalf("err = %v, want ErrMonthNotComplete", err)
			}
			if !strings.Contains(err.Error(), tc.month) || !strings.Contains(err.Error(), tc.clause) {
				t.Errorf("error %q must name the month and the failed clause %q", err, tc.clause)
			}
			if reader.rowCalls != 0 || w.calls != 0 {
				t.Errorf("reader called %d times, writer %d times; want 0, 0", reader.rowCalls, w.calls)
			}
		})
	}
}

func TestExportFOCUS_WritesCheckedRowsAndLogsSums(t *testing.T) {
	var logs bytes.Buffer
	reader := &fakeExportReader{rows: rowKindInputs(), actual: 127.004, view: 126.996} // within 9 rows' tolerance (~0.0050 EUR)
	w := &fakeFOCUSWriter{}
	if err := newExportServiceForTest(reader, zerolog.New(&logs)).ExportFOCUS(context.Background(), exportMonth, w); err != nil {
		t.Fatalf("ExportFOCUS: %v", err)
	}
	if w.calls != 1 || len(w.rows) != len(reader.rows) || !slices.Equal(w.keys, defaultKeys) {
		t.Fatalf("writer calls %d with %d rows, keys %v; want 1 with %d, keys %v", w.calls, len(w.rows), w.keys, len(reader.rows), defaultKeys)
	}
	for _, want := range []string{`"billed_cost_amount":"127.000000"`, `"effective_cost_amount":"127.000000"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log %q lacks %s", logs.String(), want)
		}
	}
}

// TestExport_BillingCurrencyFromTenant: the FOCUS BillingCurrency is the tenant's stored
// currency, and a line in another currency fails the export before anything is written.
func TestExport_BillingCurrencyFromTenant(t *testing.T) {
	plnRows := func() []model.CostExportRow {
		row := usageRow("usage", 10)
		row.Currency = "PLN"
		return []model.CostExportRow{row}
	}
	svc := func(reader *fakeExportReader, ccy model.Currency) *ExportService {
		s := newExportServiceForTest(reader, zerolog.Nop())
		s.months.reader.(*fakeTreeReader).currency = ccy
		return s
	}

	w := &fakeFOCUSWriter{}
	if err := svc(&fakeExportReader{rows: plnRows(), actual: 10, view: 10}, "PLN").ExportFOCUS(context.Background(), exportMonth, w); err != nil {
		t.Fatalf("ExportFOCUS: %v", err)
	}
	if len(w.rows) != 1 || w.rows[0].BillingCurrency != "PLN" {
		t.Fatalf("rows = %+v, want one row with BillingCurrency PLN", w.rows)
	}

	w = &fakeFOCUSWriter{}
	err := svc(&fakeExportReader{rows: plnRows(), actual: 10, view: 10}, "EUR").ExportFOCUS(context.Background(), exportMonth, w)
	if !errors.Is(err, model.ErrCurrencyMismatch) || w.calls != 0 {
		t.Fatalf("err = %v, writer calls %d; want ErrCurrencyMismatch and nothing written", err, w.calls)
	}
}

// TestExport_NoBillingCurrencyFails: with no currency recorded the export refuses before
// reading any row.
func TestExport_NoBillingCurrencyFails(t *testing.T) {
	reader := &fakeExportReader{rows: rowKindInputs(), actual: 127, view: 127}
	s := newExportServiceForTest(reader, zerolog.Nop())
	s.months.reader.(*fakeTreeReader).noCurrency = true
	err := s.ExportFOCUS(context.Background(), exportMonth, &fakeFOCUSWriter{})
	if !errors.Is(err, model.ErrNoCurrency) || reader.rowCalls != 0 {
		t.Fatalf("err = %v, row reads %d; want ErrNoCurrency and no read", err, reader.rowCalls)
	}
}

func TestExportFOCUS_FailingSelfCheckNeverWrites(t *testing.T) {
	purchase := rowKinds()[2].in
	cases := []struct {
		name         string
		rows         []model.CostExportRow
		actual, view float64
		want         string
	}{
		{"billed differs from SumCost", rowKindInputs(), 125.9, 127, "SumCost"},
		{"effective differs from SumAmortizedView", rowKindInputs(), 127, 128.1, "SumAmortizedView"},
		// A dropped or doubled small line must fail checks 1-2.
		{"billed off by 0.01", rowKindInputs(), 127.01, 127, "SumCost"},
		{"billed off by 0.50", rowKindInputs(), 126.50, 127, "SumCost"},
		{"effective off by 0.01", rowKindInputs(), 127, 126.99, "SumAmortizedView"},
		{"effective off by 0.50", rowKindInputs(), 127, 127.50, "SumAmortizedView"},
		{"billed off by 0.01 at a large row count", largeSizedRows(), 2500.01, 2500, "SumCost"},
		{"effective off by 0.01 at a large row count", largeSizedRows(), 2500, 2499.99, "SumAmortizedView"},
		// Each sum ties to its reference, but the reservation purchase has no
		// amortized re-expression, so Σ EffectiveCost ≠ Σ BilledCost.
		{"effective differs from billed", []model.CostExportRow{usageRow("usage", 10), purchase}, 110, 10, "Σ EffectiveCost vs Σ BilledCost"},
		// Each sum ties to its reference, but a stray 0.01 amortized line breaks
		// conservation; check 3 shares the tight tolerance.
		{"effective differs from billed by 0.01", []model.CostExportRow{usageRow("usage", 10), strayConsumer(0.01)}, 10, 10.01, "Σ EffectiveCost vs Σ BilledCost"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeExportReader{rows: tc.rows, actual: tc.actual, view: tc.view}
			w := &fakeFOCUSWriter{}
			err := newExportServiceForTest(reader, zerolog.Nop()).ExportFOCUS(context.Background(), exportMonth, w)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a self-check failure naming %q", err, tc.want)
			}
			if w.calls != 0 {
				t.Errorf("writer called %d times after a failed self-check", w.calls)
			}
		})
	}
}

// strayConsumer is an amortized reservation consumer line of amount with no
// matching purchase.
func strayConsumer(amount float64) model.CostExportRow {
	r := rowKinds()[4].in
	r.Key, r.Amount = "stray", amount
	return r
}

// largeSizedRows is 2,500 1 EUR usage lines, a month-sized row count, so the row
// term of exportSumTolerance is large while the tolerance stays below 0.01.
func largeSizedRows() []model.CostExportRow {
	rows := make([]model.CostExportRow, 2500)
	for i := range rows {
		rows[i] = usageRow(strconv.Itoa(i), 1)
	}
	return rows
}

func TestExportFOCUS_UnmappableRowNeverWrites(t *testing.T) {
	bad := usageRow("bad", 1)
	bad.ChargeType = "Tax"
	reader := &fakeExportReader{rows: []model.CostExportRow{usageRow("ok", 1), bad}, actual: 2, view: 2}
	w := &fakeFOCUSWriter{}
	err := newExportServiceForTest(reader, zerolog.Nop()).ExportFOCUS(context.Background(), exportMonth, w)
	if err == nil || !strings.Contains(err.Error(), "Tax") {
		t.Fatalf("err = %v, want an unknown charge type error", err)
	}
	if w.calls != 0 {
		t.Errorf("writer called %d times", w.calls)
	}
}
