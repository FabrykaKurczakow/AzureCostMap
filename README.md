# AzureCostMap

AzureCostMap pulls an Azure estate into a Neo4j graph and joins the bill onto it, one resource
at a time. It reads the inventory from Azure Resource Graph, the costs from Cost Management,
reservations from the Capacity and Consumption APIs and disk metrics from Azure Monitor. It then
serves a read-only web UI, a JSON API and an MCP endpoint over the result.

It answers questions such as:

- Where did the money go this month, by environment, your tag hierarchy (solution and component by
  default), resource and meter?
- What changed since last month, and which resources drove the change?
- What does a resource cost once its attached disks, NICs and IPs are counted?
- Which reservations go unused, which resources should be reserved, and which disks, IPs, load
  balancers and snapshots can be deleted or moved to a cheaper tier?

Everything is keyed on the ARM resource id (lowercased). Each month's ingested cost is checked
against the total Cost Management returned before the sync reports success.

The screenshots below show a synthetic demo estate; all names and amounts are made up.

![Overview: amortized cost per environment over six months](docs/img/overview-trend.png)

## Features

### Command line

| Command | What it does |
|---|---|
| `azurecostmap sync [--month YYYY-MM]` | Crawls the inventory under one management group into Neo4j. With `--month`, it also ingests that month's cost, amortizes reservations and runs the optimization checks. |
| `azurecostmap serve [--addr 127.0.0.1:8080]` | Serves the web UI, the HTTP API and the MCP endpoint, read-only. |
| `azurecostmap export --format focus-subset --month YYYY-MM [--out file]` | Writes one complete month as CSV, using FOCUS 1.4 column names and values for a subset of the columns. See [FOCUS export](docs/focus-export.md). |
| `azurecostmap reconcile --month YYYY-MM --oracle file.xlsx` | **Experimental.** Compares the graph's actual cost per subscription with a cost export spreadsheet (`.xlsx`, columns listed in [Configuration](docs/configuration.md#command-line-flags)). |

Every command accepts `--config path` (default `./config.yaml`; a missing file is fine). Running
the binary with no command runs `sync`. The exit code is 0 on success, 1 when a command fails and 2
for invalid arguments.

### Web UI

The UI has three tabs.

- **Overview.** Amortized cost per environment for every synced month, with an estimate for the
  month in progress. It also shows a suggested budget for next month per environment: active
  reservations plus a smoothed on-demand forecast plus configurable headroom.
- **Explore.** The cost tree (tenant > environment > your hierarchy levels > resource > cost
  category > meter; by default the levels are solution > component, and you can configure any
  number of tag levels) in three views:
  - **Icicle**, with a compare mode that colours every node by how much it grew or shrank against
    another month, plus a "top movers" list;
  - **List**, a table at each level;
  - **Graph**, the containment graph (subscriptions, resource groups, resources) with attached
    disks, NICs, public IPs, private endpoints and load-balancer pools, and each resource's cost
    with its attachments.
  Spend on resources that no longer exist, or that were billed but never appeared in Resource
  Graph, is marked as such.
- **Optimization.** Findings from the latest sync, one savings headline, and a per-kind view:
  - reservation waste, with per-order utilisation by month;
  - under-reserved resources, i.e. VMs and scale sets whose steady on-demand spend a one-year
    reservation would cut;
  - orphans: unattached managed disks, unassociated public IPs, empty load balancers, and old or
    Premium snapshots;
  - disk re-tier: Premium SSD v1 data disks whose measured IOPS and throughput fit a cheaper tier.
  Savings-plan suggestions from Azure and findings in a currency other than the billing currency
  are listed separately and never added to the headline. A "since last sync" section lists the
  new, reopened and resolved findings, and the whole set can be downloaded as CSV.

Resources tagged `azurecostmap=keep` keep their delete-type findings out of the headline. See
[Tagging](docs/tagging.md).

![Explore: icicle compare of two months](docs/img/explore-icicle-compare.png)

![Explore: containment graph of one resource group, from a demo estate billed in PLN](docs/img/explore-graph-pln.png)

![Optimization: unified findings with the since-last-sync line](docs/img/optimization-findings.png)

### Integrations

- **HTTP API.** JSON under `/api/*`: the same data the UI shows.
- **MCP.** A read-only MCP server at `/mcp` (streamable HTTP) with seven tools: cost trend,
  cost per hierarchy group, cost tree, findings, graph neighbourhood, budget suggestion and changes since the
  last sync.
