package service

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

const meterRes = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.network/loadbalancers/lb1"

// meterRow is a (resource, category) rollup row whose EUR is Σ its lines' amounts, as
// costRollupQuery's sum(c.amount) makes it.
func meterRow(resID, category string, lines ...model.RollupLine) model.CostRollupRow {
	r := model.CostRollupRow{
		Environment: "prod", Hierarchy: []string{"contoso-app", "edge"}, ResourceID: resID,
		ResourceName: "lb1", Category: category, Lines: lines,
	}
	for _, l := range lines {
		r.Amount += l.Amount
	}
	return r
}

// actualLine is an actual :CostLine with its meters; its amount is Σ meters.
func actualLine(meters ...model.MeterAmount) model.RollupLine {
	l := model.RollupLine{Metric: model.MetricActual, Meters: meters}
	for _, m := range meters {
		l.Amount += m.Amount
	}
	return l
}

func meter(sub, name string, amount float64) model.MeterAmount {
	return model.MeterAmount{SubCategory: sub, Name: name, Amount: amount}
}

// category returns the category leaf of the single resource in a tree built from rows
// under prod/contoso-app/edge.
func category(t *testing.T, root model.TreeNode, resName, cat string) model.TreeNode {
	t.Helper()
	n := findChild(t, findChild(t, findChild(t, findChild(t, root, "prod"), "contoso-app"), "edge"), resName)
	return findChild(t, n, cat)
}

func TestTree_MeterChildren_ConservedRankedAndLabelled(t *testing.T) {
	t.Parallel()
	// Two lines in one leaf (OnDemand + Purchase): meters sum by (sub-category, meter)
	// across lines. "Data Processed" occurs under two sub-categories, so both get the
	// prefix; "<script>" is an untrusted name passed through as data.
	rows := []model.CostRollupRow{meterRow(meterRes, model.CategoryNetwork,
		actualLine(meter("Standard", "Data Processed", 4), meter("Standard", "Rule", 2.5), meter("Standard", "Idle", 0)),
		actualLine(meter("Standard", "Data Processed", 1), meter("Gateway", "Data Processed", 0.7),
			meter("Standard", "", 3.1), meter("Standard", `<script>alert(1)</script>`, 0.2)),
	)}

	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if root.MeterDetail != model.MeterDetailSynced {
		t.Errorf("MeterDetail = %q, want synced", root.MeterDetail)
	}
	cat := category(t, root, "lb1", model.CategoryNetwork)

	want := []struct {
		name, kind, sub, raw string
		amount               float64
	}{
		{"Standard · Data Processed", model.MeterKindMeter, "Standard", "Data Processed", 5},
		{model.MeterLabelNoMeter, model.MeterKindNoMeter, "Standard", "", 3.1},
		{"Rule", model.MeterKindMeter, "Standard", "Rule", 2.5},
		{"Gateway · Data Processed", model.MeterKindMeter, "Gateway", "Data Processed", 0.7},
		{`<script>alert(1)</script>`, model.MeterKindMeter, "Standard", `<script>alert(1)</script>`, 0.2},
		{"Idle", model.MeterKindMeter, "Standard", "Idle", 0}, // 0 EUR kept, ranked last
	}
	if len(cat.Children) != len(want) {
		t.Fatalf("meter children = %v, want %d", childNames(cat), len(want))
	}
	var sum float64
	for i, w := range want {
		c := cat.Children[i]
		if c.Name != w.name || c.Kind != w.kind || c.SubCategory != w.sub || c.Meter != w.raw || c.Level != model.LevelMeter || !approx(c.Amount, w.amount) {
			t.Errorf("child %d = {%q %q %q %q %s %v}, want {%q %q %q %q meter %v}", i, c.Name, c.Kind, c.SubCategory, c.Meter, c.Level, c.Amount, w.name, w.kind, w.sub, w.raw, w.amount)
		}
		sum += c.Amount
	}
	if math.Abs(sum-cat.Amount) > 0.01 {
		t.Errorf("Σ meters %v != category %v", sum, cat.Amount)
	}
	if !approx(cat.Children[0].PctOfParent, 5/cat.Amount*100) {
		t.Errorf("pct = %v, want share of the category", cat.Children[0].PctOfParent)
	}
}

func TestTree_MeterChildren_EmptySubCategoryKeepsBareName(t *testing.T) {
	t.Parallel()
	rows := []model.CostRollupRow{meterRow(meterRes, model.CategoryNetwork,
		actualLine(meter("", "Rule", 2), meter("Standard", "Rule", 1)))}
	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	got := childNames(category(t, root, "lb1", model.CategoryNetwork))
	if len(got) != 2 || got[0] != "Rule" || got[1] != "Standard · Rule" {
		t.Fatalf("children = %v, want [Rule, Standard · Rule]", got)
	}
}

func TestTree_MeterChildren_SingleMeterStillShown(t *testing.T) {
	t.Parallel()
	rows := []model.CostRollupRow{meterRow(meterRes, model.CategoryNetwork, actualLine(meter("Standard", "Rule", 2)))}
	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	cat := category(t, root, "lb1", model.CategoryNetwork)
	if len(cat.Children) != 1 || cat.Children[0].Name != "Rule" {
		t.Fatalf("children = %v, want [Rule]", childNames(cat))
	}
}

