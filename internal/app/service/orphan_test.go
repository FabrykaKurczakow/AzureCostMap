package service

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

func orphanRun() model.SyncRun {
	return model.SyncRun{ID: "run-x", Timestamp: time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC)}
}

func TestDetectOrphans_AttachedDiskIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/attached",
		Name:                    "attached",
		ManagedBy:               "/subscriptions/s1/.../virtualmachines/vm1",
		DiskState:               "Attached",
		LastOwnershipUpdateTime: run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (attached disk)", len(recs))
	}
}

func TestDetectOrphans_ActiveSASIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/exporting",
		Name:                    "exporting",
		ManagedBy:               "",
		DiskState:               "ActiveSAS",
		LastOwnershipUpdateTime: run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (active-SAS disk)", len(recs))
	}
}

func TestDetectOrphans_ASRDiskIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/seed",
		Name:                    "vm1-asrseeddisk",
		ManagedBy:               "",
		DiskState:               "Unattached",
		LastOwnershipUpdateTime: run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (ASR disk)", len(recs))
	}
}

func TestDetectOrphans_UnderThresholdIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/young",
		Name:                    "young",
		ManagedBy:               "",
		DiskState:               "Unattached",
		LastOwnershipUpdateTime: run.Timestamp.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (under threshold)", len(recs))
	}
}

func TestDetectOrphans_QualifyingDiskSumsCost(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/orphan",
		Name:                    "orphan-data",
		ManagedBy:               "",
		DiskState:               "Unattached",
		LastOwnershipUpdateTime: run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
		CostAmounts:             []float64{10, 20, 30},
		CostCurrencies:          []string{"EUR", "EUR", "EUR"},
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1", len(recs))
	}
	rec := recs[0]
	if math.Abs(rec.Savings-60.0) >= 1e-9 {
		t.Errorf("Savings = %v, want 60.0", rec.Savings)
	}
	if rec.Currency != "EUR" {
		t.Errorf("Currency = %q, want EUR", rec.Currency)
	}
	if rec.Kind != model.KindOrphan {
		t.Errorf("Kind = %q, want %q", rec.Kind, model.KindOrphan)
	}
	if rec.Source != model.SourceGraph {
		t.Errorf("Source = %q, want %q", rec.Source, model.SourceGraph)
	}
	if rec.AsOfRun != run.ID {
		t.Errorf("AsOfRun = %q, want %q", rec.AsOfRun, run.ID)
	}
	if rec.Status != "" {
		t.Errorf("Status = %q, want empty (service must not set it)", rec.Status)
	}
	if st.recsUpsertCalled {
		t.Error("DetectOrphans must not call UpsertRecommendations")
	}
}

