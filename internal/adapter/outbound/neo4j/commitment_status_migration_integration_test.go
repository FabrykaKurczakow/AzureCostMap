//go:build integration

package neo4j

import (
	"context"
	"testing"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

// TestIntegration_CommitmentStatusMigration writes one :CostLine of each
// amortized kind with the pre-FOCUS literals, applies the migrations twice and
// checks the FOCUS spelling, idempotence, and that updated_at is untouched.
// testStore's wipe deletes every :CostLine, so the fixture keys never collide
// on a re-run.
func TestIntegration_CommitmentStatusMigration(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	session := st.driver.NewSession(ctx, neo4jdriver.SessionConfig{DatabaseName: st.database})
	defer func() { _ = session.Close(ctx) }()

	fixture, err := session.Run(ctx, `
		UNWIND $rows AS r
		CREATE (:CostLine {key: r.key, charge_type: r.charge_type, commitment_status: r.status,
		                   updated_at: datetime('2026-01-01T00:00:00Z')})`,
		map[string]any{"rows": []map[string]any{
			{"key": "cs-consumer", "charge_type": "Reservation", "status": "utilized"},
			{"key": "cs-unmatched", "charge_type": "Reservation", "status": "unutilized"},
			{"key": "cs-waste", "charge_type": "UnusedReservation", "status": "unutilized"},
		}})
	if err != nil {
		t.Fatalf("writing fixture lines: %v", err)
	}
	// applyMigrations uses its own session, so the write must be finished first.
	if _, err := fixture.Consume(ctx); err != nil {
		t.Fatalf("consuming fixture write: %v", err)
	}

	want := map[string]string{
		"cs-consumer":  "Used",
		"cs-unmatched": "Used",
		"cs-waste":     "Unused",
	}

	for pass := 1; pass <= 2; pass++ {
		if err := applyMigrations(ctx, st.driver, st.database); err != nil {
			t.Fatalf("pass %d: applying migrations: %v", pass, err)
		}
		res, err := session.Run(ctx, `
			MATCH (c:CostLine) WHERE c.key STARTS WITH 'cs-'
			RETURN c.key AS key, c.commitment_status AS status, toString(c.updated_at) AS updated`, nil)
		if err != nil {
			t.Fatalf("pass %d: reading lines: %v", pass, err)
		}
		recs, err := res.Collect(ctx)
		if err != nil {
			t.Fatalf("pass %d: collecting lines: %v", pass, err)
		}
		if len(recs) != len(want) {
			t.Fatalf("pass %d: got %d lines, want %d", pass, len(recs), len(want))
		}
		for _, rec := range recs {
			key, _ := rec.Get("key")
			status, _ := rec.Get("status")
			updated, _ := rec.Get("updated")
			if status != want[key.(string)] {
				t.Errorf("pass %d: %s commitment_status = %v, want %s", pass, key, status, want[key.(string)])
			}
			if updated != "2026-01-01T00:00:00Z" {
				t.Errorf("pass %d: %s updated_at = %v, migration must not touch it", pass, key, updated)
			}
		}
	}
}
