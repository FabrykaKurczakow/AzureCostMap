// Node-graph layout. Pure: no React, DOM or network.
// Containment is a tree (a d3-hierarchy `hierarchy`), placed deterministically as a tidy tree:
// left to right in ranked columns (one column per depth), siblings stacked by amount desc.
import { hierarchy } from 'd3-hierarchy';
import type { HierarchyNode } from 'd3-hierarchy';
import { TOP_N, attachedOf, childrenOf, isRoot, isStub } from '@/lib/graph';
import type { MergedGraph } from '@/lib/graph';
import type { GraphNode } from '@/types/api';

// Leaves 28 px apart, columns ~150 px apart (one-line labels to the right of the
// dot; an expanded node's two-line label below-left of it).
export const ROW_H = 28;
export const COL_W = 150;
/**
 * Rows kept clear below an expanded node's dot for its below-left label: the next row starts at
 * least this many rows below it (a 44 px dot's label ends ~54 px under its centre).
 */
export const LABEL_ROWS = 3;

/** The visible budget: drawn canvas nodes, the chip and pills included. */
export const BUDGET = 400;
/** `/api/graph`'s default `limit`: a container lists at most this many children, then `rest`. */
const SERVER_LIMIT = 50;

/**
 * Upper bound of the nodes an expansion whose neighbourhood is not loaded yet will add: a
 * container's top 10, its chip and its rest pill; a resource's attached disks. Disks a container
 * keeps in `rest` (drawn beside it) are not known before it loads.
 */
export function expansionEstimate(n: GraphNode): number {
  const cc = Math.max(0, n.child_count);
  // A root's reach size is unknown before it loads: its top 10, the chip and the rest pill (the
  // managed RG of a cluster is one more).
  if (n.kind === 'resource' && isRoot(n)) return TOP_N + 3;
  if (n.kind === 'resource') return cc;
  return Math.min(cc, TOP_N) + (cc > TOP_N ? 1 : 0) + (cc > SERVER_LIMIT ? 1 : 0);
}

/**
 * The drawn-node count once `n` is opened on top of `open` (the budget check). A
 * loaded neighbourhood is counted exactly by the layout. An unloaded one adds its estimate; for
 * a resource, the disk neighbours already known (an RG response carries its VMs' disk edges) are
 * placed by the layout and are not counted twice.
 */
export function predictExpand(
  g: MergedGraph,
  open: ReadonlySet<string>,
  revealed: ReadonlySet<string>,
  n: GraphNode,
  pinned: ReadonlySet<string> = new Set(),
): number {
  const drawn = layoutGraph(g, new Set(open).add(n.id), revealed, pinned).length;
  if (g.loaded.has(n.id)) return drawn;
  const known = n.kind === 'resource' ? attachedOf(g, n.id).length : 0;
  return drawn + Math.max(0, expansionEstimate(n) - known);
}

/** What a deep link's chain needs once its parents are loaded. */
export interface LinkPlan {
  /** Containers whose chip is revealed automatically (a chain member ranked 11–50). */
  reveal: string[];
  /** Chain members that sit in their parent's `rest`: drawn as pinned extras. */
  pin: string[];
  /** The first reveal that would exceed the budget; the chain stops there. */
  refused: { parentId: string; count: number; drawn: number } | null;
}

/**
 * One rule for the target and each ancestor: walking `chain` (ancestors tenant-first, then the
 * target) top-down, a member its loaded parent does not list is pinned; one ranked past the top 10
 * reveals its parent's chip when the drawn count stays within the budget, else the walk stops with
 * `refused`. The walk also stops at the first parent not loaded.
 */
export function planLink(
  g: MergedGraph,
  chain: readonly string[],
  open: ReadonlySet<string>,
  revealed: ReadonlySet<string>,
  pinned: ReadonlySet<string>,
): LinkPlan {
  const plan: LinkPlan = { reveal: [], pin: [], refused: null };
  const rev = new Set(revealed);
  const pin = new Set(pinned);
  for (let i = 1; i < chain.length; i++) {
    const parent = chain[i - 1] ?? '';
    const child = chain[i] ?? '';
    const hood = g.loaded.get(parent);
    if (!hood) break;
    const rank = hood.listed.indexOf(child);
    if (rank === -1) {
      if (!pin.has(child)) plan.pin.push(child);
      pin.add(child);
    } else if (rank >= TOP_N && !rev.has(parent)) {
      const next = new Set(rev).add(parent);
      const drawn = layoutGraph(g, open, next, pin).length;
      if (drawn > BUDGET) {
        plan.refused = { parentId: parent, count: hood.listed.length - TOP_N, drawn };
        break;
      }
      rev.add(parent);
      plan.reveal.push(parent);
    }
  }
  return plan;
}

