package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// costRow is a synthetic Usage row of subscription sub in currency ccy.
func costRow(sub string, ccy model.Currency, amount float64) model.CostRow {
	return model.CostRow{ResourceID: "/subscriptions/" + sub + "/resourcegroups/rg/providers/p/r/" + sub,
		SubscriptionID: sub, ChargeType: "Usage", Amount: amount, Currency: ccy}
}

func TestEstateCurrency(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		stored  model.Currency
		rows    []model.CostRow
		want    model.Currency
		wantErr error
		wantIn  []string
		wantSet bool
	}{
		{name: "first month records the rows' currency", rows: []model.CostRow{costRow("a", "PLN", 10)}, want: "PLN", wantSet: true},
		{name: "same as stored", stored: "JPY", rows: []model.CostRow{costRow("a", "JPY", 1000)}, want: "JPY"},
		{name: "mixed across subscriptions fails", rows: []model.CostRow{costRow("a", "EUR", 1), costRow("b", "USD", 1)},
			wantErr: model.ErrCurrencyMismatch, wantIn: []string{"a=EUR, b=USD"}},
		{name: "mixed within one subscription fails", rows: []model.CostRow{costRow("a", "EUR", 1), costRow("a", "PLN", 1)},
			wantErr: model.ErrCurrencyMismatch, wantIn: []string{"a=EUR, a=PLN"}},
		{name: "stored currency differs fails", stored: "EUR", rows: []model.CostRow{costRow("a", "USD", 1)},
			wantErr: model.ErrCurrencyMismatch, wantIn: []string{"2026-05", "EUR", "USD", "wipe the graph and re-sync"}},
		{name: "zero rows use the stored currency", stored: "PLN", want: "PLN"},
		{name: "zero rows and nothing stored fails", wantErr: model.ErrNoCurrency, wantIn: []string{"no cost rows for 2026-05"}},
		{name: "blank row currency fails", rows: []model.CostRow{costRow("a", "", 1)}, wantErr: model.ErrNoCurrency},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{billingCurrency: tt.stored}
			svc := &SyncService{store: st}
			got, record, err := svc.estateCurrency(context.Background(), "2026-05", tt.rows)
			if len(st.setCurrencies) != 0 {
				t.Errorf("estateCurrency wrote %v, want no write", st.setCurrencies)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				for _, s := range tt.wantIn {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("err %q does not name %q", err, s)
					}
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("estateCurrency = %q, %v; want %q", got, err, tt.want)
			}
			if record != tt.wantSet {
				t.Errorf("record = %v, want %v", record, tt.wantSet)
			}
		})
	}
}

// TestIngestCost_CurrencyFailureWritesNothing: a currency failure aborts before the
// month's cost lines are replaced; a zero-row subscription is no currency of its own.
func TestIngestCost_CurrencyFailureWritesNothing(t *testing.T) {
	t.Parallel()
	subs := []model.SubscriptionContainer{{SubscriptionID: "a"}, {SubscriptionID: "b"}, {SubscriptionID: "empty"}}
	for name, rows := range map[string][]model.CostRow{
		"mixed subscriptions": {costRow("a", "EUR", 1), costRow("b", "USD", 1)},
		"stored differs":      {costRow("a", "USD", 1), costRow("b", "USD", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{billingCurrency: "EUR"}
			svc := &SyncService{cost: &fakeCost{rows: rows}, store: st}
			if _, _, err := svc.ingestCost(context.Background(), model.SyncRun{}, "2026-05", subs, zerolog.Nop()); !errors.Is(err, model.ErrCurrencyMismatch) {
				t.Fatalf("err = %v, want ErrCurrencyMismatch", err)
			}
			if st.replacedPeriod != "" {
				t.Errorf("ReplaceCostLines ran for %q, want nothing written", st.replacedPeriod)
			}
		})
	}
}

