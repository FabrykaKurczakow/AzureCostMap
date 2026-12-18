// Node-graph canvas encoding. Pure: no React, DOM or network.
// Maps `layoutGraph`'s positions onto drawable nodes (size, colour step) and edges.
import { ATTACHES_DISK, RELATION_TYPES, childrenOf, diskLabel, relationText } from '@/lib/graph';
import type { MergedGraph, MoreChip } from '@/lib/graph';
import { COL_W } from '@/lib/graphLayout';
import type { LayoutItem } from '@/lib/graphLayout';
import type { GraphEdge, GraphNode, GraphRest } from '@/types/api';

// Radii 4 to 20, so leaves fit the 28 px row pitch.
export const MIN_D = 8;
export const MAX_D = 40;

/**
 * Diameter from the amount: 8 px at zero, 40 px at `maxAmount`, monotone in √max(0, amount)
 * between them.
 * Non-finite or non-positive inputs draw the minimum (negatives are listed in text, never drawn).
 */
export function nodeDiameter(amount: number, maxAmount: number): number {
  const v = Math.max(0, amount);
  if (!(v > 0) || !(maxAmount > 0) || !Number.isFinite(maxAmount)) return MIN_D;
  return Math.min(MAX_D, MIN_D + (MAX_D - MIN_D) * Math.sqrt(v / maxAmount));
}

/** 1–5 = the amber steps over share of parent amount; `zero` = zero, negative or not a number. */
export type ShareStep = 'zero' | 1 | 2 | 3 | 4 | 5;

/** The five steps and their legend text (UX artboard 5); fills are `--amber-N` in global.css. */
export const AMBER_STEPS = [
  { step: 1, text: '< 5%' },
  { step: 2, text: '5–15%' },
  { step: 3, text: '15–30%' },
  { step: 4, text: '30–50%' },
  { step: 5, text: '≥ 50% (high)' },
] as const;

export function shareStep(amount: number, parentAmount: number): ShareStep {
  if (!(amount > 0)) return 'zero';
  if (!(parentAmount > 0)) return 5;
  const s = amount / parentAmount;
  if (s < 0.05) return 1;
  if (s < 0.15) return 2;
  if (s < 0.3) return 3;
  if (s < 0.5) return 4;
  return 5;
}

export interface CanvasNode {
  /** The layout key (also the outline key of the same position). */
  key: string;
  type: 'node' | 'rest' | 'more';
  x: number;
  y: number;
  diameter: number;
  step: ShareStep;
  stub: boolean;
  /** Null for a rest or more item. */
  node: GraphNode | null;
  rest: GraphRest | null;
  /** The "11–N · K more loaded" chip of a more item. */
  more?: MoreChip | null;
  /** A pinned link target: its parent's `rest`. */
  pinned?: GraphRest;
  /** Its children are drawn: the label goes below-left of the dot. */
  expanded?: boolean;
}

export interface CanvasEdge {
  id: string;
  /** Layout keys. */
  source: string;
  target: string;
  /** The relation type of a relation edge; null on a layout edge. */
  relation: string | null;
  /** "LUN n · caching" on a disk edge, the relation text on another relation edge; null on a layout edge. */
  label: string | null;
}

export interface Canvas {
  nodes: CanvasNode[];
  edges: CanvasEdge[];
}

/**
 * Drawable nodes and edges for a layout. A node's share is of its containment parent when that
 * is loaded, else of its drawn parent; the root's share is 1. Relation edges are drawn only for
 * open roots (both ends drawn); every other drawn node gets an unlabelled line to its drawn
 * parent, unless a relation edge already joins the pair.
 */
