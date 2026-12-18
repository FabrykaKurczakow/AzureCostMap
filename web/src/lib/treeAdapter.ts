// Cost-tree adapter for the explorer. Pure: no React, DOM or network.
import type { DiffInfo } from '@/lib/icicleDiff';
import type { TreeNode } from '@/types/api';

/** The served fields the panel and table show. */
export interface GenericMeta {
  level?: string;
  type?: string;
  resourceGroup?: string;
  sku?: string;
  /** % of parent, as Go computed it; absent when 0. */
  pct?: number;
  /** Meter nodes: "meter" | "no_meter" | "reservation". */
  kind?: string;
  /** Meter nodes: the Azure MeterSubCategory, when not empty. */
  subCategory?: string;
  /** Resource nodes not on a current resource: "deleted" | "bill-only" | "purchase". */
  untracked?: string;
}

// Unit separator: cannot appear in an Azure name, so a meter key never equals a name key.
const SEP = '\u001f';

/**
 * The explorer key of a tree node: a resource's ARM `id`; a meter's (kind, sub_category, meter),
 * because its display name gains a sub-category prefix only in months where the meter name
 * repeats; otherwise the name. A reservation child has no meter fields: its SKU label
 * is its identity.
 */
export function nodeKey(n: TreeNode): string {
  if (n.id) return n.id;
  if (n.level !== 'meter' || n.kind === 'reservation') return n.name;
  return [n.kind ?? '', n.sub_category ?? '', n.meter ?? ''].join(SEP);
}

/** A month whose cost lines predate meter detail; an absent flag is not a claim. */
export function meterDetailMissing(root: TreeNode | undefined): boolean {
  return root?.meter_detail === 'not_synced';
}

/** The tree without its meter level (categories become leaves), for a mixed-month compare. */
export function dropMeters(n: GenericNode): GenericNode {
  if (n.meta.level === 'category') return n.children.length === 0 ? n : { ...n, children: [] };
  return { ...n, children: n.children.map(dropMeters) };
}

export interface GenericNode {
  /**
   * `nodeKey`: a resource's ARM `id`, a meter's raw fields, otherwise the name; unique among
   * siblings. Paths are arrays of keys.
   */
  key: string;
  name: string;
  /** The API amount. Labels, totals and % read this, never a layout width. */
  amount: number;
  /** The depth-1 ancestor's name (the environment); null for the root. */
  group: string | null;
  meta: GenericMeta;
  children: GenericNode[];
  /** Compare mode only (`diffTrees`): this node's A, B and change. */
  diff?: DiffInfo;
}

function convert(n: TreeNode, group: string | null): GenericNode {
  const meta: GenericMeta = {};
  if (n.level !== undefined) meta.level = n.level;
  if (n.type !== undefined) meta.type = n.type;
  if (n.resource_group !== undefined) meta.resourceGroup = n.resource_group;
  if (n.sku !== undefined) meta.sku = n.sku;
  if (n.pct !== undefined) meta.pct = n.pct;
  if (n.kind !== undefined) meta.kind = n.kind;
  if (n.sub_category !== undefined) meta.subCategory = n.sub_category;
  if (n.untracked !== undefined) meta.untracked = n.untracked;
  return {
    key: nodeKey(n),
    name: n.name,
    amount: n.amount,
    group,
    meta,
    children: (n.children ?? []).map((c) => convert(c, group ?? c.name)),
  };
}

/** `/api/tree` node → `{key, name, amount, group, meta, children}`. */
export function toGeneric(apiNode: TreeNode): GenericNode {
  return convert(apiNode, null);
}

export interface Focus {
  /** Root first, the focused node last. */
  chain: GenericNode[];
  /** The first path key with no node under the deepest match; null when the path resolved. */
  missing: string | null;
}

/** Walks `path` (keys below the root) level by level; stops at the deepest existing ancestor. */
export function resolveFocus(root: GenericNode, path: readonly string[]): Focus {
  const chain = [root];
  let node = root;
  for (const key of path) {
    const child = node.children.find((c) => c.key === key);
    if (!child) return { chain, missing: key };
    chain.push(child);
    node = child;
  }
  return { chain, missing: null };
}

/**
 * The resource on a key path: the deepest resource-level node it passes
 * through, so a category resolves to its parent resource; null above the resource tier.
 */
export function resourceOnPath(root: GenericNode, path: readonly string[]): string | null {
  const { chain } = resolveFocus(root, path);
  return [...chain].reverse().find((n) => n.meta.level === 'resource')?.key ?? null;
}

/**
 * The key path (below the root) of the resource whose key is `id`; [] when it is not in the tree.
 * ARM ids are case-insensitive and graph ids are lowercase, so the match ignores case; the path
 * keeps the tree's own keys.
 */
export function costPathOf(root: GenericNode, id: string): string[] {
  const want = id.toLowerCase();
  const walk = (n: GenericNode, path: string[]): string[] | null => {
    for (const c of n.children) {
      const here = [...path, c.key];
      if (c.meta.level === 'resource' && c.key.toLowerCase() === want) return here;
      // Nothing below the resource tier is a resource.
      const found = c.meta.level === 'resource' ? null : walk(c, here);
      if (found) return found;
    }
    return null;
  };
  return walk(root, []) ?? [];
}

/**
 * A readable name for a key with no node: an ARM id shows its last segment (the resource name), a
 * meter key its meter name.
 */
export function keyLabel(key: string): string {
  if (key.includes(SEP)) return key.slice(key.lastIndexOf(SEP) + 1) || '(no meter reported)';
  if (!key.startsWith('/subscriptions/')) return key;
  return key.slice(key.lastIndexOf('/') + 1) || key;
}