func TestDetectOrphans_CurrencyMismatchFailsLoud(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{orphanCandidates: []model.OrphanDiskCandidate{{
		ResourceID:              "/subscriptions/s1/.../disks/mixed",
		Name:                    "mixed",
		ManagedBy:               "",
		DiskState:               "Unattached",
		LastOwnershipUpdateTime: run.Timestamp.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
		CostAmounts:             []float64{10, 20},
		CostCurrencies:          []string{"EUR", "USD"},
	}}}
	svc := NewOrphanService(st, OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	_, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err == nil {
		t.Fatal("expected a currency-mismatch error, got nil")
	}
	if !errors.Is(err, model.ErrCurrencyMismatch) {
		t.Fatalf("error = %v, want errors.Is ErrCurrencyMismatch", err)
	}
}

// taxonomyConfig is the orphan config used by the new-type tests: the disk and
// snapshot thresholds at their documented defaults.
func taxonomyConfig() OrphanConfig {
	return OrphanConfig{MinUnattachedDays: 7, MinSnapshotDays: 30}
}

// assertOrphanRec asserts the shared identity fields every orphan finding carries:
// the deterministic key, the orphan kind, the graph source, the run stamp, and an
// EMPTY status (the writer, not the detector, owns the lifecycle).
func assertOrphanRec(t *testing.T, rec model.Recommendation, run model.SyncRun, id string) {
	t.Helper()
	if rec.Key != model.RecommendationKey(model.KindOrphan, id) {
		t.Errorf("Key = %q, want %q", rec.Key, model.RecommendationKey(model.KindOrphan, id))
	}
	if rec.Kind != model.KindOrphan {
		t.Errorf("Kind = %q, want %q", rec.Kind, model.KindOrphan)
	}
	if rec.Source != model.SourceGraph {
		t.Errorf("Source = %q, want %q", rec.Source, model.SourceGraph)
	}
	if rec.AsOfRun != run.ID {
		t.Errorf("AsOfRun = %q, want %q", rec.AsOfRun, run.ID)
	}
	if rec.Status != "" {
		t.Errorf("Status = %q, want empty (service must not set it)", rec.Status)
	}
}

func TestDetectOrphans_UnassociatedPublicIPDetected(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	const id = "/subscriptions/s1/.../publicipaddresses/orphan-ip"
	st := &fakeStore{publicIPCandidates: []model.PublicIPCandidate{{
		ResourceID:   id,
		Name:         "orphan-ip",
		Unassociated: true,
		SKUName:      "Standard",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1 (unassociated public ip)", len(recs))
	}
	assertOrphanRec(t, recs[0], run, id)
}

func TestDetectOrphans_AssociatedPublicIPIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{publicIPCandidates: []model.PublicIPCandidate{{
		ResourceID:   "/subscriptions/s1/.../publicipaddresses/in-use",
		Name:         "in-use",
		Unassociated: false,
		SKUName:      "Standard",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (associated public ip)", len(recs))
	}
}

func TestDetectOrphans_PublicIPSumsCostOnce(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{publicIPCandidates: []model.PublicIPCandidate{{
		ResourceID:     "/subscriptions/s1/.../publicipaddresses/orphan-ip",
		Name:           "orphan-ip",
		Unassociated:   true,
		SKUName:        "Standard",
		CostAmounts:    []float64{10, 20, 30},
		CostCurrencies: []string{"EUR", "EUR", "EUR"},
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1", len(recs))
	}
	if math.Abs(recs[0].Savings-60.0) >= 1e-9 {
		t.Errorf("Savings = %v, want 60.0 (three lines summed once)", recs[0].Savings)
	}
}

func TestDetectOrphans_EmptyLoadBalancerDetected(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	const id = "/subscriptions/s1/.../loadbalancers/empty-lb"
	st := &fakeStore{loadBalancerCandidates: []model.LoadBalancerCandidate{{
		ResourceID: id,
		Name:       "empty-lb",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1 (empty load balancer)", len(recs))
	}
	assertOrphanRec(t, recs[0], run, id)
}

func TestDetectOrphans_NonEmptyLoadBalancerIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{loadBalancerCandidates: []model.LoadBalancerCandidate{{
		ResourceID:       "/subscriptions/s1/.../loadbalancers/in-use-lb",
		Name:             "in-use-lb",
		BackendPoolCount: 1,
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (non-empty load balancer)", len(recs))
	}
}

func TestDetectOrphans_LoadBalancerSumsCostOnce(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{loadBalancerCandidates: []model.LoadBalancerCandidate{{
		ResourceID:     "/subscriptions/s1/.../loadbalancers/empty-lb",
		Name:           "empty-lb",
		CostAmounts:    []float64{10, 20, 30},
		CostCurrencies: []string{"EUR", "EUR", "EUR"},
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1", len(recs))
	}
	if math.Abs(recs[0].Savings-60.0) >= 1e-9 {
		t.Errorf("Savings = %v, want 60.0 (three lines summed once)", recs[0].Savings)
	}
}

func TestDetectOrphans_PremiumSnapshotDetected(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	const id = "/subscriptions/s1/.../snapshots/premium-snap"
	st := &fakeStore{snapshotCandidates: []model.SnapshotCandidate{{
		ResourceID:  id,
		Name:        "premium-snap",
		TimeCreated: run.Timestamp.Add(-1 * 24 * time.Hour).Format(time.RFC3339), // fresh
		SKUTier:     "Premium",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1 (premium snapshot regardless of age)", len(recs))
	}
	assertOrphanRec(t, recs[0], run, id)
}

func TestDetectOrphans_StaleStandardSnapshotDetected(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	const id = "/subscriptions/s1/.../snapshots/stale-snap"
	st := &fakeStore{snapshotCandidates: []model.SnapshotCandidate{{
		ResourceID:  id,
		Name:        "stale-snap",
		TimeCreated: run.Timestamp.Add(-45 * 24 * time.Hour).Format(time.RFC3339), // past 30d
		SKUTier:     "Standard",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1 (stale standard snapshot)", len(recs))
	}
	assertOrphanRec(t, recs[0], run, id)
}

func TestDetectOrphans_FreshStandardSnapshotIgnored(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{snapshotCandidates: []model.SnapshotCandidate{{
		ResourceID:  "/subscriptions/s1/.../snapshots/fresh-snap",
		Name:        "fresh-snap",
		TimeCreated: run.Timestamp.Add(-5 * 24 * time.Hour).Format(time.RFC3339), // under 30d
		SKUTier:     "Standard",
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (fresh standard snapshot)", len(recs))
	}
}

func TestDetectOrphans_SnapshotSumsCostOnce(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	st := &fakeStore{snapshotCandidates: []model.SnapshotCandidate{{
		ResourceID:     "/subscriptions/s1/.../snapshots/stale-snap",
		Name:           "stale-snap",
		TimeCreated:    run.Timestamp.Add(-45 * 24 * time.Hour).Format(time.RFC3339),
		SKUTier:        "Standard",
		CostAmounts:    []float64{10, 20, 30},
		CostCurrencies: []string{"EUR", "EUR", "EUR"},
	}}}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recommendations, want 1", len(recs))
	}
	if math.Abs(recs[0].Savings-60.0) >= 1e-9 {
		t.Errorf("Savings = %v, want 60.0 (three lines summed once)", recs[0].Savings)
	}
}

// TestDetectOrphans_NewTypeCurrencyMismatchFailsLoud covers all three new orphan
// types: a candidate whose parallel cost lines span two distinct non-empty
// currencies must FAIL LOUD with the wrapped ErrCurrencyMismatch,
// never silently pick one currency.
func TestDetectOrphans_NewTypeCurrencyMismatchFailsLoud(t *testing.T) {
	t.Parallel()

	run := orphanRun()
	tests := []struct {
		name  string
		store *fakeStore
	}{
		{
			name: "public ip",
			store: &fakeStore{publicIPCandidates: []model.PublicIPCandidate{{
				ResourceID:     "/subscriptions/s1/.../publicipaddresses/mixed",
				Name:           "mixed",
				Unassociated:   true,
				CostAmounts:    []float64{10, 20},
				CostCurrencies: []string{"EUR", "USD"},
			}}},
		},
		{
			name: "load balancer",
			store: &fakeStore{loadBalancerCandidates: []model.LoadBalancerCandidate{{
				ResourceID:     "/subscriptions/s1/.../loadbalancers/mixed",
				Name:           "mixed",
				CostAmounts:    []float64{10, 20},
				CostCurrencies: []string{"EUR", "USD"},
			}}},
		},
		{
			name: "snapshot",
			store: &fakeStore{snapshotCandidates: []model.SnapshotCandidate{{
				ResourceID:     "/subscriptions/s1/.../snapshots/mixed",
				Name:           "mixed",
				TimeCreated:    run.Timestamp.Add(-45 * 24 * time.Hour).Format(time.RFC3339),
				SKUTier:        "Standard",
				CostAmounts:    []float64{10, 20},
				CostCurrencies: []string{"EUR", "USD"},
			}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			svc := NewOrphanService(tt.store, taxonomyConfig(), zerolog.Nop())
			_, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
			if err == nil {
				t.Fatal("expected a currency-mismatch error, got nil")
			}
			if !errors.Is(err, model.ErrCurrencyMismatch) {
				t.Fatalf("error = %v, want errors.Is ErrCurrencyMismatch", err)
			}
		})
	}
}

// TestDetectOrphans_NICNeverEmitted proves a network interface never leaks into the
// orphan findings. Two complementary checks:
//
//  1. The type predicates reject the NIC type literal directly — if a future change
//     ever made one of them match a NIC, this fails immediately.
//  2. End to end: candidates of all three new types whose ResourceID is a NIC id but
//     whose qualifying signal is FALSE (associated IP, non-empty LB, fresh standard
//     snapshot) produce zero recommendations.
func TestDetectOrphans_NICNeverEmitted(t *testing.T) {
	t.Parallel()

	const nicType = "microsoft.network/networkinterfaces"
	if model.IsPublicIPAddress(nicType) || model.IsLoadBalancer(nicType) || model.IsSnapshot(nicType) {
		t.Fatalf("a NIC type %q must not match any orphan-type predicate", nicType)
	}

	run := orphanRun()
	const nicID = "/subscriptions/s1/.../networkinterfaces/nic1"
	st := &fakeStore{
		publicIPCandidates: []model.PublicIPCandidate{{
			ResourceID:   nicID,
			Name:         "nic1",
			Unassociated: false,
		}},
		loadBalancerCandidates: []model.LoadBalancerCandidate{{
			ResourceID:       nicID,
			Name:             "nic1",
			BackendPoolCount: 1,
		}},
		snapshotCandidates: []model.SnapshotCandidate{{
			ResourceID:  nicID,
			Name:        "nic1",
			TimeCreated: run.Timestamp.Add(-1 * 24 * time.Hour).Format(time.RFC3339),
			SKUTier:     "Standard",
		}},
	}
	svc := NewOrphanService(st, taxonomyConfig(), zerolog.Nop())

	recs, _, err := svc.DetectOrphans(context.Background(), run, "2026-05")
	if err != nil {
		t.Fatalf("DetectOrphans: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d recommendations, want 0 (no NIC must ever be emitted)", len(recs))
	}
}
