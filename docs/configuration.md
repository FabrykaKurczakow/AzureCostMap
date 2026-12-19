# Configuration

AzureCostMap reads its settings from three places, in this order of precedence:

1. **Environment variables.**
2. **An optional YAML file**, given with `--config path` (default `./config.yaml`). A missing file
   is not an error: environment variables alone are a complete configuration. A file that exists
   but cannot be read or parsed stops the command.
3. **Built-in defaults.**

Every command (`sync`, `serve`, `export`, `reconcile`) loads and validates the whole configuration.
`serve`, `export` and `reconcile` make no Azure calls, but they still need the Azure settings to
pass validation.

## Environment variable names

- Most keys are set through the `AZURECOSTMAP_` prefix plus the key in upper case, with dots
  replaced by underscores. For example, `extract.http_timeout` is set by
  `AZURECOSTMAP_EXTRACT_HTTP_TIMEOUT`.
- Some keys are bound to a specific, shorter name instead. The tables below give the exact name for
  every key; use exactly that name.
- List values are comma-separated in the environment and YAML lists in the file.

## Settings

### Neo4j

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `neo4j.uri` | `AZURECOSTMAP_NEO4J_URI` | `bolt://localhost:7687` | Bolt URI. Docker Compose sets `bolt://neo4j:7687` inside its containers. |
| `neo4j.username` | `AZURECOSTMAP_NEO4J_USERNAME` | `neo4j` | |
| `neo4j.password` | `NEO4J_PASSWORD` | none, required | |

### Azure identity and scope

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `azure.tenant_id` | `AZURE_TENANT_ID` | none, required | Microsoft Entra tenant ID. |
| `azure.client_id` | `AZURE_CLIENT_ID` | none, required | Application (client) ID of the service principal. |
| `azure.client_certificate_path` | `AZURE_CLIENT_CERTIFICATE_PATH` | none | Path to a PEM file holding the certificate and an unencrypted private key. Preferred over a secret. |
| `azure.client_secret` | `AZURE_CLIENT_SECRET` | none | Client secret. One of the certificate path or the secret is required; when both are set, the certificate is used. |
| `azure.mgmt_group` | `AZURECOSTMAP_MGMT_GROUP` | none, required | The management group ID (not its display name) whose subscriptions are synced. The tenant root group's ID is the tenant ID. |
| `azure.expected_subscriptions` | `AZURECOSTMAP_AZURE_EXPECTED_SUBSCRIPTIONS` | empty | List of subscription IDs the service principal should see. When set, `sync` warns about each one it cannot see, and logs visible subscriptions that are not in the list. |
| `azure.deny_subscriptions` | `AZURECOSTMAP_AZURE_DENY_SUBSCRIPTIONS` | empty | Subscription IDs left out of the visibility check above. This list does **not** exclude a subscription from inventory or cost: those come from the management group. |

The certificate or secret is the only credential AzureCostMap uses. There is no fallback to an
Azure CLI login.

### Resource Graph crawl

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `extract.page_size` | `AZURECOSTMAP_EXTRACT_PAGE_SIZE` | `1000` | Rows per Resource Graph page. Values above 1000 (the Resource Graph maximum) are lowered to 1000. Must be > 0. |
| `extract.http_timeout` | `AZURECOSTMAP_EXTRACT_HTTP_TIMEOUT` | `60s` | Timeout of each Azure HTTP request, as a Go duration (`90s`, `2m`). Must be > 0. |

### Classification

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `classification.component_map_path` | `AZURECOSTMAP_CLASSIFICATION_COMPONENT_MAP_PATH` | empty | Path to the component map. When empty, `sync` uses `config/component-map.yaml` in the working directory if it exists, otherwise the copy built into the binary. A path that is set but missing is an error. |

The component map is its own YAML file:

| Key | Required | Meaning |
|---|---|---|
| `env_tag_key` | yes | Tag key that holds the environment. Default file: `environment`. |
| `hierarchy` | yes | The tree levels between environment and resource, root to leaf. `hierarchy: []` means none (environment → resource). Default file: `solution`, then `component`. |
| `hierarchy[].tag` | yes | Tag key read for this level. The level is named after it in the tree, the API, the MCP tools and the FOCUS export. |
| `hierarchy[].inherit_from_managed_rg` | no | `true` lets a resource with no tag for this level take the value of that tag on the resource that owns its managed resource group. Default `false`. |
| `hierarchy[].by_type` | no | Map from ARM resource type to a value, used when a resource has no tag for this level (and inherited nothing). Keys are lowercased on load. |

The default file:

