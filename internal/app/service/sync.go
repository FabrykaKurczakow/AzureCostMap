// Package service holds azurecostmap's application layer: the orchestration that
// implements the inbound ports by driving the outbound ports. SyncService
// implements port.Syncer and depends only on port.AzureSource and
// port.GraphStore — never on a concrete adapter.
package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// SyncConfig carries the inventory scope and identity the sync needs, decoupled
// from the config package so the application core depends on no infrastructure.
//
// Classification drives FinOps classification (run during inventory sync): the
// environment tag and the hierarchy levels. Month, when set (YYYY-MM), turns on the
// cost ingest + reconcile pass for that billing period; empty means inventory +
// classify only.
type SyncConfig struct {
	TenantID              string
	MgmtGroup             string
	ExpectedSubscriptions []string
	DenySubscriptions     []string
	Classification        model.Classification
	Month                 string

	// OrphanMinUnattachedDays is the minimum number of days a managed disk must
	// have been unattached before it is flagged as an orphan. A value <= 0 applies
	// the detector's default (7).
	OrphanMinUnattachedDays float64

	// OrphanMinSnapshotDays is the minimum number of days a snapshot must have
	// existed before age alone flags it as an orphan (a Premium-tier snapshot is
	// flagged regardless of age). A value <= 0 applies the detector's default (30).
	OrphanMinSnapshotDays float64

	// RightsizeIOPSThresholdPct is the IOPS-consumed-P99 ceiling below which a disk is
	// flagged over-provisioned by the disk re-tier producer. A value
	// <= 0 applies the default (40).
	RightsizeIOPSThresholdPct float64

	// RightsizeCacheIOPSThresholdPct is the stricter IOPS-consumed-P99 ceiling a
	// ReadOnly-cached disk must additionally clear before a Premium SSD v2 target is priced (v2
	// has no host caching). A value <= 0 applies the default (5).
	RightsizeCacheIOPSThresholdPct float64

	// MetricsLookbackDays is the span in days of the disk-metrics lookback window the
	// Azure Monitor pull reduces percentiles over. A value <= 0 applies the
	// default (14).
	MetricsLookbackDays float64

	// SettleHorizonDays is the T-N settle horizon in days; the metrics window ends at
	// run.Timestamp - SettleHorizonDays (the trailing days are too recent to have
	// settled). A value <= 0 applies the default (3).
	SettleHorizonDays float64

	// ReservationLowUsePct is the utilisation percentage below which a reservation-waste
	// finding's detail carries low_use: true. Passed through verbatim (0 flags nothing).
	ReservationLowUsePct float64
}

// SyncService implements port.Syncer. It is constructed with the outbound ports
// in the composition root.
type SyncService struct {
	azure              port.AzureSource
	cost               port.CostSource
	reservation        port.ReservationSource
	reservationRecs    port.ReservationRecommendationSource
	benefitRecs        port.BenefitRecommendationSource
	advisorRecs        port.AdvisorRecommendationSource
	catalog            port.CatalogSource
	pricing            port.DiskPricingSource
	reservationPricing port.ReservationPricingSource
	metrics            port.PlatformMetrics
	store              port.GraphStore
	findingContext     port.FindingContextReader
	utilisation        port.ReservationUtilisationWriter
	runs               port.SyncRunRecorder
	cfg                SyncConfig
	logger             zerolog.Logger
	now                func() time.Time // the run clock; tests pin it

	// managedRGInheritance maps each managed-RG id declared in the current crawl to
	// what its parent passes down (environment and own per-level tags). Set once per
	// Sync from the fetched resources; read by realOwnerStub so cost-only stubs in a
	// managed RG inherit the same way live inventory does. Nil outside a Sync run.
	managedRGInheritance map[string]model.ManagedRGParent
}

// NewSyncService builds a SyncService from its outbound ports and scope config.
func NewSyncService(az port.AzureSource, cost port.CostSource, reservation port.ReservationSource, reservationRecs port.ReservationRecommendationSource, benefitRecs port.BenefitRecommendationSource, advisorRecs port.AdvisorRecommendationSource, catalog port.CatalogSource, pricing port.DiskPricingSource, reservationPricing port.ReservationPricingSource, metrics port.PlatformMetrics, store port.GraphStore, findingContext port.FindingContextReader, utilisation port.ReservationUtilisationWriter, runs port.SyncRunRecorder, cfg SyncConfig, logger zerolog.Logger) *SyncService {
	return &SyncService{
		azure:              az,
		cost:               cost,
		reservation:        reservation,
		reservationRecs:    reservationRecs,
		benefitRecs:        benefitRecs,
		advisorRecs:        advisorRecs,
		catalog:            catalog,
		pricing:            pricing,
		reservationPricing: reservationPricing,
		metrics:            metrics,
		store:              store,
		findingContext:     findingContext,
		utilisation:        utilisation,
		runs:               runs,
		cfg:                cfg,
		logger:             logger,
		now:                time.Now,
	}
}

