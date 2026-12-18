package neo4j

import (
	"context"
	"fmt"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// UpsertTenant MERGEs the single :Tenant root.
func (s *Store) UpsertTenant(ctx context.Context, t model.TenantNode) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	const query = `
		MERGE (t:Tenant {tenant_id: $tenant_id})
		ON CREATE SET t.created_at = datetime()
		SET t.name = $name, t.updated_at = datetime()
	`
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "upsert tenant")

	_, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(qctx, query, map[string]any{
			"tenant_id": t.TenantID,
			"name":      t.Name,
		})
		if err != nil {
			return nil, fmt.Errorf("running upsert: %w", err)
		}
		if _, err := result.Consume(qctx); err != nil {
			return nil, fmt.Errorf("consuming result: %w", err)
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("upsert tenant: %w", err)
	}
	return nil
}

// setBillingCurrencyQuery stamps the estate's billing currency on the tenant root.
const setBillingCurrencyQuery = `
MERGE (t:Tenant {tenant_id: $tenant_id})
ON CREATE SET t.created_at = datetime()
SET t.billing_currency = $currency, t.updated_at = datetime()
`

// SetBillingCurrency records c as the estate's billing currency on the :Tenant root.
func (s *Store) SetBillingCurrency(ctx context.Context, tenantID string, c model.Currency) error {
	return s.write(ctx, "set billing currency", setBillingCurrencyQuery, map[string]any{
		"tenant_id": tenantID,
		"currency":  string(c),
	})
}

// billingCurrencyQuery returns every distinct billing currency stored on a tenant root.
const billingCurrencyQuery = `
MATCH (t:Tenant) WHERE t.billing_currency IS NOT NULL
RETURN collect(DISTINCT t.billing_currency) AS currencies
`

// BillingCurrency returns the estate's billing currency; found is false when no tenant
// carries one (no cost month synced yet). Two different stored currencies, or one that
// is not a valid code, fail.
func (s *Store) BillingCurrency(ctx context.Context) (model.Currency, bool, error) {
	var stored []string
	err := s.read(ctx, "billing currency", billingCurrencyQuery, nil, func(rec *neo4jdriver.Record) error {
		stored = asStringSlice(mustGet(rec, "currencies"))
		return nil
	})
	if err != nil {
		return "", false, err
	}
	switch len(stored) {
	case 0:
		return "", false, nil
	case 1:
		c, err := model.ParseCurrency(stored[0])
		if err != nil {
			return "", false, fmt.Errorf("stored billing currency: %w", err)
		}
		return c, true, nil
	default:
		return "", false, fmt.Errorf("tenants carry different billing currencies %v: %w", stored, model.ErrCurrencyMismatch)
	}
}

const upsertSubscriptionsQuery = `
UNWIND $subscriptions AS sub
MERGE (s:Subscription {subscription_id: sub.subscription_id})
ON CREATE SET s.created_at = datetime()
SET s.name = sub.name,
    s.state = sub.state,
    s.id_raw = sub.id_raw,
    s.updated_at = datetime()
WITH s, sub
MATCH (t:Tenant {tenant_id: $tenant_id})
MERGE (t)-[:CONTAINS]->(s)
`

// UpsertSubscriptions MERGEs every subscription and links it under the tenant.
func (s *Store) UpsertSubscriptions(ctx context.Context, tenantID string, subs []model.SubscriptionNode) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	if len(subs) == 0 {
		return nil
	}
	batch := make([]map[string]any, 0, len(subs))
	for _, sub := range subs {
		batch = append(batch, map[string]any{
			"subscription_id": sub.SubscriptionID,
			"name":            sub.Name,
			"state":           sub.State,
			"id_raw":          sub.IDRaw,
		})
	}
	return s.runWriteBatches(ctx, upsertSubscriptionsQuery, "subscriptions",
		batch, map[string]any{"tenant_id": tenantID})
}

