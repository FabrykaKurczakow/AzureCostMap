package port

import (
	"context"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// GraphStore is the outbound port for the Neo4j property graph: the batched
// upsert of the tenant→subscription→resource-group→resource hierarchy, the
// archive-stale reconciliation, and the post-sync census. The neo4j adapter
// implements it; tests substitute a fake.
type GraphStore interface {
	UpsertTenant(ctx context.Context, t model.TenantNode) error
	// BillingCurrency returns the estate's billing currency stored on the tenant;
	// found is false when none is recorded yet.
	BillingCurrency(ctx context.Context) (c model.Currency, found bool, err error)
	// SetBillingCurrency records the estate's billing currency on the tenant.
	SetBillingCurrency(ctx context.Context, tenantID string, c model.Currency) error
	UpsertSubscriptions(ctx context.Context, tenantID string, subs []model.SubscriptionNode) error
	UpsertResourceGroups(ctx context.Context, groups []model.ResourceGroupNode, run model.SyncRun) error
	UpsertResources(ctx context.Context, resources []model.ResourceNode, run model.SyncRun) error
	// UpsertDiskAttachments MERGEs the ATTACHES_DISK edges (lun, caching) of one source
	// (model.DiskSourceVM or model.DiskSourceVMSSInstance) for the run, then sweeps that
	// source's prior-run edges.
	//
	// Every relation writer below follows the same contract: both endpoints are MATCHed
	// (a dangling one is counted, never created), the edge is MERGEd and stamped
	// as_of_run and updated_at, and the per-type supersede sweep runs only when
	// written > 0, so an empty or all-dangling slice changes nothing.
	UpsertDiskAttachments(ctx context.Context, source string, edges []model.DiskAttachmentEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertHasNIC writes VM → NIC (HAS_NIC).
	UpsertHasNIC(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertUsesPublicIP writes NIC → public IP (USES_PUBLIC_IP).
	UpsertUsesPublicIP(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertInLBPool writes NIC/VMSS → load balancer (IN_LB_POOL {pool}); pool is part of
	// the edge identity.
	UpsertInLBPool(ctx context.Context, edges []model.LBPoolEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertPrivateLinkTo writes private endpoint → target (PRIVATE_LINK_TO).
	UpsertPrivateLinkTo(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertHasNodePool writes AKS cluster → VMSS (HAS_NODE_POOL).
	UpsertHasNodePool(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertManagesRG writes AKS cluster → :ResourceGroup (MANAGES_RG); TargetID is the
	// resource group's id.
	UpsertManagesRG(ctx context.Context, edges []model.RelationEdge, run model.SyncRun) (model.EdgeWriteResult, error)
	// UpsertDiskMetrics MERGEs the run's :DiskMetric measurements (each keyed by
	// model.DiskMetricKey and stamped as_of_run=$run) and links them to their disk via
	// HAS_METRIC, then GLOBALLY supersedes (DETACH DELETEs) every :DiskMetric from a
	// prior run. An empty batch is a hard no-op — neither the upsert nor the sweep runs
	// — so an errored/empty pull never wipes the existing good metrics.
	//
	// CALL ONCE PER SYNC RUN with the COMPLETE metric batch: the supersede sweep is
	// global, so a per-subscription/per-page split would delete the prior calls'
	// freshly-written metrics while the run still reports green.
	UpsertDiskMetrics(ctx context.Context, metrics []model.DiskMetric, run model.SyncRun) error
	// DiskRightsizeCandidates returns every live managed disk attached to a VM (the
	// disk-retier check's examined population), with the perf specs,
	// attachment (caching/LUN), the metric written by run runID (HasMetric false when
	// none; a metric from an earlier run is never read), and per-line actual cost for
	// billingPeriod.
	DiskRightsizeCandidates(ctx context.Context, runID, billingPeriod string) ([]model.DiskRightsizeCandidate, error)
	// ReservationEstimateCandidates returns every live reservable resource — a VM
	// (type='microsoft.compute/virtualmachines'), a VM Scale Set
	// (type='microsoft.compute/virtualmachinescalesets'), a PostgreSQL flexible server
	// (type='microsoft.dbforpostgresql/flexibleservers'), or a managed disk
	// (type='microsoft.compute/disks') — with >= 1 on-demand :CostLine
	// (pricing_category='on-demand') for billingPeriod (the reservation-estimate check's
	// examined population), with the count of its reservation lines (the
	// service skips a covered one) — joined to its ARM type, region, the VM-direct arm_sku_name,
	// the top-level sku bag JSON (populated for VMSS and for a disk's Premium SSD storage type),
	// disk_tier (populated for disks), and the raw per-line on-demand amount amounts. The service
	// resolves the SKU source per type (VM: arm_sku_name; VMSS: sku.name out of the bag; disk:
	// disk_tier + storage type from the bag) via model.ReservableTypeFor.
	// Models DiskRightsizeCandidates: the cost amounts are returned as a list (not a Cypher
	// sum) so the service sums them through model.Money (currency-checked, fail-loud), and
	// the no-fan-out CALL{} shape yields exactly ONE row per resource even with N on-demand
	// cost lines.
	ReservationEstimateCandidates(ctx context.Context, billingPeriod string) ([]model.ReservationEstimateCandidate, error)
	// ArchiveStale marks live nodes not seen in run as archived, scoped to the
	// supplied subscription ids (retained as history, not deleted).
	ArchiveStale(ctx context.Context, run model.SyncRun, scope []string) (model.ArchiveResult, error)
	Census(ctx context.Context) (model.Census, error)

	// ReplaceCostLines makes a billing period's :CostLine set exactly match lines:
	// it deletes the period's existing CostLines, MERGEs the synthetic owners
	// (reservations/m365), and MERGEs each line onto its owning :AzureResource
	// (creating a minimal node for an owner absent from inventory). The whole
	// operation is idempotent per period — re-running replaces, never appends.
	ReplaceCostLines(ctx context.Context, billingPeriod string, synthetics []model.ResourceNode, lines []model.CostLineNode, run model.SyncRun) error
	// SumCost returns the total amount and the amount breakdown by the deepest
	// hierarchy level's value ('unknown' with 0 levels) for a billing period, the input
	// to the reconciliation assertion.
	SumCost(ctx context.Context, billingPeriod string) (total float64, byKey map[string]float64, err error)

	// LiveResourceIDs returns the set of all :AzureResource ids (lowercased) —
	// real, synthetic, and cost-only stubs alike — that the amortizer matches
	// reservation consumers against. A consumer instanceId present here is matched;
	// one absent routes to a per-order unmatched bucket.
	LiveResourceIDs(ctx context.Context) (map[string]struct{}, error)
	// WriteAmortization replaces a billing period's amortized :CostLine set: it
	// deletes the period's existing metric='amortized' lines, MERGEs the
	// waste/unmatched synthetic owners, and MERGEs the amortized lines (consumer +
	// waste + unmatched) onto their owners. Idempotent per period — re-running
	// replaces, never appends; actual (billed) lines are untouched.
	WriteAmortization(ctx context.Context, billingPeriod string, owners []model.ResourceNode, lines []model.CostLineNode, run model.SyncRun) error
	// SumAmortizedView returns the amortized-view total amount for a period plus its
	// per-category and per-deepest-level breakdowns. The total = Σ amount over
	// (actual non-Purchase) and (amortized) lines — the reservation purchase amount is
	// replaced by the amortized lines, not double-counted — and is the amortization
	// pass's reconciliation gate.
	SumAmortizedView(ctx context.Context, billingPeriod string) (total float64, byCategory, byKey map[string]float64, err error)

	// SumActualCostBySubscription returns the per-subscription actual (metric=
	// 'actual') amount for a billing period, keyed by the owning resource's lowercased
	// subscription_id (a blank subscription_id coalesces to ""), plus the grand total.
	// The grand total EXCLUDES the blank-subscription ("") bucket, which remains present
	// in bySub. It is the per-subscription join key the reconcile command ties against
	// the Excel oracle.
	SumActualCostBySubscription(ctx context.Context, billingPeriod string) (bySub map[string]float64, total float64, err error)

	// ReplaceReservationPurchases records a billing period's reservation Purchase-only
	// amount per order id (refunds excluded), replacing any prior record. An empty map is
	// still a record: "synced, no purchases" differs from "never recorded".
	ReplaceReservationPurchases(ctx context.Context, billingPeriod string, byOrder map[string]float64) error
	// ReservationPurchases returns the period's per-order Purchase-only amount and
	// whether a record exists at all.
	ReservationPurchases(ctx context.Context, billingPeriod string) (byOrder map[string]float64, found bool, err error)
	// ReservationAmortizedByEnvironment returns, per reservation order id, the period's
	// amortized reservation amount per owning-resource environment. Only lines that carry
	// a reservation_id are counted (a consumer line blended from several orders has
	// none).
	ReservationAmortizedByEnvironment(ctx context.Context, billingPeriod string) (map[string]map[string]float64, error)
	// ReplaceMonthForecast writes the period's :MonthForecast, replacing any prior one.
	ReplaceMonthForecast(ctx context.Context, f model.MonthForecast) error
	// DeleteMonthForecast removes the period's :MonthForecast if present.
	DeleteMonthForecast(ctx context.Context, billingPeriod string) error

	// UpsertRecommendations MERGEs the run's findings (each set status='open',
	// as_of_run=$run), then sweeps every :Recommendation whose kind is in sweepKinds,
	// with as_of_run <> $run AND status='open', to status='stale' (retained as history,
	// never deleted) — so a finding that vanished this run goes stale and a re-emitted
	// one flips back to open. sweepKinds is model.SweepKinds of the run's coverage
	// records: only kinds whose checks all evaluated this run are swept, so a
	// check that failed or did not run never resolves its findings. When sweepKinds holds
	// every mapped kind (model.SweepsUnmapped), open findings of kinds no check emits
	// (retired or unknown) are swept too. An empty recs still
	// sweeps sweepKinds (an evaluated check with 0 findings resolves all of its kind);
	// empty recs and empty sweepKinds is a no-op. The sweep runs only after the upsert
	// succeeds, so a failed batch never triggers it.
	//
	// It returns the change set: rows written open with no prior
	// node are New, written open over a stale node Reopened; findings the sweep staled
	// are Resolved, with the saving they last stored. Every other row (open over open,
	// any evaluated-empty marker) is no change. Every slice is non-nil.
	//
	// CALL ONCE PER SYNC RUN with the COMPLETE cross-source finding set: the sweep is
	// tenant-wide within sweepKinds, so any fan-out MUST thread the SAME run.ID across
	// its calls, or a later call's sweep stales the earlier call's findings.
	UpsertRecommendations(ctx context.Context, recs []model.Recommendation, run model.SyncRun, sweepKinds []string) (model.ChangeSet, error)

	// OrphanDiskCandidates returns every live managed disk (microsoft.compute/disks) in
	// the graph with its per-line actual cost for the billing period. The store
	// applies no attachment or age filter — it returns ALL live disks of the type and the
	// application layer applies the orphan predicate and threshold.
	//
	// The cost join uses a no-fan-out shape: a CALL { WITH d ... } subquery
	// aggregates each disk's :CostLine matches in ISOLATION, returning exactly one
	// row per disk, so adding the disk's scalar signal columns to the outer RETURN
	// does NOT multiply the cost rows (no cross-product). The inner match is OPTIONAL
	// so a cost-less disk is kept (its amounts list is empty) rather than dropped.
	// Cost amounts are returned as raw per-line lists (NOT a Cypher sum) so the
	// service sums them through model.Money (currency-checked, drift-free,
	// fail-loud).
	OrphanDiskCandidates(ctx context.Context, billingPeriod string) ([]model.OrphanDiskCandidate, error)

	// OrphanPublicIPCandidates returns every live public IP address
	// (microsoft.network/publicipaddresses) in the graph with its per-line actual
	// cost for the billing period. The store applies no association filter — it
	// returns ALL live public IPs of the type and the application layer applies the
	// unassociated predicate.
	//
	// The cost join uses a no-fan-out shape: a CALL { WITH n ... } subquery
	// aggregates each IP's :CostLine matches in ISOLATION, returning exactly one row
	// per IP, so adding the IP's scalar signal columns to the outer RETURN does NOT
	// multiply the cost rows (no cross-product). The inner match is OPTIONAL so a
	// cost-less IP is kept (its amounts list is empty) rather than dropped. Cost
	// amounts are returned as raw per-line lists (NOT a Cypher sum) so the service
	// sums them through model.Money (currency-checked, drift-free,
	// fail-loud).
	OrphanPublicIPCandidates(ctx context.Context, billingPeriod string) ([]model.PublicIPCandidate, error)

	// OrphanLoadBalancerCandidates returns every live load balancer
	// (microsoft.network/loadbalancers) in the graph with its per-line actual cost
	// for the billing period. The store applies no emptiness filter — it returns ALL
	// live load balancers of the type and the application layer applies the empty
	// predicate.
	//
	// The cost join uses a no-fan-out shape: a CALL { WITH n ... } subquery
	// aggregates each LB's :CostLine matches in ISOLATION, returning exactly one row
	// per LB, so adding the LB's scalar signal column to the outer RETURN does NOT
	// multiply the cost rows (no cross-product). The inner match is OPTIONAL so a
	// cost-less LB is kept (its amounts list is empty) rather than dropped. Cost
	// amounts are returned as raw per-line lists (NOT a Cypher sum) so the service
	// sums them through model.Money (currency-checked, drift-free,
	// fail-loud).
	OrphanLoadBalancerCandidates(ctx context.Context, billingPeriod string) ([]model.LoadBalancerCandidate, error)

	// OrphanSnapshotCandidates returns every live managed-disk snapshot
	// (microsoft.compute/snapshots) in the graph with its per-line actual cost for
	// the billing period. The store applies no age or tier filter — it returns ALL
	// live snapshots of the type and the application layer applies the stale/premium
	// predicate and threshold.
	//
	// The cost join uses a no-fan-out shape: a CALL { WITH n ... } subquery
	// aggregates each snapshot's :CostLine matches in ISOLATION, returning exactly
	// one row per snapshot, so adding the snapshot's scalar signal columns to the
	// outer RETURN does NOT multiply the cost rows (no cross-product). The inner match
	// is OPTIONAL so a cost-less snapshot is kept (its amounts list is empty) rather
	// than dropped. Cost amounts are returned as raw per-line lists (NOT a Cypher sum)
	// so the service sums them through model.Money (currency-checked, drift-free,
	// fail-loud).
	OrphanSnapshotCandidates(ctx context.Context, billingPeriod string) ([]model.SnapshotCandidate, error)

	// VMRegions returns the distinct lowercased locations of the graph's virtual
	// machines (type='microsoft.compute/virtualmachines'). The ISF pass uses it to
	// fetch the reservation catalog for exactly the regions the estate actually has
	// VMs in, rather than a hardcoded region.
	VMRegions(ctx context.Context) ([]string, error)
	// VMSKUNames returns each virtual machine's resource id and its ARM sku name,
	// extracted from the resource's sku JSON property (field name). VMs whose sku
	// name is empty are skipped. The ISF link pass matches these against the derived
	// families in Go (model.MatchSKUToFamily).
	VMSKUNames(ctx context.Context) ([]model.VMSKURef, error)
	// UpsertISFFamilies MERGEs each :ISFFamily by its group, setting ratios_json,
	// normalized_unit, and updated_at (created_at ON CREATE). An empty slice is a
	// no-op. Re-running refreshes the family in place.
	UpsertISFFamilies(ctx context.Context, families []model.ISFFamily) error
	// LinkResourcesToISFFamilies is AUTHORITATIVE per VM: for each link it sets that
	// VM's IN_ISF_FAMILY membership to EXACTLY its current match — one family when Group
	// is non-empty, or NONE when Group is empty (which deletes all the VM's IN_ISF_FAMILY
	// edges). Stale edges (a VM resized to another family, or out of ISF) are removed, so
	// reservation coverage is never double-counted. CALL with one link per VM read this
	// run. Idempotent: unchanged data keeps its edge, only stale edges are removed. An
	// empty slice is a no-op.
	LinkResourcesToISFFamilies(ctx context.Context, links []model.ISFLink) error
}
