# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [0.1.0] - Unreleased

First public release.

### Added

- **`sync`**: crawls an Azure estate through Azure Resource Graph, scoped to a management
  group, into a Neo4j graph keyed on ARM resource id (tenant → subscription → resource group →
  resource). Resources that disappear are archived, not deleted. Includes a scope check
  against an expected subscription list and an optional deny list.
- Resource relations in the graph: VM and VMSS disk attachments, NICs, public IPs, load
  balancer pools, private endpoints, AKS node pools and node resource groups, and
  instance-size-flexibility families.
- Classification of every resource into solution, environment and component from tags and a
  configurable component map, with inheritance for AKS and Databricks managed resource groups.
- **Cost ingestion** (`sync --month YYYY-MM`) from Cost Management, routed onto resources,
  with stubs for resources deleted mid-month so no cost is lost.
- **Reservation amortization** per order: used capacity spread onto consuming resources,
  unused capacity reported as waste.
- **Reconciliation gates** that stop the sync when stored cost, amortized cost and reservation
  splits do not add up.
- **Single billing currency** derived from the cost data and stored on the tenant; mixed or
  missing currencies fail the sync. No currency conversion anywhere.
- **Savings checks**: orphaned disks, public IPs, load balancers and snapshots; Premium SSD
  disk re-tiering using Azure Monitor metrics and retail prices; per-resource reservation
  estimates; reservation waste; Azure savings plan recommendations as context; Azure Advisor as
  a fallback.
- **Unified findings view** with one finding per resource, a currency-checked savings total,
  foreign-currency and context findings listed separately, and per-check coverage.
- `azurecostmap=keep` resource tag to set delete-type findings aside from the total.
- Change summary per sync (new, reopened and resolved findings) and an optional Slack or
  Teams webhook that receives it.
- Reservation utilisation per order and month, a suggested monthly budget, and an estimate for
  the in-progress month.
- **`serve`**: read-only HTTP server with an embedded React web UI (overview, cost explorer
  with tree, icicle chart and resource graph, optimization findings), a JSON API, a findings
  CSV export, and an MCP endpoint at `/mcp`.
- Local-by-default serving: binds to `127.0.0.1`, Host allowlist, cross-origin protection on
  `/mcp`.
- **`export`**: complete month as a CSV with a subset of FOCUS columns.
- **`reconcile`**: compares the graph's per-subscription cost with a resource-level cost
  export in `.xlsx` form.
- Service principal authentication with a client certificate (preferred) or a client secret.
- Container image (distroless, non-root) and a Docker Compose setup for Neo4j and the app.
