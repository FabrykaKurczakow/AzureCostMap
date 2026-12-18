// Node-graph data flow. Pure: no React, DOM or network.
//
// Each `/api/graph` response is one neighbourhood. They are merged by id, but what a container
// *lists* is kept per container from its own response: a disk cut into an RG's `rest` comes back
// `stub: false` from its VM's neighbourhood, so a `parent_id` hierarchy over merged nodes would
// list it and count its amount twice (once listed, once inside `rest`).
import { fmtCount, fmtMoney } from '@/lib/format';
import { untrackedLabel } from '@/lib/untracked';
import type { GraphAttachments, GraphEdge, GraphNode, GraphResponse, GraphRest } from '@/types/api';

export const ATTACHES_DISK = 'attaches_disk';
const PRIVATE_LINK_TO = 'private_link_to';
const VMSS_TYPE = 'microsoft.compute/virtualmachinescalesets';

/** The seven relation types, in `by_type` precedence order. */
export const RELATION_TYPES = [
  ATTACHES_DISK,
  'has_nic',
  'uses_public_ip',
  'in_lb_pool',
  'has_node_pool',
  PRIVATE_LINK_TO,
  'manages_rg',
] as const;

/** Text for each relation type (legend, edge hover label, outline sub-item, panel). */
export const RELATION_LABEL: Record<string, string> = {
  attaches_disk: 'attached disk',
  has_nic: 'network interface',
  uses_public_ip: 'public IP',
  in_lb_pool: 'load balancer pool',
  has_node_pool: 'node pool',
  private_link_to: 'private link',
  manages_rg: 'managed resource group',
};

export function isRelation(type: string): boolean {
  return (RELATION_TYPES as readonly string[]).includes(type);
}

/** How a reach node is attached to its root: its `by_type` bucket and the edge that decides it. */
export interface Relation {
  type: string;
  /** The deciding edge; null when the node is reached through `manages_rg → contains` alone. */
  edge: GraphEdge | null;
}

export interface Neighbourhood {
  /**
   * The ids the focus's own response listed as its children, amount desc: a container's children,
   * or a root's listed reach in wire order (amount desc → id).
   */
  listed: string[];
  /** The server's residual of the cut children (a root: `attachments.rest`); never recomputed. */
  rest: GraphRest | null;
  /** A root focus's figures, as served; null otherwise. Display only, never summed. */
  attachments: GraphAttachments | null;
  /** A root focus: each listed reach node's relation. */
  relation: Map<string, Relation>;
  /** A root focus: its relation-typed edges (drawn only while the root is expanded). */
  relationEdges: GraphEdge[];
  /** A root focus: the resource groups it manages (`manages_rg` targets, no amount). */
  managed: string[];
}

export interface MergedGraph {
  /** The first response's focus (the tenant root query), or null before it loads. */
  rootId: string | null;
  /** The loaded responses' billing currency (ISO code); "" before any loads (nothing to show). */
  currency: string;
  /** Every node and focus record, deduplicated by id; a non-stub record beats a stub. */
  nodes: Map<string, GraphNode>;
  /** Deduplicated by `source|type|target`. */
  edges: GraphEdge[];
  /** Per loaded focus id. */
  loaded: Map<string, Neighbourhood>;
  /** Ids some loaded container lists; any other non-root node is shown as a stub. */
  listedAnywhere: Set<string>;
}

/** amount desc → name asc → id asc (the server's order). */
export function byAmount(a: GraphNode, b: GraphNode): number {
  return b.amount - a.amount || a.name.localeCompare(b.name) || a.id.localeCompare(b.id);
}

