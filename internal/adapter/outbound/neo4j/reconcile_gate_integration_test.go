//go:build integration

package neo4j

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

/*
Frozen golden estate (sub s1 / rg1, sub s2 / rg2):

  Sub s1 / rg1:
    orphan-a:         Unattached, ManagedBy blank, old ts.
                      TWO CostLines (distinct categories): compute 110.00 + storage 45.00 = 155.00
    orphan-b:         Unattached, old ts.
                      ONE CostLine: network 68.40
    attached:         ManagedBy = a VM id, DiskState "Attached", old ts.
                      ONE CostLine 999.00 -> EXCLUDED (attached)
    ms-asr-replica-x: prefix "ms-asr-" so IsASRDisk excludes it; Unattached, old ts.
                      ONE CostLine 888.00 -> EXCLUDED

  Sub s2 / rg2:
    orphan-c:         Unattached, old ts.
                      ONE CostLine: compute 194.35
    activesas-disk:   DiskState "ActiveSAS", ManagedBy blank, old ts.
                      ONE CostLine 777.00 -> EXCLUDED by IsExcludedDiskState

  frozen projectedMonthlySavings = 155.00 + 68.40 + 194.35 = 417.75 EUR
  expected emitted orphan count  = 3 (orphan-a, orphan-b, orphan-c)
*/

const (
	frozenSavings   = 417.75
	wantOrphanCount = 3
)