// TestSync_TwoMonthsDifferentCurrencyFails: syncing the in-progress month ingests the
// last complete month first; when the two months bill in different currencies the
// second fails and nothing is written for it.
func TestSync_TwoMonthsDifferentCurrencyFails(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	current := now.Format("2006-01")
	lookback := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0).Format("2006-01")
	cost := &fakeCost{rowsByMonth: map[string][]model.CostRow{
		lookback: {costRow("s1", "EUR", 100)},
		current:  {costRow("s1", "USD", 100)},
	}}
	st := &fakeStore{
		census:   model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 2, LiveResources: 2, LiveResourceGroups: 1},
		sumTotal: 100, amortViewTotal: 100,
	}
	cfg := costConfig()
	cfg.Month = current
	az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
	svc := NewSyncService(az, cost, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, &fakeFindingContext{}, st, st, cfg, zerolog.Nop())

	_, err := svc.Sync(context.Background())
	if time.Now().UTC().Format("2006-01") != current {
		t.Skip("month rolled over during the test")
	}
	if !errors.Is(err, model.ErrCurrencyMismatch) || !strings.Contains(err.Error(), current) {
		t.Fatalf("err = %v, want ErrCurrencyMismatch naming %s", err, current)
	}
	if st.replacedPeriod != lookback {
		t.Errorf("last replaced period = %q, want only %s written", st.replacedPeriod, lookback)
	}
}

// TestIngestCost_ReplaceFailureRecordsNoCurrency: the first month's currency is
// recorded only after its cost lines are stored, so a failed replace leaves the tenant
// without one.
func TestIngestCost_ReplaceFailureRecordsNoCurrency(t *testing.T) {
	t.Parallel()
	st := &fakeStore{replaceCostErr: errors.New("write failed")}
	svc := &SyncService{cost: &fakeCost{rows: []model.CostRow{costRow("a", "PLN", 10)}}, store: st}
	_, _, err := svc.ingestCost(context.Background(), model.SyncRun{}, "2026-05", []model.SubscriptionContainer{{SubscriptionID: "a"}}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "replacing cost lines") {
		t.Fatalf("err = %v, want the replace failure", err)
	}
	if st.billingCurrency != "" || len(st.setCurrencies) != 0 {
		t.Fatalf("billing currency = %q (set %v), want none recorded", st.billingCurrency, st.setCurrencies)
	}
}

// dailyQueryRow is one row of the daily cost query in the live column order: Cost,
// UsageDate (yyyymmdd Number), ChargeType, Currency.
type dailyQueryRow struct {
	Cost       float64
	UsageDate  int
	ChargeType string
	Currency   model.Currency
}

// syntheticDaily is a made-up daily cost query result for 2026-12 in one currency.
func syntheticDaily() []dailyQueryRow {
	return []dailyQueryRow{
		{12.5, 20261201, "Usage", "EUR"},
		{12.5, 20261202, "Usage", "EUR"},
		{30, 20261202, "Purchase", "EUR"},
		{12.5, 20261203, "Usage", "EUR"},
		{4, 20261204, "Usage", "EUR"},
	}
}

func toDailyCosts(t *testing.T, rows []dailyQueryRow) []model.DailyCost {
	t.Helper()
	out := make([]model.DailyCost, 0, len(rows))
	for _, r := range rows {
		date, err := time.Parse("20060102", strconv.Itoa(r.UsageDate))
		if err != nil {
			t.Fatalf("fixture usage date %d: %v", r.UsageDate, err)
		}
		out = append(out, model.DailyCost{Date: date, ChargeType: r.ChargeType, Amount: r.Cost, Currency: r.Currency})
	}
	return out
}

