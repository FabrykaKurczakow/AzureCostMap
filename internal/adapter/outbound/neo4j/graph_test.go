package neo4j

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// TestGraph_LabelWhitelistNoInjection: each kind maps to a fixed query whose key is
// the bound $key, and an unknown kind is refused before any session exists (the Store
// has a nil driver, so reaching Cypher would panic).
func TestGraph_LabelWhitelistNoInjection(t *testing.T) {
	t.Parallel()
	kinds := []string{model.GraphKindTenant, model.GraphKindSubscription, model.GraphKindResourceGroup, model.GraphKindResource}
	if len(graphFocusHeads) != len(kinds) || len(graphReachHeads) != 3 {
		t.Fatalf("whitelists hold %d focus / %d reach kinds, want 4 / 3", len(graphFocusHeads), len(graphReachHeads))
	}
	for _, k := range kinds {
		if q := graphFocusHeads[k]; !strings.Contains(q, "$key") || strings.Contains(q, "%") {
			t.Errorf("focus query for %q is not a fixed $key query: %s", k, q)
		}
		if q, ok := graphReachHeads[k]; ok && (!strings.Contains(q, "$key") || strings.Contains(q, "%")) {
			t.Errorf("reach query for %q is not a fixed $key query: %s", k, q)
		}
	}

	st := &Store{logger: zerolog.Nop()}
	ctx := context.Background()
	evil := model.GraphRef{Kind: "AzureResource) DETACH DELETE n //", Key: "x"}
	if _, _, err := st.GraphFocus(ctx, "2026-11", evil); !errors.Is(err, errGraphKind) {
		t.Fatalf("GraphFocus err = %v, want errGraphKind", err)
	}
	if _, _, err := st.GraphContainer(ctx, "2026-11", evil); !errors.Is(err, errGraphKind) {
		t.Fatalf("GraphContainer err = %v, want errGraphKind", err)
	}
	if _, _, err := st.GraphContainer(ctx, "2026-11", model.GraphRef{Kind: model.GraphKindResource}); !errors.Is(err, errGraphKind) {
		t.Fatalf("GraphContainer(resource) err = %v, want errGraphKind (not a container)", err)
	}
}

// TestGraphMeta_Untracked: every resource read's meta carries the untracked class
// from the row's id, type and status.
func TestGraphMeta_Untracked(t *testing.T) {
	t.Parallel()
	st := &Store{logger: zerolog.Nop()}
	const disk = "/subscriptions/s1/resourcegroups/rg/providers/microsoft.compute/disks/d1"
	tests := []struct{ name, id, typ, status, want string }{
		{"live", disk, "microsoft.compute/disks", "live", ""},
		{"archived", disk, "microsoft.compute/disks", "archived", model.UntrackedDeleted},
		{"cost-only", disk, "cost-only", "live", model.UntrackedBillOnly},
		{"savings plan", "/providers/microsoft.billingbenefits/savingsplanorders/x", "cost-only", "live", model.UntrackedPurchase},
		{"synthetic", "synthetic://reservations/s1", "synthetic", "live", ""},
	}
	for _, tt := range tests {
		row := map[string]any{"type": tt.typ, "status": tt.status}
		m := st.graphMeta(func(k string) any { return row[k] }, tt.id)
		if m.Untracked != tt.want || m.Type != tt.typ || m.Status != tt.status {
			t.Errorf("%s: meta = %+v, want untracked %q", tt.name, m, tt.want)
		}
	}
}

// TestEdgeTime_MissingIsZeroNotError: a relation edge without updated_at reads as the
// zero time (the service then gives the root a nil as_of); a datetime is kept in UTC;
// a value of another type is still an error.
func TestEdgeTime_MissingIsZeroNotError(t *testing.T) {
	t.Parallel()
	if got, err := edgeTime(nil, "has_nic", "a", "b"); err != nil || !got.IsZero() {
		t.Errorf("edgeTime(nil) = %v, %v; want the zero time, no error", got, err)
	}
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.FixedZone("CET", 3600))
	if got, err := edgeTime(ts, "has_nic", "a", "b"); err != nil || !got.Equal(ts) || got.Location() != time.UTC {
		t.Errorf("edgeTime(datetime) = %v, %v; want %v in UTC", got, err, ts)
	}
	if _, err := edgeTime("2026-12-01", "has_nic", "a", "b"); err == nil {
		t.Error("edgeTime(string) err = nil, want an error")
	}
}