export interface LayoutItem {
  /** The id path of the position; `<parent key>>rest` / `<parent key>>more` for those items. */
  key: string;
  /** Node id; null for a rest or more item. */
  id: string | null;
  type: 'node' | 'rest' | 'more';
  /** Not listed by any loaded container (dashed, "in <parent_name>"). */
  stub: boolean;
  /** A pinned link target in its parent's `rest`. */
  pinned: boolean;
  parentKey: string | null;
  depth: number;
  /** Left edge of the column. */
  x: number;
  /** Row centre. */
  y: number;
}

interface Datum {
  key: string;
  id: string | null;
  type: LayoutItem['type'];
  stub: boolean;
  pinned: boolean;
  children: Datum[];
}

/**
 * Lays out the open part of the merged graph. An open container lists its shown children (top 10
 * unless `revealed`), the "more" chip, its `rest`, then the disks it holds in `rest` (outside the
 * rest item; `rest.amount` is untouched). An open resource gets, as children, its attached disks
 * that are not placed under their own parent (parent not loaded or not open): they move under
 * the parent once it is open and loaded.
 */
export function layoutGraph(
  g: MergedGraph,
  open: ReadonlySet<string>,
  revealed: ReadonlySet<string> = new Set(),
  pinned: ReadonlySet<string> = new Set(),
): LayoutItem[] {
  const root = g.rootId === null ? undefined : g.nodes.get(g.rootId);
  if (!root) return [];
  const placed = new Set<string>();
  const openResources: Datum[] = [];

  const datum = (n: GraphNode, parentKey: string): Datum => {
    placed.add(n.id);
    const stub = isStub(g, n.id);
    const d: Datum = {
      key: `${parentKey}>${n.id}`,
      id: n.id,
      type: 'node',
      stub,
      pinned: stub && pinned.has(n.id),
      children: [],
    };
    if (!open.has(n.id)) return d;
    if (n.kind === 'resource') {
      openResources.push(d);
      return d;
    }
    const c = childrenOf(g, n.id, revealed, pinned);
    if (!c) return d;
    const leaf = (type: 'rest' | 'more'): Datum => ({
      key: `${d.key}>${type}`,
      id: null,
      type,
      stub: false,
      pinned: false,
      children: [],
    });
    for (const x of c.shown) if (!placed.has(x.id)) d.children.push(datum(x, d.key));
    if (c.more) d.children.push(leaf('more'));
    if (c.rest) d.children.push(leaf('rest'));
    for (const x of c.extras) if (!placed.has(x.id)) d.children.push(datum(x, d.key));
    return d;
  };
  const top = datum(root, '');
  // Second pass, after every container placed its own: the disks still unplaced sit beside the
  // resource they are attached to. A root with its reach loaded gets its top 10
  // reach nodes in wire order, the "more" chip, the `attachments.rest` pill, then its managed RGs
  // (no amount, outside the cap; the outline's order).
  for (const d of openResources) {
    const id = d.id ?? '';
    const hood = g.loaded.get(id);
    const c = hood?.attachments ? childrenOf(g, id, revealed) : null;
    const place = (ids: readonly string[]): void => {
      for (const other of ids) {
        if (placed.has(other)) continue;
        placed.add(other);
        d.children.push({
          key: `${d.key}>${other}`,
          id: other,
          type: 'node',
          stub: c ? isStub(g, other) : true,
          pinned: false,
          children: [],
        });
      }
    };
    if (!c || !hood) {
      place(attachedOf(g, id).map((a) => a.node.id));
      continue;
    }
    place(c.shown.map((x) => x.id));
    for (const type of ['more', 'rest'] as const) {
      if (!c[type]) continue;
      d.children.push({
        key: `${d.key}>${type}`,
        id: null,
        type,
        stub: false,
        pinned: false,
        children: [],
      });
    }
    place(hood.managed);
  }

  // A tidy tree: leaves take consecutive rows in document order, so a sibling
  // starts below the whole subtree before it and no two drawn nodes share a row band; a parent is
  // centred on its first and last child, and keeps LABEL_ROWS clear below its dot for its label.
  // (d3's `tree()` packs subtrees by contour, which interleaved a node's children with its
  // siblings' rows.)
  const laid = hierarchy(top);
  const ys = new Map<HierarchyNode<Datum>, number>();
  let cursor = 0;
  laid.eachAfter((h) => {
    const kids = h.children;
    if (!kids) {
      ys.set(h, cursor);
      cursor += ROW_H;
      return;
    }
    const y = ((ys.get(kids[0] ?? h) ?? 0) + (ys.get(kids.at(-1) ?? h) ?? 0)) / 2;
    ys.set(h, y);
    cursor = Math.max(cursor, y + LABEL_ROWS * ROW_H);
  });
  return laid.descendants().map((h) => ({
    key: h.data.key,
    id: h.data.id,
    type: h.data.type,
    stub: h.data.stub,
    pinned: h.data.pinned,
    parentKey: h.parent?.data.key ?? null,
    depth: h.depth,
    // Depth runs left to right, breadth top to bottom.
    x: h.depth * COL_W,
    y: ys.get(h) ?? 0,
  }));
}