const upsertResourceGroupsQuery = `
UNWIND $groups AS g
MERGE (rg:ResourceGroup {id: g.id})
ON CREATE SET rg.created_at = datetime(), rg.first_seen_at = $ts
SET rg.name            = g.name,
    rg.id_raw          = g.id_raw,
    rg.subscription_id = g.subscription_id,
    rg.resource_group  = g.resource_group,
    rg.location        = g.location,
    rg.status          = 'live',
    rg.archived_at     = null,
    rg.last_seen_run   = $run,
    rg.last_seen_at    = $ts,
    rg.updated_at      = datetime()
WITH rg, g
MATCH (sub:Subscription {subscription_id: g.subscription_id})
MERGE (sub)-[:CONTAINS]->(rg)
`

// UpsertResourceGroups MERGEs resource groups, stamps the run/seen bookkeeping,
// flips any previously-archived RG back to live, and links each under its
// subscription.
func (s *Store) UpsertResourceGroups(ctx context.Context, groups []model.ResourceGroupNode, run model.SyncRun) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	if len(groups) == 0 {
		return nil
	}
	batch := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		batch = append(batch, map[string]any{
			"id":              g.ID,
			"name":            g.Name,
			"id_raw":          g.IDRaw,
			"subscription_id": g.SubscriptionID,
			"resource_group":  g.ResourceGroup,
			"location":        g.Location,
		})
	}
	return s.runWriteBatches(ctx, upsertResourceGroupsQuery, "groups",
		batch, map[string]any{"run": run.ID, "ts": run.Timestamp})
}

// linkResourceToParentFragment is the single shared Cypher fragment that attaches a
// bound :AzureResource (variable `res`) to its parent, used by BOTH the inventory
// upsert and the cost-owner upsert so the two ingest paths route a resource into the
// graph identically. It assumes an UNWIND row variable named `row` carrying
// subscription_id, resource_group, and resource_group_id, and that $tenant_id and
// $ts are bound params at the call site.
//
// The three FOREACH blocks form a mutually-exclusive partition (Cypher has no ELIF):
//
//   - resource_group present              → link :ResourceGroup -[:CONTAINS]-> res
//     (and ensure :Subscription -[:CONTAINS]-> :ResourceGroup),
//   - resource_group blank, subscription  → link :Subscription -[:CONTAINS]-> res,
//   - resource_group blank, no subscription → link :Tenant -[:CONTAINS]-> res.
//
// Exactly one block fires, so a resource attached under its RG NEVER also gets a
// direct :Subscription edge — the no-double-parent invariant. The RG seed properties
// are ON CREATE ONLY: when cost ingest runs after inventory it sees mostly-existing
// rich RG nodes and must not clobber them; ON CREATE only fires for the rare
// cost-only RG that inventory never produced.
//
// The leading `WITH res, row` lives in the fragment, so each call site MUST NOT emit
// its own `WITH res, row` before splicing it in (that would double the WITH).
const linkResourceToParentFragment = `
WITH res, row
FOREACH (_ IN CASE WHEN row.resource_group <> '' THEN [1] ELSE [] END |
  MERGE (rg:ResourceGroup {id: row.resource_group_id})
  ON CREATE SET rg.subscription_id = row.subscription_id,
                rg.resource_group  = row.resource_group,
                rg.name            = row.resource_group,
                rg.status          = 'live',
                rg.created_at      = datetime(),
                rg.first_seen_at   = $ts
  MERGE (sub:Subscription {subscription_id: row.subscription_id})
  MERGE (sub)-[:CONTAINS]->(rg)
  MERGE (rg)-[:CONTAINS]->(res)
)
FOREACH (_ IN CASE WHEN row.resource_group = '' AND row.subscription_id <> '' THEN [1] ELSE [] END |
  MERGE (sub:Subscription {subscription_id: row.subscription_id})
  MERGE (sub)-[:CONTAINS]->(res)
)
FOREACH (_ IN CASE WHEN row.resource_group = '' AND row.subscription_id = '' THEN [1] ELSE [] END |
  MERGE (t:Tenant {tenant_id: $tenant_id})
  MERGE (t)-[:CONTAINS]->(res)
)
`