// Sync executes one inventory sync.
//
// Order: scope-coverage check (fail on empty) → fetch containers + resources →
// normalize + collision-guard → upsert tenant/subs/RGs/resources → archive-stale
// (guarded). The archive sweep runs only on a complete, non-error, non-empty
// crawl and is scoped to the subscriptions actually populated, so a subscription
// that dropped out of SP visibility is suppressed rather than mass-archived.
func (s *SyncService) Sync(ctx context.Context) (model.SyncResult, error) {
	run := model.SyncRun{ID: newRunID(), Timestamp: s.now().UTC(), TenantID: strings.ToLower(s.cfg.TenantID)}
	runLogger := s.logger.With().Str("sync_run_id", run.ID).Logger()
	runLogger.Info().Time("started_at", run.Timestamp).Msg("inventory sync starting")
	hierarchy := strings.Join(append([]string{model.LevelEnvironment}, s.cfg.Classification.Keys()...), " > ")
	runLogger.Info().Str("hierarchy", hierarchy).Msg("hierarchy: " + hierarchy)

	// 0. Hierarchy guard, before any other write: a graph built with another hierarchy
	//    cannot be mixed with this one. It records the signature on a fresh graph.
	if err := s.guardHierarchy(ctx, run.TenantID); err != nil {
		return model.SyncResult{}, err
	}

	// 1. Scope coverage — fail loud on an empty visible set; warn on missing.
	scope, err := s.checkScopeCoverage(ctx, runLogger)
	if err != nil {
		return model.SyncResult{}, err
	}

	// 2. Fetch the two firehoses. Containers first so RG nodes exist before
	//    resources attach to them.
	containers, err := s.azure.FetchContainers(ctx, s.cfg.MgmtGroup)
	if err != nil {
		return model.SyncResult{}, fmt.Errorf("fetching containers: %w", err)
	}
	resources, err := s.azure.FetchResources(ctx, s.cfg.MgmtGroup)
	if err != nil {
		return model.SyncResult{}, fmt.Errorf("fetching resources: %w", err)
	}
	// VMSS instances (computeresources) carry the VMSS disk relations. Fatal on failure,
	// before any write: no partial relation input under a green run.
	vmssInstances, err := s.azure.FetchVMSSInstances(ctx, s.cfg.MgmtGroup)
	if err != nil {
		return model.SyncResult{}, fmt.Errorf("fetching vmss instances: %w", err)
	}
	runLogger.Info().
		Int("subscriptions", len(containers.Subscriptions)).
		Int("resource_groups", len(containers.ResourceGroups)).
		Int("resources", len(resources)).
		Int("vmss_instances", len(vmssInstances)).
		Msg("arg crawl complete")
	relations := collectRelationEdges(resources, vmssInstances)

	// 3. Normalize keys + collision guard, then classify each resource
	//    (classification runs during inventory sync).
	resourceRows, resCollisions := model.NormalizeResources(resources)
	rgRows, rgCollisions := model.NormalizeResourceGroups(containers.ResourceGroups)
	logCollisions(runLogger, "AzureResource", resCollisions)
	logCollisions(runLogger, "ResourceGroup", rgCollisions)
	// Build the managed-RG inheritance map once and reuse it for
	// both live inventory (ClassifyResources) and the cost-only stub path
	// (realOwnerStub via s.managedRGInheritance): a resource in an AKS/Databricks-
	// managed RG inherits environment (and each level that has inherit_from_managed_rg)
	// from the parent that declares the RG.
	s.managedRGInheritance = model.BuildManagedRGInheritance(resources, s.cfg.Classification)
	model.ClassifyResources(resourceRows, resources, s.cfg.Classification, s.managedRGInheritance)
	logUnknownLevels(runLogger, s.cfg.Classification.Keys(), resourceRows)

	// 4. Upsert the hierarchy: tenant → subscriptions → resource groups →
	//    resources.
	if err := s.upsertHierarchy(ctx, scope, containers, rgRows, resourceRows, run, runLogger); err != nil {
		return model.SyncResult{}, err
	}

	// 4b. VM→disk attachment edges (the LUN mapping right-sizing joins on). Run after
	//     the hierarchy so both disk and VM nodes exist. Derived from the raw resources
	//     (the VM storageProfile), which Normalize drops.
	//     This slice stays VM-only: ingestDiskMetrics and right-sizing read VM data disks.
	attachments := model.CollectDiskAttachments(resources)
	vmDisks, err := s.store.UpsertDiskAttachments(ctx, model.DiskSourceVM, attachments, run)
	if err != nil {
		return model.SyncResult{}, fmt.Errorf("upserting disk attachments: %w", err)
	}
	logEdgeWrite(runLogger, "ATTACHES_DISK", model.DiskSourceVM, vmDisks)
	// Surface (don't drop) the count of managed disks no edge references, over the VM
	// and the VMSS instance edges (no silent cap). Computed purely in Go from
	// the in-memory crawl.
	allDisks := append(append([]model.DiskAttachmentEdge{}, attachments...), relations.vmssDisks...)
	edgeless := model.CountEdgelessManagedDisks(resources, allDisks)
	runLogger.Info().Int("disk_attachments", len(attachments)).
		Int("vmss_disk_attachments", len(relations.vmssDisks)).
		Int("edgeless_managed_disks", edgeless).Msg("disk attachment edges upserted")

	// 4c. Relation edges. Without --month they are written here; the VMSS
	//     OS disks exist only as cost-only stubs, which the cost pass creates, so an OS
	//     disk whose stub does not exist yet dangles (accepted). With
	//     --month they are written after the cost pass.
	if s.cfg.Month == "" {
		if err := s.writeRelationEdges(ctx, relations, run, runLogger); err != nil {
			return model.SyncResult{}, err
		}
	}

	// 5. Archive-stale — guarded. Skip entirely on an implausible zero;
	//    scope to the subscriptions this crawl actually populated.
	archiveScope := model.UniqueLowerSubscriptionIDs(resourceRows, rgRows)
	archived, err := s.reconcile(ctx, run, archiveScope, len(resourceRows), runLogger)
	if err != nil {
		return model.SyncResult{}, err
	}

	// 5b. ISF normalization — derive :ISFFamily nodes from the Capacity
	//     Catalogs API and link eligible compute via IN_ISF_FAMILY. Runs AFTER the
	//     hierarchy upsert because it needs VM nodes present, and is run on EVERY
	//     sync (not month-gated): ISF families are estate-STRUCTURE data (which SKUs
	//     a reservation flexes across), not cost data, so they should track the
	//     inventory, not the cost month. It is INDEPENDENT of the recommendation
	//     combined-batch / stale-sweep — :ISFFamily is its own node, not a
	//     :Recommendation — so it is not folded into that pass.
	//
	//     The catalog is region-keyed (a price/flexibility sheet, not per-sub data),
	//     so it is queried under ONE subscription: the first lowercased subscription
	//     from the containers crawl. A failure FAILS the sync LOUD (consistent with
	//     fail-loud); the hierarchy is already committed (Neo4j writes are not
	//     transactional across passes, same as the cost/recs passes), but the ISF
	//     families simply will not have been written/refreshed this run.
	if err := s.normalizeISF(ctx, containers.Subscriptions, runLogger); err != nil {
		return model.SyncResult{}, err
	}

	// 6. Census — the post-sync ground-truth log line.
	census, err := s.store.Census(ctx)
	if err != nil {
		return model.SyncResult{}, fmt.Errorf("reading census: %w", err)
	}
	runLogger.Info().
		Int("tenants", census.Tenants).
		Int("subscriptions", census.Subscriptions).
		Int("resource_groups", census.ResourceGroups).
		Int("live_resource_groups", census.LiveResourceGroups).
		Int("resources", census.Resources).
		Int("live_resources", census.LiveResources).
		Int("orphans", census.Orphans).
		Dur("duration", time.Since(run.Timestamp)).
		Msg("inventory sync complete")

	if census.Orphans > 0 {
		runLogger.Warn().Int("orphans", census.Orphans).
			Msg("resources with no CONTAINS parent detected; a containers/resources mismatch may be present")
	}

	// 7. Cost ingest + reconcile — only when a billing month is configured. The
	//    per-order amortization conservation flows out here so the recommendation
	//    pass (step 8) can file one reservation-waste finding per wasteful order.
	//
	//    The recommendation pass prices off recMonth: every cost-scaled saving
	//    (orphan, reservation estimator, disk right-sizing, reservation waste) would be
	//    understated by an in-progress month's month-to-date lines. When the requested
	//    month is in progress, recMonth is the last complete month and is ingested
	//    (and reconciled, fail-loud) too — FIRST, so the in-progress month's forecast
	//    reads a fresh previous-month reservation purchase record.
	var amortPerOrder []model.OrderConservation
	var estate model.Currency // the estate's billing currency; set by the cost pass
	var recMonth string
	var runChecks bool
	if s.cfg.Month != "" {
		var err error
		recMonth, err = recLookbackMonth(s.cfg.Month, run.Timestamp)
		if err != nil {
			return model.SyncResult{}, err
		}
		runLogger.Info().
			Str("sync_month", s.cfg.Month).
			Str("billing_period", recMonth).
			Msg("recommendation pass lookback month")
		// Findings describe the estate now, so only the newest complete month
		// may write, update or stale them. A past-month sync still loads its cost data.
		runChecks = recMonth == newestCompleteMonth(run.Timestamp)
		if !runChecks {
			runLogger.Info().
				Str("billing_period", recMonth).
				Msgf("recommendation checks skipped: %s is not the newest complete month", recMonth)
		}

		months := []string{s.cfg.Month}
		if recMonth != s.cfg.Month {
			months = []string{recMonth, s.cfg.Month}
		}
		// The first month records (or checks) the estate currency; the second is
		// checked against it, so a sync whose two months differ fails on the second.
		for _, month := range months {
			perOrder, ccy, err := s.ingestCost(ctx, run, month, containers.Subscriptions, runLogger)
			if err != nil {
				return model.SyncResult{}, err
			}
			estate = ccy
			if month == recMonth {
				amortPerOrder = perOrder
			}
		}
		// Relation edges after the cost pass, so the cost-only OS-disk stubs exist.
		if err := s.writeRelationEdges(ctx, relations, run, runLogger); err != nil {
			return model.SyncResult{}, err
		}
	}

	// 8. Recommendation ingest — only when a billing month is configured.
	//
	//    INVARIANT: the stale-sweep in UpsertRecommendations marks prior-run open
	//    findings stale for every kind whose checks all have a coverage record this run
	//    (the sweep rule). It MUST NOT run unless EVERY recommendation source for
	//    this run has successfully produced its findings — otherwise a producer that
	//    fails AFTER a sibling already swept would leave prior findings staled with no
	//    replacement. Therefore all producers fetch+build FIRST, and a SINGLE terminal
	//    upsert writes the combined batch exactly once at the end.
	//
	//    The seam is extensible: a new pass is appended here, before the single
	//    terminal upsert — never with its own upsert.
	//
	//    Runs only when recMonth is the newest complete month (step 7).
	//
	// Per-check coverage records, one per check that ran this pass. A check
	// that failed aborts the sync; one that did not run (no pricing source wired) adds no
	// record. Recorded on :SyncRun at the end of the sync.
	var coverage []model.Coverage
	var summary *model.RunSummary
	if runChecks {
		var recs []model.Recommendation

		// Orphan pass — unattached managed-disk findings, joined to the period's
		// actual cost (the saving is the disk's cost for that period).
		days := s.cfg.OrphanMinUnattachedDays
		if days <= 0 {
			days = 7
		}
		snapDays := s.cfg.OrphanMinSnapshotDays
		if snapDays <= 0 {
			snapDays = 30
		}
		orphan := NewOrphanService(s.store, OrphanConfig{MinUnattachedDays: days, MinSnapshotDays: snapDays, Estate: estate}, runLogger)
		orphanRecs, orphanCov, err := orphan.DetectOrphans(ctx, run, recMonth)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("detecting orphans: %w", err)
		}
		coverage = append(coverage, orphanCov...)
		runLogger.Info().
			Int("recommendations", len(orphanRecs)).
			Str("billing_period", recMonth).
			Msg("orphan detection complete")
		recs = append(recs, orphanRecs...)

		// Reservation/RI corroboration FETCH. The reservation-api
		// signal no longer EMITS :Recommendation nodes; its family-level NetSavings is
		// folded into the per-resource estimator findings as a cross-check. A fetch
		// failure aborts BEFORE any upsert, so no sweep runs on a truncated set.
		recSvc := NewReservationRecommendationService(s.reservationRecs, runLogger)
		ids := lowerSubscriptionIDs(containers.Subscriptions)
		resRows, err := recSvc.Fetch(ctx, ids, recMonth)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("fetching reservation corroboration: %w", err)
		}
		runLogger.Info().
			Int("reservation_rows", len(resRows)).
			Str("billing_period", recMonth).
			Msg("reservation corroboration fetch complete")

		// Benefit/SP pass — Azure's primary benefitRecommendations (savings-plan)
		// signal, transcribed into :Recommendation findings tagged with the currency
		// Azure reports (no FX); they are context, never summed into a headline. A
		// failure here aborts BEFORE any upsert, so no sweep runs on a truncated set.
		benefitSvc := NewBenefitRecommendationService(s.benefitRecs, runLogger)
		benefitRecs, benefitCov, err := benefitSvc.Recommend(ctx, run, ids, recMonth)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("recommending savings plans: %w", err)
		}
		coverage = append(coverage, benefitCov)
		runLogger.Info().
			Int("recommendations", len(benefitRecs)).
			Str("billing_period", recMonth).
			Msg("benefit recommendation ingest complete")
		recs = append(recs, benefitRecs...)

		// Per-resource reservation-savings pass. For every
		// uncovered VM/VMSS it applies the no-FX USD ratio to the resource's real billed
		// on-demand spend, then folds Azure's family-level reservation NetSavings into
		// each finding's detail_json as a cross-check (never summed into savings_amount).
		// These findings are the reservation-coverage PRIMARY for advisor precedence
		// (their TargetResourceID is a real resource_id, so ParseARMID resolves the sub).
		// Skipped when no reservation-pricing source is wired (e.g. inventory-only tests).
		var estimatorRecs []model.Recommendation
		if s.reservationPricing != nil {
			reservationSvc := NewReservationEstimateService(s.store, s.reservationPricing, estate, runLogger)
			rawEstimatorRecs, familyByResourceID, estimatorCov, derr := reservationSvc.DetectUnderReservedResources(ctx, run, recMonth)
			if derr != nil {
				return model.SyncResult{}, fmt.Errorf("detecting under-reserved resources: %w", derr)
			}
			coverage = append(coverage, estimatorCov)
			estimatorRecs, err = model.FoldReservationCorroboration(rawEstimatorRecs, resRows, familyByResourceID)
			if err != nil {
				return model.SyncResult{}, fmt.Errorf("folding reservation corroboration: %w", err)
			}
			runLogger.Info().
				Int("recommendations", len(estimatorRecs)).
				Str("billing_period", recMonth).
				Msg("per-resource reservation-savings recommendation ingest complete")
			recs = append(recs, estimatorRecs...)
		}

		// Advisor fallback + precedence pass. ONLY the RI + SP recs are
		// "primary" coverage signals; orphan recs are NOT part of the
		// precedence input. The advisor producer transcribes every active advisor
		// cost rec, then ResolveAdvisorPrecedence drops the ones a primary already
		// covers for the same (subscription, coverage-category). A fetch failure
		// aborts BEFORE the terminal upsert, so no sweep runs on a truncated set.
		primaryRecs := append([]model.Recommendation{}, estimatorRecs...)
		primaryRecs = append(primaryRecs, benefitRecs...)

		advisorSvc := NewAdvisorRecommendationService(s.advisorRecs, runLogger)
		advisorRecsBuilt, advisorCov, err := advisorSvc.Recommend(ctx, run, s.cfg.MgmtGroup, recMonth)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("recommending advisor fallback: %w", err)
		}
		coverage = append(coverage, advisorCov) // counted before precedence drops covered rows.
		emitted := model.ResolveAdvisorPrecedence(primaryRecs, advisorRecsBuilt)
		runLogger.Info().
			Int("recommendations", len(advisorRecsBuilt)).
			Int("emitted", len(emitted)).
			Int("suppressed", len(advisorRecsBuilt)-len(emitted)).
			Str("billing_period", recMonth).
			Msg("advisor fallback recommendation ingest complete")
		recs = append(recs, emitted...)

		// Reservation-waste pass. Builds one finding per order with
		// waste > 0 from the per-order amortization conservation computed in step 7.
		// A build error returns BEFORE the single terminal upsert (abort-before-write),
		// so no stale-sweep runs on a truncated batch.
		wasteSvc := NewReservationWasteService(estate, s.cfg.ReservationLowUsePct, runLogger)
		wasteRecs, wasteCov, err := wasteSvc.Build(ctx, run, recMonth, amortPerOrder)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("building reservation-waste recommendations: %w", err)
		}
		coverage = append(coverage, wasteCov)
		runLogger.Info().
			Int("recommendations", len(wasteRecs)).
			Str("billing_period", recMonth).
			Msg("reservation-waste recommendation ingest complete")
		recs = append(recs, wasteRecs...)

		// Disk re-tier pass. Joins disk specs + :DiskMetric + caching +
		// :CostLine and prices the cheapest of a smaller v1 tier, v2, Standard SSD and
		// Standard HDD via the retail sheets, one disk-retier finding per disk. A
		// pricing/derivation error aborts BEFORE the terminal upsert (abort-before-write),
		// so no stale-sweep runs on a truncated batch. Skipped when no pricing source is
		// wired (e.g. inventory-only tests).
		if s.pricing != nil {
			// Disk metrics ingest. Pull Azure Monitor platform disk
			// metrics for the in-scope DATA-disk attachments and persist them as
			// :DiskMetric BEFORE DetectRetier reads the candidate set below — a disk with
			// no metric from this run is skipped (no-metric) by the re-tier check. Guarded
			// on a wired metrics source (skipped in inventory-only tests). Runs in the same
			// run as the rightsize read.
			if s.metrics != nil {
				if err := s.ingestDiskMetrics(ctx, run, attachments, runLogger); err != nil {
					return model.SyncResult{}, err
				}
			}

			// The re-tier window length is the window the ingest above fetched the hourly
			// series over. Rounded up: a longer window prices more hours at the cap, which
			// errs high. Only this run's metrics are read (DiskRightsizeCandidates filters
			// on as_of_run), so every series was fetched over this window.
			w := s.diskMetricWindow(run.Timestamp)
			rightsizeSvc := NewRightsizeService(s.store, s.pricing, RightsizeConfig{
				IOPSThresholdPct:      s.cfg.RightsizeIOPSThresholdPct,
				CacheIOPSThresholdPct: s.cfg.RightsizeCacheIOPSThresholdPct,
				IOWindowHours:         int(math.Ceil(w.To.Sub(w.From).Hours())),
				Estate:                estate,
			}, runLogger)
			retierRecs, retierCov, err := rightsizeSvc.DetectRetier(ctx, run, recMonth)
			if err != nil {
				return model.SyncResult{}, fmt.Errorf("detecting disk re-tier: %w", err)
			}
			coverage = append(coverage, retierCov)
			runLogger.Info().
				Int("recommendations", len(retierRecs)).
				Str("billing_period", recMonth).
				Msg("disk re-tier recommendation ingest complete")
			recs = append(recs, retierRecs...)
		}

		// Enrichment pass: the per-resource
		// findings get their target's bill and commitment line counts in detail_json,
		// then the bill guard fails the sync, before any write, if a saving exceeds its
		// basis. New enrichments extend this pass rather than adding their own. Every
		// finding gets KeptByTag from its target's azurecostmap tag, and each
		// unknown azurecostmap flag on a crawled resource is warned about once.
		inv := model.NewFindingInventory(resources, relations.managesRG)
		for _, w := range inv.SteeringWarnings {
			runLogger.Warn().Str("resource_id", w.ResourceID).Str("flag", w.Flag).
				Msg("unknown azurecostmap tag flag ignored")
		}
		contexts := map[string]model.FindingContext{}
		if ids := model.FindingContextIDs(recs); len(ids) > 0 {
			if contexts, err = s.findingContext.FindingContext(ctx, recMonth, ids); err != nil {
				return model.SyncResult{}, fmt.Errorf("reading finding context: %w", err)
			}
		}
		if recs, err = model.EnrichFindings(recs, contexts, inv); err != nil {
			return model.SyncResult{}, fmt.Errorf("enriching findings: %w", err)
		}
		if err := model.CheckBillGuard(recs); err != nil {
			return model.SyncResult{}, fmt.Errorf("checking savings against their basis: %w", err)
		}

		// Single terminal upsert: the combined batch is written exactly once, so the
		// stale-sweep runs only after every producer above has succeeded. Unbalanced
		// records are dropped first, so their kinds are not swept.
		coverage = balancedCoverage(runLogger, coverage)
		// The change baseline is read before the upsert, so a failure here writes
		// nothing.
		prev, err := s.runs.PreviousRun(ctx)
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("reading previous run summary: %w", err)
		}
		changes, err := s.store.UpsertRecommendations(ctx, recs, run, model.SweepKinds(coverage))
		if err != nil {
			return model.SyncResult{}, fmt.Errorf("upserting recommendations: %w", err)
		}
		recordCoverage(runLogger, recMonth, coverage)
		// The findings are committed: a summary failure is logged and the run is still
		// recorded (coverage, no summary), so it does not cost the run its coverage.
		if summary, err = s.runSummary(ctx, prev, changes, estate); err != nil {
			runLogger.Error().Err(err).Msg("run summary not recorded")
		}
	}

	// 9. :SyncRun — every sync records one, after the findings
	//    upsert. Not atomic with it: a failure here fails the sync loudly. A run whose
	//    checks did not run records no coverage and no change summary.
	run.BillingPeriod, run.ChecksRan = recMonth, runChecks
	if err := s.runs.RecordRun(ctx, run, coverage, summary); err != nil {
		return model.SyncResult{}, fmt.Errorf("recording sync run: %w", err)
	}

	return model.SyncResult{
		Run:            run,
		Subscriptions:  len(containers.Subscriptions),
		ResourceGroups: len(rgRows),
		Resources:      len(resourceRows),
		Archived:       archived,
		Census:         census,
		Summary:        summary,
	}, nil
}