/** Merges neighbourhoods; `responses[0]` is the root. Undefined entries (not loaded) are skipped. */
export function mergeNeighbourhoods(
  responses: readonly (GraphResponse | undefined)[],
): MergedGraph {
  const nodes = new Map<string, GraphNode>();
  const edges = new Map<string, GraphEdge>();
  const loaded = new Map<string, Neighbourhood>();
  const listedAnywhere = new Set<string>();
  const put = (n: GraphNode): void => {
    const had = nodes.get(n.id);
    const keep = !had || (had.stub && !n.stub) ? n : had;
    const other = keep === n ? had : n;
    // Field-level: `shared_by` and a root's display figure survive from any record carrying them
    // (K6: every record that carries them agrees). Amount fields are never combined.
    nodes.set(
      n.id,
      other
        ? {
            ...keep,
            shared_by: Math.max(keep.shared_by, other.shared_by),
            meta: {
              ...keep.meta,
              with_attachments_amount:
                keep.meta.with_attachments_amount ?? other.meta.with_attachments_amount,
              attachments_as_of: keep.meta.attachments_as_of ?? other.meta.attachments_as_of,
            },
          }
        : keep,
    );
  };
  for (const r of responses) {
    if (!r) continue;
    put(r.focus);
    r.nodes.forEach(put);
    for (const e of r.edges) edges.set(`${e.source}|${e.type}|${e.target}`, e);
    const att = r.focus.attachments;
    if (r.focus.kind === 'resource' && att) {
      // A root focus: its listed reach in wire order; the managed RGs are edge targets only.
      const reach = r.nodes.filter((n) => n.kind === 'resource');
      loaded.set(r.focus.id, {
        listed: reach.map((n) => n.id),
        rest: att.rest,
        attachments: att,
        relation: new Map(reach.map((n) => [n.id, relationOf(r.edges, n.id)])),
        relationEdges: r.edges.filter((e) => isRelation(e.type)),
        managed: r.nodes.filter((n) => n.kind === 'resource-group').map((n) => n.id),
      });
      continue;
    }
    const listed =
      r.focus.kind === 'resource'
        ? []
        : r.nodes.filter((n) => !n.stub && n.parent_id === r.focus.id).sort(byAmount);
    listed.forEach((n) => listedAnywhere.add(n.id));
    loaded.set(r.focus.id, {
      listed: listed.map((n) => n.id),
      rest: r.rest,
      attachments: null,
      relation: new Map(),
      relationEdges: [],
      managed: [],
    });
  }
  return {
    rootId: responses[0]?.focus.id ?? null,
    currency: responses.find((r) => r !== undefined)?.billing_currency ?? '',
    nodes,
    edges: [...edges.values()],
    loaded,
    listedAnywhere,
  };
}

/**
 * A reach node's `by_type` bucket: the relation edges that end at it (a
 * private link's reach node is its source, PE → AKS), the first in precedence order; else
 * `manages_rg` when only an RG's `contains` reaches it; else null (its path was cut by the cap).
 */
export function relationOf(edges: readonly GraphEdge[], id: string): Relation {
  for (const type of RELATION_TYPES) {
    const edge = edges.find(
      (e) => e.type === type && (type === PRIVATE_LINK_TO ? e.source : e.target) === id,
    );
    if (edge) return { type, edge };
  }
  if (edges.some((e) => e.type === 'contains' && e.target === id))
    return { type: 'manages_rg', edge: null };
  return { type: '', edge: null };
}

/** A root: a VM, standalone VMSS or AKS cluster, served with its display figure. */
export function isRoot(n: GraphNode): boolean {
  return n.meta.with_attachments_amount !== null;
}

/** "€X own · €Y with attachments" (a root; display only). */
export function figureText(n: GraphNode, currency: string): string {
  return `${fmtMoney(n.amount, currency)} own · ${fmtMoney(n.meta.with_attachments_amount ?? undefined, currency)} with attachments`;
}

/** True for a node reached from two or more roots: its amount is in no root's figure (D-020, K3). */
export function isShared(n: GraphNode): boolean {
  return n.shared_by >= 2;
}

export const EXCLUDED = 'not included in any with-attachments figure';

/** "shared by 4, not included in any with-attachments figure". */
export function sharedText(n: GraphNode): string {
  return `shared by ${fmtCount(n.shared_by)}, ${EXCLUDED}`;
}

/** "attached disk, LUN 0 · None", "load balancer pool, pool-a", "related". */
export function relationText(r: Relation): string {
  const label = RELATION_LABEL[r.type] ?? 'related';
  if (r.edge?.type === ATTACHES_DISK) return `${label}, ${diskLabel(r.edge)}`;
  if (r.edge?.props.pool) return `${label}, ${r.edge.props.pool}`;
  return label;
}

/** A readable label for a node id with no record: the last ARM segment, or the key. */
export function idLabel(id: string): string {
  const key = id.slice(id.indexOf(':') + 1);
  return key.slice(key.lastIndexOf('/') + 1) || key;
}

