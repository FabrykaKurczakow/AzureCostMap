# Tagging

AzureCostMap groups cost in this tree:

```
tenant → environment → <hierarchy levels> → resource → cost category → meter
```

The environment and the hierarchy levels of a resource come from its Azure tags, read at sync time.
A small file, the component map, names the environment tag and lists the hierarchy levels, each
with its optional fallbacks. The default hierarchy has two levels, `solution` then `component`:

```
tenant → environment → solution → component → resource → cost category → meter
```

## Environment and the hierarchy levels

| Dimension | Default tag key | Meaning |
|---|---|---|
| environment | `environment` | Where the resource runs, e.g. `prod`, `staging`, `dev`. Always the first level. |
| solution (level 1) | `solution` | The product or workload it belongs to, e.g. `web-shop` |
| component (level 2) | `component` | The group one level above the resource, e.g. `database`, `network`, `storage` |

Environment is fixed: it is always there, always first, and named by `env_tag_key`. The levels
below it are yours to choose. List any number of tag keys, root to leaf, under `hierarchy` in the
component map; each one becomes a tree level named after its tag key. For example, a
department → team → solution → component hierarchy:

```yaml
env_tag_key: environment
hierarchy:
  - tag: department
  - tag: team
  - tag: solution
  - tag: component
```