// runSummary builds the change summary of a run whose checks ran:
// prev is the newest earlier run that carries a summary (nil = first run), the headline
// is model.Headline over the open findings read back after the upsert and sweep (so open
// findings of kinds this run did not sweep still count). Amounts are in estate.
func (s *SyncService) runSummary(ctx context.Context, prev *model.PreviousRun, changes model.ChangeSet, estate model.Currency) (*model.RunSummary, error) {
	open, err := s.runs.OpenFindings(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading open findings for the run summary: %w", err)
	}
	summary, err := model.BuildRunSummary(prev, changes, open, estate)
	if err != nil {
		return nil, fmt.Errorf("building run summary: %w", err)
	}
	return &summary, nil
}

// checkScopeCoverage enumerates SP-visible subscriptions and compares to the
// expected set. Warns on missing, fails on empty.
func (s *SyncService) checkScopeCoverage(ctx context.Context, logger zerolog.Logger) (model.ScopeCoverage, error) {
	visible, err := s.azure.ListSubscriptions(ctx)
	if err != nil {
		return model.ScopeCoverage{}, fmt.Errorf("enumerating visible subscriptions: %w", err)
	}

	cov := model.ComputeScopeCoverage(visible, s.cfg.ExpectedSubscriptions, s.cfg.DenySubscriptions)
	if cov.Empty() {
		return model.ScopeCoverage{}, fmt.Errorf("scope-coverage check failed: the service principal can see no subscriptions (after denylist) — inventory would be silently empty")
	}
	if len(cov.Missing) > 0 {
		logger.Warn().
			Strs("missing_subscriptions", cov.Missing).
			Int("visible", len(cov.Visible)).
			Msg("scope-coverage: expected subscriptions are not visible to the service principal; their inventory will be suppressed, not archived")
	}
	if len(cov.Unexpected) > 0 {
		logger.Info().
			Strs("unexpected_subscriptions", cov.Unexpected).
			Msg("scope-coverage: subscriptions visible that were not in the expected set")
	}
	logger.Info().Int("visible_subscriptions", len(cov.Visible)).Msg("scope-coverage check passed")
	return cov, nil
}

