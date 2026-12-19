# Architecture

This document is for contributors. It explains how AzureCostMap is put together: the graph
model, what `sync` does and in which order, how cost is ingested and reconciled, how findings
are produced and resolved, and how `serve` exposes the result. Where this document and the code
disagree, the code is right — please open an issue or a PR.

## Overview

AzureCostMap is one Go binary with four subcommands:

| Subcommand | What it does |
|---|---|
| `sync [--month YYYY-MM]` | Crawls the Azure estate with Azure Resource Graph and upserts it into Neo4j. With `--month`, it also ingests that month's cost, amortizes reservations, reconciles, and runs the savings checks. |
| `serve [--addr 127.0.0.1:8080]` | Read-only HTTP server: the embedded web UI, a JSON API under `/api/`, and an MCP endpoint at `/mcp`. |
| `export --format focus-subset --month YYYY-MM [--out file]` | Writes one complete month as a CSV with a subset of FOCUS columns. |
| `reconcile --month YYYY-MM --oracle file.xlsx` | Compares the graph's per-subscription actual cost with a resource-level cost export (`.xlsx`) and fails on drift. |

Every subcommand opens the Neo4j store, which applies the schema migrations in
`internal/adapter/outbound/neo4j/migrations/` on connect.

```mermaid
flowchart LR
  subgraph Azure
    ARG["Resource Graph"]
    CM["Cost Management"]
    RES["Reservations / Consumption"]
    ADV["Advisor"]
    MON["Azure Monitor metrics"]
    CAT["Capacity catalogs"]
  end
  RP["Retail Prices API (public)"]
  SYNC["azurecostmap sync"]
  DB[("Neo4j")]
  SERVE["azurecostmap serve"]
  UI["Web UI"]
  API["/api/*"]
  MCP["/mcp"]
  HOOK["Webhook (optional)"]

  ARG --> SYNC
  CM --> SYNC
  RES --> SYNC
  ADV --> SYNC
  MON --> SYNC
  CAT --> SYNC
  RP --> SYNC
  SYNC --> DB
  SYNC -.-> HOOK
  DB --> SERVE
  SERVE --> UI
  SERVE --> API
  SERVE --> MCP
```

`sync` authenticates as a service principal (certificate or client secret, see
[Getting started](getting-started.md)). The Retail Prices API is public and called without
credentials.

## Code layout (ports and adapters)

The code follows a hexagonal layout. Dependencies point inward:
`cmd` → `adapter` → `app` → `domain`.

```
cmd/azurecostmap/          composition root: parses args, loads config, wires adapters into services
config/                    defaults embedded in the binary (component map)
internal/
  domain/
    model/                 pure domain logic: cost routing, amortization, currency and Money,
                           detectors, precedence and resolution rules. No I/O.
    port/                  interfaces the app layer depends on (AzureSource, GraphStore, ...)
  app/service/             orchestration: SyncService and the read services used by serve
  adapter/
    inbound/cli/           argument parsing and the sync/serve/export/reconcile commands
    inbound/http/          JSON API, MCP endpoint, Host allowlist, SPA serving
    outbound/azure/        Azure REST clients (ARG, Cost Management, reservations, Advisor,
                           Monitor, capacity catalogs, Retail Prices) and the credential
    outbound/neo4j/        graph store: migrations, upserts, reads
    outbound/webhook/      Slack / Teams notifier
    outbound/focuscsv/     FOCUS-subset CSV writer
    outbound/excel/        .xlsx parser used by reconcile
  config/                  Viper config (YAML file + AZURECOSTMAP_* env)
web/                       React + TypeScript SPA, embedded into the binary
```

Rules of thumb:

- `internal/domain` imports nothing from `app` or `adapter`.
- `internal/app` depends on `port` interfaces, never on a concrete adapter.
- `cmd/azurecostmap/main.go` is the only place that imports adapter packages.

## Graph model

Node keys are lowercased ARM ids where an ARM id exists. Properties are `snake_case`.

### Nodes

