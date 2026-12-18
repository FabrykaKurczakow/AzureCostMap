# Getting started

This guide creates a read-only service principal, grants it the roles AzureCostMap needs, runs the
first sync and opens the UI. The second half covers operations and troubleshooting.

## 1. Create a service principal

AzureCostMap authenticates as a service principal with either a certificate (preferred) or a
client secret. It reads these variables:

| Variable | Meaning |
|---|---|
| `AZURE_TENANT_ID` | Tenant ID |
| `AZURE_CLIENT_ID` | Application (client) ID |
| `AZURE_CLIENT_CERTIFICATE_PATH` | PEM file with the certificate and an unencrypted private key |
| `AZURE_CLIENT_SECRET` | Client secret, used only when no certificate path is set |

Under Docker Compose, set `AZURE_CERT_FILE` to the host path of the PEM file instead of
`AZURE_CLIENT_CERTIFICATE_PATH`; Compose mounts the file and sets the path for you.

With the Azure CLI, create the principal with a self-signed certificate and the `Reader` role on
the management group in one step:

```bash
MG=/providers/Microsoft.Management/managementGroups/contoso-platform

az ad sp create-for-rbac --name azurecostmap-reader \
  --role Reader --scopes "$MG" \
  --create-cert
```

The output contains `appId` (the client ID), `tenant` (the tenant ID) and
`fileWithCertAndPrivateKey`, the path of a PEM file holding both the private key and the
certificate. Move that file somewhere safe and point `AZURE_CERT_FILE` (Compose) or
`AZURE_CLIENT_CERTIFICATE_PATH` (binary) at it. Never commit it.

For a client secret instead, leave out `--create-cert`; the output's `password` is the secret.

