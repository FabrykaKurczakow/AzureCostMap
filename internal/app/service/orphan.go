package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
)

// defaultMinUnattachedDays is the orphan-disk age threshold applied when the
// configured value is unset (<= 0): a disk must have been unattached at least this
// many days before it is flagged.
const defaultMinUnattachedDays = 7

// defaultMinSnapshotDays is the snapshot age threshold applied when the configured
// value is unset (<= 0): a snapshot must have existed at least this many days before
// age alone flags it (a Premium-tier snapshot is flagged regardless of age).
const defaultMinSnapshotDays = 30

// OrphanConfig tunes orphan detection. MinUnattachedDays is the minimum number of
// days a managed disk must have been unattached before it is flagged; a value <= 0
// applies the default (7). MinSnapshotDays is the minimum number of days a snapshot
// must have existed before age alone flags it; a Premium snapshot is flagged
// regardless of age; a value <= 0 applies the default (30). Estate is the estate's
// billing currency: every candidate's cost lines must be in it, and a candidate with
// no cost lines saves zero in it.
type OrphanConfig struct {
	MinUnattachedDays float64
	MinSnapshotDays   float64
	Estate            model.Currency
}

// OrphanService derives unattached managed-disk orphan recommendations from the
// inventory graph. It depends only on the GraphStore outbound port.
type OrphanService struct {
	store  port.GraphStore
	cfg    OrphanConfig
	logger zerolog.Logger
}

// NewOrphanService builds an OrphanService from the graph store and its tuning
// config (constructor injection).
func NewOrphanService(store port.GraphStore, cfg OrphanConfig, logger zerolog.Logger) *OrphanService {
	return &OrphanService{store: store, cfg: cfg, logger: logger}
}

// orphanDetail is the per-recommendation detail_json payload. Marshaled (never
// string-concatenated) so the JSON is always well-formed.
type orphanDetail struct {
	ManagedBy               string  `json:"managed_by"`
	DiskState               string  `json:"disk_state"`
	LastOwnershipUpdateTime string  `json:"last_ownership_update_time"`
	UnattachedDays          float64 `json:"unattached_days"`
	CostLineCount           int     `json:"cost_line_count"`
	Guidance                string  `json:"guidance"`
}

// DetectOrphans scans the graph's orphan candidate types and returns one
// :Recommendation per finding. It emits four kinds of orphan finding: an unattached
// managed disk past its age threshold (default 7 days), an unassociated public IP,
// an empty load balancer, and a stale-or-premium managed-disk snapshot (a snapshot
// past its age threshold (default 30 days), or any Premium-tier snapshot regardless
// of age). It does NOT persist anything (no UpsertRecommendations call) and does NOT
// set Status — the writer owns the supersede-by-run lifecycle.
//
// Each finding's saving is the SUM of its actual cost lines, computed through
// model.Money so a currency mismatch across lines FAILS LOUD (returns the wrapped
// ErrCurrencyMismatch) rather than silently picking one currency.
//
// It also returns one coverage record per orphan check, in the order
// orphan-disk, orphan-public-ip, orphan-load-balancer, orphan-snapshot. Examined = the
// live resources of that type the store returns; each is flagged (a finding) or not
// flagged. The orphan checks have no skip reasons.
//
// Future work: cross-check candidates against Azure Advisor's own unattached-disk
// findings before emitting.
func (s *OrphanService) DetectOrphans(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, []model.Coverage, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("context cancelled: %w", err)
	}

	recs, diskCov, err := s.detectDisks(ctx, run, billingPeriod)
	if err != nil {
		return nil, nil, err
	}

	pipRecs, pipCov, err := s.detectPublicIPs(ctx, run, billingPeriod)
	if err != nil {
		return nil, nil, err
	}
	recs = append(recs, pipRecs...)

	lbRecs, lbCov, err := s.detectLoadBalancers(ctx, run, billingPeriod)
	if err != nil {
		return nil, nil, err
	}
	recs = append(recs, lbRecs...)

	snapRecs, snapCov, err := s.detectSnapshots(ctx, run, billingPeriod)
	if err != nil {
		return nil, nil, err
	}
	recs = append(recs, snapRecs...)

	return recs, []model.Coverage{diskCov, pipCov, lbCov, snapCov}, nil
}

