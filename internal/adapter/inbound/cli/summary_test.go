package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// stubSyncer returns a canned result.
type stubSyncer struct{ res model.SyncResult }

func (s stubSyncer) Sync(_ context.Context) (model.SyncResult, error) { return s.res, nil }

// TestRunSync_PrintsSummary checks the printed line against hand-written text.
func TestRunSync_PrintsSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		summary *model.RunSummary
		want    string
	}{
		{"checks did not run", nil, ""},
		{
			name:    "first run",
			summary: &model.RunSummary{FirstRun: true, Currency: "EUR", HeadlineTo: 417.75, OpenCount: 12},
			want:    "First sync with checks: headline 417.75 EUR, 12 open findings\n",
		},
		{
			// other = (93.5 − 100) − (10 + 3.5 − 7.25) = −12.75.
			name: "changes",
			summary: &model.RunSummary{PreviousRunID: "r1", Currency: "EUR", HeadlineFrom: 100, HeadlineTo: 93.5,
				NewKeys: []string{"a", "b"}, ReopenedKeys: []string{"c"}, ResolvedKeys: []string{"d"},
				NewAmount: 10, ReopenedAmount: 3.5, ResolvedAmount: 7.25},
			want: "Since last sync: 2 new (10.00 EUR), 1 reopened (3.50 EUR), 1 resolved (7.25 EUR), headline 100.00 EUR → 93.50 EUR (-12.75 EUR from changed amounts and overlaps)\n",
		},
		{
			// One counted and one foreign-currency new finding: the foreign one is counted
			// apart, never in the sum.
			name: "foreign new finding",
			summary: &model.RunSummary{PreviousRunID: "r1", Currency: "EUR", HeadlineFrom: 50, HeadlineTo: 60,
				NewKeys: []string{"e", "u"}, NewForeign: 1, NewAmount: 10},
			want: "Since last sync: 1 new (10.00 EUR) (+1 foreign-currency), 0 reopened (0.00 EUR), 0 resolved (0.00 EUR), headline 50.00 EUR → 60.00 EUR (0.00 EUR from changed amounts and overlaps)\n",
		},
		{
			name:    "unchanged",
			summary: &model.RunSummary{PreviousRunID: "r1", Currency: "EUR", HeadlineFrom: 417.75, HeadlineTo: 417.75},
			want:    "Since last sync: 0 new (0.00 EUR), 0 reopened (0.00 EUR), 0 resolved (0.00 EUR), headline 417.75 EUR → 417.75 EUR (0.00 EUR from changed amounts and overlaps)\n",
		},
		{
			name:    "first run in a 0-digit currency",
			summary: &model.RunSummary{FirstRun: true, Currency: "JPY", HeadlineTo: 3150, OpenCount: 2},
			want:    "First sync with checks: headline 3150 JPY, 2 open findings\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := RunSync(context.Background(), stubSyncer{model.SyncResult{Summary: tt.summary}}, &out); err != nil {
				t.Fatalf("RunSync: %v", err)
			}
			if out.String() != tt.want {
				t.Errorf("printed %q, want %q", out.String(), tt.want)
			}
		})
	}
}