// TestIngestCost_DailyCurrencyCheckedBeforeWrites: the in-progress month's daily rows
// pass the same currency rule as the monthly rows (one valid code, the estate's) and
// are checked before the first write; a plain daily fetch error stays soft.
func TestIngestCost_DailyCurrencyCheckedBeforeWrites(t *testing.T) {
	t.Parallel()
	mixed := syntheticDaily()
	mixed[2].Currency = "USD"
	blank := syntheticDaily()
	blank[3].Currency = ""
	tests := []struct {
		name     string
		daily    []dailyQueryRow
		dailyErr error
		wantErr  error
	}{
		{name: "valid", daily: syntheticDaily()},
		{name: "mixed currency", daily: mixed, wantErr: model.ErrCurrencyMismatch},
		{name: "blank currency", daily: blank, wantErr: model.ErrNoCurrency},
		{name: "adapter reports no currency", dailyErr: errors.Join(errors.New("daily cost query"), model.ErrNoCurrency), wantErr: model.ErrNoCurrency},
		{name: "plain fetch error stays soft", dailyErr: errors.New("throttled")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{sumTotal: 50, amortViewTotal: 50}
			cost := &fakeCost{rows: []model.CostRow{costRow("s1", "EUR", 50)}, daily: toDailyCosts(t, tt.daily), dailyErr: tt.dailyErr}
			svc := &SyncService{cost: cost, reservation: &fakeReservation{}, store: st}
			_, ccy, err := svc.ingestCost(context.Background(), decSync, "2026-12", []model.SubscriptionContainer{{SubscriptionID: "s1"}}, zerolog.Nop())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if st.replacedPeriod != "" || len(st.setCurrencies) != 0 || st.forecast != nil || len(st.forecastDeleted) != 0 {
					t.Fatalf("wrote before failing: replaced %q, currency %v, forecast %v, deleted %v",
						st.replacedPeriod, st.setCurrencies, st.forecast, st.forecastDeleted)
				}
				return
			}
			if err != nil || ccy != "EUR" {
				t.Fatalf("ingestCost = %q, %v; want EUR", ccy, err)
			}
			if st.replacedPeriod != "2026-12" || len(st.setCurrencies) != 1 || st.setCurrencies[0] != "EUR" {
				t.Fatalf("replaced %q, currency %v; want 2026-12 written and EUR recorded", st.replacedPeriod, st.setCurrencies)
			}
			if wantForecast := tt.dailyErr == nil; (st.forecast != nil) != wantForecast {
				t.Fatalf("forecast = %+v, want written=%v", st.forecast, wantForecast)
			}
		})
	}
}

// TestReservationWaste_RequiresCurrency: the waste findings carry the estate currency
// passed in, and an invalid one fails instead of defaulting.
func TestReservationWaste_RequiresCurrency(t *testing.T) {
	t.Parallel()
	perOrder := []model.OrderConservation{{OrderID: "o1", SubscriptionID: "s1", Purchase: 100, Used: 60, Waste: 40, Util: 0.6}}

	recs, _, err := NewReservationWasteService("PLN", 95, zerolog.Nop()).Build(context.Background(), model.SyncRun{ID: "r"}, "2026-05", perOrder)
	if err != nil || len(recs) != 1 || recs[0].Currency != "PLN" {
		t.Fatalf("recs = %+v, err %v; want one PLN finding", recs, err)
	}
	if _, _, err := NewReservationWasteService("", 95, zerolog.Nop()).Build(context.Background(), model.SyncRun{ID: "r"}, "2026-05", perOrder); !errors.Is(err, model.ErrNoCurrency) {
		t.Fatalf("blank estate err = %v, want ErrNoCurrency", err)
	}
}