// upsertHierarchy writes tenant, subscriptions, resource groups, and resources in
// dependency order. Subscriptions come from the containers crawl (their
// authoritative state is enriched from the SP-visible enumeration where
// available).
func (s *SyncService) upsertHierarchy(
	ctx context.Context,
	scope model.ScopeCoverage,
	containers *model.Containers,
	rgRows []model.ResourceGroupNode,
	resourceRows []model.ResourceNode,
	run model.SyncRun,
	logger zerolog.Logger,
) error {
	tenantID := strings.ToLower(s.cfg.TenantID)
	if err := s.store.UpsertTenant(ctx, model.TenantNode{TenantID: tenantID, Name: s.cfg.MgmtGroup}); err != nil {
		return fmt.Errorf("upserting tenant: %w", err)
	}

	subRows := subscriptionRows(containers.Subscriptions, scope)
	if err := s.store.UpsertSubscriptions(ctx, tenantID, subRows); err != nil {
		return fmt.Errorf("upserting subscriptions: %w", err)
	}
	if err := s.store.UpsertResourceGroups(ctx, rgRows, run); err != nil {
		return fmt.Errorf("upserting resource groups: %w", err)
	}
	if err := s.store.UpsertResources(ctx, resourceRows, run); err != nil {
		return fmt.Errorf("upserting resources: %w", err)
	}
	logger.Info().
		Int("subscriptions", len(subRows)).
		Int("resource_groups", len(rgRows)).
		Int("resources", len(resourceRows)).
		Msg("graph upsert complete")
	return nil
}

