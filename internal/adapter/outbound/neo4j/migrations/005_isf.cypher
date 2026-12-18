// AzureCostMap instance-size-flexibility (ISF) schema.
//
// :ISFFamily is one ISF group (e.g. "DSv2 Series"): the set of VM SKUs a single
// reservation's coverage flexes across, with each SKU's ratio. Its identity is the
// group name, so re-running a sync MERGEs onto the same family node and refreshes
// ratios_json / normalized_unit in place. Eligible compute attaches via
// (:AzureResource)-[:IN_ISF_FAMILY]->(:ISFFamily).
//
// AUTHORITATIVE EDGE PASS: the link pass is authoritative PER VM — it sets each VM's
// current ISF membership to EXACTLY one family (or none) and removes any stale
// IN_ISF_FAMILY edge (a VM resized to another family, or resized out of ISF). It is not
// merely additive, so ISF coverage cannot be double-counted.
//
// :ISFFamily NODES are intentionally NOT stale-swept — a deliberate choice. Families
// accrete and refresh in place (MERGE by group); a family no longer backed by the
// catalog keeps its node. A reader MUST NOT assume the :ISFFamily node set is
// authoritative; only the IN_ISF_FAMILY edge set (per VM) is.
//
// Property convention: snake_case, mirroring the inventory/cost/recommendation
// schemas: group, ratios_json, normalized_unit, created_at, updated_at.

CREATE CONSTRAINT isf_family_group IF NOT EXISTS
  FOR (f:ISFFamily) REQUIRE f.group IS UNIQUE;

// No secondary index. The group UNIQUE constraint already backs the only access
// patterns: the upsert MERGEs by group, and the link pass MERGEs the family by
// group. SKU→family matching is done in Go (model.MatchSKUToFamily) against the
// in-memory family set, not by querying a SKU index, so an index on a ratios_json
// substring would add write amplification for zero read benefit.
