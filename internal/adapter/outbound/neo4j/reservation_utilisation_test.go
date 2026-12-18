package neo4j

import (
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestUtilisationRow_RejectsMissingIdentity: a null (absent) or empty key, order_id
// or billing_period is an error, not a row collapsed onto "".
func TestUtilisationRow_RejectsMissingIdentity(t *testing.T) {
	t.Parallel()
	full := func() map[string]any {
		return map[string]any{"key": "ord-a|2026-11", "order_id": "ord-a", "billing_period": "2026-11",
			"sku": "Standard_B2ats_v2", "purchase_amount": 800.0, "used_amount": 600.0, "waste_amount": 200.0,
			"util_pct": 75.0, "currency": "EUR"}
	}
	tests := []struct {
		name    string
		edit    func(m map[string]any)
		wantErr bool
	}{
		{name: "complete", edit: func(map[string]any) {}},
		{name: "null key", edit: func(m map[string]any) { delete(m, "key") }, wantErr: true},
		{name: "empty key", edit: func(m map[string]any) { m["key"] = "" }, wantErr: true},
		{name: "null order_id", edit: func(m map[string]any) { m["order_id"] = nil }, wantErr: true},
		{name: "empty order_id", edit: func(m map[string]any) { m["order_id"] = "" }, wantErr: true},
		{name: "null billing_period", edit: func(m map[string]any) { delete(m, "billing_period") }, wantErr: true},
		{name: "empty billing_period", edit: func(m map[string]any) { m["billing_period"] = "" }, wantErr: true},
		{name: "null sku is allowed", edit: func(m map[string]any) { delete(m, "sku") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := full()
			tt.edit(m)
			row, err := utilisationRow(func(k string) any { return m[k] })
			if tt.wantErr {
				if err == nil {
					t.Fatalf("utilisationRow = %+v, nil; want an error", row)
				}
				return
			}
			if err != nil {
				t.Fatalf("utilisationRow: %v", err)
			}
			want := model.ReservationUtilisation{Key: "ord-a|2026-11", OrderID: "ord-a", BillingPeriod: "2026-11",
				SKU: asString(m["sku"]), Purchase: 800, Used: 600, Waste: 200, UtilPct: 75, Currency: "EUR"}
			if row != want {
				t.Fatalf("row = %+v, want %+v", row, want)
			}
		})
	}
}