/** "2026-12-01 08:30 UTC" from an RFC3339 UTC time (string slicing: no local time zone). */
export function asOfText(asOf: string): string {
  return `${asOf.slice(0, 10)} ${asOf.slice(11, 16)} UTC`;
}

/** True for a node no loaded container lists (it reads "in <parent_name>"). */
export function isStub(g: MergedGraph, id: string): boolean {
  return id !== g.rootId && !g.listedAnywhere.has(id);
}

function nodesOf(g: MergedGraph, ids: readonly string[]): GraphNode[] {
  return ids.flatMap((id) => g.nodes.get(id) ?? []);
}

/**
 * A disk edge touches `id`. A cluster's VMSS disk edges (root focus) do not count:
 * they would pull its node RG's cut disks out of `rest` as extras.
 */
function hasDiskEdge(g: MergedGraph, id: string): boolean {
  return g.edges.some(
    (e) =>
      e.type === ATTACHES_DISK &&
      (e.source === id || e.target === id) &&
      g.nodes.get(e.source)?.meta.type !== VMSS_TYPE,
  );
}

/** An expansion shows its top 10 listed children; the rest of the loaded ones wait behind a chip. */
export const TOP_N = 10;

/** The chip "11–50 · N more loaded · €X · show": listed children loaded but not yet shown. */
export interface MoreChip {
  /** 1-based ranks of the hidden children: 11 … listed.length. */
  from: number;
  to: number;
  count: number;
  /** Σ of the hidden children's amount (Σ shown + more + rest = the container's amount). */
  amount: number;
}

export interface ContainerChildren {
  /** Every listed child the server returned (up to its limit), amount desc. */
  listed: GraphNode[];
  /** The listed children drawn: the top 10, or all once the chip is revealed. */
  shown: GraphNode[];
  /** The chip, or null when nothing listed is hidden. */
  more: MoreChip | null;
  rest: GraphRest | null;
  /** Disk-edge nodes whose parent is this container but which it does not list (in its `rest`). */
  extras: GraphNode[];
}

const NONE: ReadonlySet<string> = new Set();

/**
 * The resource filter (Go `keepResource`): a resource is
 * shown when it has a non-zero amount in the month, or is live inventory. Containers always pass.
 */
export function keepResource(n: GraphNode): boolean {
  if (n.kind !== 'resource') return true;
  const { status, type } = n.meta;
  return n.amount !== 0 || (status === 'live' && type !== 'cost-only' && type !== 'synthetic');
}

/**
 * A loaded container's children; null when its neighbourhood is not loaded. `revealed` holds the
 * containers whose chip was activated (they show every listed child). `pinned` holds link targets
 * (and their ancestors) that sit in their parent's `rest`: drawn as extras, never summed.
 */
export function childrenOf(
  g: MergedGraph,
  id: string,
  revealed: ReadonlySet<string> = NONE,
  pinned: ReadonlySet<string> = NONE,
): ContainerChildren | null {
  const hood = g.loaded.get(id);
  if (!hood) return null;
  const ids = new Set(hood.listed);
  const extras = [...g.nodes.values()]
    .filter(
      (n) => n.parent_id === id && !ids.has(n.id) && (pinned.has(n.id) || hasDiskEdge(g, n.id)),
    )
    .sort(byAmount);
  const listed = nodesOf(g, hood.listed);
  const cut = !revealed.has(id) && listed.length > TOP_N;
  const hidden = cut ? listed.slice(TOP_N) : [];
  return {
    listed,
    shown: cut ? listed.slice(0, TOP_N) : listed,
    more: cut
      ? {
          from: TOP_N + 1,
          to: listed.length,
          count: hidden.length,
          amount: hidden.reduce((s, n) => s + n.amount, 0),
        }
      : null,
    rest: hood.rest,
    extras,
  };
}

/** A pinned link target in its parent's `rest`: "shown via link · included in +780 more". */
export function pinText(rest: GraphRest | null | undefined): string {
  return `shown via link · included in +${fmtCount(rest?.count ?? 0)} more`;
}

/** "11–14 · 4 more loaded · €1,234.56 · show". */
export function moreText(m: MoreChip, currency: string): string {
  return `${fmtCount(m.from)}–${fmtCount(m.to)} · ${fmtCount(m.count)} more loaded · ${fmtMoney(m.amount, currency)} · show`;
}

export interface Attached {
  node: GraphNode;
  edge: GraphEdge;
  /** True when the item is the edge's source (a VM's disk); false for a disk's VM. */
  outgoing: boolean;
}

