// AzureCostMap physical-infrastructure schema.
//
// :AzureResource is keyed on the ARM `resource_id`, so another graph keyed on
// the same id can MERGE onto the same nodes without a remap. AzureCostMap
// writes the AUTHORITATIVE row from Azure Resource Graph; a partial writer
// keyed the same way MERGEs onto the same node.
//
// Property convention: snake_case.

CREATE CONSTRAINT tenant_id IF NOT EXISTS
  FOR (t:Tenant) REQUIRE t.tenant_id IS UNIQUE;

CREATE CONSTRAINT subscription_id IF NOT EXISTS
  FOR (s:Subscription) REQUIRE s.subscription_id IS UNIQUE;

CREATE CONSTRAINT resource_group_id IF NOT EXISTS
  FOR (g:ResourceGroup) REQUIRE g.id IS UNIQUE;

CREATE CONSTRAINT azure_resource_id IF NOT EXISTS
  FOR (r:AzureResource) REQUIRE r.resource_id IS UNIQUE;

CREATE INDEX azure_resource_subscription IF NOT EXISTS
  FOR (r:AzureResource) ON (r.subscription_id);

CREATE INDEX azure_resource_group IF NOT EXISTS
  FOR (r:AzureResource) ON (r.resource_group);

CREATE INDEX azure_resource_type IF NOT EXISTS
  FOR (r:AzureResource) ON (r.type);

// status drives the live/archived filter and the reconcile sweep; index it so
// the archive-stale pass over a single subscription scope stays cheap.
CREATE INDEX azure_resource_status IF NOT EXISTS
  FOR (r:AzureResource) ON (r.status);

CREATE INDEX resource_group_subscription IF NOT EXISTS
  FOR (g:ResourceGroup) ON (g.subscription_id);

CREATE INDEX resource_group_status IF NOT EXISTS
  FOR (g:ResourceGroup) ON (g.status);