// detectDisks returns one :Recommendation per unattached managed disk past the age
// threshold, joined to the period's actual cost, and the orphan-disk coverage record.
func (s *OrphanService) detectDisks(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, model.Coverage, error) {
	threshold := s.cfg.MinUnattachedDays
	if threshold <= 0 {
		threshold = defaultMinUnattachedDays
	}

	candidates, err := s.store.OrphanDiskCandidates(ctx, billingPeriod)
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("fetching orphan disk candidates: %w", err)
	}

	now := run.Timestamp
	recs := make([]model.Recommendation, 0, len(candidates))
	tally := model.NewCoverageTally(model.CheckOrphanDisk)
	for _, c := range candidates {
		// The store pre-filters to type='microsoft.compute/disks', so the literal is
		// the type for every candidate; the predicate re-applies the unattached /
		// excluded-state / ASR carve-outs.
		if !model.IsOrphanDiskCandidate("microsoft.compute/disks", c.DiskState, c.Name) {
			tally.Pass()
			continue
		}

		days, ok := model.UnattachedAgeDays(c.LastOwnershipUpdateTime, c.FirstSeenAt, now)
		if !ok || days < threshold {
			tally.Pass()
			continue
		}

		savings, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.cfg.Estate)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("summing disk cost for %s: %w", c.ResourceID, err)
		}

		detailBytes, err := json.Marshal(orphanDetail{
			ManagedBy:               c.ManagedBy,
			DiskState:               c.DiskState,
			LastOwnershipUpdateTime: c.LastOwnershipUpdateTime,
			UnattachedDays:          days,
			CostLineCount:           len(c.CostAmounts),
			Guidance:                "advisory only: snapshot the disk, verify no dependency, then delete (irreversible)",
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling orphan detail for %s: %w", c.ResourceID, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              model.RecommendationKey(model.KindOrphan, c.ResourceID),
			Kind:             model.KindOrphan,
			TargetResourceID: c.ResourceID,
			Savings:          savings,
			Currency:         currency,
			Source:           model.SourceGraph,
			Lookback:         billingPeriod,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(candidates)), nil
}

// publicIPDetail is the detail_json payload for an unassociated public-IP finding.
type publicIPDetail struct {
	SKUName       string `json:"sku_name"`
	CostLineCount int    `json:"cost_line_count"`
	Guidance      string `json:"guidance"`
}

// loadBalancerDetail is the detail_json payload for an empty load-balancer finding.
type loadBalancerDetail struct {
	CostLineCount int    `json:"cost_line_count"`
	Guidance      string `json:"guidance"`
}

// snapshotDetail is the detail_json payload for a stale-or-premium snapshot finding.
type snapshotDetail struct {
	TimeCreated   string  `json:"time_created"`
	SKUTier       string  `json:"sku_tier"`
	SourceDiskID  string  `json:"source_disk_id"`
	AgeDays       float64 `json:"age_days"`
	CostLineCount int     `json:"cost_line_count"`
	Guidance      string  `json:"guidance"`
}

// detectPublicIPs returns one :Recommendation per unassociated public IP, joined to
// the period's actual cost. The store returns ALL public IPs; the predicate re-gates
// each on type+unassociated so only genuine orphans are emitted. Each saving is the
// SUM of the IP's actual cost lines through model.Money (fail-loud on a currency
// mismatch). It sets no Status — the writer owns the lifecycle.
func (s *OrphanService) detectPublicIPs(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, model.Coverage, error) {
	candidates, err := s.store.OrphanPublicIPCandidates(ctx, billingPeriod)
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("fetching orphan public-ip candidates: %w", err)
	}

	recs := make([]model.Recommendation, 0, len(candidates))
	tally := model.NewCoverageTally(model.CheckOrphanPublicIP)
	for _, c := range candidates {
		if !model.IsUnassociatedPublicIP("microsoft.network/publicipaddresses", c.Unassociated) {
			tally.Pass()
			continue
		}

		savings, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.cfg.Estate)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("summing public-ip cost for %s: %w", c.ResourceID, err)
		}

		detailBytes, err := json.Marshal(publicIPDetail{
			SKUName:       c.SKUName,
			CostLineCount: len(c.CostAmounts),
			Guidance:      "advisory only: confirm the address is not reserved for failover, then dissociate/delete",
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling public-ip detail for %s: %w", c.ResourceID, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              model.RecommendationKey(model.KindOrphan, c.ResourceID),
			Kind:             model.KindOrphan,
			TargetResourceID: c.ResourceID,
			Savings:          savings,
			Currency:         currency,
			Source:           model.SourceGraph,
			Lookback:         billingPeriod,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(candidates)), nil
}