- **Webhook.** Optionally, `sync` posts its "since last sync" summary to a Slack or Microsoft
  Teams webhook.
- **CSV.** Findings as CSV, and the FOCUS-subset cost export.

See [Integrations](docs/integrations.md).

## Quick start

You need Docker with Compose, a management group to read and a service principal that can read
it. [Getting started](docs/getting-started.md) shows how to create the service principal and which
roles it needs.

1. **Configure.** Copy `.env.example` to `.env` and set `NEO4J_PASSWORD`, `AZURE_TENANT_ID`,
   `AZURE_CLIENT_ID` and `AZURECOSTMAP_MGMT_GROUP`. `AZURECOSTMAP_MGMT_GROUP` is required: it is
   the ID of the management group to sync (not its display name), and every command refuses to
   start without it. For the credential, set either `AZURE_CERT_FILE` (the host path to a PEM
   file holding the certificate and an unencrypted private key, readable by uid 65532: see
   [Getting started](docs/getting-started.md#3-configure)) or `AZURE_CLIENT_SECRET`.
2. **Start Neo4j.**
   ```bash
   docker compose up -d neo4j
   ```
3. **Run the first sync.** Use the current month: the sync then also loads the last complete
   month and runs the optimization checks.
   ```bash
   docker compose --profile app run --build --rm azurecostmap-sync sync --month YYYY-MM
   ```
   Replace `YYYY-MM` with the current month, for example `2026-12`.
4. **Start the UI.**
   ```bash
   docker compose --profile app up -d --build azurecostmap-api
   ```
5. **Open** <http://localhost:8080> (or the port set in `API_PORT`).

To fill the trend with history, sync earlier months one at a time (`sync --month 2026-11`, then
`sync --month 2026-10`, and so on). A past month loads cost only; the checks run only for the
newest complete month.

To build from source instead: Go (version in `go.mod`) and bun (version in `web/package.json`).

```bash
(cd web && bun install && bun run build)   # optional: without it, GET / answers 503 "UI not built"
go build -o bin/azurecostmap ./cmd/azurecostmap
```

## Limitations

> **Warning: `serve` has no authentication.** Anyone who can reach its port can read every cost,
> resource name and finding through the UI, `/api/*` and `/mcp`.
>
> - By default the binary listens on `127.0.0.1:8080` only, and the provided Compose file
>   publishes the port on `127.0.0.1` only.
> - `--addr :8080`, `docker run -p 8080:8080` (which publishes on every interface), or a reverse
>   proxy without authentication publishes all cost data to the network.
> - The `Host` allowlist (`localhost`, `127.0.0.1`, `[::1]` plus `AZURECOSTMAP_ALLOWED_HOSTS`)
>   stops DNS-rebinding attacks from web pages in a browser. It is not access control: any
>   non-browser client that reaches the port can send `Host: localhost`.
>
> For remote access, put `serve` behind a reverse proxy that authenticates users and list the
> proxy's host names in `AZURECOSTMAP_ALLOWED_HOSTS`. See [SECURITY.md](SECURITY.md).

- **One billing currency per estate.** The graph records the currency of the first month you sync
  and every amount is shown in it. Any currency works. Non-EUR currencies are covered by automated
  tests only; the tool has not yet been run against a real non-EUR estate.
- **A management group with more than one billing currency fails the sync.** The error lists every
  subscription and its currency. A month in a different currency from the one recorded also fails;
  wipe the graph and sync again.
- **No currency conversion.** Savings that Azure reports in another currency (for example USD
  savings-plan suggestions) are shown in that currency and never summed with billing-currency
  amounts.
- **Read-only.** AzureCostMap never changes anything in Azure. Every finding is advice for a person
  to act on.
- **Cost is queried per subscription.** Charges that carry no subscription are not ingested.
- **The FOCUS export is a subset.** It is not a conformant FOCUS dataset. See
  [FOCUS export](docs/focus-export.md).

## Documentation

- [Getting started](docs/getting-started.md): service principal, roles, first sync, operations and
  troubleshooting
- [Configuration](docs/configuration.md): every setting, environment variable and flag
- [Integrations](docs/integrations.md): HTTP API, MCP, webhook, findings CSV
- [FOCUS export](docs/focus-export.md): columns, row rule, known gaps
- [Tagging](docs/tagging.md): how resources are grouped into environments and a configurable
  tag hierarchy

## License

Apache License 2.0. See [LICENSE](LICENSE).