// subscriptionRows builds Subscription nodes from the containers crawl, enriching
// each with the state from the SP-visible enumeration when known.
func subscriptionRows(containers []model.SubscriptionContainer, scope model.ScopeCoverage) []model.SubscriptionNode {
	visibleState := scope.States
	rows := make([]model.SubscriptionNode, 0, len(containers))
	for _, c := range containers {
		id := strings.ToLower(c.SubscriptionID)
		state := ""
		if st, ok := visibleState[id]; ok {
			state = st
		}
		rows = append(rows, model.SubscriptionNode{
			SubscriptionID: id,
			Name:           c.Name,
			State:          state,
			IDRaw:          c.IDRaw,
		})
	}
	return rows
}

// lowerSubscriptionIDs extracts the lowercased subscription ids from the
// containers crawl, for fanning the reservation-recommendation fetch out per
// subscription.
func lowerSubscriptionIDs(subs []model.SubscriptionContainer) []string {
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, strings.ToLower(s.SubscriptionID))
	}
	return ids
}

// reconcile runs archive-stale with two guards: it refuses to archive on an
// implausible zero-resource crawl (a likely partial/errored fetch that slipped
// through), and scopes the sweep to the subscriptions actually populated.
func (s *SyncService) reconcile(ctx context.Context, run model.SyncRun, scope []string, resourceCount int, logger zerolog.Logger) (model.ArchiveResult, error) {
	if resourceCount == 0 {
		logger.Warn().Msg("reconcile skipped: crawl returned zero resources (implausible for a populated estate); not archiving to avoid mass-archive on a partial crawl")
		return model.ArchiveResult{}, nil
	}
	if len(scope) == 0 {
		logger.Warn().Msg("reconcile skipped: no subscriptions in archive scope")
		return model.ArchiveResult{}, nil
	}

	result, err := s.store.ArchiveStale(ctx, run, scope)
	if err != nil {
		return model.ArchiveResult{}, fmt.Errorf("archiving stale nodes: %w", err)
	}
	logger.Info().
		Int("archived_resources", result.Resources).
		Int("archived_resource_groups", result.ResourceGroups).
		Strs("scope", scope).
		Msg("archive-stale reconciliation complete")
	return result, nil
}

