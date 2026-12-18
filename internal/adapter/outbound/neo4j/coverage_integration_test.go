//go:build integration

package neo4j

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// fakeCoverageReservationPricing prices one VM SKU as reservable; every other lookup is
// not reservable. Disks and DBs are absent from the fixture's estimator population.
type fakeCoverageReservationPricing struct{}

func (fakeCoverageReservationPricing) VMReservation(_ context.Context, sku, _ string) (port.VMReservationPricing, error) {
	if sku == "Standard_D4s_v5" {
		return port.VMReservationPricing{ReservedAnnualUSD: 1243.0, OndemandHourlyUSDLinux: 0.23, Reservable: true}, nil
	}
	return port.VMReservationPricing{}, nil
}

func (fakeCoverageReservationPricing) DBVCoreReservation(_ context.Context, _, _ string) (port.DBReservationPricing, error) {
	return port.DBReservationPricing{}, nil
}

func (fakeCoverageReservationPricing) DiskReservation(_ context.Context, _, _, _ string) (port.DiskReservationPricing, error) {
	return port.DiskReservationPricing{}, nil
}

var _ port.ReservationPricingSource = fakeCoverageReservationPricing{}

// TestIntegration_CoverageMatchesIndependentCounts: on one fixture
// graph, each graph-backed check's examined count equals a separately written Cypher count
// of its population, and its flagged count equals the findings it emitted. Archived
// resources, unattached disks and VMSS-only disks are seeded so that a query that let
// them in would fail the count. not_flagged and the skips are hand-computed literals.
func TestIntegration_CoverageMatchesIndependentCounts(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	wipeDiskMetrics(t, st)
	t.Cleanup(func() {
		wipeDiskMetrics(t, st)
		wipe(t, st)
	})

	ts := time.Now().UTC()
	run := model.SyncRun{ID: "run-coverage", Timestamp: ts, TenantID: "tenant"}
	const bp = "2026-05"
	seedRun(t, st, run.ID, ts, nil)

	id := func(provider, name string) string {
		return "/subscriptions/s1/resourcegroups/rg1/providers/" + provider + "/" + name
	}
	vm := func(name, sku string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id("microsoft.compute/virtualmachines", name), IDRaw: id("microsoft.compute/virtualmachines", name),
			Name: name, Type: "microsoft.compute/virtualmachines", SubscriptionID: "s1", ResourceGroup: "rg1",
			Location: "polandcentral", ARMSKUName: sku, SKUJSON: "{}", TagsJSON: "{}"}
	}
	old := ts.Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	young := ts.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	disk := func(name, state string) model.ResourceNode {
		return model.ResourceNode{ResourceID: id("microsoft.compute/disks", name), IDRaw: id("microsoft.compute/disks", name),
			Name: name, Type: "microsoft.compute/disks", SubscriptionID: "s1", ResourceGroup: "rg1", Location: "westeurope",
			SKUJSON: `{"name":"Premium_LRS","tier":"Premium"}`, TagsJSON: "{}", DiskState: state, LastOwnershipUpdateTime: old,
			DiskSizeGB: 1024, DiskIOPSReadWrite: 5000, DiskMBpsReadWrite: 200, DiskTier: "P30"}
	}
	other := func(provider, typ, name string, mutate func(n *model.ResourceNode)) model.ResourceNode {
		n := model.ResourceNode{ResourceID: id(provider, name), IDRaw: id(provider, name), Name: name, Type: typ,
			SubscriptionID: "s1", ResourceGroup: "rg1", SKUJSON: "{}", TagsJSON: "{}"}
		mutate(&n)
		return n
	}
	pip := func(name string, unassociated bool) model.ResourceNode {
		return other("microsoft.network/publicipaddresses", "microsoft.network/publicipaddresses", name,
			func(n *model.ResourceNode) { n.PublicIPUnassociated = unassociated })
	}
	lb := func(name string, pools int64) model.ResourceNode {
		return other("microsoft.network/loadbalancers", "microsoft.network/loadbalancers", name,
			func(n *model.ResourceNode) { n.LoadBalancerBackendPoolCount = pools })
	}
	snap := func(name, created string) model.ResourceNode {
		return other("microsoft.compute/snapshots", "microsoft.compute/snapshots", name,
			func(n *model.ResourceNode) { n.SnapshotTimeCreated, n.SnapshotSKUTier = created, "Standard" })
	}
	vmss := other("microsoft.compute/virtualmachinescalesets", "microsoft.compute/virtualmachinescalesets", "pool",
		func(n *model.ResourceNode) { n.Location = "westeurope" })

	if err := st.UpsertResources(ctx, []model.ResourceNode{
		vm("vm1", "Standard_D4s_v5"), vm("vm-covered", "Standard_D4s_v5"), vm("vm-costless", "Standard_D4s_v5"), vm("vm-archived", "Standard_D4s_v5"),
		vmss,
		disk("d-idle", "Attached"), disk("d-nometric", "Attached"), disk("d-os", "Attached"), disk("d-busy", "Attached"),
		disk("d-orphan", "Unattached"), disk("d-vmss", "Attached"), disk("d-archived", "Unattached"),
		pip("pip-free", true), pip("pip-used", false), pip("pip-archived", true),
		lb("lb-empty", 0), lb("lb-archived", 0),
		snap("snap-old", old), snap("snap-young", young), snap("snap-archived", old),
	}, run); err != nil {
		t.Fatalf("upsert resources: %v", err)
	}

	vmID := id("microsoft.compute/virtualmachines", "vm1")
	dID := func(name string) string { return id("microsoft.compute/disks", name) }
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVM, []model.DiskAttachmentEdge{
		{VMResourceID: vmID, DiskResourceID: dID("d-idle"), LUN: 0, Caching: "None"},
		{VMResourceID: vmID, DiskResourceID: dID("d-nometric"), LUN: 1, Caching: "None"},
		{VMResourceID: vmID, DiskResourceID: dID("d-os"), LUN: -1, Caching: "ReadWrite"},
		{VMResourceID: vmID, DiskResourceID: dID("d-busy"), LUN: 2, Caching: "None"},
		{VMResourceID: vmID, DiskResourceID: dID("d-archived"), LUN: 3, Caching: "None"},
	}, run); err != nil {
		t.Fatalf("upsert vm disk attachments: %v", err)
	}
	if _, err := st.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance, []model.DiskAttachmentEdge{
		{VMResourceID: vmss.ResourceID, DiskResourceID: dID("d-vmss"), LUN: 0, Caching: "None"},
	}, run); err != nil {
		t.Fatalf("upsert vmss disk attachments: %v", err)
	}
	if err := st.UpsertDiskMetrics(ctx, []model.DiskMetric{
		{Key: model.DiskMetricKey(dID("d-idle"), 0, "P14D"), ResourceID: dID("d-idle"), LUN: 0, Window: "P14D", IOPSP99: 0, TargetIOPS: 5000},
		{Key: model.DiskMetricKey(dID("d-busy"), 2, "P14D"), ResourceID: dID("d-busy"), LUN: 2, Window: "P14D", IOPSP99: 90, TargetIOPS: 5000},
		{Key: model.DiskMetricKey(dID("d-archived"), 3, "P14D"), ResourceID: dID("d-archived"), LUN: 3, Window: "P14D", IOPSP99: 0, TargetIOPS: 5000},
	}, run); err != nil {
		t.Fatalf("upsert disk metrics: %v", err)
	}
	for _, name := range []string{"d-idle", "d-nometric", "d-os", "d-busy", "d-archived"} {
		seedCostLine(t, st, dID(name), bp, 137.00, "EUR")
	}
	seedPricedCostLine(t, st, vmID, bp, 100.00, "EUR", "on-demand")
	seedPricedCostLine(t, st, id("microsoft.compute/virtualmachines", "vm-covered"), bp, 50.00, "EUR", "on-demand")
	seedPricedCostLine(t, st, id("microsoft.compute/virtualmachines", "vm-covered"), bp, 0, "EUR", "reservation")
	seedPricedCostLine(t, st, id("microsoft.compute/virtualmachines", "vm-archived"), bp, 80.00, "EUR", "on-demand")

	for _, archived := range []string{
		id("microsoft.compute/virtualmachines", "vm-archived"), dID("d-archived"),
		id("microsoft.network/publicipaddresses", "pip-archived"), id("microsoft.network/loadbalancers", "lb-archived"),
		id("microsoft.compute/snapshots", "snap-archived"),
	} {
		archiveOwnerInline(t, st, archived)
	}

	// Independent population counts, written apart from the store's candidate queries.
	liveOfType := func(typ string) int {
		return int(countParentEdge(t, st,
			`MATCH (n:AzureResource {type: $type}) WHERE coalesce(n.status,'live') = 'live' RETURN count(n) AS n`,
			map[string]any{"type": typ}))
	}
	vmAttachedDisks := int(countParentEdge(t, st,
		`MATCH (:AzureResource {type: 'microsoft.compute/virtualmachines'})-[a:ATTACHES_DISK]->(d:AzureResource {type: 'microsoft.compute/disks'})
		 WHERE coalesce(a.source,'vm') = 'vm' AND coalesce(d.status,'live') = 'live'
		 RETURN count(DISTINCT d) AS n`, nil))
	onDemandReservable := int(countParentEdge(t, st,
		`MATCH (r:AzureResource)-[:INCURS]->(c:CostLine {billing_period: $bp, metric: 'actual', pricing_category: 'on-demand'})
		 WHERE r.type IN ['microsoft.compute/virtualmachines', 'microsoft.compute/virtualmachinescalesets', 'microsoft.dbforpostgresql/flexibleservers', 'microsoft.compute/disks']
		   AND coalesce(r.status,'live') = 'live'
		 RETURN count(DISTINCT r) AS n`, map[string]any{"bp": bp}))

	orphanRecs, orphanCov, err := service.NewOrphanService(st, service.OrphanConfig{MinUnattachedDays: 7}, zerolog.Nop()).DetectOrphans(ctx, run, bp)
	if err != nil {
		t.Fatalf("detect orphans: %v", err)
	}
	retierRecs, retierCov, err := service.NewRightsizeService(st, fakeDiskPricing{}, service.RightsizeConfig{IOPSThresholdPct: 40}, zerolog.Nop()).DetectRetier(ctx, run, bp)
	if err != nil {
		t.Fatalf("detect re-tier: %v", err)
	}
	estimateRecs, _, estimateCov, err := service.NewReservationEstimateService(st, fakeCoverageReservationPricing{}, "EUR", zerolog.Nop()).DetectUnderReservedResources(ctx, run, bp)
	if err != nil {
		t.Fatalf("detect under-reserved resources: %v", err)
	}

	findingsOn := func(recs []model.Recommendation, provider string) int {
		n := 0
		for _, r := range recs {
			if strings.Contains(r.TargetResourceID, "/providers/"+provider+"/") {
				n++
			}
		}
		return n
	}

	for _, tc := range []struct {
		cov                    model.Coverage
		wantCheck              string
		population, findings   int
		wantNotFlagged         int
		wantSkipped            []model.CoverageSkip
		wantExamined, wantFlag int // hand-computed from the fixture
	}{
		{orphanCov[0], model.CheckOrphanDisk, liveOfType("microsoft.compute/disks"), findingsOn(orphanRecs, "microsoft.compute/disks"),
			5, nil, 6, 1}, // d-orphan flagged; the five attached disks pass; d-archived not examined.
		{orphanCov[1], model.CheckOrphanPublicIP, liveOfType("microsoft.network/publicipaddresses"), findingsOn(orphanRecs, "microsoft.network/publicipaddresses"),
			1, nil, 2, 1},
		{orphanCov[2], model.CheckOrphanLoadBalancer, liveOfType("microsoft.network/loadbalancers"), findingsOn(orphanRecs, "microsoft.network/loadbalancers"),
			0, nil, 1, 1},
		{orphanCov[3], model.CheckOrphanSnapshot, liveOfType("microsoft.compute/snapshots"), findingsOn(orphanRecs, "microsoft.compute/snapshots"),
			1, nil, 2, 1},
		{retierCov, model.CheckDiskRetier, vmAttachedDisks, len(retierRecs),
			1, []model.CoverageSkip{{Reason: model.SkipNoMetric, Count: 1}, {Reason: model.SkipOSDisk, Count: 1}}, 4, 1},
		{estimateCov, model.CheckReservationEstimate, onDemandReservable, len(estimateRecs),
			0, []model.CoverageSkip{{Reason: model.SkipReservationCovered, Count: 1}}, 2, 1},
	} {
		t.Run(tc.wantCheck, func(t *testing.T) {
			c := tc.cov
			if c.Check != tc.wantCheck {
				t.Fatalf("check = %q, want %q", c.Check, tc.wantCheck)
			}
			if c.Examined != tc.population {
				t.Errorf("examined = %d, independent population count = %d", c.Examined, tc.population)
			}
			if c.Flagged != tc.findings {
				t.Errorf("flagged = %d, findings emitted = %d", c.Flagged, tc.findings)
			}
			if tc.population != tc.wantExamined || tc.findings != tc.wantFlag {
				t.Errorf("fixture drift: population %d findings %d, hand-computed %d / %d", tc.population, tc.findings, tc.wantExamined, tc.wantFlag)
			}
			if c.NotFlagged != tc.wantNotFlagged {
				t.Errorf("not_flagged = %d, want %d", c.NotFlagged, tc.wantNotFlagged)
			}
			if len(c.Skipped) != len(tc.wantSkipped) {
				t.Fatalf("skipped = %+v, want %+v", c.Skipped, tc.wantSkipped)
			}
			for i, s := range tc.wantSkipped {
				if c.Skipped[i] != s {
					t.Errorf("skipped[%d] = %+v, want %+v", i, c.Skipped[i], s)
				}
			}
		})
	}
}