// TestIntegration_OrphanReconcileGate is the frozen golden-estate reconciliation
// gate: it seeds a fixed estate of orphan and excluded disks across two
// subscriptions and asserts the orphan service emits exactly the expected findings,
// totals to the frozen EUR savings, and carries no kind violations.
func TestIntegration_OrphanReconcileGate(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	ts := time.Now().UTC()
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// Seed s1/rg1 hierarchy (tenant + s1 + rg1, no resources yet).
	seedRun(t, st, "run-1", ts, nil)

	// Seed s2/rg2 directly.
	if err := st.UpsertSubscriptions(ctx, "tenant", []model.SubscriptionNode{
		{SubscriptionID: "s2", Name: "Sub2", State: "Enabled", IDRaw: "/subscriptions/s2"},
	}); err != nil {
		t.Fatalf("upsert s2: %v", err)
	}
	if err := st.UpsertResourceGroups(ctx, []model.ResourceGroupNode{
		{ID: "/subscriptions/s2/resourcegroups/rg2", Name: "rg2", IDRaw: "/subscriptions/s2/resourceGroups/rg2",
			SubscriptionID: "s2", ResourceGroup: "rg2", Location: "we"},
	}, run); err != nil {
		t.Fatalf("upsert rg2: %v", err)
	}

	diskID := func(sub, rg, name string) string {
		return "/subscriptions/" + sub + "/resourcegroups/" + rg + "/providers/microsoft.compute/disks/" + name
	}

	// OLD timestamp for every disk, clearing the 7-day unattached threshold.
	oldTS := ts.Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	vmID := "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"

	disks := []model.ResourceNode{
		{
			ResourceID: diskID("s1", "rg1", "orphan-a"), IDRaw: diskID("s1", "rg1", "orphan-a"),
			Name: "orphan-a", Type: "microsoft.compute/disks",
			DiskState: "Unattached", SubscriptionID: "s1", ResourceGroup: "rg1",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
		{
			ResourceID: diskID("s1", "rg1", "orphan-b"), IDRaw: diskID("s1", "rg1", "orphan-b"),
			Name: "orphan-b", Type: "microsoft.compute/disks",
			DiskState: "Unattached", SubscriptionID: "s1", ResourceGroup: "rg1",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
		{
			ResourceID: diskID("s1", "rg1", "attached"), IDRaw: diskID("s1", "rg1", "attached"),
			Name: "attached", Type: "microsoft.compute/disks",
			ManagedBy: vmID, DiskState: "Attached", SubscriptionID: "s1", ResourceGroup: "rg1",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
		{
			ResourceID: diskID("s1", "rg1", "ms-asr-replica-x"), IDRaw: diskID("s1", "rg1", "ms-asr-replica-x"),
			Name: "ms-asr-replica-x", Type: "microsoft.compute/disks",
			DiskState: "Unattached", SubscriptionID: "s1", ResourceGroup: "rg1",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
		{
			ResourceID: diskID("s2", "rg2", "orphan-c"), IDRaw: diskID("s2", "rg2", "orphan-c"),
			Name: "orphan-c", Type: "microsoft.compute/disks",
			DiskState: "Unattached", SubscriptionID: "s2", ResourceGroup: "rg2",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
		{
			ResourceID: diskID("s2", "rg2", "activesas-disk"), IDRaw: diskID("s2", "rg2", "activesas-disk"),
			Name: "activesas-disk", Type: "microsoft.compute/disks",
			DiskState: "ActiveSAS", SubscriptionID: "s2", ResourceGroup: "rg2",
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
		},
	}
	if err := st.UpsertResources(ctx, disks, run); err != nil {
		t.Fatalf("upsert disks: %v", err)
	}

	costLine := func(id, category string, amount float64) model.CostLineNode {
		return model.CostLineNode{
			Key:           model.CostLineKey(id, "2026-05", "Usage", category, model.MetricActual, model.PricingUnknown),
			ResourceID:    id,
			BillingPeriod: "2026-05",
			ChargeType:    "Usage",
			Metric:        model.MetricActual,
			Category:      category,
			Amount:        amount,
			Currency:      "EUR",
		}
	}

	lines := []model.CostLineNode{
		costLine(diskID("s1", "rg1", "orphan-a"), model.CategoryCompute, 110.00),
		costLine(diskID("s1", "rg1", "orphan-a"), model.CategoryStorage, 45.00),
		costLine(diskID("s1", "rg1", "orphan-b"), model.CategoryNetwork, 68.40),
		costLine(diskID("s1", "rg1", "attached"), model.CategoryCompute, 999.00),
		costLine(diskID("s1", "rg1", "ms-asr-replica-x"), model.CategoryCompute, 888.00),
		costLine(diskID("s2", "rg2", "orphan-c"), model.CategoryCompute, 194.35),
		costLine(diskID("s2", "rg2", "activesas-disk"), model.CategoryCompute, 777.00),
	}
	if err := st.ReplaceCostLines(ctx, "2026-05", nil, lines, run); err != nil {
		t.Fatalf("replace cost lines: %v", err)
	}

	svc := service.NewOrphanService(st, service.OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())

	recs, _, err := svc.DetectOrphans(ctx, run, "2026-05")
	if err != nil {
		t.Fatalf("detect orphans: %v", err)
	}

	if len(recs) != wantOrphanCount {
		ids := make([]string, 0, len(recs))
		for _, r := range recs {
			ids = append(ids, r.TargetResourceID)
		}
		t.Fatalf("orphan count = %d, want %d; returned targets = %v", len(recs), wantOrphanCount, ids)
	}

	total, err := model.TotalSavings(recs, "EUR")
	if err != nil {
		t.Fatalf("total savings: %v", err)
	}
	if math.Abs(total-frozenSavings) > 1e-6 {
		t.Fatalf("total savings = %v, want %v", total, frozenSavings)
	}

	if viol := model.KindViolations(recs); len(viol) != 0 {
		t.Fatalf("kind violations = %v, want none", viol)
	}
}

/*
Frozen full-subsystem golden estate (live-Neo4j companion to the CI-defended
gate). Each kind below is seeded through its REAL service except the
reservation kind (see note); the union is then run through the production
reconciliation pipeline, model.Headline (kept set-aside → ResolveMutualExclusion →
ClassifyFinding → TotalSavings; nothing here is kept).

  Sub s1 / rg1:
    overlap-disk:     REAL OVERLAP. ONE disk seeded so BOTH real store reads
                      surface it and BOTH real services flag it:
                        - orphan service: disk NODE carries DiskState "Unattached",
                          ManagedBy blank, old LastOwnershipUpdateTime → orphan
                          predicate passes; EUR cost line 417.75 → orphan saving.
                        - rightsize service: same disk has a :DiskMetric (IOPS P99
                          0) + an ATTACHES_DISK edge (caching None, LUN 0) + P30
                          Premium_LRS specs → DiskRightsizeCandidates returns it and
                          RetierRecommendations emits disk-retier.
                      OrphanDiskCandidates returns ALL disks (no attachment filter);
                      DiskRightsizeCandidates requires a VM ATTACHES_DISK edge (LUN/caching)
                      and reads the :HAS_METRIC metric optionally (none = skipped). The
                      orphan predicate keys on the disk NODE's disk_state/managed_by,
                      which are independent of the ATTACHES_DISK edge — so one disk can
                      co-surface in both reads. Resolver: orphan (rank 0) WINS, the
                      disk-retier finding is the DROPPED loser.
                      Orphan sub-total: 417.75 EUR (frozen).
                      Rightsize sub-total: runtime-computed by RetierRecommendations
                      (USD-ratio × real-EUR); asserted present + > 0, then dropped.

    reservation kind: HAND-AUTHORED (KindReservationWaste, EUR, 33.25, on a distinct
                      reservationRecommendations target). The reservation services
                      (UnderReservedService.Detect / ReservationWaste) consume Azure
                      reservation-API rows (model.ReservationRecommendationRow), NOT a
                      graph read — there is no store-backed seed recipe in this
                      integration harness (no Azure reservations API client is wired
                      here), so the reservation kind is injected
                      as a frozen hand-authored rec to complete the multi-kind estate.
                      Reservation sub-total: 33.25 EUR (frozen).

  Post-resolution EUR total = orphan 417.75 + reservation 33.25 + (runtime rightsize
  survivor? NO — the rightsize finding lands on the SAME overlap target as the orphan
  and is dropped). The overlap disk contributes ONLY its orphan saving (417.75). So:
    frozen EUR total = 417.75 (orphan) + 33.25 (reservation) = 451.00.
  The runtime disk-retier figure is asserted > 0 BEFORE resolution (proving the
  rightsize service really fired on the overlap disk) and then asserted ABSENT from the
  survivors (proving the orphan won the collapse).
*/

const (
	frozenFullOrphan      = 417.75 // overlap disk's single EUR cost line.
	frozenFullReservation = 33.25  // hand-authored reservation-waste saving.
	frozenFullTotal       = 451.00 // orphan 417.75 + reservation 33.25; rightsize dropped.
)

// fakeDiskPricing is a local port.DiskPricingSource for the integration gate. The
// production unit-test fake lives unexported in package service and cannot be
// imported here, so this returns the SAME westeurope sheets the rightsize unit tests
// use, anchoring the runtime savings to real prices.
type fakeDiskPricing struct{}

func (fakeDiskPricing) FetchPremiumV1PriceSheet(_ context.Context, _ string) (model.PremiumV1PriceSheet, error) {
	return model.PremiumV1PriceSheet{
		Region:     "westeurope",
		MonthlyUSD: map[string]float64{"P30 LRS": 148.68, "P20 LRS": 80.54},
	}, nil
}

func (fakeDiskPricing) FetchStandardDiskPriceSheet(_ context.Context, _ string) (model.StandardDiskPriceSheet, error) {
	// The overlap disk has no hourly I/O series, so its Standard candidates are skipped;
	// the sheet only has to be fetchable (westeurope prices).
	return model.StandardDiskPriceSheet{
		Region:          "westeurope",
		MonthlyUSD:      map[string]float64{"E30 LRS": 76.8, "S30 LRS": 40.96},
		SSDOpsUSDPer10K: 0.002,
		HDDOpsUSDPer10K: 0.0005,
	}, nil
}

func (fakeDiskPricing) FetchPremiumV2Rates(_ context.Context, _ string) (model.PremiumV2Rates, error) {
	return model.PremiumV2Rates{
		Region:                   "westeurope",
		CapacityUSDPerGiBHour:    0.00013,
		IOPSUSDPerHour:           0.000008,
		ThroughputUSDPerMBpsHour: 0.000065,
		FreeIOPS:                 model.PremiumV2BaselineIOPS,
		FreeMBps:                 model.PremiumV2BaselineMBps,
	}, nil
}

var _ port.DiskPricingSource = fakeDiskPricing{}

// TestIntegration_FullSubsystemReconcileGate seeds ONE disk that BOTH the real orphan
// service and the real rightsize service flag (the mandatory cross-kind overlap), plus
// a hand-authored reservation-waste rec, then runs the production reconciliation
// pipeline over the union and asserts the overlap collapses to the orphan, the EUR
// total is the frozen sub-totals, the rightsize finding really fired but was dropped,
// and there are no kind violations.
func TestIntegration_FullSubsystemReconcileGate(t *testing.T) {
	// NOT run by ci.yml (no -tags=integration); the CI-defended full-subsystem
	// invariant lives in internal/domain/model/reconcile_gate_test.go.
	st := testStore(t)
	wipeDiskMetrics(t, st)
	wipeRecommendations(t, st)
	ctx := context.Background()
	ts := time.Now().UTC()
	run := model.SyncRun{ID: "run-1", Timestamp: ts, TenantID: "tenant"}

	// Seed the tenant/sub/rg hierarchy (no resources yet).
	seedRun(t, st, "run-1", ts, nil)

	const (
		vmID         = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/virtualmachines/vm1"
		overlapDisk  = "/subscriptions/s1/resourcegroups/rg1/providers/microsoft.compute/disks/overlap-disk"
		billingMonth = "2026-05"
	)
	oldTS := ts.Add(-60 * 24 * time.Hour).Format(time.RFC3339)

	// ONE disk that satisfies BOTH detectors:
	//   - orphan: DiskState "Unattached" + blank ManagedBy + old ts.
	//   - rightsize: P30 Premium_LRS specs + region (the :DiskMetric and ATTACHES_DISK
	//     edge that complete the rightsize join are seeded below).
	if err := st.UpsertResources(ctx, []model.ResourceNode{
		{ResourceID: vmID, IDRaw: vmID, Name: "vm1", Type: "microsoft.compute/virtualmachines",
			SubscriptionID: "s1", ResourceGroup: "rg1", Location: "westeurope", SKUJSON: "{}", TagsJSON: "{}"},
		{ResourceID: overlapDisk, IDRaw: overlapDisk, Name: "overlap-disk", Type: "microsoft.compute/disks",
			DiskState: "Unattached", SubscriptionID: "s1", ResourceGroup: "rg1", Location: "westeurope",
			SKUJSON:  `{"name":"Premium_LRS","tier":"Premium"}`,
			TagsJSON: "{}", LastOwnershipUpdateTime: oldTS,
			DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30", BurstingEnabled: false},
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}
	// :DiskMetric (IOPS P99 0 → over-provisioned) — without it the re-tier check skips the disk (no-metric).
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		{Key: model.DiskMetricKey(overlapDisk, 0, "P14D"), ResourceID: overlapDisk, LUN: 0, Window: "P14D", IOPSP95: 0, IOPSP99: 0, BWP95: 0, TargetIOPS: 5000},
	}, run); err != nil {
		t.Fatalf("upsert disk metrics: %v", err)
	}
	// ATTACHES_DISK edge (caching None, LUN 0) — supplies LUN>=0 + caching None so
	// RetierRecommendations does not exclude the disk. This edge is what lets the
	// rightsize join surface the disk; the orphan predicate keys on the disk node's
	// own disk_state/managed_by, so the edge does NOT suppress the orphan finding.
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: overlapDisk, LUN: 0, Caching: "None"},
	}, run); err != nil {
		t.Fatalf("upsert disk attachments: %v", err)
	}
	// ONE EUR cost line = the orphan saving AND the rightsize cost base.
	seedCostLine(t, st, overlapDisk, billingMonth, frozenFullOrphan, "EUR")

	// REAL orphan service.
	orphanSvc := service.NewOrphanService(st, service.OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop())
	orphanRecs, _, err := orphanSvc.DetectOrphans(ctx, run, billingMonth)
	if err != nil {
		t.Fatalf("detect orphans: %v", err)
	}
	if len(orphanRecs) != 1 || orphanRecs[0].TargetResourceID != overlapDisk {
		t.Fatalf("orphan recs = %+v, want exactly one on the overlap disk", orphanRecs)
	}
	if math.Abs(orphanRecs[0].Savings-frozenFullOrphan) > 1e-6 {
		t.Fatalf("orphan saving = %v, want %v", orphanRecs[0].Savings, frozenFullOrphan)
	}

	// REAL re-tier service — emits one disk-retier on the SAME overlap disk. The figure
	// is runtime-computed (USD-ratio × real-EUR), so it is captured, not frozen.
	rightsizeSvc := service.NewRightsizeService(st, fakeDiskPricing{}, service.RightsizeConfig{IOPSThresholdPct: 40}, zerolog.Nop())
	rightsizeRecs, _, err := rightsizeSvc.DetectRetier(ctx, run, billingMonth)
	if err != nil {
		t.Fatalf("detect re-tier: %v", err)
	}
	if len(rightsizeRecs) == 0 {
		t.Fatalf("rightsize produced no recs; the overlap disk must surface as a rightsize candidate")
	}
	var rightsizeSaving float64
	for _, r := range rightsizeRecs {
		if r.TargetResourceID != overlapDisk {
			t.Fatalf("rightsize rec on unexpected target %q, want the overlap disk", r.TargetResourceID)
		}
		if r.Savings > rightsizeSaving {
			rightsizeSaving = r.Savings
		}
	}
	if rightsizeSaving <= 0 {
		t.Fatalf("rightsize saving = %v, want > 0 (runtime-computed)", rightsizeSaving)
	}

	// HAND-AUTHORED reservation kind. The reservation services consume Azure
	// reservation-API rows, not a graph read; no Azure reservations client is wired
	// into this store integration harness, so the reservation kind is injected as a
	// frozen hand-authored rec on a DISTINCT target to complete the
	// multi-kind estate.
	reservationTarget := model.UnderReservedTargetID("s1", "reservation-waste-family")
	reservationRec := model.Recommendation{
		Key:              model.RecommendationKey(model.KindReservationWaste, reservationTarget),
		Kind:             model.KindReservationWaste,
		TargetResourceID: reservationTarget,
		Savings:          frozenFullReservation,
		Currency:         "EUR",
		Source:           model.SourceReservationAPI,
		AsOfRun:          run.ID,
		DetailJSON:       "{}",
	}

	// Union: real orphan + real rightsize + hand-authored reservation.
	union := make([]model.Recommendation, 0, len(orphanRecs)+len(rightsizeRecs)+1)
	union = append(union, orphanRecs...)
	union = append(union, rightsizeRecs...)
	union = append(union, reservationRec)

	// Production reconciliation pipeline: the headline definition. The
	// expected figures stay hand-computed literals.
	headline, err := model.Headline(union, "EUR")
	if err != nil {
		t.Fatalf("computing headline: %v", err)
	}
	foreignRecs, countedTotal := headline.Foreign, headline.Total
	survivors := append(append([]model.Recommendation{}, headline.Counted...), foreignRecs...)

	// No kind violations after resolution.
	if viol := model.KindViolations(survivors); len(viol) != 0 {
		t.Fatalf("kind violations after resolution = %v, want none", viol)
	}

	// The overlap disk survives under KindOrphan only (the collapse proof): the
	// rightsize finding(s) on the same target are dropped.
	var overlapSurvivor *model.Recommendation
	for i := range survivors {
		if survivors[i].TargetResourceID == overlapDisk {
			if overlapSurvivor != nil {
				t.Fatalf("overlap disk has >1 survivor, want exactly one (collapse failed)")
			}
			overlapSurvivor = &survivors[i]
		}
	}
	if overlapSurvivor == nil {
		t.Fatalf("overlap disk absent from survivors")
	}
	if overlapSurvivor.Kind != model.KindOrphan {
		t.Fatalf("overlap survivor kind = %q, want orphan (rank 0 wins over rightsize)", overlapSurvivor.Kind)
	}
	if math.Abs(overlapSurvivor.Savings-frozenFullOrphan) > 1e-6 {
		t.Fatalf("overlap survivor saving = %v, want %v (orphan, NOT the dropped rightsize %v)", overlapSurvivor.Savings, frozenFullOrphan, rightsizeSaving)
	}

	// Orphan sub-total is traceable: sum the orphan-kind survivors == frozen 417.75.
	var orphanSubtotal float64
	for _, r := range survivors {
		if r.Kind == model.KindOrphan {
			orphanSubtotal += r.Savings
		}
	}
	if math.Abs(orphanSubtotal-frozenFullOrphan) > 1e-6 {
		t.Fatalf("orphan sub-total = %v, want %v", orphanSubtotal, frozenFullOrphan)
	}

	// Frozen post-resolution EUR total = orphan + reservation (the rightsize finding is
	// dropped because it collides on the overlap target). USD bucket is empty (no FX).
	if len(foreignRecs) != 0 {
		t.Fatalf("usd survivors = %+v, want none", foreignRecs)
	}
	if math.Abs(countedTotal-frozenFullTotal) > 1e-6 {
		t.Fatalf("amount total = %v, want %v (orphan 417.75 + reservation 33.25; rightsize dropped)", countedTotal, frozenFullTotal)
	}

	// The dropped rightsize saving must NOT appear among survivors (it lost the collapse).
	for _, r := range survivors {
		if r.Kind == model.KindDiskRetier {
			t.Fatalf("rightsize finding %q survived, want dropped (orphan won the overlap)", r.Kind)
		}
	}
}