| Label | Key (unique constraint) | Notes |
|---|---|---|
| `:Tenant` | `tenant_id` | The single root. Carries `billing_currency` once cost has been synced, and the hierarchy the graph was built with: `env_tag_key` and `hierarchy_keys` (the level tags, root to leaf; an empty list with no levels), recorded by the first sync. |
| `:Subscription` | `subscription_id` | |
| `:ResourceGroup` | `id` | `status` is `live` or `archived`. |
| `:AzureResource` | `resource_id` | Real resources from Resource Graph, plus `cost-only` stubs and `synthetic` owners (see below). `status` is `live` or `archived`. Carries the classification: `environment`, and `hierarchy`, a list with one value per configured hierarchy level, root to leaf (an empty list with no levels). |
| `:CostLine` | `key` | One month's charge for one owner. `key` is `sha1(resource_id \| billing_period \| charge_type \| category \| metric \| pricing_category)`. `metric` is `actual` or `amortized`. |
| `:Recommendation` | `key` | One finding. `key` is `sha1(kind \| target_resource_id)`. `status` is `open` or `stale`. |
| `:DiskMetric` | `key` | Disk utilization percentiles for one data disk, LUN and window, from Azure Monitor. Written when the checks run; the previous run's metrics are deleted. |
| `:ISFFamily` | `group` | An instance-size-flexibility group and its SKU ratios. |
| `:SyncRun` | `run_id` | One sync: timestamp, billing period, whether checks ran, per-check coverage and change summary. |
| `:ReservationPurchases` | `billing_period` | Per-order reservation purchase amounts for a month. |
| `:ReservationUtilisation` | `key` (`order_id\|billing_period`) | One reservation order's purchase, use and waste for a complete month. |
| `:MonthForecast` | `billing_period` | Inputs of the in-progress month's estimate. Kept off `:CostLine` so it never enters a reconciled total. |

Kinds of `:AzureResource` that are not real inventory:

- **Cost-only stubs** (`type = 'cost-only'`): a resource that has cost in the month but is not
  in the current inventory (for example, it was deleted mid-month). The stub keeps its cost
  anchored so no amount is lost.
