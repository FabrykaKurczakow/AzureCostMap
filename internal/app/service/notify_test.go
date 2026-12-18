package service

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

type fakeSyncer struct {
	res model.SyncResult
	err error
}

func (f fakeSyncer) Sync(_ context.Context) (model.SyncResult, error) { return f.res, f.err }

type fakeRunReader struct {
	changes model.RunChanges
	ok      bool
	err     error
}

func (f fakeRunReader) LatestCoverage(_ context.Context) ([]model.Coverage, error) { return nil, nil }

func (f fakeRunReader) LatestChanges(_ context.Context) (model.RunChanges, bool, error) {
	return f.changes, f.ok, f.err
}

type fakeNotifier struct {
	sent   []model.Notification
	err    error
	panics bool
}

func (f *fakeNotifier) Notify(ctx context.Context, n model.Notification) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("notify called without a deadline")
	}
	f.sent = append(f.sent, n)
	if f.panics {
		panic("https://hooks.example.com/S3CR3T")
	}
	return f.err
}

// TestNotifyingSyncer covers when the webhook is posted and that its failures (error,
// panic) never fail the sync.
func TestNotifyingSyncer(t *testing.T) {
	t.Parallel()
	summary := &model.RunSummary{FirstRun: true, Currency: "EUR", HeadlineTo: 12, OpenCount: 1, NewKeys: []string{"k1"}, ReopenedKeys: []string{"k2"}, NewAmount: 12}
	withSummary := model.SyncResult{Run: model.SyncRun{ID: "run-1"}, Summary: summary}
	newRec := model.RecommendationRecord{Recommendation: model.Recommendation{Key: "k1", Kind: model.KindOrphan,
		TargetResourceID: "/subscriptions/s/providers/Microsoft.Compute/disks/d1", Savings: 12, Currency: "EUR"}}
	reopenedRec := model.RecommendationRecord{Recommendation: model.Recommendation{Key: "k2", Kind: model.KindDiskRetier,
		TargetResourceID: "/subscriptions/s/providers/Microsoft.Compute/disks/d2", Savings: 3, Currency: "EUR"}}
	thisRun := fakeRunReader{ok: true, changes: model.RunChanges{RunID: "run-1", New: []model.RecommendationRecord{newRec},
		Reopened: []model.RecommendationRecord{reopenedRec}}}
	line := "First sync with checks: headline 12.00 EUR, 1 open findings"
	full := []string{line, "New:", "• orphan · d1 · 12.00 EUR", "Reopened:", "• disk-retier · d2 · 3.00 EUR"}
	countsOnly := []string{line, "New:", "+1 more", "Reopened:", "+1 more"}

	tests := []struct {
		name      string
		syncer    fakeSyncer
		runs      fakeRunReader
		notifyErr error
		panics    bool
		wantErr   bool
		wantSent  [][]string // the Lines of each posted notification
		wantLog   string
	}{
		{name: "checks did not run: nothing posted", syncer: fakeSyncer{res: model.SyncResult{Run: model.SyncRun{ID: "run-1"}}}, runs: thisRun},
		{name: "sync failed: nothing posted", syncer: fakeSyncer{err: errors.New("boom")}, runs: thisRun, wantErr: true},
		{name: "summary with items", syncer: fakeSyncer{res: withSummary}, runs: thisRun,
			wantSent: [][]string{full}, wantLog: "webhook notification posted"},
		{name: "post fails: sync still succeeds", syncer: fakeSyncer{res: withSummary}, runs: thisRun, notifyErr: errors.New("webhook at h answered HTTP 500"),
			wantSent: [][]string{full}, wantLog: "webhook notification failed"},
		{name: "post panics: sync still succeeds", syncer: fakeSyncer{res: withSummary}, runs: thisRun, panics: true,
			wantSent: [][]string{full}, wantLog: "webhook notification panicked"},
		{name: "read fails: counts only", syncer: fakeSyncer{res: withSummary}, runs: fakeRunReader{err: errors.New("neo4j down")},
			wantSent: [][]string{countsOnly}, wantLog: "changed findings not read"},
		{name: "no stored summary: counts only", syncer: fakeSyncer{res: withSummary}, runs: fakeRunReader{},
			wantSent: [][]string{countsOnly}, wantLog: "no stored summary found"},
		{name: "newest summary is another run: counts only", syncer: fakeSyncer{res: withSummary},
			runs:     fakeRunReader{ok: true, changes: model.RunChanges{RunID: "run-0", New: []model.RecommendationRecord{newRec}}},
			wantSent: [][]string{countsOnly}, wantLog: "not this run's"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			notifier := &fakeNotifier{err: tt.notifyErr, panics: tt.panics}
			s := NewNotifyingSyncer(tt.syncer, tt.runs, notifier, zerolog.New(&logs))
			res, err := s.Sync(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("Sync error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && res.Run.ID != "run-1" {
				t.Errorf("result run id = %q, want the inner result passed through", res.Run.ID)
			}
			var sent [][]string
			for _, n := range notifier.sent {
				sent = append(sent, n.Lines())
			}
			if !slices.EqualFunc(sent, tt.wantSent, slices.Equal) {
				t.Errorf("posted %q, want %q", sent, tt.wantSent)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("logs %q do not contain %q", logs.String(), tt.wantLog)
			}
			if strings.Contains(logs.String(), "S3CR3T") {
				t.Errorf("logs %q leak the recovered panic value", logs.String())
			}
		})
	}
}
