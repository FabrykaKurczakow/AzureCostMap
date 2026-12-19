package model

import "time"

// SyncRun identifies a single inventory sync: a random run id and the UTC
// timestamp stamped on every node it touches. Reconciliation archives nodes
// whose last_seen_run differs from this run's ID. TenantID is the lowercased
// tenant GUID — cost ingest needs it to link the tenant-level m365 synthetic
// under its :Tenant root.
//
// BillingPeriod and ChecksRan are filled at the end of a sync and persisted on the
// :SyncRun node: the month the recommendation checks priced against ("" for a sync
// without --month), and whether the checks ran. The hierarchy the sync classified
// with is recorded on the :Tenant node (HierarchySignature), not on the run.
type SyncRun struct {
	ID            string
	Timestamp     time.Time
	TenantID      string
	BillingPeriod string
	ChecksRan     bool
}

// Census is the post-sync node-count snapshot used to confirm the graph matches
// the expected estate. Live* counts exclude archived nodes; Orphans counts
// resources with no CONTAINS parent (an RG-less resource attached to its
// subscription is NOT an orphan).
type Census struct {
	Tenants            int
	Subscriptions      int
	ResourceGroups     int
	Resources          int
	LiveResourceGroups int
	LiveResources      int
	Orphans            int
}

// ArchiveResult reports how many nodes the reconcile pass archived.
type ArchiveResult struct {
	Resources      int
	ResourceGroups int
}

// SyncResult is the outcome of a completed sync: the run identity, what was
// upserted, what was archived, and the resulting census. It is the application
// layer's structured return value (logged by the caller). Summary is the change summary
// recorded on the run's :SyncRun; nil when the checks did not run.
type SyncResult struct {
	Run            SyncRun
	Subscriptions  int
	ResourceGroups int
	Resources      int
	Archived       ArchiveResult
	Census         Census
	Summary        *RunSummary
}
