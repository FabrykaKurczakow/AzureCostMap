package neo4j

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

func TestTree_SKUFallsBackToSKUJSONName(t *testing.T) {
	tests := []struct {
		name, armSKU, skuJSON, want string
	}{
		{"arm sku wins", "Standard_D4s_v5", `{"name":"Premium_LRS","tier":"Premium"}`, "Standard_D4s_v5"},
		{"falls back to sku json name", "", `{"name":"Premium_LRS","tier":"Premium"}`, "Premium_LRS"},
		{"json without name", "", `{"tier":"Basic"}`, ""},
		{"both empty", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveSKU(zerolog.Nop(), "/r/x", tt.armSKU, tt.skuJSON); got != tt.want {
				t.Fatalf("resolveSKU(%q, %q) = %q, want %q", tt.armSKU, tt.skuJSON, got, tt.want)
			}
		})
	}
}

func TestTree_SKUBadJSONIsEmptyNotError(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&buf).Level(zerolog.DebugLevel)

	if got := resolveSKU(logger, "/r/bad", "", `{"name":`); got != "" {
		t.Fatalf("bad json sku = %q, want empty", got)
	}
	out := buf.String()
	if !strings.Contains(out, `"level":"debug"`) || !strings.Contains(out, "/r/bad") {
		t.Fatalf("bad json must be logged at debug with the resource id, got %q", out)
	}
}

// TestRollupLines decodes the collected lines in the shape the driver returns them
// ([]any of map[string]any, lists as []any): meters zipped, absent lists → nil Meters,
// unequal lists → error.
func TestRollupLines(t *testing.T) {
	got, err := rollupLines([]any{
		map[string]any{"metric": "actual", "sku": "", "amount": 3.5,
			"names": []any{"Rule", ""}, "subs": []any{"Standard", "Standard"}, "amounts": []any{2.5, int64(1)}},
		map[string]any{"metric": "amortized", "sku": "Standard_D4s_v5", "amount": 4.0, "names": nil, "subs": nil, "amounts": nil},
	})
	if err != nil {
		t.Fatalf("rollupLines: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("lines = %+v", got)
	}
	a := got[0]
	if a.Metric != "actual" || a.Amount != 3.5 || len(a.Meters) != 2 ||
		a.Meters[0] != (model.MeterAmount{SubCategory: "Standard", Name: "Rule", Amount: 2.5}) ||
		a.Meters[1] != (model.MeterAmount{SubCategory: "Standard", Name: "", Amount: 1}) {
		t.Errorf("actual line = %+v", a)
	}
	if b := got[1]; b.Metric != "amortized" || b.SKU != "Standard_D4s_v5" || b.Meters != nil {
		t.Errorf("amortized line = %+v", b)
	}

	_, err = rollupLines([]any{map[string]any{"metric": "actual", "names": []any{"a", "b"}, "subs": []any{"s"}, "amounts": []any{1.0, 2.0}}})
	if err == nil || !strings.Contains(err.Error(), "differ in length") {
		t.Fatalf("error = %v, want unequal-length failure", err)
	}
}

// TestCostLineBatch_MeterLists checks the write params: parallel lists for a line with
// meters, null (absent property) for a line without.
func TestCostLineBatch_MeterLists(t *testing.T) {
	batch := costLineBatch([]model.CostLineNode{
		{Key: "a", Metric: model.MetricActual, Amount: 3,
			Meters: []model.MeterAmount{{SubCategory: "S", Name: "Rule", Amount: 2}, {SubCategory: "S", Name: "", Amount: 1}}},
		{Key: "b", Metric: model.MetricAmortized, Amount: 4},
	})
	if !reflect.DeepEqual(batch[0]["meter_names"], []string{"Rule", ""}) ||
		!reflect.DeepEqual(batch[0]["meter_sub_categories"], []string{"S", "S"}) ||
		!reflect.DeepEqual(batch[0]["meter_amounts"], []float64{2, 1}) {
		t.Errorf("actual line params = %v", batch[0])
	}
	for _, k := range []string{"meter_names", "meter_sub_categories", "meter_amounts"} {
		if batch[1][k] != nil {
			t.Errorf("amortized %s = %v, want nil", k, batch[1][k])
		}
	}
}
