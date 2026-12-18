//go:build integration

package neo4j

import (
	"context"
	"testing"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestIntegration_ReservationUtilisation writes, reads back with raw Cypher, and
// re-runs the write to prove it is idempotent (same node count, values overwritten,
// a cleared expiry removed).
func TestIntegration_ReservationUtilisation(t *testing.T) {
	st := testStore(t)
	wipeReservationUtilisation(t, st)
	t.Cleanup(func() { wipeReservationUtilisation(t, st) })
	ctx := context.Background()

	rows := []model.ReservationUtilisation{
		{Key: "ord-a|2026-11", OrderID: "ord-a", BillingPeriod: "2026-11", SKU: "Standard_B2ats_v2",
			Purchase: 800, Used: 600, Waste: 200, UtilPct: 75, Currency: "EUR",
			ExpiryDate: time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC), ProvisioningState: "Succeeded"},
		{Key: "ord-b|2026-11", OrderID: "ord-b", BillingPeriod: "2026-11",
			Purchase: 120, Waste: 120, Currency: "EUR"},
	}
	// Another month's node: no write for 2026-11 may touch it.
	october := []model.ReservationUtilisation{{Key: "ord-a|2026-10", OrderID: "ord-a", BillingPeriod: "2026-10",
		Purchase: 800, Used: 800, UtilPct: 100, Currency: "EUR"}}
	if err := st.UpsertReservationUtilisation(ctx, "2026-10", october); err != nil {
		t.Fatalf("october upsert: %v", err)
	}
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", rows); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	got := readReservationUtilisation(t, st)
	if len(got) != 3 {
		t.Fatalf("nodes after first upsert = %d, want 3 (2 for November, 1 for October)", len(got))
	}
	a := got["ord-a|2026-11"]
	if a["order_id"] != "ord-a" || a["billing_period"] != "2026-11" || a["sku"] != "Standard_B2ats_v2" ||
		a["purchase_amount"] != 800.0 || a["used_amount"] != 600.0 || a["waste_amount"] != 200.0 || a["util_pct"] != 75.0 ||
		a["currency"] != "EUR" || a["expiry_date"] != "2027-06-01" || a["provisioning_state"] != "Succeeded" {
		t.Fatalf("ord-a = %v", a)
	}
	if b := got["ord-b|2026-11"]; b["expiry_date"] != nil || b["waste_amount"] != 120.0 || b["provisioning_state"] != "" {
		t.Fatalf("ord-b = %v, want no expiry_date, waste 120, empty state", b)
	}

	// The budget read returns November only, sorted, with the expiry parsed back and
	// ord-b's missing expiry as the zero time.
	read, err := st.ReservationUtilisation(ctx, "2026-11")
	if err != nil {
		t.Fatalf("reading November utilisation: %v", err)
	}
	if len(read) != 2 || read[0].OrderID != "ord-a" || read[1].OrderID != "ord-b" {
		t.Fatalf("read = %+v, want ord-a then ord-b", read)
	}
	if r := read[0]; r.Key != "ord-a|2026-11" || r.BillingPeriod != "2026-11" || r.SKU != "Standard_B2ats_v2" ||
		r.Purchase != 800 || r.Used != 600 || r.Waste != 200 || r.UtilPct != 75 || r.Currency != "EUR" ||
		!r.ExpiryDate.Equal(time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)) || r.ProvisioningState != "Succeeded" {
		t.Fatalf("read ord-a = %+v", r)
	}
	if r := read[1]; !r.ExpiryDate.IsZero() || r.Purchase != 120 {
		t.Fatalf("read ord-b = %+v, want zero expiry, purchase 120", r)
	}
	if none, err := st.ReservationUtilisation(ctx, "2026-09"); err != nil || len(none) != 0 {
		t.Fatalf("read of an unsynced month = %+v, %v; want empty, nil", none, err)
	}

	// Re-run: same keys, ord-a's figures changed and its expiry cleared.
	rows[0].Used, rows[0].Waste, rows[0].UtilPct = 640, 160, 80
	rows[0].ExpiryDate = time.Time{}
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", rows); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	got = readReservationUtilisation(t, st)
	if len(got) != 3 {
		t.Fatalf("nodes after re-run = %d, want 3 (MERGE on key)", len(got))
	}
	if a := got["ord-a|2026-11"]; a["used_amount"] != 640.0 || a["waste_amount"] != 160.0 || a["util_pct"] != 80.0 || a["expiry_date"] != nil {
		t.Fatalf("ord-a after re-run = %v, want used 640 waste 160 util 80, no expiry_date", a)
	}

	// Re-sync with ord-b gone: its November node is swept, October untouched.
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", rows[:1]); err != nil {
		t.Fatalf("upsert without ord-b: %v", err)
	}
	got = readReservationUtilisation(t, st)
	if _, ok := got["ord-b|2026-11"]; ok || len(got) != 2 || got["ord-a|2026-10"] == nil {
		t.Fatalf("after ord-b dropped: keys = %v, want ord-a|2026-11 and ord-a|2026-10", keysOf(got))
	}

	// An empty set sweeps the whole period, still leaving October.
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", nil); err != nil {
		t.Fatalf("empty upsert: %v", err)
	}
	got = readReservationUtilisation(t, st)
	if len(got) != 1 || got["ord-a|2026-10"] == nil {
		t.Fatalf("after empty November: keys = %v, want only ord-a|2026-10", keysOf(got))
	}

	// A row for another period is rejected before anything is written.
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", october); err == nil {
		t.Fatal("upsert of an October row as November: want error, got nil")
	}
	if got = readReservationUtilisation(t, st); len(got) != 1 {
		t.Fatalf("rejected upsert changed the graph: keys = %v", keysOf(got))
	}
}

