# Tagging

AzureCostMap groups cost in this tree:

```
tenant → environment → solution → component → resource → cost category → meter
```

The environment, solution and component of a resource come from its Azure tags, read at sync time.
A small file, the component map, supplies the tag keys and a fallback for the component.

## The three tags

| Dimension | Default tag key | Meaning |
|---|---|---|
| environment | `environment` | Where the resource runs, e.g. `prod`, `staging`, `dev` |
| solution | `solution` | The product or workload it belongs to, e.g. `web-shop` |
| component | `component` | The group one level above the resource, e.g. `database`, `network`, `storage` |

Tag keys are matched exactly (case-sensitive) and can be changed in the component map
(`env_tag_key`, `solution_tag_key`, `component_tag_key`). See
[Configuration](configuration.md#classification).

The three dimensions are independent: no dimension is derived from another. A solution groups
components; a component groups resources. For example:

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

1. The resource's `environment` tag.
2. Otherwise, inherited from the resource that owns its managed resource group (see below).
3. Otherwise `unknown`.

**solution**

1. The resource's `solution` tag.
2. Otherwise, inherited from the resource that owns its managed resource group.
3. Otherwise `unknown`.

**component**

1. The resource's `component` tag.
2. Otherwise, `component_by_type` in the component map: lowercase ARM resource type → component.
3. Otherwise `unassigned`.

Only the component has a fallback by resource type, because a type usually maps cleanly to a
component. A subscription or resource group often mixes environments and solutions, so they are
never guessed from those.

The default component map ships with:

```yaml
component_by_type:
  microsoft.compute/disks:             storage
  microsoft.network/loadbalancers:     network
  microsoft.network/publicipaddresses: network
```

Add entries for the resource types that cannot carry your tags.

## Managed resource groups

Some services create a resource group of their own and fill it with resources you cannot tag
reliably: an AKS cluster's node resource group, or a Databricks workspace's managed resource group.
Resources in such a group inherit environment and solution from the resource that declares the
group:

| Declaring resource | Property |
|---|---|
| AKS managed cluster | `properties.nodeResourceGroup` (a resource group name in the cluster's subscription) |
| Databricks workspace | `properties.managedResourceGroupId` (a full resource group id) |

Any resource type that sets one of these two properties works the same way. A resource's own tag
always wins over the inherited value. The component is never inherited; it falls back to
`component_by_type`. Inheritance also applies to resources that appear in the bill but are already
gone from the inventory, such as autoscaled nodes.

So to classify an AKS cluster's nodes, disks and load balancers, tag the cluster itself with
`environment` and `solution`.

## Choosing the environment for shared resources

A practical rule: give a resource the highest environment that depends on it, ordered for example
`prod > staging > test > dev`. A hub network that production depends on is `prod`, even if
development uses it too. Express "shared" on the component axis (for example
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