- **Synthetic owners** (`type = 'synthetic'`, ids starting with `synthetic://`): owners for cost
  that has no real resource. Examples: per-subscription reservation purchases
  (`synthetic://reservations/<sub>`), per-subscription cost with a blank resource id
  (`synthetic://unattributed/<sub>`), and per-order reservation waste and unmatched use
  (`synthetic://reservation-waste/<order>`, `synthetic://reservation-unmatched/<order>`).
  Their environment is `unknown`; their hierarchy is `shared` on every level above the deepest
  and the bucket name on the deepest (see [Tagging](tagging.md#cost-with-no-resource-behind-it)).

### Relationships

```mermaid
flowchart TD
  T[":Tenant"] -->|CONTAINS| S[":Subscription"]
  S -->|CONTAINS| G[":ResourceGroup"]
  G -->|CONTAINS| R[":AzureResource"]
  S -.->|"CONTAINS (no RG)"| R
  T -.->|"CONTAINS (no subscription)"| R
  R -->|INCURS| C[":CostLine"]
  R -->|HAS_METRIC| M[":DiskMetric"]
  R -->|IN_ISF_FAMILY| F[":ISFFamily"]
  R -->|"ATTACHES_DISK, HAS_NIC, USES_PUBLIC_IP, IN_LB_POOL, PRIVATE_LINK_TO, HAS_NODE_POOL"| R2[":AzureResource"]
  R -->|MANAGES_RG| G2[":ResourceGroup"]
```

| Relationship | From → to | Meaning |
|---|---|---|
| `CONTAINS` | Tenant → Subscription → ResourceGroup → AzureResource | Containment. A resource without a resource group hangs off its subscription; one without a subscription hangs off the tenant. |
| `INCURS` | AzureResource → CostLine | The resource owns this cost. |
| `ATTACHES_DISK` | VM or VMSS → managed disk | Properties `lun` (OS disk is `-1`), `caching`, `source` (`vm` or VMSS instance). |
| `HAS_NIC` | VM → NIC | |
| `USES_PUBLIC_IP` | NIC → public IP | |
| `IN_LB_POOL` | NIC or VMSS → load balancer | Property `pool`. |
| `PRIVATE_LINK_TO` | Private endpoint → target | |
| `HAS_NODE_POOL` | AKS cluster → VMSS | |
| `MANAGES_RG` | AKS cluster → its node resource group | |
| `IN_ISF_FAMILY` | VM → ISFFamily | At most one per VM. |
| `HAS_METRIC` | Disk → DiskMetric | |

There is **no edge to `:Recommendation`**. A finding refers to its resource through the
`target_resource_id` property. Join on that property, not on an edge.

The relation edges (`ATTACHES_DISK` through `MANAGES_RG`) are informational: cost and
containment reads only follow `CONTAINS` and `INCURS`, so these edges never change a cost figure.
Each relation upsert matches both ends; an edge whose end is not in the graph is counted as
dangling and not created.

### Lifecycle

- Resources and resource groups that disappear from a complete crawl are marked
  `status = 'archived'`, never deleted. The archive sweep is skipped when the crawl returned
  zero resources, and is limited to the subscriptions the crawl actually populated, so a
  subscription that drops out of the service principal's visibility is not mass-archived.
- A month's `:CostLine` set is replaced on every sync of that month: re-syncing a month
  replaces, it does not append.
- Findings that are not re-emitted by a later run flip to `status = 'stale'` (kept, not
  deleted) and flip back to `open` if they reappear.

## The sync pipeline

`SyncService.Sync` in `internal/app/service/sync.go` runs these steps in order. A failing step
stops the sync with a non-zero exit (the few exceptions, such as a failed change summary, are
logged instead). Neo4j writes are not transactional across steps.

```mermaid
flowchart TD
  A0["0. Hierarchy guard: config keys vs recorded keys"] --> A
  A["1. Scope check: list visible subscriptions"] --> B["2. Fetch containers, resources, VMSS instances (ARG)"]
  B --> C["3. Normalize keys, classify resources"]
  C --> D["4. Upsert tenant, subscriptions, RGs, resources; VM disk attachments"]
  D --> D2["Relation edges (only without --month)"]
  D2 --> E["5. Archive stale nodes (guarded)"]
  E --> F["6. ISF families from capacity catalogs"]
  F --> G{"--month set?"}
  G -- no --> Z["9. Record :SyncRun"]
  G -- yes --> H["7. Cost ingest + amortization + reconciliation, then relation edges"]
  H --> I{"Billing period is the newest complete month?"}
  I -- no --> Z
  I -- yes --> J["8. Run checks, enrich, single upsert of findings"]
  J --> Z
```

0. **Hierarchy guard.** Logs the hierarchy (`hierarchy: environment > solution > component`) and
   compares the configured `env_tag_key` and level tags with the ones recorded on the `:Tenant`.
   If they are recorded and differ in any way, or none are recorded but the graph already holds
   resources, the sync stops before writing anything: a graph holds one hierarchy, and changing it
   needs a wipe and a re-sync of every month (see [Tagging](tagging.md#changing-the-hierarchy)).
   On an empty graph it records them first, so a first sync that fails later is still guarded.
1. **Scope check.** Lists the subscriptions the service principal can see and compares them
   with `azure.expected_subscriptions` minus `azure.deny_subscriptions`. No visible
   subscription is a hard failure; missing ones are a warning.
2. **Crawl.** Fetches subscriptions and resource groups, then resources, then VMSS instances
   from Resource Graph, scoped to `azure.mgmt_group`.
3. **Normalize and classify.** ARM ids are lowercased; two different raw ids that collide on
   the lowercased key are logged and the second is skipped. Each resource gets its
   `environment` and one value per hierarchy level from its tags and the component map. Per
   level: the resource's own tag, then (if the level sets `inherit_from_managed_rg`) the tag of
   the AKS or Databricks resource that owns its managed resource group, then the level's
   `by_type` map, then `unknown`; environment inherits the same way. A warning per level reports
   how many resources ended up `unknown`. See [Tagging](tagging.md).
4. **Upsert the hierarchy**, then the VM → disk attachment edges. Without `--month`, the other
   relation edges are written here too; with `--month` they are written after the cost pass, so
   that edges to cost-only stubs (such as VMSS OS disks) find their target.
5. **Archive stale nodes** (see Lifecycle).
6. **ISF families.** Reads the capacity catalogs and links eligible VMs to their
   instance-size-flexibility family. Runs on every sync, with or without `--month`.
7. **Cost** (only with `--month`). See the next section. When the requested month is the
   current, in-progress month, the previous (last complete) month is ingested first, because the
   checks price against a complete month.
8. **Checks** (only when the billing period is the newest complete month). See
   [Findings](#findings).
9. **Record the run.** Every sync writes a `:SyncRun`. `serve` and `export` read the level names
   from the `:Tenant`'s `hierarchy_keys`, never from the component map.

If a webhook is configured, a wrapper posts the run's change summary after a successful sync
that ran the checks. A failed post is logged and never fails the sync.

## Cost ingestion

`ingestCost` in `internal/app/service/cost.go`:

1. Fetches the month's cost rows per subscription from Cost Management. A subscription that
   returns zero rows is logged as a warning (zero rows is not the same as zero spend).
2. Derives the billing currency from the rows and checks it (see
   [Currency model](#currency-model)). Nothing is written before this passes.
3. Routes every row to exactly one owner (`model.RouteCostRows`): its real resource, a
   cost-only stub, or a synthetic owner. Rows that share owner, charge type, category and
   pricing category are summed into one `:CostLine`, so rows that land on the same key are never
   dropped.
4. Replaces the month's `:CostLine` set.
5. **Reconciles** (see below).
6. Records the month's per-order reservation purchases.
7. **Amortizes reservations** (see below).
8. Stores the in-progress month's forecast inputs, if the month is not complete.

### Reservation amortization

A reservation purchase appears in the bill as one lump. The amortized view spreads it onto the
resources that used the reservation. This is done per reservation order, in
`model.Amortize`:

- `P` is the order's purchase in the month, net of refunds.
- `util` is Azure's average utilization for the order (0–100 %, clamped).
- `used = P × util` is split across the order's consumers in proportion to their used hours.
- `waste = P × (1 − util)` goes to a per-order waste owner
  (`synthetic://reservation-waste/<order>`).
- Used share for a consumer that is not in the inventory goes to a per-order unmatched owner,
  so the amount is not lost.
- A consumer fed by several orders gets one amortized line with the sum.

The amortized lines carry `metric = 'amortized'`, `pricing_category = 'reservation'` and the
FOCUS commitment fields (`commitment_status` is `Used` for consumed capacity, `Unused` for
waste). The amortized view is the actual lines **minus** the actual reservation purchase and
refund lines, **plus** the amortized lines. An order whose refunds exceed its purchase in the
month stops the sync: there is no rule for spreading a negative amount.

The per-order `waste` feeds the `reservation-waste` check and the reservation utilisation
records.

### Reconciliation

Every cost sync checks that money is conserved. Each check stops the sync when it fails.

| Check | Compares | Tolerance |
|---|---|---|
| Ingestion | Graph-stored actual total for the month vs the sum of the fetched rows | 100 minor units of the billing currency |
| Meters | Each actual line's meter amounts vs the line amount (before anything is written) | float rounding only (1e-6) |
| Per order | `used + waste` vs `P` for each order | 1 minor unit |
| Amortized view | Amortized total vs actual total (amortization moves money, it does not create it) | 100 minor units |
| Split | Σ consumer + Σ waste + Σ unmatched vs Σ `P` | 1 minor unit |

The sync logs the stored total, fetched total and drift, plus a breakdown by the deepest
hierarchy level (everything is `unknown` with no levels).

The separate `reconcile` subcommand is an external check: it ties the graph's per-subscription
actual cost against a resource-level cost export in `.xlsx` form (columns located by header:
`SubscriptionId`, `subscriptionName`, `chargeType`, `paygCostInBillingCurrency`,
`billingCurrency`). It gates each subscription on its own, fails when the export's currency
differs from the estate's, and reports rows with a blank subscription as a separate, expected
gap.

## Findings

Checks run only when the billing period is the newest complete month, because findings
describe the estate as it is now. A past-month sync still loads cost but does not touch
findings.

All producers build their findings first; a **single** upsert at the end writes them. If any
producer fails, nothing is written, so a partial run cannot mark earlier findings stale.

| Check (coverage name) | Produces kind | Source of the saving |
|---|---|---|
| `orphan-disk` | `orphan` | Managed disk unattached for at least `orphan_min_unattached_days` (default 7): its billed cost. |
| `orphan-public-ip` | `orphan` | Public IP not associated with anything: its billed cost. |
| `orphan-load-balancer` | `orphan` | Load balancer with nothing behind it: its billed cost. |
| `orphan-snapshot` | `orphan` | Snapshot older than `orphan_min_snapshot_days` (default 30), or any Premium snapshot: its billed cost. |
| `disk-retier` | `disk-retier` | Premium SSD v1 data disk, priced against a smaller v1 tier, Premium SSD v2, Standard SSD and Standard HDD using Azure Monitor IOPS/throughput percentiles. Saving = billed cost × (1 − candidate price ÷ current price). |
| `reservation-estimate` | `under-reserved-resource` | VM, VMSS, database or disk with on-demand spend that a 1-year reservation would cut. Saving = billed on-demand cost × (1 − annual reserved price ÷ annual on-demand price), from retail prices. Azure's own reservation recommendation is attached as a cross-check in the detail. |
| `reservation-waste` | `reservation-waste` | One per reservation order with waste above zero, from the amortization. |
| `savings-plan-context` | `savings-plan-context` | Azure's savings plan recommendation, kept as context. |
| `advisor` | `under-reserved` | Azure Advisor cost recommendations, used only as a fallback (see below). |

Prices from the Retail Prices API are in USD. The `disk-retier` and `reservation-estimate`
checks only use them as a **ratio** applied to the resource's real billed cost, so those savings
are in the billing currency and no exchange rate is involved. Savings plan and Advisor findings
carry the currency Azure reports, which can differ (see [Currency model](#currency-model)).

Before the upsert:

- **Advisor precedence.** An Advisor recommendation is dropped when a primary finding already
  covers the same subscription and coverage category (`model.ResolveAdvisorPrecedence`). In
  practice the primary is the per-resource reservation estimate: savings plan context targets
  carry no subscription, so they do not suppress Advisor.
- **Enrichment.** Findings get their target's bill and commitment line counts, and the
  `azurecostmap=keep` tag flag (`kept_by_tag`).
- **Bill guard.** A finding whose saving exceeds its basis stops the sync.
- **Coverage.** Each check records how many resources it examined, flagged, did not flag or
  skipped (and why). Only kinds whose checks all recorded coverage this run are swept to stale.

### Unified savings resolution

`model.Headline` is the single definition of the savings headline, used by the unified findings
view, the MCP `findings` tool and the change summary:

1. **Kept.** Delete-type findings (orphans) on resources tagged `azurecostmap=keep` are set
   aside. They are listed but not counted.
2. **Context.** `savings-plan-context` findings are set aside. They are listed but never
   summed, in any currency.
3. **One finding per resource.** When several findings target the same resource, one survives
   (`model.ResolveMutualExclusion`): `orphan` beats the right-sizing kinds (`disk-retier`),
   which beat the reservation kinds (`under-reserved`, `under-reserved-resource`,
   `reservation-waste`). Within a rank the larger saving wins. Deleting a resource makes resizing
   or reserving it moot.
4. **Currency split.** Survivors in the billing currency are counted; survivors in another
   currency are listed as foreign and never summed.
5. **Total.** The counted savings are summed with currency checking.

The unified view also reports **degraded** kinds: expected kinds that did not evaluate in
scope, so a missing check is visible rather than silently reading as zero.

## Currency model

- **One estate, one currency.** The billing currency is derived from the cost rows. If a
  month's rows carry more than one currency, the sync fails and lists every
  subscription=currency pair. A blank or non-ISO-4217 currency fails as well; a currency is
  never assumed.
- **Stored on the tenant.** The first cost sync stores it as `:Tenant.billing_currency`, right
  after that month's cost lines are written (so the tenant never records a currency no cost
  backs). A later month in a
  different currency fails the sync; the fix is to wipe the graph and re-sync.
- **No FX.** Nothing is ever converted. Amounts are summed through a currency-checked `Money`
  type, and summing two currencies is an error.
- **Foreign and context findings stay separate.** A finding in another currency (for example,
  a savings plan recommendation Azure reports in USD) is listed next to the headline, never
  added to it.
- **Tolerances scale with the currency.** Reconciliation tolerances are expressed in minor
  units of the billing currency (0.01 for EUR or USD, 1 for JPY).

Before the first cost sync there is no currency, and the money routes answer 404.

## Serve

`serve` reads the graph and never writes Azure or graph data. Routes (from
`internal/adapter/inbound/http/handler.go`):

- `GET /api/tree`, `/api/groups`, `/api/trend`, `/api/budget`, `/api/graph`,
  `/api/changes`, `/api/reservations/utilisation`
- `GET /api/recommendations`, `/api/recommendations/unified`, per-kind views under
  `/api/recommendations/`, and `/api/recommendations/export.csv`
- `/mcp`: MCP over streamable HTTP, stateless, JSON responses. Tools: `cost_trend`,
  `cost_groups`, `cost_tree`, `findings`, `graph_neighbourhood`, `budget_suggestion`,
  `changes_since_last_sync`. Each returns the JSON of its HTTP route (`cost_tree` cuts the
  tree at a requested depth, the deepest hierarchy level by default).

The tree, groups and export read the hierarchy level names from the `:Tenant`'s
`hierarchy_keys`. A stored hierarchy that does not have one value per recorded key (the graph
holds data from another hierarchy) fails the request rather than moving money between groups; so
does a graph with no recorded keys. The API answers `409` with a generic message and logs the
resource at error level.
- `GET /healthz` (always 200) and `GET /readyz` (pings Neo4j)
- `GET /`, `/index.html`, `/assets/*`: the SPA

### Embedded SPA

The UI is a React 19 + TypeScript single-page app in `web/`, built by Vite. `bun run build`
writes it to `web/dist/app/`, and `web/embed.go` embeds `web/dist` into the binary with
`//go:embed`. A committed `web/dist/.gitkeep` keeps a Go-only build compiling; such a binary
answers `GET /` with `503 UI not built`.

The SPA and the API share one origin, so there is no CORS and no runtime configuration file.
Navigation state lives in the URL hash, so the server needs no SPA fallback route. In
development, `bun run dev` serves the UI and proxies `/api` to `AZURECOSTMAP_API` (default
`http://localhost:8080`).

The UI has three views: Overview (cost trend and budget suggestion), Explore (cost tree, icicle
chart and resource graph) and Optimization (findings, changes since the last sync, reservation
utilisation).

## Security model

`serve` has **no authentication**. Anyone who can reach it can read all cost data and findings.
The defences are about keeping it local:

- **Loopback by default.** The binary listens on `127.0.0.1:8080` unless `--addr` says
  otherwise. The container image runs `serve --addr :8080` (all interfaces inside the
  container); the provided compose file publishes it on `127.0.0.1` only.
- **Host allowlist.** Every request to the API, the SPA and `/mcp` must carry a `Host` of
  `localhost`, `127.0.0.1`, `::1` or a name listed in `serve.allowed_hosts`
  (`AZURECOSTMAP_ALLOWED_HOSTS`); anything else gets 403. This blocks DNS-rebinding attacks from
  a malicious web page. It is **not** access control: a client that can reach the port can send
  an allowed `Host`. `/healthz` and `/readyz` are outside the allowlist so orchestrator probes
  work.
- **Cross-origin protection on `/mcp`.** The MCP handler is wrapped in Go's
  `http.CrossOriginProtection`, which rejects cross-site browser requests.
- **Response headers.** HTML responses carry a strict `Content-Security-Policy`
  (`default-src 'self'`, `frame-ancestors 'none'`); responses from the API and SPA handler carry
  `X-Content-Type-Options: nosniff`.
- **Timeouts.** The server sets read, write, idle and header timeouts.

For remote access, put `serve` behind a reverse proxy that authenticates users, and add the
proxy's host name to `serve.allowed_hosts`. See [SECURITY.md](../SECURITY.md).