// TestEstates_SyncTreeUnifiedChangesExport runs one synthetic estate per billing
// currency through the service chain: sync (cost lines, tenant currency, an orphan
// finding, the run summary), the cost tree, the unified view and the FOCUS export. Each
// step must carry the estate's currency, and the JPY figures are whole yen.
func TestEstates_SyncTreeUnifiedChangesExport(t *testing.T) {
	t.Parallel()
	const orphanID = "/subscriptions/s1/resourceGroups/rg1/providers/microsoft.compute/disks/orphan"
	tests := []struct {
		ccy   model.Currency
		lines [3]float64 // the orphan's three cost lines
		total float64    // the month's cost
	}{
		{"EUR", [3]float64{10, 20, 30.5}, 100},
		{"USD", [3]float64{10, 20, 30.5}, 100},
		{"PLN", [3]float64{40, 80, 122}, 400},
		{"JPY", [3]float64{1000, 2000, 3050}, 10000},
	}
	for _, tt := range tests {
		t.Run(string(tt.ccy), func(t *testing.T) {
			t.Parallel()
			ccy := string(tt.ccy)
			bill := tt.lines[0] + tt.lines[1] + tt.lines[2]
			st := &fakeStore{
				census:   model.Census{Tenants: 1, Subscriptions: 1, ResourceGroups: 1, Resources: 3, LiveResources: 3, LiveResourceGroups: 1},
				sumTotal: tt.total, sumByComponent: map[string]float64{"contoso-db": tt.total},
				amortViewTotal: tt.total, amortViewCategory: map[string]float64{"storage": tt.total}, amortViewComp: map[string]float64{"contoso-db": tt.total},
				trackChanges: true,
				orphanCandidates: []model.OrphanDiskCandidate{{
					ResourceID: orphanID, Name: "orphan-data", DiskState: "Unattached",
					LastOwnershipUpdateTime: juneClock().Add(-30 * 24 * time.Hour).Format(time.RFC3339),
					CostAmounts:             tt.lines[:], CostCurrencies: []string{ccy, ccy, ccy},
				}},
			}
			costRows := []model.CostRow{costRow("s1", tt.ccy, tt.total)}
			az := &fakeAzure{resources: sampleResources(), containers: sampleContainers(), subs: subs("s1")}
			fc := &fakeFindingContext{contexts: map[string]model.FindingContext{orphanID: {Bill: model.NewMoney(bill, tt.ccy)}}}
			svc := NewSyncService(az, &fakeCost{rows: costRows}, &fakeReservation{}, &fakeReservationRecs{}, &fakeBenefitRecs{}, &fakeAdvisorRecs{}, &fakeCatalog{}, nil, nil, nil, st, fc, st, st, costConfig(), zerolog.Nop())
			svc.now = juneClock

			res, err := svc.Sync(context.Background())
			if err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if st.billingCurrency != tt.ccy {
				t.Errorf("tenant currency = %q, want %s", st.billingCurrency, ccy)
			}
			for _, l := range st.replacedLines {
				if l.Currency != ccy {
					t.Errorf("cost line %s currency = %q, want %s", l.Key, l.Currency, ccy)
				}
			}
			if len(st.recsUpsertBatches) != 1 {
				t.Fatalf("recommendation upserts = %d, want 1", len(st.recsUpsertBatches))
			}
			for _, r := range st.recsUpsertBatches[0] {
				if r.Kind == model.KindOrphan && (r.Currency != ccy || r.Savings != bill) {
					t.Errorf("orphan = %v %q, want %v %s", r.Savings, r.Currency, bill, ccy)
				}
			}
			s := res.Summary
			if s == nil || s.Currency != tt.ccy || s.HeadlineTo != model.RoundMinor(bill, tt.ccy) || s.NewAmount != model.RoundMinor(bill, tt.ccy) {
				t.Fatalf("summary = %+v, want headline and new %v %s", s, model.RoundMinor(bill, tt.ccy), ccy)
			}
			if tt.ccy == "JPY" && s.HeadlineTo != 6050 {
				t.Errorf("JPY headline = %v, want 6050 whole yen", s.HeadlineTo)
			}
			if line := model.SummaryLine(*s); !strings.Contains(line, " "+ccy) {
				t.Errorf("summary line %q does not carry %s", line, ccy)
			}

			// Tree over rows that conserve within one minor unit.
			tree, err := newTreeServiceForTest([]model.CostRollupRow{{ResourceID: orphanID, Environment: "prod", Solution: "app", Component: "web",
				Amount: bill}}).Tree(context.Background(), "2026-05", tt.ccy)
			if err != nil || tree.Amount != bill {
				t.Fatalf("Tree = %v, %v; want root %v", tree.Amount, err, bill)
			}

			// Unified: the orphan counts; a USD savings-plan context row never does.
			reader := &fakeReader{rollupRows: []model.RecommendationContainmentRow{
				containmentRow(model.KindOrphan, orphanID, ccy, "s1", "sub", "rg1", bill),
				containmentRow(model.KindSavingsPlanContext, "synthetic://savings-plan/Shared/x/P1Y", "USD", "", "", "", 999),
			}, evaluatedKinds: []string{model.KindOrphan}}
			u, err := NewRecommendationService(reader, reader, zerolog.Nop()).Unified(context.Background(), model.RecommendationFilter{}, tt.ccy)
			if err != nil || u.Total != bill || len(u.Counted) != 1 || len(u.Context) != 1 || len(u.Foreign) != 0 {
				t.Fatalf("Unified = total %v counted %d context %d foreign %d, %v; want %v / 1 / 1 / 0", u.Total, len(u.Counted), len(u.Context), len(u.Foreign), err, bill)
			}

			// FOCUS export stamps the tenant currency.
			row := usageRow("usage", tt.total)
			row.Currency = ccy
			exp := newExportServiceForTest(&fakeExportReader{rows: []model.CostExportRow{row}, actual: tt.total, view: tt.total}, zerolog.Nop())
			exp.months.reader.(*fakeTreeReader).currency = tt.ccy
			w := &fakeFOCUSWriter{}
			if err := exp.ExportFOCUS(context.Background(), exportMonth, w); err != nil || len(w.rows) != 1 || w.rows[0].BillingCurrency != ccy {
				t.Fatalf("export rows = %+v, %v; want one %s row", w.rows, err, ccy)
			}
		})
	}
}