func TestTree_MeterChildren_AmortizedReservationGetsSKUChild(t *testing.T) {
	t.Parallel()
	const vm = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/virtualmachines/vm1"
	rows := []model.CostRollupRow{
		meterRow(vm, model.CategoryReservation,
			model.RollupLine{Metric: model.MetricAmortized, SKU: "Standard_D4s_v5", Amount: 40},
		),
		meterRow(vm, model.CategoryCompute, actualLine(meter("Dsv5 Series", "D4s v5", 10))),
		meterRow("synthetic://reservation-waste/o1", model.CategoryReservation,
			model.RollupLine{Metric: model.MetricAmortized, SKU: "", Amount: 3}, // blended: no SKU
		),
	}
	rows[0].ResourceName, rows[1].ResourceName, rows[2].ResourceName = "vm1", "vm1", "waste"

	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-11", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	res := category(t, root, "vm1", model.CategoryReservation)
	if len(res.Children) != 1 {
		t.Fatalf("reservation children = %v, want one SKU child", childNames(res))
	}
	if c := res.Children[0]; c.Name != "Reservation · Standard_D4s_v5" || c.Kind != model.MeterKindReservation || c.SubCategory != "" || c.Meter != "" || !approx(c.Amount, 40) {
		t.Errorf("SKU child = %+v", c)
	}
	waste := category(t, root, "waste", model.CategoryReservation)
	if len(waste.Children) != 1 || waste.Children[0].Name != "Reservation · (no single SKU)" {
		t.Errorf("blended child = %v", childNames(waste))
	}
	if root.MeterDetail != model.MeterDetailSynced {
		t.Errorf("amortized lines without meters must not mark the month not synced; got %q", root.MeterDetail)
	}
}

func TestTree_MeterChildren_NotSyncedMonth(t *testing.T) {
	t.Parallel()
	// A month synced before meter lists were recorded: actual lines have no meter lists. No category gets
	// children (the amortized SKU child neither), the root says not_synced, totals hold.
	rows := []model.CostRollupRow{
		meterRow(meterRes, model.CategoryNetwork, model.RollupLine{Metric: model.MetricActual, Amount: 7}),
		meterRow(meterRes, model.CategoryReservation, model.RollupLine{Metric: model.MetricAmortized, SKU: "x", Amount: 2}),
	}
	root, err := newTreeServiceForTest(rows).Tree(context.Background(), "2026-05", "EUR")
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if root.MeterDetail != model.MeterDetailNotSynced {
		t.Errorf("MeterDetail = %q, want not_synced", root.MeterDetail)
	}
	for _, cat := range []string{model.CategoryNetwork, model.CategoryReservation} {
		if c := category(t, root, "lb1", cat); len(c.Children) != 0 {
			t.Errorf("%s children = %v, want none", cat, childNames(c))
		}
	}
	if !approx(root.Amount, 9) {
		t.Errorf("root = %v, want 9 EUR (meter level never changes totals)", root.Amount)
	}
}

func TestTree_MeterChildren_ConservationFailureIsAnError(t *testing.T) {
	t.Parallel()
	// Corrupt stored lists: meters sum to 1 EUR on a 5 EUR line.
	rows := []model.CostRollupRow{meterRow(meterRes, model.CategoryNetwork,
		model.RollupLine{Metric: model.MetricActual, Amount: 5, Meters: []model.MeterAmount{meter("Standard", "Rule", 1)}})}
	_, err := NewTreeService(&fakeTreeReader{rows: rows}, zerolog.Nop()).Tree(context.Background(), "2026-11", "EUR")
	if err == nil || !strings.Contains(err.Error(), "meter conservation") {
		t.Fatalf("error = %v, want meter conservation failure", err)
	}
}

// TestSync_MeterGate covers the meter sync gate end to end through Sync: routed
// lines reach the store with their meters, and a line whose meters cannot tie (a NaN
// amount) aborts before ReplaceCostLines touches the month.
func TestSync_MeterGate(t *testing.T) {
	t.Parallel()
	const res = "/subscriptions/s1/resourceGroups/rg1/providers/p/r/a"
	tests := []struct {
		name    string
		amount  float64
		wantErr bool
	}{
		{"meters tie: lines stored with meters", 12000, false},
		{"meters cannot tie: sync fails loudly, month untouched", math.NaN(), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{
				census:         model.Census{Tenants: 1, Subscriptions: 1, Resources: 2, LiveResources: 2},
				sumTotal:       12000,
				sumByKey:       map[string]float64{"contoso-db": 12000},
				amortViewTotal: 12000, // no reservations: the amortized view equals the actual total
			}
			rows := []model.CostRow{{ResourceID: res, SubscriptionID: "s1", ChargeType: "Usage",
				MeterCategory: "Virtual Machines", MeterSubCategory: "Dsv5", Meter: "D4s v5", Amount: tt.amount, Currency: "EUR"}}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			svc := NewSyncService(az, &fakeCost{rows: rows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{},
				&fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, costConfig(), zerolog.Nop())

			_, err := svc.Sync(context.Background())
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "meter conservation") {
					t.Fatalf("error = %v, want meter conservation failure", err)
				}
				if st.replacedPeriod != "" {
					t.Errorf("ReplaceCostLines ran for %q; the gate must abort before it", st.replacedPeriod)
				}
				return
			}
			if err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if st.replacedPeriod == "" || len(st.replacedLines) != 1 {
				t.Fatalf("replaced lines = %d (period %q), want 1; sync err = %v", len(st.replacedLines), st.replacedPeriod, err)
			}
			if m := st.replacedLines[0].Meters; len(m) != 1 || m[0].Name != "D4s v5" || m[0].Amount != 12000 {
				t.Errorf("stored meters = %+v", m)
			}
		})
	}
}
