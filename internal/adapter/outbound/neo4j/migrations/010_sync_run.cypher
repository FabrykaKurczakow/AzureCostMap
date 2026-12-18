// AzureCostMap sync run schema.
//
// :SyncRun {run_id} is one sync: ts, billing_period, checks_ran and coverage_json (the
// per-check coverage records; absent when the checks did not run).

CREATE CONSTRAINT sync_run_id IF NOT EXISTS
  FOR (r:SyncRun) REQUIRE r.run_id IS UNIQUE;