/** A resource's `attaches_disk` neighbours: its disks first, then the VMs it is attached to. */
export function attachedOf(g: MergedGraph, id: string): Attached[] {
  const out: Attached[] = [];
  for (const outgoing of [true, false]) {
    const found: Attached[] = [];
    for (const edge of g.edges) {
      if (edge.type !== ATTACHES_DISK) continue;
      const other = outgoing
        ? edge.source === id && edge.target
        : edge.target === id && edge.source;
      const node = other ? g.nodes.get(other) : undefined;
      if (node) found.push({ node, edge, outgoing });
    }
    out.push(...found.sort((a, b) => byAmount(a.node, b.node)));
  }
  return out;
}

/** "LUN 0 · ReadOnly", or "OS disk · ReadWrite" for lun −1. */
export function diskLabel(edge: GraphEdge): string {
  const { lun, caching = '' } = edge.props;
  return `${lun === -1 ? 'OS disk' : `LUN ${lun ?? '?'}`} · ${caching}`;
}

/** "LUN 0 · caching ReadOnly", or "OS disk · caching ReadWrite" for lun −1. */
export function cachingText(edge: GraphEdge): string {
  const { lun, caching = '' } = edge.props;
  return `${lun === -1 ? 'OS disk' : `LUN ${lun ?? '?'}`} · caching ${caching}`;
}

/** "LUN 0" or "OS disk": an attached item's short column text. */
export function lunText(edge: GraphEdge): string {
  return edge.props.lun === -1 ? 'OS disk' : `LUN ${edge.props.lun ?? '?'}`;
}

/**
 * Where an attachment lives, seen from the selected node: "in this RG", or "in <rg>"; a stub reads
 * "stub, in <rg>; not summed", or just "stub, in <rg>" when its amount is in the
 * selected root's with-attachments figure (`summed`); a shared node adds its shared text.
 */
export function whereText(n: GraphNode, homeRg: string, stub: boolean, summed = false): string {
  const where = stub
    ? `stub, in ${n.parent_name}${summed ? '' : '; not summed'}`
    : n.parent_id === homeRg
      ? 'in this RG'
      : `in ${n.parent_name}`;
  return isShared(n) ? `${where}; ${sharedText(n)}` : where;
}

const KIND_LABEL: Record<string, string> = {
  tenant: 'tenant',
  subscription: 'subscription',
  'resource-group': 'resource group',
  resource: 'resource',
};

/** A node's kind in words: "tenant", "subscription", "resource group", "resource". */
export function kindWord(n: GraphNode): string {
  return KIND_LABEL[n.kind] ?? n.kind;
}

/** "1 child", "1,234 children". */
export function plural(n: number, one: string, many: string): string {
  return `${fmtCount(n)} ${n === 1 ? one : many}`;
}

/** The kind part of an item's text: "resource, 2 attached disks", "subscription, 12 children". */
export function kindText(n: GraphNode): string {
  const kind = KIND_LABEL[n.kind] ?? n.kind;
  // A root's sub-items are its attachments grouped by relation, not "N attached
  // disks"; its item already reads "€Y with attachments".
  if (n.kind === 'resource' && isRoot(n)) return kind;
  if (n.child_count <= 0) return kind;
  if (n.kind !== 'resource') return `${kind}, ${plural(n.child_count, 'child', 'children')}`;
  // A resource's child_count is its ATTACHES_DISK neighbour count: a disk counts its VM.
  if (n.meta.type === 'microsoft.compute/disks')
    return `${kind}, attached to ${plural(n.child_count, 'VM', 'VMs')}`;
  return `${kind}, ${plural(n.child_count, 'attached disk', 'attached disks')}`;
}

export interface OutlineItem {
  /** The id path of this position (a disk can be an RG child and a VM sub-item). */
  key: string;
  type: 'node' | 'rest' | 'more' | 'attached';
  /** The node shown; null for a rest or more item. */
  node: GraphNode | null;
  /** The nearest node item above (null for the root). */
  parentId: string | null;
  parentKey: string | null;
  level: number;
  posinset: number;
  setsize: number;
  expandable: boolean;
  expanded: boolean;
  /** Not listed by any loaded container: reads "in <parent_name>". */
  stub: boolean;
  rest?: GraphRest;
  /** The chip of a more item (loaded children 11–N, not shown yet). */
  more?: MoreChip;
  /** A pinned link target: its parent's `rest`, which still holds its amount. */
  pinned?: GraphRest;
  /** The disk edge of an attached sub-item. */
  edge?: GraphEdge;
  /** A root's reach sub-item (or managed RG): how it is attached. */
  relation?: Relation;
}

