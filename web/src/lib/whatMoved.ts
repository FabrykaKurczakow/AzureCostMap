// The compare panel's "what moved". Pure: no React, DOM or network.
// Input is a `diffTrees` node; every delta is the node's own B − A, never a layout width.
import { classifyDiff, PCT_BASE_MIN } from '@/lib/icicleDiff';
import type { DiffInfo } from '@/lib/icicleDiff';
import type { GenericNode } from '@/lib/treeAdapter';

export interface Mover {
  /** The node key (ARM id for a resource, the name for a category). */
  key: string;
  name: string;
  diff: DiffInfo;
}

export interface TopMovers {
  listed: Mover[];
  /** The rest: their count and the Σ of their own deltas. */
  more: { count: number; delta: number };
}

export const TOP_MOVERS = 10;

const NO_DIFF = classifyDiff(0, 0);

/** Code-unit order, so the ranking never depends on the browser locale. */
function cmp(x: string, y: string): number {
  return x < y ? -1 : x > y ? 1 : 0;
}

/** |Δ| desc → name asc → key asc. */
function rank(a: Mover, b: Mover): number {
  return (
    Math.abs(b.diff.delta) - Math.abs(a.diff.delta) || cmp(a.name, b.name) || cmp(a.key, b.key)
  );
}

/** Descendants at `level`, not descending below a match (tenant → … → resource → category). */
function atLevel(n: GenericNode, level: string, out: GenericNode[]): GenericNode[] {
  for (const c of n.children) {
    if (c.meta.level === level) out.push(c);
    else atLevel(c, level, out);
  }
  return out;
}

const mover = (n: GenericNode): Mover => ({ key: n.key, name: n.name, diff: n.diff ?? NO_DIFF });

/**
 * Ranks the resource-tier descendants of the focus; a resource focus ranks its categories, a
 * category focus its meters (itself when it has none), a meter focus lists itself.
 * Lists `limit`, then the rest as a count and Σ of their deltas.
 */
export function topMovers(focus: GenericNode, limit = TOP_MOVERS): TopMovers {
  const level = focus.meta.level;
  const nodes =
    level === 'meter' || (level === 'category' && focus.children.length === 0)
      ? [focus]
      : level === 'resource' || level === 'category'
        ? focus.children
        : atLevel(focus, 'resource', []);
  const ranked = nodes.map(mover).sort(rank);
  const rest = ranked.slice(limit);
  return {
    listed: ranked.slice(0, limit),
    more: { count: rest.length, delta: rest.reduce((s, m) => s + m.diff.delta, 0) },
  };
}

/**
 * The category cut under the focus: A and B summed per category name, then classified. Empty for
 * a meter focus, which sits below the category tier.
 */
export function byCategory(focus: GenericNode): Mover[] {
  const leaves = focus.meta.level === 'category' ? [focus] : atLevel(focus, 'category', []);
  const sums = new Map<string, { a: number; b: number }>();
  for (const l of leaves) {
    const d = l.diff ?? NO_DIFF;
    const s = sums.get(l.name) ?? { a: 0, b: 0 };
    sums.set(l.name, { a: s.a + d.a, b: s.b + d.b });
  }
  return [...sums]
    .map(([name, s]) => ({ key: name, name, diff: classifyDiff(s.a, s.b) }))
    .sort(rank);
}

/**
 * The Optimization link shows when the reservation category moved outside the ±1%
 * no-change band; when its % is omitted, when |Δ| > PCT_BASE_MIN or it is new or gone.
 */
export function showOptimizationLink(reservation: DiffInfo | undefined): boolean {
  if (reservation === undefined) return false;
  if (reservation.pct !== null) return Math.abs(reservation.pct) > 1;
  return Math.abs(reservation.delta) > PCT_BASE_MIN || reservation.tag !== null;
}