`hierarchy: []` gives `environment → resource`. See
[Configuration](configuration.md#classification) for the file format and its validation rules.

Tag keys are matched ignoring case, as Azure tag names are: with `tag: solution`, a resource tagged
`Solution=shop` lands under `shop`. If a resource carries two keys that differ only in case, the one
spelled exactly as configured wins, otherwise the first in byte order (with `tag: solution`,
`SOLUTION` wins over `Solution`). The levels are independent:
no level is derived from another. For example, with the default hierarchy:

```
environment=prod  solution=web-shop  component=database   → the SQL databases
environment=prod  solution=web-shop  component=frontend   → the App Service plans and apps
```

## Values are read as they are

AzureCostMap does not validate tag values against a list. `prod` and `production` become two
separate environments in the tree, which shows where tagging is inconsistent. Enforce a vocabulary
with Azure Policy at deployment time if you need one.

## How each dimension is resolved

**environment**

1. The resource's environment tag.
2. Otherwise, inherited from the resource that owns its managed resource group (see below).
3. Otherwise `unknown`.

**each hierarchy level**, in order:

1. The resource's own tag for that level. An empty value counts as no tag.
2. Otherwise, if the level sets `inherit_from_managed_rg: true`: the value of that tag on the
   resource that owns the resource's managed resource group (see below).
3. Otherwise, if the level has a `by_type` map: the entry for the resource's lowercase ARM type.
4. Otherwise `unknown`.

Both fallbacks are off unless the level sets them. When a level sets both, inheritance wins:
belonging to a specific AKS cluster is better evidence of ownership than the resource type.

A `by_type` map suits a level where a resource type maps cleanly to a value. A subscription or
resource group often mixes environments and solutions, so levels are never guessed from those.

The default component map sets inheritance on `solution` and ships this `by_type` map on
`component`:

```yaml
hierarchy:
  - tag: solution
    inherit_from_managed_rg: true
  - tag: component
    by_type:
      microsoft.compute/disks:             storage
      microsoft.network/loadbalancers:     network
      microsoft.network/publicipaddresses: network
```

Add `by_type` entries for the resource types that cannot carry your tags.

After classification, `sync` logs one warning per level that has resources classified `unknown`:

```
level=component unknown=12 of 840 resources (1.4%)
```

## Managed resource groups

Some services create a resource group of their own and fill it with resources you cannot tag
reliably: an AKS cluster's node resource group, or a Databricks workspace's managed resource group.
Resources in such a group inherit their environment, and every level that sets
`inherit_from_managed_rg`, from the resource that declares the group:

| Declaring resource | Property |
|---|---|
| AKS managed cluster | `properties.nodeResourceGroup` (a resource group name in the cluster's subscription) |
| Databricks workspace | `properties.managedResourceGroupId` (a full resource group id) |

Any resource type that sets one of these two properties works the same way. A resource's own tag
always wins over the inherited value. Inheritance copies only the declaring resource's **own tag**
for that level: if the declaring resource does not carry that tag, nothing is inherited and the
resource falls through to its own `by_type` value or `unknown`. A `by_type` value of the declaring
resource is never passed down. Inheritance also applies to resources that appear in the bill but
are already gone from the inventory, such as autoscaled nodes.

So to classify an AKS cluster's nodes, disks and load balancers with the default hierarchy, tag the
cluster itself with `environment` and `solution`.

## Cost with no resource behind it

Some cost has no real resource behind it: reservation purchases, unattributed spend, Microsoft 365
charges, reservation waste and reservations that matched no consumer. AzureCostMap puts it under
environment `unknown` and a fixed path through the hierarchy: `shared` on every level above the
deepest, and the bucket name (`reservations`, `unattributed`, `m365`, `reservation-waste`,
`reservation-unmatched`) on the deepest level. With the default hierarchy that is, for example,
`unknown → shared → reservations`. With one level the bucket name takes that level; with no levels
the cost sits directly under its environment.

A real resource tagged with the same path (for example `solution=shared`, `component=reservations`)
lands in the same tree node as the bucket. That is accepted: the node's total is the sum of both.
Avoid these values in your tags if you want the buckets on their own.

## Changing the hierarchy

The first sync into an empty graph records the hierarchy on the tenant node before it writes
anything else: the `env_tag_key` and the level tags in order. Every later sync compares its config
with that record and stops before writing anything when:

- the levels differ in any way (a level added, removed, renamed or reordered), or the
  `env_tag_key` differs:

  ```
  hierarchy changed: graph has [solution component], config has [department team solution component]; wipe the graph and re-sync every month (see docs/tagging.md "Changing the hierarchy")
  ```

- the graph holds resources but records no hierarchy (it was built by a version that did not record
  one):

  ```
  graph was built without a recorded hierarchy; wipe and re-sync every month (see docs/tagging.md "Changing the hierarchy")
  ```

A first sync that fails partway has already recorded its hierarchy, so rerunning it with the same
config works.

`by_type` and `inherit_from_managed_rg` are not part of the record. A change to them applies only to
what the next sync rewrites: every resource in the inventory, and the cost-only and synthetic owners
of the month it syncs. Resources gone from the inventory, and owners of months you do not re-sync,
keep their old values. To apply such a change everywhere, wipe and re-sync as below.

There is no migration. Wipe the graph and re-sync every month you had ingested:

```bash
docker compose down -v
docker compose up -d neo4j
docker compose --profile app run --build --rm azurecostmap-sync sync --month 2026-11
docker compose --profile app run --build --rm azurecostmap-sync sync --month 2026-12
```

`down -v` deletes the volumes, so every synced month and every finding is gone; sync each month
again (one `sync --month` per month).

If one level shows close to 100% `unknown` in the sync warning after a change, its tag key is
probably mistyped in the component map.

## Choosing the environment for shared resources

A practical rule: give a resource the highest environment that depends on it, ordered for example
`prod > staging > test > dev`. A hub network that production depends on is `prod`, even if
development uses it too. Express "shared" on a hierarchy level (for example
`component=shared-network`) rather than as an environment value.

The consequence is deliberate: a non-production environment's total then shows what it alone owns,
and shared infrastructure that production needs is counted under production. AzureCostMap does no
cost splitting. It does not enforce this rule either; it reads whatever the tag says.

## The `azurecostmap` tag: keeping a resource

Tag a resource `azurecostmap=keep` to say it is kept on purpose, for example a disk you hold for a
restore:

- its delete-type findings (orphans) move to a separate "kept" list and are left out of the savings
  headline;
- its other findings, such as a cheaper disk tier, still count.

The tag key is matched case-insensitively. The value is a comma-separated list of flags; `keep` is
the only flag. Other flags are ignored, and `sync` logs a warning for each one.