/**
 * Can this node be expanded: it has children (containers), disk neighbours (resources), or it is a
 * root (an AKS cluster has `child_count` 0 but a reach).
 */
export function expandable(n: GraphNode): boolean {
  return n.child_count > 0 || (n.kind === 'resource' && isRoot(n));
}

/** Order of a relation in the outline's grouping (unknown / cut paths last). */
function rank(r: Relation | undefined): number {
  const i = (RELATION_TYPES as readonly string[]).indexOf(r?.type ?? '');
  return i === -1 ? RELATION_TYPES.length : i;
}

/**
 * The visible outline in document order: the root, then for each open, loaded item its shown
 * children (top 10 unless `revealed`), the "more" chip, its `rest` (not expandable) and the disks
 * in its `rest`; an open resource lists its disk neighbours as leaf sub-items. `open` holds the
 * expanded ids (the root's id included).
 */
export function buildOutline(
  g: MergedGraph,
  open: ReadonlySet<string>,
  revealed: ReadonlySet<string> = NONE,
  pinned: ReadonlySet<string> = NONE,
): OutlineItem[] {
  const root = g.rootId === null ? undefined : g.nodes.get(g.rootId);
  if (!root) return [];
  const out: OutlineItem[] = [];
  type Entry = Omit<OutlineItem, 'level' | 'posinset' | 'setsize' | 'parentKey' | 'parentId'>;
  const add = (
    entries: Entry[],
    level: number,
    parent: OutlineItem | null,
    path: ReadonlySet<string>,
  ): void => {
    entries.forEach((e, i) => {
      const item: OutlineItem = {
        ...e,
        level,
        posinset: i + 1,
        setsize: entries.length,
        parentKey: parent?.key ?? null,
        parentId: parent?.node?.id ?? null,
      };
      out.push(item);
      if (item.expanded && item.node) {
        const here = new Set(path).add(item.node.id);
        add(childEntries(item, here), level + 1, item, here);
      }
    });
  };
  const nodeEntry = (n: GraphNode, parentKey: string, path: ReadonlySet<string>): Entry => ({
    key: `${parentKey}>${n.id}`,
    type: 'node',
    node: n,
    expandable: expandable(n) && !path.has(n.id),
    expanded: expandable(n) && !path.has(n.id) && open.has(n.id),
    stub: isStub(g, n.id),
  });
  const attachedEntry = (key: string, x: GraphNode, extra: Partial<Entry>): Entry => ({
    key: `${key}>${x.id}`,
    type: 'attached',
    node: x,
    expandable: false,
    expanded: false,
    stub: isStub(g, x.id),
    ...extra,
  });
  const childEntries = (item: OutlineItem, path: ReadonlySet<string>): Entry[] => {
    const n = item.node;
    if (!n) return [];
    const hood = g.loaded.get(n.id);
    const isReach = n.kind === 'resource' && hood?.attachments != null;
    if (n.kind === 'resource' && !isReach) {
      return attachedOf(g, n.id).map((a) => attachedEntry(item.key, a.node, { edge: a.edge }));
    }
    const c = childrenOf(g, n.id, revealed, pinned);
    if (!c || !hood) return [];
    const entries = isReach
      ? // The top 10 in wire order, then grouped by relation type (stable sort).
        c.shown
          .map((x) => attachedEntry(item.key, x, { relation: hood.relation.get(x.id) }))
          .sort((a, b) => rank(a.relation) - rank(b.relation))
      : c.shown.map((x) => nodeEntry(x, item.key, path));
    if (c.more) {
      entries.push({
        key: `${item.key}>more`,
        type: 'more',
        node: null,
        expandable: false,
        expanded: false,
        stub: false,
        more: c.more,
      });
    }
    if (c.rest) {
      entries.push({
        key: `${item.key}>rest`,
        type: 'rest',
        node: null,
        expandable: false,
        expanded: false,
        stub: false,
        rest: c.rest,
      });
    }
    const extras = c.extras.map((x): Entry => {
      const e = nodeEntry(x, item.key, path);
      return pinned.has(x.id) ? { ...e, pinned: c.rest ?? { count: 0, amount: 0 } } : e;
    });
    // A root's managed RGs (no amount, outside the cap) come after its rest, like a container's extras.
    const managed = isReach
      ? nodesOf(g, hood.managed).map((x) =>
          attachedEntry(item.key, x, { relation: { type: 'manages_rg', edge: null } }),
        )
      : [];
    return [...entries, ...extras, ...managed];
  };
  add([nodeEntry(root, '', new Set())], 1, null, new Set());
  return out;
}