// TestIntegration_ReservationUtilisationRead writes two months through the writer and
// reads them back through the port, checked against the rows written and a separate
// Cypher count.
func TestIntegration_ReservationUtilisationRead(t *testing.T) {
	st := testStore(t)
	wipeReservationUtilisation(t, st)
	t.Cleanup(func() { wipeReservationUtilisation(t, st) })
	ctx := context.Background()

	got, err := st.AllReservationUtilisation(ctx)
	if err != nil {
		t.Fatalf("read empty: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("empty read = %#v, want an empty non-nil slice", got)
	}

	october := []model.ReservationUtilisation{
		{Key: "ord-a|2026-10", OrderID: "ord-a", BillingPeriod: "2026-10", SKU: "Standard_B2ats_v2",
			Purchase: 800, Used: 800, UtilPct: 100, Currency: "EUR"},
	}
	november := []model.ReservationUtilisation{
		{Key: "ord-a|2026-11", OrderID: "ord-a", BillingPeriod: "2026-11", SKU: "Standard_B2ats_v2",
			Purchase: 800, Used: 600, Waste: 200, UtilPct: 75, Currency: "EUR",
			ExpiryDate: time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC), ProvisioningState: "Succeeded"},
		{Key: "ord-b|2026-11", OrderID: "ord-b", BillingPeriod: "2026-11", SKU: "Standard_D4s_v5",
			Purchase: 120, Waste: 120, Currency: "EUR"},
	}
	if err := st.UpsertReservationUtilisation(ctx, "2026-10", october); err != nil {
		t.Fatalf("october upsert: %v", err)
	}
	if err := st.UpsertReservationUtilisation(ctx, "2026-11", november); err != nil {
		t.Fatalf("november upsert: %v", err)
	}

	got, err = st.AllReservationUtilisation(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored := len(readReservationUtilisation(t, st)); len(got) != stored || stored != 3 {
		t.Fatalf("read %d rows, raw Cypher sees %d, want 3", len(got), stored)
	}
	byKey := make(map[string]model.ReservationUtilisation, len(got))
	for _, r := range got {
		byKey[r.Key] = r
	}
	for _, want := range append(october, november...) {
		// The reader leaves the lifecycle facts out (nothing serves them).
		want.ExpiryDate, want.ProvisioningState = time.Time{}, ""
		if byKey[want.Key] != want {
			t.Fatalf("row %s = %+v, want %+v", want.Key, byKey[want.Key], want)
		}
	}
}

func keysOf(m map[string]map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// readReservationUtilisation returns every :ReservationUtilisation's properties by key.
func readReservationUtilisation(t *testing.T, st *Store) map[string]map[string]any {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(context.Background(), session, "read reservation utilisation")
	result, err := session.Run(context.Background(), `MATCH (u:ReservationUtilisation) RETURN u.key AS key, properties(u) AS props`, nil)
	if err != nil {
		t.Fatalf("reading reservation utilisation: %v", err)
	}
	out := make(map[string]map[string]any)
	for result.Next(context.Background()) {
		rec := result.Record()
		key, _ := rec.Get("key")
		props, _ := rec.Get("props")
		out[key.(string)] = props.(map[string]any)
	}
	if err := result.Err(); err != nil {
		t.Fatalf("iterating reservation utilisation: %v", err)
	}
	return out
}

func wipeReservationUtilisation(t *testing.T, st *Store) {
	t.Helper()
	session := st.driver.NewSession(context.Background(), neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer closeSession(context.Background(), session, "wipe reservation utilisation")
	if _, err := session.Run(context.Background(), `MATCH (u:ReservationUtilisation) DETACH DELETE u`, nil); err != nil {
		t.Fatalf("wiping reservation utilisation: %v", err)
	}
}