// detectLoadBalancers returns one :Recommendation per empty load balancer, joined to
// the period's actual cost. The store returns ALL load balancers; the predicate
// re-gates each on type+empty so only genuine orphans are emitted. Each saving is the
// SUM of the LB's actual cost lines through model.Money (fail-loud on a currency
// mismatch). It sets no Status — the writer owns the lifecycle.
func (s *OrphanService) detectLoadBalancers(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, model.Coverage, error) {
	candidates, err := s.store.OrphanLoadBalancerCandidates(ctx, billingPeriod)
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("fetching orphan load-balancer candidates: %w", err)
	}

	recs := make([]model.Recommendation, 0, len(candidates))
	tally := model.NewCoverageTally(model.CheckOrphanLoadBalancer)
	for _, c := range candidates {
		if !model.IsEmptyLoadBalancer("microsoft.network/loadbalancers", c.BackendPoolCount, c.InboundRuleCount, c.OutboundRuleCount) {
			tally.Pass()
			continue
		}

		savings, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.cfg.Estate)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("summing load-balancer cost for %s: %w", c.ResourceID, err)
		}

		detailBytes, err := json.Marshal(loadBalancerDetail{
			CostLineCount: len(c.CostAmounts),
			Guidance:      "advisory only: confirm no backend pool or rule is pending, then delete the load balancer",
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling load-balancer detail for %s: %w", c.ResourceID, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              model.RecommendationKey(model.KindOrphan, c.ResourceID),
			Kind:             model.KindOrphan,
			TargetResourceID: c.ResourceID,
			Savings:          savings,
			Currency:         currency,
			Source:           model.SourceGraph,
			Lookback:         billingPeriod,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(candidates)), nil
}

// detectSnapshots returns one :Recommendation per stale-or-premium managed-disk
// snapshot, joined to the period's actual cost. The store returns ALL snapshots; the
// predicate re-gates each on type and (Premium tier OR age past the resolved
// threshold) so only genuine orphans are emitted. The threshold is resolved from
// s.cfg.MinSnapshotDays defaulting to defaultMinSnapshotDays, mirroring how
// DetectOrphans resolves the disk threshold. Each saving is the SUM of the snapshot's
// actual cost lines through model.Money (fail-loud on a currency mismatch). It sets
// no Status — the writer owns the lifecycle.
func (s *OrphanService) detectSnapshots(ctx context.Context, run model.SyncRun, billingPeriod string) ([]model.Recommendation, model.Coverage, error) {
	minSnapshotDays := s.cfg.MinSnapshotDays
	if minSnapshotDays <= 0 {
		minSnapshotDays = defaultMinSnapshotDays
	}

	candidates, err := s.store.OrphanSnapshotCandidates(ctx, billingPeriod)
	if err != nil {
		return nil, model.Coverage{}, fmt.Errorf("fetching orphan snapshot candidates: %w", err)
	}

	now := run.Timestamp
	recs := make([]model.Recommendation, 0, len(candidates))
	tally := model.NewCoverageTally(model.CheckOrphanSnapshot)
	for _, c := range candidates {
		days, ok := model.SnapshotAgeDays(c.TimeCreated, c.FirstSeenAt, now)
		if !model.IsStaleOrPremiumSnapshot("microsoft.compute/snapshots", c.SKUTier, days, ok, minSnapshotDays) {
			tally.Pass()
			continue
		}

		savings, currency, err := sumCostLines(c.CostAmounts, c.CostCurrencies, s.cfg.Estate)
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("summing snapshot cost for %s: %w", c.ResourceID, err)
		}

		detailBytes, err := json.Marshal(snapshotDetail{
			TimeCreated:   c.TimeCreated,
			SKUTier:       c.SKUTier,
			SourceDiskID:  c.SourceDiskID,
			AgeDays:       days,
			CostLineCount: len(c.CostAmounts),
			Guidance:      "advisory only: snapshot retention may be intentional — verify it is not a required restore point, then delete (irreversible)",
		})
		if err != nil {
			return nil, model.Coverage{}, fmt.Errorf("marshaling snapshot detail for %s: %w", c.ResourceID, err)
		}

		tally.Flag()
		recs = append(recs, model.Recommendation{
			Key:              model.RecommendationKey(model.KindOrphan, c.ResourceID),
			Kind:             model.KindOrphan,
			TargetResourceID: c.ResourceID,
			Savings:          savings,
			Currency:         currency,
			Source:           model.SourceGraph,
			Lookback:         billingPeriod,
			AsOfRun:          run.ID,
			DetailJSON:       string(detailBytes),
		})
	}
	return recs, tally.Coverage(len(candidates)), nil
}