Reference:
[Create a service principal containing a certificate using Azure CLI](https://learn.microsoft.com/cli/azure/azure-cli-sp-tutorial-3).

## 2. Grant the roles

### What AzureCostMap calls

Every call is a read. The only non-Azure-Resource-Manager call is the public Retail Prices API.

| API | Endpoint | Used for |
|---|---|---|
| Subscriptions - List | `GET /subscriptions` | Visibility check at the start of every sync |
| Resource Graph | `POST /providers/Microsoft.ResourceGraph/resources`, scoped to the management group | Inventory (`resources`, `resourcecontainers`, `computeresources`) and Azure Advisor cost recommendations (`advisorresources`) |
| Cost Management Query | `POST /subscriptions/{id}/providers/Microsoft.CostManagement/query` | Actual cost per resource and meter; daily cost for the in-progress month's estimate |
| Cost Management Benefit Recommendations | `GET /subscriptions/{id}/providers/Microsoft.CostManagement/benefitRecommendations` | Savings-plan suggestions |
| Consumption Reservation Recommendations | `GET /subscriptions/{id}/providers/Microsoft.Consumption/reservationRecommendations` | Cross-check for the per-resource reservation estimate |
| Reservation Order - List | `GET /providers/Microsoft.Capacity/reservationOrders` | Reservation orders, for amortization and waste |
| Consumption Reservation Summaries and Details | `GET /providers/Microsoft.Capacity/reservationorders/{id}/providers/Microsoft.Consumption/reservationSummaries` and `.../reservationDetails` | Daily utilisation per order and which resources consumed it |
| Capacity Catalogs | `GET /subscriptions/{id}/providers/Microsoft.Capacity/catalogs` | Instance size flexibility groups and ratios |
| Azure Monitor Metrics | `GET {vm id}/providers/microsoft.insights/metrics` | Disk IOPS and throughput per VM disk, for the disk re-tier check |
| Azure Retail Prices | `GET https://prices.azure.com/api/retail/prices` | Disk and reservation list prices. Public, no authentication. |

### Role assignments

The recommended set is four read-only roles:

| Role | Scope | Why |
|---|---|---|
| **Reader** | The management group | Subscriptions - List, Resource Graph (including Advisor) and Capacity Catalogs. Its `*/read` action covers every control-plane read, metrics included, and Microsoft lists Reader as read-only on the Query API. |
| **Cost Management Reader** | The management group | The role Microsoft documents for cost data and cost recommendations: Cost Management Query, Benefit Recommendations, Consumption Reservation Recommendations (`Microsoft.CostManagement/*/read`, `Microsoft.Consumption/*/read`). |
| **Monitoring Reader** | The management group | The role Microsoft documents for querying Azure Monitor metrics. |
| **Reservations Reader** | Tenant: `/providers/Microsoft.Capacity` | Read access to every reservation in the tenant. Microsoft documents it as the role for viewing all reservations and their utilisation. |

Reader overlaps the second and third roles; they are listed because they are the roles Microsoft
names for cost data and metrics.

Assign the three management-group roles (Reader is already in place if you used the command
above):

```bash
APP_ID=<appId from step 1>
MG=/providers/Microsoft.Management/managementGroups/contoso-platform

az role assignment create --assignee "$APP_ID" --role "Cost Management Reader" --scope "$MG"
az role assignment create --assignee "$APP_ID" --role "Monitoring Reader" --scope "$MG"
```

**Reservations need a separate, tenant-level assignment.** A reservation is a tenant-level resource
with its own access control: it does not inherit roles from subscriptions or management groups.
Reservation Order - List returns only the orders the caller has access to. Without this role the
list comes back empty, and every reservation purchase in the bill is treated as 0% used (full
waste); the sync logs `reservation order has a purchase but no usage row this period; treating as
0% utilized (full waste)` for each order. Assigning a role at `/providers/Microsoft.Capacity`
requires User Access Administrator rights at the tenant level, which a Global Administrator gets by
elevating access (remove the elevation afterwards). Microsoft's PowerShell for it:

```powershell
Connect-AzAccount -Tenant <TenantId>
New-AzRoleAssignment -Scope "/providers/Microsoft.Capacity" -PrincipalId <ObjectId> -RoleDefinitionName "Reservations Reader"
```

`<ObjectId>` is the service principal's object ID (not the application ID).

The same with the Azure CLI, as a Global Administrator:

```bash
OBJ=$(az ad sp show --id "$APP_ID" --query id -o tsv)

# Elevate to User Access Administrator at "/" (if the next command then fails with
# AuthorizationFailed, run `az account clear` and `az login` to refresh the token).
az rest --method post --url "/providers/Microsoft.Authorization/elevateAccess?api-version=2016-07-01"

az role assignment create --assignee-object-id "$OBJ" --assignee-principal-type ServicePrincipal \
  --role "Reservations Reader" --scope "/providers/Microsoft.Capacity"

# Remove the elevation again.
az role assignment delete --assignee "$(az ad signed-in-user show --query id -o tsv)" \
  --role "User Access Administrator" --scope "/"
```

Instead of the tenant-level role, you can give the principal Reader on each reservation order; new
orders then need their own assignment.

**Billing account settings.** On an Enterprise Agreement, role-based cost access works only when
"Account owners can view charges" is on. On a Microsoft Customer Agreement, the billing profile
setting "Azure charges" must be on. Customers of a Cloud Solution Provider get Cost Management data
only on a Microsoft Customer Agreement, when the partner has enabled it.

After a cost role is assigned, Microsoft notes it can take up to 30 minutes before the data is
accessible.

References:

- Resource Graph permissions:
  <https://learn.microsoft.com/azure/governance/resource-graph/overview#permissions-in-azure-resource-graph>
- Reader role: <https://learn.microsoft.com/azure/role-based-access-control/built-in-roles/general#reader>
- Cost Management roles and the Query API:
  <https://learn.microsoft.com/azure/cost-management-billing/costs/understand-work-scopes>
- Cost Management access by scope and billing settings:
  <https://learn.microsoft.com/azure/cost-management-billing/costs/assign-access-acm-data>
- Cost Management Reader actions:
  <https://learn.microsoft.com/azure/role-based-access-control/built-in-roles/management-and-governance#cost-management-reader>
- Monitoring Reader:
  <https://learn.microsoft.com/azure/role-based-access-control/built-in-roles/monitor#monitoring-reader>
  and <https://learn.microsoft.com/azure/azure-monitor/fundamentals/roles-permissions-security>
- Advisor permissions: <https://learn.microsoft.com/azure/advisor/permissions>
- Reservation permissions: <https://learn.microsoft.com/azure/cost-management-billing/reservations/view-reservations>
- Reservation utilisation access:
  <https://learn.microsoft.com/azure/cost-management-billing/reservations/reservation-utilization>
- Reservations Reader at tenant level:
  <https://learn.microsoft.com/azure/cost-management-billing/reservations/manage-reservations-rbac-powershell>
- Reservation Order - List:
  <https://learn.microsoft.com/rest/api/reserved-vm-instances/reservation-order/list>
- Elevate access: <https://learn.microsoft.com/azure/role-based-access-control/elevate-access-global-admin>
- Retail Prices API: <https://learn.microsoft.com/rest/api/cost-management/retail-prices/azure-retail-prices>

## 3. Configure

```bash
cp .env.example .env
```

Fill in these lines (edit the existing lines in `.env` in place rather than appending new ones):

```bash
NEO4J_PASSWORD=choose-a-password
AZURE_TENANT_ID=00000000-0000-0000-0000-000000000000
AZURE_CLIENT_ID=00000000-0000-0000-0000-000000000001
AZURE_CERT_FILE=./azure-sp.pem          # or AZURE_CLIENT_SECRET=...
AZURECOSTMAP_MGMT_GROUP=contoso-platform
```

`AZURECOSTMAP_MGMT_GROUP` is required: every command refuses to start without it. It is the
management group ID, not its display name. To read the whole tenant, use the tenant root group,
whose ID is the tenant ID. All settings are described in [Configuration](configuration.md).

**Certificate file permissions under Docker.** The image runs as the distroless `nonroot` user
(uid 65532), so the mounted PEM file must be readable by uid 65532. A file with mode `600` owned by
your own user is unreadable inside the container on Linux; Docker Desktop on macOS usually hides
this. Either:

```bash
chmod 644 azure-sp.pem             # keep it in a directory only you can reach
# or
sudo chown 65532 azure-sp.pem && chmod 400 azure-sp.pem
```

Otherwise the sync fails with `permission denied` while reading the certificate (see
[Common errors](#common-errors)).

## 4. First sync

```bash
docker compose up -d neo4j
docker compose --profile app run --build --rm azurecostmap-sync sync --month 2026-12
```

Pass the current month. The sync then:

1. checks which subscriptions the principal can see, and stops if it sees none;
2. crawls the inventory under the management group;
3. ingests the last complete month and the current month to date, amortizes reservations and
   checks that the stored total matches what Cost Management returned;
4. runs the optimization checks on the last complete month;
5. prints a one-line summary.

Each later sync with checks prints what changed since the previous one, for example
`Since last sync: 2 new (74.70 EUR), 0 reopened (0.00 EUR), 1 resolved (21.90 EUR), headline 361.15 EUR → 418.05 EUR (4.10 EUR from changed amounts and overlaps)`.

Without `--month`, `sync` updates the inventory only.

## 5. Open the UI

```bash
docker compose --profile app up -d --build azurecostmap-api
```

Open <http://localhost:8080>. To use a different host port, set `API_PORT` in `.env`.

Inside its container, `serve` listens on all interfaces (`--addr :8080`); Compose publishes the
port on 127.0.0.1 only. There is no login: see the warning in the [README](../README.md#limitations).

---

# Operations and troubleshooting

## Neo4j

Docker Compose runs `neo4j:2026.11-community` with no plugins: AzureCostMap needs neither APOC nor
GDS. Data lives in the named volumes `neo4j_data` and `neo4j_logs`. The Neo4j browser is at
<http://localhost:7474> (user `neo4j`, password `NEO4J_PASSWORD`).

Every command applies pending schema migrations when it connects, so a new version upgrades the
graph the first time any command runs, `serve` included.

## Wipe and start over

```bash
docker compose down -v
docker compose up -d neo4j
docker compose --profile app run --build --rm azurecostmap-sync sync --month 2026-12
```

`down -v` deletes the volumes, so every synced month and every finding is gone. You need this when
the estate's billing currency changes: a month in a different currency from the recorded one fails
the sync.

## Deleted resources

Nothing is deleted from the graph. A resource or resource group that a sync no longer finds is
marked archived, with the time it was archived; if it comes back, it becomes live again. Cost
billed to it stays attached, and the UI labels such spend as being on a resource that no longer
exists. Cost billed to a resource that Resource Graph never returned is labelled "bill-only".

The archive step is guarded:

- It runs only after a complete crawl. A crawl that returns no resources archives nothing.
- It covers only the subscriptions the crawl returned. A subscription the principal can no longer
  see (for example after a role assignment was removed) keeps its resources live instead of having
  them all archived.

## How long a sync takes, and throttling

A sync takes minutes: expect roughly 5 to 10 minutes for about ten subscriptions. Most of the time
goes to Cost Management, which allows, per tenant, 12 query
processing units per 10 seconds, 60 per minute and 600 per hour, where one month of data costs one
unit ([Microsoft Learn](https://learn.microsoft.com/azure/cost-management-billing/costs/manage-automation#query-api-query-processing-units)).
Those quotas are shared with everyone else in the tenant who uses Cost Management, the portal
included.

AzureCostMap stays inside them:

- **Pacing.** It waits at least 1.2 seconds before every Cost Management query (about 50 per
  minute), and queries the subscriptions one after another.
- **Retry-after headers.** On a 429 or a 5xx it retries up to 8 times. It waits for the largest of
  the service's own retry-after headers
  (`x-ms-ratelimit-microsoft.costmanagement-qpu-retry-after`,
  `x-ms-ratelimit-microsoft.costmanagement-entity-retry-after`,
  `x-ms-ratelimit-microsoft.costmanagement-clienttype-retry-after`,
  `x-ms-ratelimit-microsoft.consumption-retry-after`), or the standard `Retry-After` when none of
  those is present, but never less than an exponential step of 1, 2, 4… seconds (capped at 30).
  A single hint is honoured for at most 5 minutes.
- **Remaining-request counters.** When a response reports 0 requests left on the entity or
  client-type quota, the next request waits for the matching retry-after, or 60 seconds if there is
  none.

A throttled request logs a warning with every `x-ms-ratelimit-*` header, so the log shows which
quota ran out. When retries run out, or any subscription's cost query fails, the sync stops without
writing that month: a partial month is never stored.

A sync with `--month` sends at least one cost query per subscription and ingested month, plus,
for the month in progress, one daily-cost query per subscription. (A failed daily query only
drops the current-month estimate, with a warning; it does not stop the sync.) Microsoft recommends calling the cost APIs no more than once a
day, because cost data is refreshed about every four hours; schedule `sync` accordingly.

## Common errors

**`reservation order has usage but no purchase this period (data gap); treating as zero-cost`.** Not
a permission problem: Azure returned usage for the order, but the synced month's cost data has no
purchase row for it, so that order adds no amortized cost for the month. A missing Reservations
Reader role shows the opposite warning, `… has a purchase but no usage row …` (see step 2).

**Configuration.** The command stops before doing anything and names the missing or invalid key:

```
validating config: azure.mgmt_group is required (AZURECOSTMAP_MGMT_GROUP)
validating config: a service-principal credential is required: set AZURE_CLIENT_CERTIFICATE_PATH (preferred) or AZURE_CLIENT_SECRET
validating config: neo4j.password is required (NEO4J_PASSWORD)
validating config: serve.allowed_hosts entry "proxy:443" must be a host name without port or scheme
```

**Permission denied reading the certificate.**

```
resolving credential: reading certificate /etc/azurecostmap/azure-sp.pem: open /etc/azurecostmap/azure-sp.pem: permission denied
```

The container runs as uid 65532 and cannot read the mounted PEM file. Make it readable by that
user (see [Certificate file permissions under Docker](#3-configure)).

**The principal sees no subscriptions.**

```
scope-coverage check failed: the service principal can see no subscriptions (after denylist) — inventory would be silently empty
```

The principal has no role on any subscription yet, or its assignments have not applied. Check the
Reader assignment on the management group.

**403 from one API.** Every Azure failure (except the daily-cost query above) stops the sync before anything from the failing step is
written. The message names the API, for example `cost request failed: status 403: ...` (Cost
Management), `reservation request failed: status 403: ...` (Capacity and Consumption) or
`disk metrics for <disk id> lun 0: ...` (Azure Monitor). Grant the role from the table in
[step 2](#role-assignments) that covers that API.

**More than one currency.**

```
cost rows for 2026-11 are in more than one currency (<subscription>=EUR, <subscription>=USD): one estate must bill in one currency
```

Point `AZURECOSTMAP_MGMT_GROUP` at a management group whose subscriptions all bill in one currency.
A month whose currency differs from the one already stored fails with `wipe the graph and re-sync`.

**A month with no cost at all.** On an empty graph, a first `--month` with no cost rows fails with
`billing currency cannot be determined`: the currency is never guessed. Sync a month that has
spend.

**"No cost data synced yet".** Until a sync with `--month` has stored cost, the UI shows
`No cost data synced yet — run azurecostmap sync --month YYYY-MM`, and the API's money routes
answer `404`. A sync without `--month` loads only the inventory.

**"no complete month synced".** `/api/tree` and `/api/components` without `?month=` (and the MCP
tools without `month`) answer `404` with this message when no complete month is stored, which
includes an empty graph. See [Integrations](integrations.md#month-parameter).

**`UI not built`.** `GET /` answers `503` when the binary was built without the web UI. Build the
UI (`bun run build` in `web/`) before `go build`, or use the Docker image, which always includes it.

**`403 forbidden: host not allowed`.** `serve` received a `Host` header it does not accept. Add the
name to `AZURECOSTMAP_ALLOWED_HOSTS`.

## Uninstall

1. Stop and delete the containers and the graph:
   ```bash
   docker compose --profile app down -v
   ```
2. Remove the role assignments:
   ```bash
   az role assignment delete --assignee "$APP_ID" --scope "$MG"
   ```
   and, as a user with tenant-level User Access Administrator rights, the Reservations Reader
   assignment at `/providers/Microsoft.Capacity`.
3. Delete the application and its service principal:
   ```bash
   az ad app delete --id "$APP_ID"
   ```
4. Delete the PEM file or the client secret you stored.
