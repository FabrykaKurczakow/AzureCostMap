# Integrations

`azurecostmap serve` exposes the same read-only data three ways: the web UI, a JSON API and an MCP
endpoint. `sync` can also post a summary to a webhook.

> **No authentication.** Everything below is readable by anyone who can reach `serve` and passes
> the `Host` check (`localhost`, `127.0.0.1`, `[::1]` and the names in
> `AZURECOSTMAP_ALLOWED_HOSTS`). See [Configuration](configuration.md#serve).

## HTTP API

All routes are `GET` and return JSON unless noted. Every response carries
`X-Content-Type-Options: nosniff`.

### Money and the billing currency

Every money route returns `billing_currency`, the ISO 4217 code of the estate's billing currency,
and every amount in it. Before the first sync with `--month` there is no billing currency, and the
money routes answer:

```json
404 {"error": "no billing currency recorded: run sync --month YYYY-MM", "code": "no_cost_data"}
```

The exception is `/api/tree` and `/api/groups` called without `month`: they resolve the month
first, so on an empty graph they answer `404 {"error": "no complete month synced"}` without a
`code`.

`/api/tree` and `/api/groups` read the hierarchy level names the graph records. With none recorded
they answer `409 {"error": "no hierarchy recorded; re-sync"}`. When the graph holds a resource whose
stored hierarchy does not match them (it was synced with another hierarchy) they answer
`409 {"error": "hierarchy mismatch: the graph holds data from a different hierarchy; wipe and re-sync"}`;
the resource and the values are logged at error level, not returned. See
[Tagging](tagging.md#changing-the-hierarchy). The MCP tools `cost_tree` and `cost_groups` return the
same messages as tool errors.

Errors always have the shape `{"error": "..."}`. Internal details are logged, never returned.

### Month parameter

Where a route takes `?month=YYYY-MM`, leaving it out means the newest complete month. A complete
month has been synced, is before the current UTC month, and has no in-progress estimate. With no
complete month the route answers `404 {"error": "no complete month synced"}`; a malformed month
answers `400`.

### Routes

| Route | Parameters | Returns |
|---|---|---|
| `/api/tree` | `month` | The cost tree for a month: tenant > environment > the configured hierarchy levels (by default solution > component) > resource > category > meter. Each node has `name`, `level`, `amount` and `pct` (share of its parent); a hierarchy node's `level` is its tag key. Resource nodes add `type`, `resource_group`, `id` (resource id) and `sku`. A resource whose spend is not on a current resource adds `untracked` (`deleted`, `bill-only` or `purchase`) and `original_type`. |
| `/api/groups` | `month`, `level` | Cost per value of one hierarchy level, largest first (ties by name): `{billing_currency, level, groups: [{name, amount, pct}]}`. `level` is a hierarchy tag key and defaults to the deepest level. An unknown level, or a hierarchy with no levels, answers `400`. |
| `/api/trend` | none | Amortized cost per environment for every synced month: `environments`, and `series: [{month, total_amount, reservation_amount, by_environment, by_environment_reservation_amount, estimate?}]`. `estimate` is present only for a month that was still in progress at its last sync. |
| `/api/budget` | none | Suggested budget for the month after the newest complete month, per environment and in total: the reservation part (active orders), a smoothed on-demand forecast with its error band, the suggestion with headroom, the in-progress month's estimate and a back-test. |
| `/api/recommendations` | `kind`, `subscription`, `include_stale` | Findings, optionally filtered by kind and subscription. |
| `/api/recommendations/reservation-gaps` | `subscription`, `include_stale` | Findings of kind `under-reserved` (Azure Advisor reservation and savings-plan coverage advice). |
| `/api/recommendations/reservation-resource` | `subscription`, `include_stale` | Findings of kind `under-reserved-resource`: VMs and scale sets a one-year reservation would make cheaper. |
| `/api/recommendations/reservation-waste` | `subscription`, `include_stale` | Findings of kind `reservation-waste`: unused reservation capacity per order. |
| `/api/recommendations/disk-retier` | `subscription`, `include_stale` | Findings of kind `disk-retier`: Premium SSD v1 data disks with a cheaper tier that fits their load. |
| `/api/recommendations/unified` | `subscription`, `include_stale` | Every kind resolved into one view (where two findings target the same resource, one wins), with `total_amount` (the savings headline), the findings, a `rollup` by subscription and resource group, `degraded` (kinds that did not evaluate) and `coverage`. |
| `/api/recommendations/export.csv` | `subscription`, `include_stale` | The unified set as CSV. See [Findings CSV](#findings-csv). |
| `/api/changes` | none | What the newest sync with checks changed: new, reopened and resolved findings, their sums, and the headline before and after. `first_run` is true when there is no earlier sync to compare. |
| `/api/graph` | `month` (required), `node`, `limit` | One containment neighbourhood: the focus node, its ancestors, up to `limit` children (default 50, 1–200) and the edges between them. `node` is `<kind>:<key>` with kind `tenant`, `subscription`, `resource-group` or `resource`; leaving it out means the tenant. When the focus is a resource that owns attachments (for example a VM), `focus.attachments` gives its cost with its attached disks, NICs, public IPs and the like; otherwise it is `null`. An unsynced month and an unknown node are separate `404`s. |
| `/api/reservations/utilisation` | none | Every reservation order's utilisation per complete month (`purchase_amount`, `used_amount`, `waste_amount`, `util_pct`), and a summary of the newest complete month per currency. |
| `/api/healthz` | none | `{"status":"ok"}`. |
| `/healthz` | none | Liveness: `{"status":"ok"}` while the process runs. Not subject to the `Host` check. |
| `/readyz` | none | Readiness: pings Neo4j with a 2-second timeout; `503 {"status":"unavailable"}` when it is unreachable. Not subject to the `Host` check. |
| `/mcp` | | The MCP endpoint, see below. |
| `/` | | The web UI. `503` when the binary was built without it. |
| `/index.html` | | Redirects to `/`. |
| `/assets/` | | The UI's static files. |

`include_stale` is `true` or `false` (default `false`); anything else is a `400`. Stale findings are
ones a later sync no longer reported.

### Findings

Each finding in the recommendation routes has:

| Field | Meaning |
|---|---|
| `kind` | `orphan`, `disk-retier`, `under-reserved-resource`, `reservation-waste`, `under-reserved` or `savings-plan-context` |
| `action` | What to do: `delete`, `review-aks`, `retier`, `review-reservation`, `buy-reservation` or `buy-savings-plan` |
| `target_resource_id` | The resource the finding is about |
| `savings_amount`, `currency` | Monthly saving, in the finding's own currency (never converted) |
| `source`, `lookback`, `as_of_run`, `age_seconds`, `stale` | Where the finding came from, which period it was computed over, and when |
| `detail` | Per-kind evidence (sizes, prices, utilisation, guidance) |
| `aks_cluster` | Set when the target is in an AKS-managed resource group |
| `kept_by_tag` | `true` when the target carries `azurecostmap=keep` |

Findings are split into lists, and only `items` may be summed:

- `items`: findings in the billing currency that count toward the headline;
- `foreign_items`: the same kinds in another currency;
- `context_items`: savings-plan suggestions, in any currency;
- `kept_items`: delete-type findings on resources tagged `azurecostmap=keep`.

`unevaluated: true` means the checks never ran for the request; an empty `items` with
`unevaluated: false` means they ran and found nothing. `coverage` lists, per check, how many items it
examined, flagged and skipped (with reasons).

## MCP

`serve` hosts a read-only [Model Context Protocol](https://modelcontextprotocol.io) server at
`/mcp`:

- **Transport:** streamable HTTP, stateless, plain JSON responses. Send `POST` requests; there are
  no sessions.
- **No authentication.** Same exposure as the UI and `/api/*`, including the `Host` check. Browser
  cross-site requests are rejected.
- Every tool is read-only and returns the same JSON as the matching HTTP route, as one text block.

| Tool | Input | Same JSON as |
|---|---|---|
| `cost_trend` | none | `/api/trend` |
| `cost_groups` | `month?`, `level?` | `/api/groups` |
| `cost_tree` | `month?`, `depth?`, `environment?`, `level?`, `name?` | `/api/tree`, cut below `depth` |
| `findings` | `subscription?`, `include_stale?` | `/api/recommendations/unified` |
| `graph_neighbourhood` | `month?`, `ref`, `limit?` | `/api/graph` |
| `budget_suggestion` | none | `/api/budget` |
| `changes_since_last_sync` | none | `/api/changes` |

- `month` defaults to the newest complete month.
- `cost_tree.depth` is one of `tenant`, `environment`, a hierarchy level's tag key, `resource`,
  `category` or `meter`. It defaults to the deepest hierarchy level (`environment` with no
  levels). The full tree of a large estate is too big for a model's context, so pair `resource`
  or deeper with a filter. `environment` keeps one environment; `level` with `name` (set both or
  neither) keeps the nodes of that hierarchy level with that exact name, and needs a depth at that
  level or deeper. Amounts are always the node's full figures, never recomputed for the filtered
  view.
- `graph_neighbourhood.ref` is `<kind>:<key>` as for `/api/graph`; an empty string or `tenant:`
  means the tenant. `limit` is 1–200, default 50.

Point your MCP client at `http://localhost:8080/mcp` as an HTTP (streamable HTTP) server. The file
and key names depend on the client; a typical entry looks like this:

```json
{
  "mcpServers": {
    "azurecostmap": {
      "type": "http",
      "url": "http://localhost:8080/mcp"
    }
  }
}
```

A client running in a vendor's cloud cannot reach a `serve` bound to your machine's loopback
address.

## Webhook

When `notify.webhook_url` is set, each `sync` whose checks ran posts its summary to a Slack incoming
webhook or a Microsoft Teams Workflows webhook. Syncs without `--month`, syncs of a past month and
failed syncs post nothing. A failed post logs a warning and never fails the sync. Redirects are not
followed, and any 2xx answer counts as success.

| Key | Environment variable | Default |
|---|---|---|
| `notify.webhook_url` | `AZURECOSTMAP_NOTIFY_WEBHOOK_URL` | empty (off); must be `https` with a host |
| `notify.webhook_format` | `AZURECOSTMAP_NOTIFY_WEBHOOK_FORMAT` | `slack` (or `teams`) |

The message is the same line `sync` prints, followed by up to 5 new, 5 reopened and 5 resolved
findings and a `+N more` count for the rest:

```
Since last sync: 2 new (72.05 EUR), 0 reopened (0.00 EUR), 1 resolved (21.90 EUR), headline 361.15 EUR → 415.40 EUR (4.10 EUR from changed amounts and overlaps)
New:
• orphan · disk-shop-old-01 · 68.40 EUR
• orphan · pip-shop-dev · 3.65 EUR
Resolved:
• disk-retier · datadisk-shop-api-01 · 21.90 EUR
```

- **Slack:** the body is `{"text": "..."}`. Create an incoming webhook for the channel and use its
  URL.
- **Teams:** the body is a message with one Adaptive Card (version 1.4), one text block per line.
  In the channel, add the Workflows template "Send webhook alerts to a channel", use the URL it
  gives you, and set `webhook_format: teams`. The flow answers 202 when it accepts the request,
  which does not prove delivery; check the flow's run history.

Neither body has been posted to a real Slack or Teams endpoint yet; both follow the vendors'
documented formats and are tested against a local server.

**Data disclosure.** The webhook sends data to a third party (Slack or Microsoft). It sends:

- the savings headline before and after, the sums and counts of new, reopened and resolved
  findings, in the billing currency;
- for each listed finding: its kind, a short name and its saving. The short name is the last
  segment of the finding's target id:
  - for orphans, disk re-tier and under-reserved resources: the resource name;
  - for reservation waste: the full reservation order ID;
  - for Azure Advisor coverage advice: the recommendation category and type, e.g.
    `reservation_...`;
  - for savings-plan suggestions: `savings plan <sku> <term>`.
  If a target id ended with `/`, the whole id would be sent; the targets AzureCostMap builds do not.

Subscription IDs and resource group names are not part of these short names. The webhook URL contains its post token:
keep it in `.env`, not in a committed file.

## Findings CSV

`GET /api/recommendations/export.csv` (the "Download CSV" link in the Optimization tab) returns the
unified set as `azurecostmap-findings-YYYY-MM-DD.csv`, UTF-8 with a byte-order mark so that Excel
reads it correctly. It honours `subscription` and `include_stale` like `/api/recommendations/unified`.

Rows come in this order: counted findings (in the view's order), findings in another currency,
savings-plan suggestions, then kept findings. Zero-saving findings are included. An empty result is
a header-only file.

| Column | Meaning |
|---|---|
| `kind` | Finding kind |
| `action` | What to do |
| `target_resource_id` | The resource |
| `subscription_id`, `resource_group`, `resource_type` | Parsed from the resource id |
| `savings` | Monthly saving, in `currency`, unrounded |
| `currency` | The row's own currency; nothing is converted or summed |
| `source`, `lookback`, `as_of_run` | Origin and period |
| `stale` | `true` for superseded findings |
| `guidance` | AzureCostMap's advice text, where the kind has one |
| `kept_by_tag` | `true` when the resource carries `azurecostmap=keep`. This marks the tag only: a kept resource's non-delete finding (for example a re-tier) is still counted. Whether a row counts follows from its position. |

Values are written as stored, without formula-injection escaping: no column holds free text from
Azure. Resource ids, subscription IDs, types and resource group names cannot start a formula (Azure
does not allow `=`, `+`, `@` in resource group names; a leading `-` is allowed), and `guidance` is
text AzureCostMap writes itself. The free-text problem and solution descriptions from Azure Advisor
are not exported.