// normalizeISF runs the ISF pass: it picks the catalog query
// subscription (the first lowercased subscription from the containers crawl) and
// delegates to ISFService. With no subscriptions it is a clean no-op — there is
// nothing to query the region-keyed catalog under.
func (s *SyncService) normalizeISF(ctx context.Context, subs []model.SubscriptionContainer, logger zerolog.Logger) error {
	ids := lowerSubscriptionIDs(subs)
	if len(ids) == 0 {
		logger.Info().Msg("isf pass skipped: no subscriptions to query the catalog under")
		return nil
	}
	isf := NewISFService(s.catalog, s.store, logger)
	if err := isf.Sync(ctx, ids[0]); err != nil {
		return fmt.Errorf("normalizing isf: %w", err)
	}
	return nil
}

// ingestDiskMetrics pulls Azure Monitor platform disk metrics for the run's in-scope
// DATA-disk attachments and writes them as :DiskMetric in ONE terminal upsert.
//
// OS disks (LUN < 0) are filtered out: right-sizing never evaluates them, and querying
// them would double the Monitor request volume. On no targets it logs and skips (no
// spurious call). A transport/permission/decode error from the metrics source ABORTS
// the sync BEFORE any write (abort-before-write, like the sibling recommendation
// producers) — so an SP missing Monitor Reader fails the run loud rather than silently
// leaving both disk views structurally empty. A per-target no-data condition is NOT
// such an error: the adapter drops that target, so a deallocated VM does not abort.
//
// MANDATORY key stamp: the adapter leaves Key/AsOfRun zero by contract. Each metric's
// Key is stamped from model.DiskMetricKey and AsOfRun from run.ID BEFORE the upsert —
// without it every metric MERGEs on key="" and collapses to one node (a shared-key
// MERGE is last-write-wins).
func (s *SyncService) ingestDiskMetrics(ctx context.Context, run model.SyncRun, attachments []model.DiskAttachmentEdge, logger zerolog.Logger) error {
	targets := make([]port.DiskMetricTarget, 0, len(attachments))
	for _, a := range attachments {
		if a.LUN < 0 {
			continue // OS disk — never a right-sizing candidate.
		}
		targets = append(targets, port.DiskMetricTarget{
			DiskResourceID: a.DiskResourceID,
			VMResourceID:   a.VMResourceID,
			LUN:            a.LUN,
		})
	}
	if len(targets) == 0 {
		logger.Info().Msg("disk metrics ingest skipped: no data-disk attachments in scope")
		return nil
	}

	window := s.diskMetricWindow(run.Timestamp)

	metrics, err := s.metrics.DiskMetrics(ctx, targets, window)
	if err != nil {
		return fmt.Errorf("collecting disk metrics: %w", err)
	}
	// Stamp identity + run scope before the upsert (see the key-stamp note above).
	for i := range metrics {
		metrics[i].Key = model.DiskMetricKey(metrics[i].ResourceID, metrics[i].LUN, metrics[i].Window)
		metrics[i].AsOfRun = run.ID
	}
	if err := s.store.UpsertDiskMetrics(ctx, metrics, run); err != nil {
		return fmt.Errorf("upserting disk metrics: %w", err)
	}
	logger.Info().
		Int("targets", len(targets)).
		Int("metrics", len(metrics)).
		Str("window", window.Label).
		Str("billing_period", s.cfg.Month).
		Msg("disk metrics ingest complete")
	return nil
}