// upsertResourcesQuery MERGEs an :AzureResource and attaches it to its container via
// the shared linkResourceToParentFragment. A resource with a resource_group is
// interposed under its :ResourceGroup (which is in turn linked under its
// :Subscription); an RG-less resource links directly under its :Subscription; an
// RG-less, subscription-less resource links under the :Tenant. Exactly one of those
// branches fires per row.
var upsertResourcesQuery = `
UNWIND $resources AS row
MERGE (res:AzureResource {resource_id: row.resource_id})
ON CREATE SET res.created_at = datetime(), res.first_seen_at = $ts
SET res.id_raw          = row.id_raw,
    res.name            = row.name,
    res.type            = row.type,
    res.kind            = row.kind,
    res.location        = row.location,
    res.subscription_id = row.subscription_id,
    res.resource_group  = row.resource_group,
    res.sku             = row.sku_json,
    res.tags_json       = row.tags_json,
    res.solution        = row.solution,
    res.component       = row.component,
    res.environment      = row.environment,
    res.managed_by      = row.managed_by,
    res.disk_state      = row.disk_state,
    res.last_ownership_update_time = row.last_ownership_update_time,
    res.pip_unassociated = row.pip_unassociated,
    res.pip_sku_name = row.pip_sku_name,
    res.lb_backend_pool_count = row.lb_backend_pool_count,
    res.lb_inbound_rule_count = row.lb_inbound_rule_count,
    res.lb_outbound_rule_count = row.lb_outbound_rule_count,
    res.snapshot_time_created = row.snapshot_time_created,
    res.snapshot_sku_tier = row.snapshot_sku_tier,
    res.snapshot_source_disk_id = row.snapshot_source_disk_id,
    res.disk_size_gb = row.disk_size_gb,
    res.disk_iops_read_write = row.disk_iops_read_write,
    res.disk_mbps_read_write = row.disk_mbps_read_write,
    res.disk_tier = row.disk_tier,
    res.bursting_enabled = row.bursting_enabled,
    res.arm_sku_name = row.arm_sku_name,
    res.provider        = 'azure',
    res.status          = 'live',
    res.archived_at     = null,
    res.last_seen_run   = $run,
    res.last_seen_at    = $ts,
    res.updated_at      = datetime()
` + linkResourceToParentFragment

// UpsertResources MERGEs resources, stamps run/seen bookkeeping, and attaches each
// to its parent via linkResourceToParentFragment: resource group (interposed under
// its subscription), subscription (RG-less), or tenant (RG-less and
// subscription-less).
//
// resource_group_id is the lowercased ARM id of the owning RG, derived by the
// adapter, so the FOREACH MERGE targets the RG node by its key rather than
// re-deriving it in Cypher. A resource whose RG was not returned by the
// containers crawl will MERGE-create a minimal RG node here; in a complete crawl
// that branch is unreachable because every RG is upserted first.
//
// tenant_id is threaded into the param map because the shared fragment references
// $tenant_id (the tenant branch); Neo4j binds params at plan time, so the param must
// be present even though inventory resources never reach that branch.
func (s *Store) UpsertResources(ctx context.Context, resources []model.ResourceNode, run model.SyncRun) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context cancelled: %w", err)
	}
	if len(resources) == 0 {
		return nil
	}
	batch := make([]map[string]any, 0, len(resources))
	for _, r := range resources {
		rgID := ""
		if r.ResourceGroup != "" {
			rgID = resourceGroupID(r.SubscriptionID, r.ResourceGroup)
		}
		batch = append(batch, map[string]any{
			"resource_id":                r.ResourceID,
			"id_raw":                     r.IDRaw,
			"name":                       r.Name,
			"type":                       r.Type,
			"kind":                       r.Kind,
			"location":                   r.Location,
			"subscription_id":            r.SubscriptionID,
			"resource_group":             r.ResourceGroup,
			"resource_group_id":          rgID,
			"sku_json":                   r.SKUJSON,
			"tags_json":                  r.TagsJSON,
			"solution":                   r.Solution,
			"component":                  r.Component,
			"environment":                r.Environment,
			"managed_by":                 r.ManagedBy,
			"disk_state":                 r.DiskState,
			"last_ownership_update_time": r.LastOwnershipUpdateTime,
			"pip_unassociated":           r.PublicIPUnassociated,
			"pip_sku_name":               r.PublicIPSKUName,
			"lb_backend_pool_count":      r.LoadBalancerBackendPoolCount,
			"lb_inbound_rule_count":      r.LoadBalancerInboundRuleCount,
			"lb_outbound_rule_count":     r.LoadBalancerOutboundRuleCount,
			"snapshot_time_created":      r.SnapshotTimeCreated,
			"snapshot_sku_tier":          r.SnapshotSKUTier,
			"snapshot_source_disk_id":    r.SnapshotSourceDiskID,
			"disk_size_gb":               r.DiskSizeGB,
			"disk_iops_read_write":       r.DiskIOPSReadWrite,
			"disk_mbps_read_write":       r.DiskMBpsReadWrite,
			"disk_tier":                  r.DiskTier,
			"bursting_enabled":           r.BurstingEnabled,
			"arm_sku_name":               r.ARMSKUName,
		})
	}
	return s.runWriteBatches(ctx, upsertResourcesQuery, "resources",
		batch, map[string]any{"run": run.ID, "ts": run.Timestamp, "tenant_id": run.TenantID})
}