/** A node's share of its containment parent's amount; null for the root, a stub or a zero parent. */
export function shareOfParent(
  g: MergedGraph,
  n: GraphNode,
): { pct: number; parent: GraphNode } | null {
  const parent = g.nodes.get(n.parent_id);
  if (n.id === g.rootId || !parent || parent.stub || !(parent.amount > 0)) return null;
  return { pct: (n.amount / parent.amount) * 100, parent };
}

/** The text an item is named by outside the outline (status line, table, panel heading). */
export function itemName(item: OutlineItem): string {
  if (item.node) return item.node.name;
  if (item.more) return `${fmtCount(item.more.count)} more loaded`;
  return `+${fmtCount(item.rest?.count ?? 0)} more (rest)`;
}

/**
 * The graph's visible status line: `<month> · <last expanded>: top <shown> of
 * <loaded> loaded shown, <n> more in rest · <selected> selected[, <n> attached disks]`. Segments
 * that do not apply are left out. `expanded` is in insertion order, so the last open id is the
 * node expanded last; the root's own expansion is not one.
 */
export function graphStatusLine(
  g: MergedGraph,
  month: string,
  expanded: Iterable<string>,
  items: readonly OutlineItem[],
  selected: OutlineItem | undefined,
  revealed: ReadonlySet<string> = NONE,
  pinned: ReadonlySet<string> = NONE,
): string {
  const parts = [month];
  const open = new Set(items.filter((i) => i.expanded && i.node).map((i) => i.node?.id));
  const last = [...expanded].reverse().find((id) => id !== g.rootId && open.has(id));
  const n = last === undefined ? undefined : g.nodes.get(last);
  if (n) {
    const c = childrenOf(g, n.id, revealed, pinned);
    const what = [
      c && c.listed.length > 0
        ? `top ${fmtCount(c.shown.length)} of ${fmtCount(c.listed.length)} loaded shown`
        : '',
      c?.rest ? `${fmtCount(c.rest.count)} more in rest` : '',
    ].filter(Boolean);
    parts.push(`${n.name} expanded${what.length > 0 ? `: ${what.join(', ')}` : ''}`);
  }
  if (selected) {
    const disks = selected.node
      ? attachedOf(g, selected.node.id).filter((a) => a.outgoing).length
      : 0;
    const extra = disks > 0 ? `, ${plural(disks, 'attached disk', 'attached disks')}` : '';
    parts.push(`${itemName(selected)} selected${extra}`);
  }
  return parts.join(' · ');
}

export interface GraphTableRow {
  key: string;
  name: string;
  kind: string;
  amount: number;
  /** % of the containment parent's amount; null when there is none to divide by. */
  pct: number | null;
}

/** The graph table (the nodes drawn on the canvas, in outline order). */
export function graphTableRows(
  g: MergedGraph,
  items: readonly OutlineItem[],
  drawn: ReadonlySet<string>,
): GraphTableRow[] {
  return items
    .filter((i) => drawn.has(i.key))
    .map((i): GraphTableRow => {
      const n = i.node;
      if (n) {
        return {
          key: i.key,
          name: n.name,
          // A resource not in current inventory says so in its kind cell.
          kind: [kindWord(n), untrackedLabel(n.meta.untracked)].filter(Boolean).join(' · '),
          amount: n.amount,
          pct: shareOfParent(g, n)?.pct ?? null,
        };
      }
      const amount = i.more?.amount ?? i.rest?.amount ?? 0;
      const parentAmount = g.nodes.get(i.parentId ?? '')?.amount ?? 0;
      return {
        key: i.key,
        name: itemName(i),
        kind: i.more ? 'more' : 'rest',
        amount,
        pct: parentAmount > 0 ? (amount / parentAmount) * 100 : null,
      };
    });
}