// diskMetricWindow is the run's disk-metrics window: metricWindow with the configured
// lookback and settle horizon, unset (<= 0) values defaulting to 14 and 3 days. Both the
// metrics ingest and the re-tier window length read it, so they cannot disagree.
func (s *SyncService) diskMetricWindow(now time.Time) port.MetricWindow {
	lookbackDays := s.cfg.MetricsLookbackDays
	if lookbackDays <= 0 {
		lookbackDays = 14
	}
	settleDays := s.cfg.SettleHorizonDays
	if settleDays <= 0 {
		settleDays = 3
	}
	return metricWindow(now, lookbackDays, settleDays)
}

// metricWindow builds the settled disk-metrics lookback window. The window ends at
// now - settleDays (the trailing days are too recent to have settled) and
// spans lookbackDays back from that end; the label is "P<lookbackDays>D" (e.g. P14D),
// which is persisted on :DiskMetric. The end is truncated to the hour so the
// PT1H I/O buckets line up with the window and the hourly series' io_start is From; for
// whole-hour lookbacks From is then hour-aligned too. It is pure (now is passed in — the
// caller supplies run.Timestamp — so there is no Clock seam) and unit-tested directly.
func metricWindow(now time.Time, lookbackDays, settleDays float64) port.MetricWindow {
	to := now.UTC().Add(-time.Duration(settleDays * float64(24*time.Hour))).Truncate(time.Hour)
	from := to.Add(-time.Duration(lookbackDays * float64(24*time.Hour)))
	return port.MetricWindow{
		From:  from,
		To:    to,
		Label: fmt.Sprintf("P%dD", int(lookbackDays)),
	}
}

// recLookbackMonth returns the billing month (YYYY-MM) the recommendation pass prices
// against. A sync of the in-progress calendar month (month == now's UTC month) has only
// month-to-date cost lines, which would understate every cost-scaled saving, so it is
// replaced by the last complete month. Any other month is returned unchanged. Pure (now
// is passed in — the caller supplies run.Timestamp), like metricWindow.
func recLookbackMonth(month string, now time.Time) (string, error) {
	m, err := time.Parse("2006-01", month)
	if err != nil {
		return "", fmt.Errorf("parsing sync month %q: %w", month, err)
	}
	now = now.UTC()
	current := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if !m.Equal(current) {
		return month, nil
	}
	return newestCompleteMonth(now), nil
}

// newestCompleteMonth returns the calendar month (YYYY-MM) before now's UTC month: the
// newest month that has fully ended at now. Pure (the caller supplies run.Timestamp).
func newestCompleteMonth(now time.Time) string {
	now = now.UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0).Format("2006-01")
}

// relationEdges holds the relation slices collected once from the crawl.
// vmssDisks is kept apart from the VM attachments: ingestDiskMetrics and right-sizing
// read the VM slice only.
type relationEdges struct {
	hasNIC, usesPublicIP, privateLinkTo, hasNodePool, managesRG []model.RelationEdge
	inLBPool                                                    []model.LBPoolEdge
	vmssDisks                                                   []model.DiskAttachmentEdge
}

func collectRelationEdges(resources []model.Resource, instances []model.VMSSInstance) relationEdges {
	var rel relationEdges
	rel.hasNIC, rel.usesPublicIP = model.CollectNICEdges(resources)
	rel.inLBPool = model.CollectLBPoolEdges(resources)
	rel.privateLinkTo = model.CollectPrivateLinkEdges(resources)
	rel.hasNodePool = model.CollectNodePoolEdges(resources)
	rel.managesRG = model.CollectManagesRGEdges(resources)
	rel.vmssDisks = model.CollectVMSSDiskAttachments(instances)
	return rel
}