export function toCanvas(layout: LayoutItem[], g: MergedGraph, open: ReadonlySet<string>): Canvas {
  const byKey = new Map(layout.map((i) => [i.key, i]));
  const keyOfId = new Map<string, string>();
  for (const i of layout) if (i.id !== null) keyOfId.set(i.id, i.key);
  const nodeOf = (i: LayoutItem | undefined): GraphNode | undefined =>
    i?.id == null ? undefined : g.nodes.get(i.id);

  let maxAmount = 0;
  for (const i of layout) maxAmount = Math.max(maxAmount, nodeOf(i)?.amount ?? 0);
  const parents = new Set(layout.map((i) => i.parentKey));

  const nodes = layout.map((i): CanvasNode => {
    const parent = i.parentKey === null ? undefined : byKey.get(i.parentKey);
    if (i.type === 'rest') {
      const rest = (parent?.id != null ? g.loaded.get(parent.id)?.rest : null) ?? null;
      return { ...pos(i), type: 'rest', diameter: 0, step: 'zero', stub: false, node: null, rest };
    }
    if (i.type === 'more') {
      // A more item exists only while its container is cut, so the unrevealed chip is the one drawn.
      const more = (parent?.id != null ? childrenOf(g, parent.id)?.more : null) ?? null;
      const leaf = { diameter: 0, step: 'zero', stub: false, node: null, rest: null } as const;
      return { ...pos(i), type: 'more', ...leaf, more };
    }
    const n = nodeOf(i);
    const amount = n?.amount ?? 0;
    // A stub record (a cluster's managed RG, served at zero) is not a containment total. Under a
    // root, the share is of the root's with-attachments figure (its own amount is often zero, an
    // AKS).
    const home = g.nodes.get(n?.parent_id ?? '');
    const drawnParent = nodeOf(parent);
    const parentAmount =
      i.parentKey === null
        ? amount
        : home && !home.stub
          ? home.amount
          : (drawnParent?.meta.with_attachments_amount ?? drawnParent?.amount ?? 0);
    const pinRest = i.pinned && parent?.id != null ? g.loaded.get(parent.id)?.rest : undefined;
    return {
      ...pos(i),
      type: 'node',
      diameter: nodeDiameter(amount, maxAmount),
      step: shareStep(amount, parentAmount),
      stub: i.stub,
      node: n ?? null,
      rest: null,
      ...(i.pinned ? { pinned: pinRest ?? { count: 0, amount: 0 } } : {}),
      ...(parents.has(i.key) ? { expanded: true } : {}),
    };
  });

  // Relation edges: an expanded root's own relation edges,
  // plus a disk edge whose VM is expanded (a VM served without figures). Both ends drawn.
  const relations = new Map<string, GraphEdge>();
  const add = (e: GraphEdge): void => {
    relations.set(`${e.source}|${e.type}|${e.target}`, e);
  };
  for (const id of open) g.loaded.get(id)?.relationEdges.forEach(add);
  for (const e of g.edges) if (e.type === ATTACHES_DISK && open.has(e.source)) add(e);
  const edges: CanvasEdge[] = [];
  const joined = new Set<string>();
  for (const [id, e] of relations) {
    const s = keyOfId.get(e.source);
    const t = keyOfId.get(e.target);
    if (s === undefined || t === undefined) continue;
    edges.push({
      id,
      source: s,
      target: t,
      relation: e.type,
      label: e.type === ATTACHES_DISK ? diskLabel(e) : relationText({ type: e.type, edge: e }),
    });
    joined.add(`${s}|${t}`).add(`${t}|${s}`);
  }
  for (const i of layout) {
    if (i.parentKey === null || joined.has(`${i.parentKey}|${i.key}`)) continue;
    edges.push({
      id: `tree|${i.key}`,
      source: i.parentKey,
      target: i.key,
      relation: null,
      label: null,
    });
  }
  return { nodes, edges };
}

/**
 * A same-column relation arc: its bow to the left, wider the more rows it spans,
 * clamped inside one column so a far-apart disk never sweeps across other columns; and its label's
 * right edge at the arc's leftmost point (a cubic with both controls at x − bow peaks at
 * x − 0.75 · bow). Clamped arcs share that x; their labels stay apart by y (distinct targets have
 * distinct midpoints, half a row apart at least).
 */
export function arcGeometry(rows: number): { bow: number; labelDx: number } {
  const bow = Math.min(24 + 22 * Math.max(0, rows), COL_W - 30);
  return { bow, labelDx: -(0.75 * bow + 4) };
}

/** The relation types drawn on a canvas, in precedence order (the legend lists only these). */
export function presentRelations(canvas: Canvas): string[] {
  const drawn = new Set(canvas.edges.map((e) => e.relation));
  return RELATION_TYPES.filter((t) => drawn.has(t));
}

function pos(i: LayoutItem): { key: string; x: number; y: number } {
  return { key: i.key, x: i.x, y: i.y };
}
