package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// getChanges serves GET /api/changes over recs and returns the status and body.
func getChanges(t *testing.T, recs *fakeRecs) (status int, body string) {
	t.Helper()
	h := NewHandler(&fakeTree{}, &fakeTree{}, recs, &fakeGraph{}, &fakeBudget{}, &fakeUtilisation{}, fstest.MapFS{}, zerolog.Nop()).Handler()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/changes", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestChanges_Envelope checks the wire body against hand-written JSON for: no summary
// yet, a first run, and a run with all three change lists.
func TestChanges_Envelope(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	orphan := model.RecommendationRecord{Recommendation: model.Recommendation{Kind: model.KindOrphan, TargetResourceID: "t-new",
		Savings: 10, Currency: "EUR", Status: model.StatusOpen, AsOfRun: "run-2"}}
	reopened := model.RecommendationRecord{Recommendation: model.Recommendation{Kind: model.KindDiskRetier, TargetResourceID: "t-re",
		Savings: 3.5, Currency: "EUR", Status: model.StatusOpen, AsOfRun: "run-2"}}
	resolved := model.RecommendationRecord{Recommendation: model.Recommendation{Kind: model.KindOrphan, TargetResourceID: "t-gone",
		Savings: 7.25, Currency: "EUR", Status: model.StatusStale, AsOfRun: "run-1"}}

	item := func(kind, action, target, amount, run string, stale bool) string {
		s := "false"
		if stale {
			s = "true"
		}
		return `{"kind":"` + kind + `","action":"` + action + `","target_resource_id":"` + target + `","savings_amount":` + amount +
			`,"currency":"EUR","source":"","as_of_run":"` + run + `","lookback":"","age_seconds":0,"stale":` + s + `,"kept_by_tag":false}`
	}

	tests := []struct {
		name string
		recs *fakeRecs
		want string
	}{
		{
			name: "no summary yet",
			recs: &fakeRecs{},
			want: `{"billing_currency":"EUR","run_id":null,"ts":null,"previous_run_id":null,"first_run":true,"headline_from":null,"headline_to":null,` +
				`"open_count":0,"new_amount":0,"reopened_amount":0,"resolved_amount":0,"other_amount":null,` +
				`"new_count":0,"reopened_count":0,"resolved_count":0,"new_foreign_count":0,"reopened_foreign_count":0,"resolved_foreign_count":0,"new_context_count":0,"reopened_context_count":0,"resolved_context_count":0,` +
				`"new":[],"reopened":[],"resolved":[]}`,
		},
		{
			name: "first run",
			recs: &fakeRecs{changesOK: true, changes: model.RunChanges{RunID: "run-1", Timestamp: ts,
				Summary: model.RunSummary{FirstRun: true, HeadlineTo: 10, OpenCount: 1, NewKeys: []string{"k"}, NewAmount: 10},
				New:     []model.RecommendationRecord{orphan}}},
			want: `{"billing_currency":"EUR","run_id":"run-1","ts":"2026-12-17T09:00:00Z","previous_run_id":null,"first_run":true,"headline_from":null,"headline_to":10,` +
				`"open_count":1,"new_amount":10,"reopened_amount":0,"resolved_amount":0,"other_amount":null,` +
				`"new_count":1,"reopened_count":0,"resolved_count":0,"new_foreign_count":0,"reopened_foreign_count":0,"resolved_foreign_count":0,"new_context_count":0,"reopened_context_count":0,"resolved_context_count":0,"new":[` +
				item("orphan", "delete", "t-new", "10", "run-2", false) + `],"reopened":[],"resolved":[]}`,
		},
		{
			// other = (93.5 − 100) − (10 + 3.5 − 7.25) = −12.75.
			name: "all three lists",
			recs: &fakeRecs{changesOK: true, changes: model.RunChanges{RunID: "run-2", Timestamp: ts,
				Summary: model.RunSummary{PreviousRunID: "run-1", HeadlineFrom: 100, HeadlineTo: 93.5, OpenCount: 4,
					NewAmount: 10, ReopenedAmount: 3.5, ResolvedAmount: 7.25},
				New: []model.RecommendationRecord{orphan}, Reopened: []model.RecommendationRecord{reopened},
				Resolved: []model.RecommendationRecord{resolved}}},
			want: `{"billing_currency":"EUR","run_id":"run-2","ts":"2026-12-17T09:00:00Z","previous_run_id":"run-1","first_run":false,"headline_from":100,"headline_to":93.5,` +
				`"open_count":4,"new_amount":10,"reopened_amount":3.5,"resolved_amount":7.25,"other_amount":-12.75,` +
				`"new_count":0,"reopened_count":0,"resolved_count":0,"new_foreign_count":0,"reopened_foreign_count":0,"resolved_foreign_count":0,"new_context_count":0,"reopened_context_count":0,"resolved_context_count":0,` +
				`"new":[` + item("orphan", "delete", "t-new", "10", "run-2", false) + `],` +
				`"reopened":[` + item("disk-retier", "retier", "t-re", "3.5", "run-2", false) + `],` +
				`"resolved":[` + item("orphan", "delete", "t-gone", "7.25", "run-1", true) + `]}`,
		},
		{
			// Counts come from the stored keys and the stored foreign/context counts, not the
			// lists: new has keys {a, b, u, x} with 1 foreign and 1 context → 2 counted while
			// only one node is still listed; resolved {g, h} → 2 while one is listed;
			// reopened {r} is 1 foreign → 0 + 1 with its node gone.
			// other = (90 − 100) − (10 + 0 − 7.25) = −12.75.
			name: "counts from the summary, not the lists",
			recs: &fakeRecs{changesOK: true, changes: model.RunChanges{RunID: "run-3", Timestamp: ts,
				Summary: model.RunSummary{PreviousRunID: "run-2", HeadlineFrom: 100, HeadlineTo: 90, OpenCount: 3,
					NewKeys: []string{"a", "b", "u", "x"}, ReopenedKeys: []string{"r"}, ResolvedKeys: []string{"g", "h"},
					NewAmount: 10, ResolvedAmount: 7.25, NewForeign: 1, ReopenedForeign: 1, NewContext: 1},
				New: []model.RecommendationRecord{orphan}, Resolved: []model.RecommendationRecord{resolved}}},
			want: `{"billing_currency":"EUR","run_id":"run-3","ts":"2026-12-17T09:00:00Z","previous_run_id":"run-2","first_run":false,"headline_from":100,"headline_to":90,` +
				`"open_count":3,"new_amount":10,"reopened_amount":0,"resolved_amount":7.25,"other_amount":-12.75,` +
				`"new_count":2,"reopened_count":0,"resolved_count":2,"new_foreign_count":1,"reopened_foreign_count":1,"resolved_foreign_count":0,"new_context_count":1,"reopened_context_count":0,"resolved_context_count":0,` +
				`"new":[` + item("orphan", "delete", "t-new", "10", "run-2", false) + `],"reopened":[],` +
				`"resolved":[` + item("orphan", "delete", "t-gone", "7.25", "run-1", true) + `]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, body := getChanges(t, tt.recs)
			if code != http.StatusOK {
				t.Fatalf("status = %d, want 200", code)
			}
			if body != tt.want+"\n" {
				t.Errorf("body =\n%s\nwant\n%s", body, tt.want)
			}
		})
	}
}

// TestChanges_ReadErrorIs500: a read failure is a 500 with the client-safe message only.
func TestChanges_ReadErrorIs500(t *testing.T) {
	t.Parallel()
	code, body := getChanges(t, &fakeRecs{changesErr: errors.New("bolt: connection refused")})
	if code != http.StatusInternalServerError || body != `{"error":"reading changes"}`+"\n" {
		t.Fatalf("got %d %q, want 500 reading changes", code, body)
	}
}