// writeRelationEdges writes every relation family and logs each one's
// sent / written / dangling. A write error aborts the sync (fail loud).
func (s *SyncService) writeRelationEdges(ctx context.Context, rel relationEdges, run model.SyncRun, logger zerolog.Logger) error {
	writes := []struct {
		edgeType, source string
		write            func() (model.EdgeWriteResult, error)
	}{
		{"HAS_NIC", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertHasNIC(ctx, rel.hasNIC, run) }},
		{"USES_PUBLIC_IP", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertUsesPublicIP(ctx, rel.usesPublicIP, run) }},
		{"IN_LB_POOL", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertInLBPool(ctx, rel.inLBPool, run) }},
		{"PRIVATE_LINK_TO", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertPrivateLinkTo(ctx, rel.privateLinkTo, run) }},
		{"HAS_NODE_POOL", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertHasNodePool(ctx, rel.hasNodePool, run) }},
		{"MANAGES_RG", "", func() (model.EdgeWriteResult, error) { return s.store.UpsertManagesRG(ctx, rel.managesRG, run) }},
		{"ATTACHES_DISK", model.DiskSourceVMSSInstance, func() (model.EdgeWriteResult, error) {
			return s.store.UpsertDiskAttachments(ctx, model.DiskSourceVMSSInstance, rel.vmssDisks, run)
		}},
	}
	for _, w := range writes {
		res, err := w.write()
		if err != nil {
			return fmt.Errorf("writing %s edges: %w", w.edgeType, err)
		}
		logEdgeWrite(logger, w.edgeType, w.source, res)
	}
	return nil
}

// balancedCoverage drops every record whose outcomes do not sum to its examined count,
// logging the error. A counting bug must not abort the sync or block real findings; a
// check without a record leaves its prior findings untouched.
func balancedCoverage(logger zerolog.Logger, coverage []model.Coverage) []model.Coverage {
	kept := make([]model.Coverage, 0, len(coverage))
	for _, c := range coverage {
		if err := c.Balanced(); err != nil {
			logger.Error().Err(err).Str("check", c.Check).Msg("coverage record dropped")
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// recordCoverage logs one line per check coverage record; the records are
// persisted on :SyncRun by RecordRun at the end of the sync.
func recordCoverage(logger zerolog.Logger, billingPeriod string, coverage []model.Coverage) {
	for _, c := range coverage {
		ev := logger.Info().Str("check", c.Check).
			Str("billing_period", billingPeriod).
			Int("examined", c.Examined).
			Int("flagged", c.Flagged).
			Int("not_flagged", c.NotFlagged)
		for _, sk := range c.Skipped {
			ev = ev.Int("skipped_"+sk.Reason, sk.Count)
		}
		ev.Msg("check coverage")
	}
}

func logEdgeWrite(logger zerolog.Logger, edgeType, source string, res model.EdgeWriteResult) {
	ev := logger.Info().Str("edge_type", edgeType)
	if source != "" {
		ev = ev.Str("source", source)
	}
	ev.Int("sent", res.Sent).Int("written", res.Written).Int("dangling", res.Dangling()).Msg("relation edges written")
}

// logCollisions emits one warning per collision. label distinguishes the node
// kind in the log.
func logCollisions(logger zerolog.Logger, label string, collisions []model.Collision) {
	for _, c := range collisions {
		logger.Warn().
			Str("kind", label).
			Str("lowercased_key", c.Key).
			Str("first_id_raw", c.FirstRaw).
			Str("colliding_id_raw", c.OtherRaw).
			Msg("two distinct ARM ids collide on the lowercased key; keeping the first, skipping the second (not merging)")
	}
}

// newRunID mints a random 128-bit sync run id, hex-encoded. crypto/rand makes
// collisions across concurrent or rapid successive runs negligible.
func newRunID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read on a healthy system does not fail; fall back to a
		// timestamp-derived id so a sync never aborts purely on entropy.
		return fmt.Sprintf("ts-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// guardHierarchy compares the configured hierarchy signature (env_tag_key and the
// ordered level keys) with the one the graph records:
//   - recorded and different in any way (key order, name or count, or env_tag_key):
//     refuse;
//   - none recorded but the graph already holds resources (built before signatures
//     were recorded): refuse;
//   - none recorded on an empty graph: record it, before any other write, so a first
//     sync that fails later is still guarded and a same-config rerun passes.
func (s *SyncService) guardHierarchy(ctx context.Context, tenantID string) error {
	want := s.cfg.Classification.Signature()
	state, err := s.runs.HierarchyState(ctx)
	if err != nil {
		return fmt.Errorf("reading recorded hierarchy: %w", err)
	}
	const fix = `wipe the graph and re-sync every month (see docs/tagging.md "Changing the hierarchy")`
	switch {
	case state.Found && state.Recorded.Equal(want):
		return nil
	case state.Found:
		var diffs []string
		if !slices.Equal(state.Recorded.Keys, want.Keys) {
			diffs = append(diffs, fmt.Sprintf("graph has %v, config has %v", state.Recorded.Keys, want.Keys))
		}
		if state.Recorded.EnvTagKey != want.EnvTagKey {
			diffs = append(diffs, fmt.Sprintf("graph has env_tag_key %q, config has %q", state.Recorded.EnvTagKey, want.EnvTagKey))
		}
		return fmt.Errorf("hierarchy changed: %s; %s", strings.Join(diffs, "; "), fix)
	case state.HasResources:
		return errors.New(`graph was built without a recorded hierarchy; wipe and re-sync every month (see docs/tagging.md "Changing the hierarchy")`)
	}
	if err := s.runs.RecordHierarchy(ctx, tenantID, want); err != nil {
		return fmt.Errorf("recording hierarchy: %w", err)
	}
	return nil
}

// logUnknownLevels emits, after classification, one WARN per hierarchy level that has
// any resource classified 'unknown' (no tag and no fallback). It must trend to ~0; a
// level near 100% usually means a mistyped tag key.
func logUnknownLevels(logger zerolog.Logger, keys []string, rows []model.ResourceNode) {
	for i, key := range keys {
		unknown := 0
		for _, r := range rows {
			if i < len(r.Hierarchy) && r.Hierarchy[i] == model.GroupUnknown {
				unknown++
			}
		}
		if unknown == 0 {
			continue
		}
		pct := float64(unknown) / float64(len(rows)) * 100
		logger.Warn().
			Str("dimension", key).
			Int("unknown", unknown).
			Int("total", len(rows)).
			Float64("pct", round2(pct)).
			Msgf("level=%s unknown=%d of %d resources (%.1f%%)", key, unknown, len(rows), pct)
	}
}