// resourceGroupID reconstructs the lowercased ARM id of a resource group from its
// subscription id and RG name. The ARM canonical form is
// /subscriptions/<sub>/resourcegroups/<name>; ARG returns RG container ids in
// exactly this lowercased shape, so the two keys match.
func resourceGroupID(subscriptionID, resourceGroup string) string {
	return "/subscriptions/" + subscriptionID + "/resourcegroups/" + resourceGroup
}

// ArchiveStale marks live nodes not seen in the current run as archived, scoped to
// the supplied subscription ids. Nodes are retained (history), not deleted: status
// flips to 'archived' and archived_at is stamped. A node that reappears in a later
// run flips back to 'live' via the upsert.
//
// Scoping to scope is the safety control: a subscription that dropped out of
// the SP's visibility is excluded from the scope, so its inventory is suppressed
// (left live) rather than mass-archived as if deleted. The caller is responsible
// for only invoking this after a complete, non-error crawl with a plausible
// (non-zero) result.
func (s *Store) ArchiveStale(ctx context.Context, run model.SyncRun, scope []string) (model.ArchiveResult, error) {
	if err := ctx.Err(); err != nil {
		return model.ArchiveResult{}, fmt.Errorf("context cancelled: %w", err)
	}

	resCount, err := s.archiveStaleLabel(ctx, "AzureResource", run, scope)
	if err != nil {
		return model.ArchiveResult{}, fmt.Errorf("archiving stale resources: %w", err)
	}
	rgCount, err := s.archiveStaleLabel(ctx, "ResourceGroup", run, scope)
	if err != nil {
		return model.ArchiveResult{}, fmt.Errorf("archiving stale resource groups: %w", err)
	}
	return model.ArchiveResult{Resources: resCount, ResourceGroups: rgCount}, nil
}

// archiveStaleLabel runs the archive sweep for one node label. The label is drawn
// from a fixed internal set (never user input), so interpolating it into the query
// is safe. Cost-pass artifact owners (synthetic / cost-only) are excluded from the
// sweep so they are never archived for being absent from the inventory run.
func (s *Store) archiveStaleLabel(ctx context.Context, label string, run model.SyncRun, scope []string) (int, error) {
	query := fmt.Sprintf(`
		MATCH (n:%s)
		WHERE n.last_seen_run <> $run
		  AND n.status = 'live'
		  AND n.subscription_id IN $scope
		  AND NOT coalesce(n.type,'') IN ['synthetic','cost-only']
		SET n.status = 'archived', n.archived_at = $ts
		RETURN count(n) AS archived
	`, label)

	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(qctx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(qctx, session, "archive stale "+label)

	result, err := session.ExecuteWrite(qctx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		rows, err := tx.Run(qctx, query, map[string]any{
			"run":   run.ID,
			"ts":    run.Timestamp,
			"scope": scope,
		})
		if err != nil {
			return nil, fmt.Errorf("running archive: %w", err)
		}
		rec, err := rows.Single(qctx)
		if err != nil {
			return nil, fmt.Errorf("reading archive count: %w", err)
		}
		v, _ := rec.Get("archived")
		return v, nil
	})
	if err != nil {
		return 0, err
	}
	return asInt(result), nil
}
