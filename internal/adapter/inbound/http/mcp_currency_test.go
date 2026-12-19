package http

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMCP_CurrencyShapes: the money tools return the same billing_currency shapes as
// their routes (cost_groups is an object), and with no recorded currency they
// fail with the run-sync message.
func TestMCP_CurrencyShapes(t *testing.T) {
	t.Parallel()
	h, tree, _, _ := mcpFixtureHandler()
	tree.currency = "PLN"
	_, cs := mcpServer(t, h)

	text, isErr := callTool(t, cs, "cost_groups", nil)
	if isErr {
		t.Fatalf("cost_groups tool error %q", text)
	}
	var groups groupsJSON
	if err := json.Unmarshal([]byte(text), &groups); err != nil || groups.BillingCurrency != "PLN" || len(groups.Groups) != 1 {
		t.Fatalf("cost_groups = %s (err %v), want an object with billing_currency PLN and one group", text, err)
	}
	for _, tool := range []string{"cost_tree", "cost_trend", "findings", "budget_suggestion", "changes_since_last_sync"} {
		text, isErr := callTool(t, cs, tool, nil)
		if isErr || !strings.Contains(text, `"billing_currency":"PLN"`) {
			t.Errorf("%s = %.120s (error %v), want billing_currency PLN", tool, text, isErr)
		}
	}
}

func TestMCP_NoCurrencyIsToolError(t *testing.T) {
	t.Parallel()
	h, tree, _, _ := mcpFixtureHandler()
	tree.noCurrency = true
	_, cs := mcpServer(t, h)
	for _, tool := range []string{"cost_groups", "cost_tree", "cost_trend", "findings", "budget_suggestion", "changes_since_last_sync", "graph_neighbourhood"} {
		var args map[string]any
		if tool == "graph_neighbourhood" {
			args = map[string]any{"ref": ""}
		}
		text, isErr := callTool(t, cs, tool, args)
		if !isErr || !strings.Contains(text, "no billing currency recorded: run sync --month YYYY-MM") {
			t.Errorf("%s = %q (error %v), want the run-sync tool error", tool, text, isErr)
		}
	}
}
