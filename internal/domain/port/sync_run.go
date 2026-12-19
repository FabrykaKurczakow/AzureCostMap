package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// SyncRunRecorder is the outbound port that persists one :SyncRun node per sync and
// the hierarchy signature the graph was built with. The neo4j store implements it;
// tests substitute a fake. Kept apart from GraphStore to keep each port small.
type SyncRunRecorder interface {
	// RecordRun writes the run's :SyncRun {run_id, ts, billing_period, checks_ran,
	// coverage_json} from run (BillingPeriod, ChecksRan) and coverage, plus the change
	// summary when summary is non-nil. A run whose checks did not run (run.ChecksRan
	// false) is written without coverage or summary. Re-recording the same run id
	// overwrites it.
	RecordRun(ctx context.Context, run model.SyncRun, coverage []model.Coverage, summary *model.RunSummary) error
	// HierarchyState returns the recorded hierarchy signature (the :Tenant node's
	// env_tag_key and hierarchy_keys; Found false when no tenant carries one) and
	// whether any :AzureResource exists. The sync's guard reads it before writing.
	// Tenants carrying different signatures fail.
	HierarchyState(ctx context.Context) (model.HierarchyState, error)
	// RecordHierarchy MERGEs the :Tenant {tenant_id} and stores sig on it
	// (hierarchy_keys always as a list, empty for 0 levels).
	RecordHierarchy(ctx context.Context, tenantID string, sig model.HierarchySignature) error
	// PreviousRun returns the newest :SyncRun that carries a summary (the change
	// baseline), or nil when none does.
	PreviousRun(ctx context.Context) (*model.PreviousRun, error)
	// OpenFindings returns every open finding (evaluated-empty markers excluded), the
	// set the run summary's headline is computed over.
	OpenFindings(ctx context.Context) ([]model.Recommendation, error)
}

// SyncRunReader is the outbound port that reads what the API serves from :SyncRun. The
// neo4j store implements it; tests substitute a fake.
type SyncRunReader interface {
	// LatestCoverage returns the coverage records of the newest :SyncRun with
	// checks_ran true, sorted by check; empty (non-nil) when there is no such run.
	LatestCoverage(ctx context.Context) ([]model.Coverage, error)
	// LatestChanges returns the newest :SyncRun that carries a summary, with its new,
	// reopened and resolved findings read back by key; ok is false when no run does.
	LatestChanges(ctx context.Context) (changes model.RunChanges, ok bool, err error)
}