// TestUnified_USDEstate_ContextSeparate: on a USD estate the USD savings-plan context
// row is listed in Context and kept out of Total, though it shares the estate currency.
func TestUnified_USDEstate_ContextSeparate(t *testing.T) {
	t.Parallel()
	reader := &fakeReader{rollupRows: []model.RecommendationContainmentRow{
		containmentRow(model.KindOrphan, "/subscriptions/s1/resourcegroups/rg1/providers/p/r/a", "USD", "s1", "sub", "rg1", 40),
		containmentRow(model.KindSavingsPlanContext, "synthetic://savings-plan/Shared/x/P1Y", "USD", "", "", "", 500),
	}, evaluatedKinds: []string{model.KindOrphan}}
	u, err := NewRecommendationService(reader, reader, zerolog.Nop()).Unified(context.Background(), model.RecommendationFilter{}, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if u.Total != 40 || len(u.Counted) != 1 || len(u.Context) != 1 || u.Context[0].Savings != 500 {
		t.Fatalf("Unified = %+v, want total 40 and the 500 context row in Context", u)
	}
}

// TestSumCostLines: lines must be in the estate currency; no lines is a zero in it.
func TestSumCostLines(t *testing.T) {
	t.Parallel()
	if total, ccy, err := sumCostLines(nil, nil, "JPY"); err != nil || total != 0 || ccy != "JPY" {
		t.Errorf("empty = %v %q %v, want 0 JPY", total, ccy, err)
	}
	if total, ccy, err := sumCostLines([]float64{1, 2}, []string{"PLN", "pln"}, "PLN"); err != nil || total != 3 || ccy != "PLN" {
		t.Errorf("two PLN lines = %v %q %v, want 3 PLN", total, ccy, err)
	}
	if _, _, err := sumCostLines([]float64{1}, []string{""}, "EUR"); !errors.Is(err, model.ErrNoCurrency) {
		t.Errorf("blank line err = %v, want ErrNoCurrency", err)
	}
	if _, _, err := sumCostLines([]float64{1}, []string{"USD"}, "EUR"); !errors.Is(err, model.ErrCurrencyMismatch) {
		t.Errorf("foreign line err = %v, want ErrCurrencyMismatch", err)
	}
}