```yaml
env_tag_key: environment
hierarchy:
  - tag: solution
    inherit_from_managed_rg: true
  - tag: component
    by_type:
      microsoft.compute/disks: storage
      microsoft.network/loadbalancers: network
      microsoft.network/publicipaddresses: network
```

`sync` refuses to start, naming the level index and tag, when a level:

- has an empty `tag`, or one with leading or trailing whitespace;
- has a `by_type` entry with an empty value (`""`, only spaces, or no value), or two `by_type` keys
  that differ only in case (ARM types are case-insensitive);
- repeats another level's tag (compared case-insensitively, as Azure tag names are);
- uses the `env_tag_key` (case-insensitively);
- is named, in any case, `tenant`, `environment`, `resource`, `category` or `meter` (the fixed tree
  levels);
- would get the same FOCUS export column as another level or a fixed column
  (see [FOCUS export](focus-export.md)).

A file without `env_tag_key` (or with one that has leading or trailing whitespace) or without
`hierarchy` is rejected, and so is any unknown key, including
the old `solution_tag_key`, `component_tag_key` and `component_by_type` (the error names the
replacement).

Changing the hierarchy needs a wipe and a re-sync of every month; see
[Tagging](tagging.md#changing-the-hierarchy). See [Tagging](tagging.md) for how the levels are
applied.

### Optimization checks

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `recommendations.orphan_min_unattached_days` | `AZURECOSTMAP_RECOMMENDATIONS_ORPHAN_MIN_UNATTACHED_DAYS` | `7` | Days a managed disk must have been unattached before it is an orphan. |
| `recommendations.orphan_min_snapshot_days` | `AZURECOSTMAP_RECOMMENDATIONS_ORPHAN_MIN_SNAPSHOT_DAYS` | `30` | Age in days after which a snapshot is an orphan. Premium snapshots are flagged at any age. |
| `recommendations.settle_horizon_days` | `AZURECOSTMAP_RECOMMENDATIONS_SETTLE_HORIZON_DAYS` | `3` | The most recent days left out of the disk-metrics window, because they have not settled yet. Must be > 0. |
| `recommendations.metrics_lookback_days` | `AZURECOSTMAP_RECOMMENDATIONS_METRICS_LOOKBACK_DAYS` | `14` | Length in days of the disk-metrics window used by the disk re-tier check. Must be > 0. |
| `recommendations.rightsize_iops_threshold_pct` | `AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_IOPS_THRESHOLD_PCT` | `40` | IOPS-consumed P99 (percent) a disk must stay below to be considered for a cheaper tier. `0` or less means the default. |
| `recommendations.rightsize_cache_iops_threshold_pct` | `AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_CACHE_IOPS_THRESHOLD_PCT` | `5` | Stricter IOPS-consumed P99 ceiling for a disk with ReadOnly host caching before Premium SSD v2 (which has no host caching) is priced for it. `0` or less means the default. |
| `recommendations.reservation_low_use_pct` | `AZURECOSTMAP_RECOMMENDATIONS_RESERVATION_LOW_USE_PCT` | `95` | Utilisation percentage below which a reservation-waste finding is marked low use. Must be between 0 and 100. |

### Budget

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `budget.headroom_pct` | `AZURECOSTMAP_BUDGET_HEADROOM_PCT` | `10` | Percentage added on top of the forecast in the suggested budget: suggestion = forecast × (1 + headroom / 100). Must be a finite number ≥ 0. |

### Webhook

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `notify.webhook_url` | `AZURECOSTMAP_NOTIFY_WEBHOOK_URL` | empty (off) | Slack or Teams webhook URL. Must be `https`, with a host and without `user:password@`. The URL is a secret: it is never logged or shown in an error, only its host. |
| `notify.webhook_format` | `AZURECOSTMAP_NOTIFY_WEBHOOK_FORMAT` | `slack` | `slack` or `teams`. |

See [Integrations](integrations.md#webhook) for what is sent.

### Serve

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `serve.allowed_hosts` | `AZURECOSTMAP_ALLOWED_HOSTS` | empty | Extra `Host` header names that `serve` accepts besides `localhost`, `127.0.0.1` and `::1`. Comma-separated in the environment, a list in YAML. Names only: an entry with a port, a scheme or a `/` is rejected at startup. Matching is case-insensitive. |

Requests with any other `Host` get `403 forbidden: host not allowed`. The orchestrator probes
`/healthz` and `/readyz` are not checked.

### Logging

| Key | Environment variable | Default | Notes |
|---|---|---|---|
| `log.level` | `AZURECOSTMAP_LOG_LEVEL` | `info` | `trace`, `debug`, `info`, `warn`, `error`, `fatal` or `panic`. Logs go to stderr. |

### Inactive keys

These keys are read and parsed, but no feature uses them yet.

| Key | Environment variable | Default |
|---|---|---|
| `metrics.guest_enabled` | `AZURECOSTMAP_METRICS_GUEST_ENABLED` | `false` |
| `metrics.prometheus.url` | `AZURECOSTMAP_METRICS_PROMETHEUS_URL` | empty |

## Example file

```yaml
azure:
  mgmt_group: contoso-platform
  expected_subscriptions:
    - 00000000-0000-0000-0000-000000000001
    - 00000000-0000-0000-0000-000000000002
recommendations:
  rightsize_iops_threshold_pct: 30
budget:
  headroom_pct: 15
serve:
  allowed_hosts:
    - costs.contoso.example
log:
  level: debug
```

Credentials and the Neo4j password are usually kept in the environment rather than in this file.

## Command-line flags

| Command | Flag | Default | Notes |
|---|---|---|---|
| all | `--config path` | `./config.yaml` | YAML configuration file; may be missing. |
| `sync` | `--month YYYY-MM` | none | Billing month to ingest. Without it, `sync` updates the inventory only: no cost, no checks. |
| `serve` | `--addr host:port` | `127.0.0.1:8080` | Listen address. `--addr :8080` listens on every interface. |
| `export` | `--format focus-subset` | none, required | The only format. |
| `export` | `--month YYYY-MM` | none, required | A complete, synced month. |
| `export` | `--out file` | stdout | Output file, replaced atomically. |
| `reconcile` | `--month YYYY-MM` | none, required | Experimental. |
| `reconcile` | `--oracle file.xlsx` | none, required | Experimental. Cost export spreadsheet with the columns `SubscriptionId`, `subscriptionName`, `chargeType`, `paygCostInBillingCurrency` and `billingCurrency`. |

With no command, the binary runs `sync` (so `azurecostmap --config file` is a sync).

### What `--month` does

- **The current month:** ingests the month to date and the last complete month. The checks run,
  priced on the complete month.
- **The last complete month:** ingests it and runs the checks.
- **An older month:** ingests its cost only. Findings always describe the estate now, so only the
  newest complete month writes them.

Re-syncing a month replaces its cost; it never adds to it.

## Docker Compose and `.env`

`docker-compose.yml` reads `.env` (copy it from `.env.example`). It mounts no YAML file, so under
Compose every setting comes from the environment.

| Variable | Used by | Notes |
|---|---|---|
| `NEO4J_PASSWORD` | Compose and the app | Required: Compose refuses to start without it. Sets the Neo4j password. |
| `AZURE_TENANT_ID`, `AZURE_CLIENT_ID` | app | Passed through. |
| `AZURE_CERT_FILE` | Compose | Host path to the PEM file. Compose mounts it read-only at `/etc/azurecostmap/azure-sp.pem` and sets `AZURE_CLIENT_CERTIFICATE_PATH` to that path. Leave it unset to use a client secret. |
| `AZURE_CLIENT_SECRET` | app | Used when `AZURE_CERT_FILE` is unset. |
| `AZURECOSTMAP_MGMT_GROUP` | app | Required. |
| `AZURECOSTMAP_NEO4J_URI` | app outside Compose | For running the binary on the host. Compose overrides it inside its containers. |
| `AZURECOSTMAP_ALLOWED_HOSTS` | app | See [Serve](#serve). |
| `NEO4J_HTTP_PORT`, `NEO4J_BOLT_PORT` | Compose | Host ports for the Neo4j browser and Bolt. Defaults 7474 and 7687, bound to 127.0.0.1. |
| `API_PORT` | Compose | Host port of `serve`. Default 8080, bound to 127.0.0.1. |
| `NEO4J_TEST_PASSWORD` | Compose | Password of the throwaway `neo4j-test` service used by the integration tests. Default `azurecostmaptest`. |

Compose sets `AZURECOSTMAP_NEO4J_URI`, `AZURECOSTMAP_LOG_LEVEL` (`info`) and
`AZURE_CLIENT_CERTIFICATE_PATH` in the service definition, which takes precedence over the same names
in `.env`. To change the log level under Compose, edit `docker-compose.yml`.

Any other `AZURECOSTMAP_*` variable from the tables above can go in `.env`.

## Running the binary on the host

Export the variables, then run the binary:

```bash
set -a; . ./.env; set +a
export AZURE_CLIENT_CERTIFICATE_PATH=./azure-sp.pem   # when using a certificate
export AZURECOSTMAP_NEO4J_URI=bolt://localhost:7687
./bin/azurecostmap sync --month 2026-12
```

`scripts/run.sh` does the same for `go run`: it loads `.env` and passes its arguments through, for
example `./scripts/run.sh serve`.
