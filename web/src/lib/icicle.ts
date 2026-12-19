// Icicle month-mode layout. Pure: no
// React, DOM or network. `.value` is the d3 layout width only; every displayed number reads the
// API amount (`amount`).
import { hierarchy, partition } from 'd3-hierarchy';
import type { HierarchyRectangularNode } from 'd3-hierarchy';
import { fmtCount, fmtMoney, fmtPct, fmtSignedMoney } from '@/lib/format';
import { classifyDiff, deltaText } from '@/lib/icicleDiff';
import type { DiffInfo } from '@/lib/icicleDiff';
import { OTHER } from '@/lib/trend';
import type { GenericNode } from '@/lib/treeAdapter';
import { untrackedLabel } from '@/lib/untracked';

/** Items under this share of the clamped parent width fold into one "N smaller" block. */
export const SMALL_SHARE = 0.005;
/** viewBox width. Fixed and scaled by the SVG; measure the canvas if labels need real px. */
export const LAYOUT_WIDTH = 1000;
export const ROW_HEIGHT = 40;
/** Rows drawn: the focus plus 4 levels below it; deeper levels appear on zoom. */
export const LEVELS = 5;

export interface Clamped {
  node: GenericNode;
  /** Layout width: `max(0, amount)` for a leaf, Σ children widths otherwise. */
  width: number;
  /** Children with width > 0. */
  children: Clamped[];
  /** Children with width 0 and a negative amount: never drawn, always listed. */
  negatives: GenericNode[];
  /** Children with width 0 otherwise (zero or a non-number): counted as too small to draw. */
  zeros: GenericNode[];
}

/** A leaf's width: `max(0, amount)`; in compare mode `max(0, A, B)`. */
function leafWidth(node: GenericNode): number {
  const v = node.diff ? Math.max(node.diff.a, node.diff.b) : node.amount;
  return Number.isFinite(v) ? Math.max(0, v) : 0;
}

/**
 * Bottom-up clamp over the whole subtree; each child lands in exactly one bucket. A leaf's layout
 * width is `max(0, amount)`, or `max(0, A, B)` on a `diffTrees` node.
 */
export function clampForLayout(node: GenericNode): Clamped {
  const out: Clamped = { node, width: 0, children: [], negatives: [], zeros: [] };
  if (node.children.length === 0) {
    out.width = leafWidth(node);
    return out;
  }
  for (const child of node.children) {
    const c = clampForLayout(child);
    if (c.width > 0) {
      out.children.push(c);
      out.width += c.width;
    } else if (child.amount < 0 || (child.diff?.a ?? 0) < 0) out.negatives.push(child);
    else out.zeros.push(child);
  }
  return out;
}

export interface Grouped {
  kept: Clamped[];
  smaller: Clamped[];
}

/** Folds 2+ children under `share` of the clamped parent width; a lone small item stays. */
export function groupSmall(children: Clamped[], parentWidth: number, share = SMALL_SHARE): Grouped {
  if (!(parentWidth > 0)) return { kept: children, smaller: [] };
  const limit = parentWidth * share;
  const smaller = children.filter((c) => c.width < limit);
  if (smaller.length < 2) return { kept: children, smaller: [] };
  return { kept: children.filter((c) => c.width >= limit), smaller };
}

/** Label inset from the block's left edge; the same space is kept free on the right. */
export const LABEL_PAD = 8;

/**
 * Rough label fit for the 10 px font: ~6 px per character plus the padding on both sides (clear
 * of the selection ring), and a row tall enough for one line.
 */
export function labelFits(w: number, h: number, text: string): boolean {
  return h >= 16 && text.length * 6 + 2 * LABEL_PAD <= w;
}

/** The band class of a block: its diverging step when it carries a change, else its Trends series. */
export function fillClass(b: Block, seriesNames: readonly string[]): string {
  if (b.diff !== null) return `diff-${b.diff.step}`;
  const slot = b.kind === 'node' ? seriesSlot(seriesNames, b.group) : null;
  return slot === null ? 'neutral' : `series-${slot}`;
}

/** The Trends colour slot (1..8) for an environment, from `chartSeries(...).names`. */
export function seriesSlot(names: readonly string[], group: string | null): number | null {
  if (group === null) return null;
  const i = names.indexOf(group);
  if (i >= 0) return i + 1;
  const other = names.indexOf(OTHER);
  return other >= 0 ? other + 1 : null;
}

export interface Block {
  /** Unique within the layout: the JSON of the key path; a "smaller" block appends "+". */
  id: string;
  /** Keys below the layout root; null for a "smaller" block (it has no hash). */
  keys: string[] | null;
  kind: 'node' | 'smaller';
  node: GenericNode | null;
  members: GenericNode[];
  name: string;
  amount: number;
  parentId: string | null;
  /** % of the parent's `amount`; null when the parent amount is ≤ 0 or unknown. */
  pct: number | null;
  ariaLabel: string;
  /** The SVG label, or null when it does not fit (dropped, never cut). */
  label: string | null;
  group: string | null;
  /** Compare mode: the block's own change (an "N smaller" block: of its members' sums). */
  diff: DiffInfo | null;
  depth: number;
  x: number;
  y: number;
  w: number;
  h: number;
}

/** One expanded level: Σ of each bucket's `amount`, which together equal `parentAmount`. */
export interface LevelSum {
  parentId: string;
  parentAmount: number;
  drawn: number;
  smaller: number;
  negative: number;
  tooSmall: number;
}

export interface IcicleModel {
  blocks: Block[];
  /**
   * Negatives anywhere under the root; `parents` are their parents' names, in tree order.
   * `delta`: Σ of their changes in compare mode (0 in month mode).
   */
  negatives: { count: number; amount: number; delta: number; parents: string[] };
  tooSmall: { count: number; amount: number };
  levels: LevelSum[];
  /** viewBox height. */
  height: number;
}

interface LNode {
  kind: 'node' | 'smaller';
  clamped: Clamped | null;
  members: Clamped[];
  keys: string[];
  name: string;
  amount: number;
  width: number;
  group: string | null;
  diff: DiffInfo | null;
  children: LNode[];
}

function sum(xs: readonly { amount: number }[]): number {
  return xs.reduce((s, x) => s + (Number.isFinite(x.amount) ? x.amount : 0), 0);
}

/** An "N smaller" block's change: classified on its members' summed A and B. */
export function sumDiff(members: readonly GenericNode[]): DiffInfo | null {
  if (members.some((m) => m.diff === undefined)) return null;
  return classifyDiff(
    sum(members.map((m) => ({ amount: m.diff?.a ?? 0 }))),
    sum(members.map((m) => ({ amount: m.diff?.b ?? 0 }))),
  );
}

function build(c: Clamped, keys: string[], depth: number): LNode {
  const l: LNode = {
    kind: 'node',
    clamped: c,
    members: [],
    keys,
    name: c.node.name,
    amount: c.node.amount,
    width: c.width,
    group: c.node.group,
    diff: c.node.diff ?? null,
    children: [],
  };
  if (depth >= LEVELS - 1) return l;
  const g = groupSmall(c.children, c.width);
  l.children = g.kept.map((k) => build(k, [...keys, k.node.key], depth + 1));
  if (g.smaller.length > 0) {
    const members = g.smaller.map((k) => k.node);
    l.children.push({
      kind: 'smaller',
      clamped: null,
      members: g.smaller,
      keys,
      name: `${fmtCount(g.smaller.length)} smaller`,
      amount: sum(members),
      width: g.smaller.reduce((s, k) => s + k.width, 0),
      group: null,
      diff: sumDiff(members),
      children: [],
    });
  }
  return l;
}

function blockId(l: LNode): string {
  return JSON.stringify(l.keys) + (l.kind === 'smaller' ? '+' : '');
}

/** An empty model: what a layout returns before anything is placed. */
export function emptyModel(): IcicleModel {
  return {
    blocks: [],
    negatives: { count: 0, amount: 0, delta: 0, parents: [] },
    tooSmall: { count: 0, amount: 0 },
    levels: [],
    height: 0,
  };
}

/** Counts negatives at any depth: their absence changes the drawn sizes, so the note names them. */
export function collectNegatives(c: Clamped, model: IcicleModel): void {
  for (const neg of c.negatives) {
    model.negatives.count += 1;
    model.negatives.amount += neg.amount;
    model.negatives.delta += neg.diff?.delta ?? 0;
    model.negatives.parents.push(c.node.name);
  }
  for (const k of c.children) collectNegatives(k, model);
}

/**
 * Month mode: "Not drawn: N item(s), −€X (in <parent>) — see the List view", or null. With
 * `months` (a diff), the change is given instead: B's amount alone reads "−€0.00" for an item
 * negative in A only. The List view shows one month, so a compare note has no pointer to it.
 */
export function negativeNote(
  model: IcicleModel,
  currency: string,
  months?: { a: string; b: string },
): string | null {
  const { count, amount, delta, parents } = model.negatives;
  if (count === 0) return null;
  const places = new Set(parents);
  const where = places.size === 1 ? parents[0] : `${places.size} places`;
  const items = `${fmtCount(count)} ${count === 1 ? 'item' : 'items'}`;
  if (months === undefined) {
    return `Not drawn: ${items}, −${fmtMoney(Math.abs(amount), currency)} (in ${where}) — see the List view`;
  }
  return `Not drawn: ${items} negative in ${months.a} or ${months.b}, Δ ${fmtSignedMoney(delta, currency)} (in ${where})`;
}

/** The key path of a node block id (`JSON` of keys); null for a "smaller" id or anything else. */
export function idKeys(id: string): string[] | null {
  if (id.endsWith('+')) return null;
  try {
    const v: unknown = JSON.parse(id);
    return Array.isArray(v) && v.every((s) => typeof s === 'string') ? v : null;
  } catch {
    return null;
  }
}

export function pctOf(amount: number, parentAmount: number | undefined): number | null {
  return parentAmount !== undefined && parentAmount > 0 && Number.isFinite(amount)
    ? (amount / parentAmount) * 100
    : null;
}

export interface LayoutOptions {
  width?: number;
  rowHeight?: number;
  /** The focus's parent amount, so the focus block carries its own % of parent. */
  parentAmount?: number;
}

/**
 * Lays out `root` (the focus) as an icicle: `d3.partition()` over the clamped, grouped tree, the
 * focus plus 4 levels. The `.sum()` accessor returns the clamped width for leaves and 0 for nodes
 * with children (d3 adds it at internal nodes too). Blocks under 1 unit wide are dropped and
 * counted in `tooSmall`; negatives are counted in `negatives`.
 */
export function icicleLayout(
  root: GenericNode,
  currency: string,
  opts: LayoutOptions = {},
): IcicleModel {
  const money = (v: number): string => fmtMoney(v, currency);
  const width = opts.width ?? LAYOUT_WIDTH;
  const rowHeight = opts.rowHeight ?? ROW_HEIGHT;
  const clamped = clampForLayout(root);
  const model = emptyModel();

  collectNegatives(clamped, model);
  if (!(clamped.width > 0)) return model;

  const tree = hierarchy(build(clamped, [], 0), (l) => l.children).sum((l) =>
    l.children.length > 0 ? 0 : l.width,
  );
  const levels = tree.height + 1;
  model.height = levels * rowHeight;
  const laid = partition<LNode>().size([width, model.height])(tree);

  const tooSmall = (amount: number): void => {
    model.tooSmall.count += 1;
    model.tooSmall.amount += Number.isFinite(amount) ? amount : 0;
  };

  const visit = (
    n: HierarchyRectangularNode<LNode>,
    parent: Block | null,
    parentAmount: number | undefined,
  ): Block | null => {
    const l = n.data;
    if (n.x1 - n.x0 < 1) {
      if (l.kind === 'smaller') for (const m of l.members) tooSmall(m.node.amount);
      else tooSmall(l.amount);
      return null;
    }
    const pct = pctOf(l.amount, parentAmount);
    const d = l.diff;
    // Compare mode: name + signed delta, else the delta only; a tag is text too.
    const change =
      d === null ? '' : fmtSignedMoney(d.delta, currency) + (d.tag === null ? '' : ` ${d.tag}`);
    const texts =
      d === null ? [`${l.name} · ${money(l.amount)}`] : [`${l.name} · ${change}`, change];
    // A resource not in current inventory says so (the hover card is aria-hidden).
    const notCurrent = untrackedLabel(l.clamped?.node.meta.untracked);
    const ariaLabel =
      (d === null
        ? `${l.name}, ${money(l.amount)}${pct === null ? '' : `, ${fmtPct(pct)} of parent`}`
        : `${l.name}, ${money(d.b)}, ${deltaText(d, currency)}${d.tag === null ? '' : `, ${d.tag}`}`) +
      (notCurrent === undefined ? '' : `, ${notCurrent}`);
    const b: Block = {
      id: blockId(l),
      keys: l.kind === 'smaller' ? null : l.keys,
      kind: l.kind,
      node: l.clamped?.node ?? null,
      members: l.members.map((m) => m.node),
      name: l.name,
      amount: l.amount,
      parentId: parent?.id ?? null,
      pct,
      ariaLabel,
      label: null,
      group: l.group,
      diff: d,
      depth: n.depth,
      x: n.x0,
      y: n.y0,
      w: n.x1 - n.x0,
      h: n.y1 - n.y0,
    };
    b.label = texts.find((t) => labelFits(b.w, b.h, t)) ?? null;
    model.blocks.push(b);
    if (l.kind === 'smaller') return b;

    const c = l.clamped;
    const kids = n.children ?? [];
    if (c === null || kids.length === 0) return b;
    const level: LevelSum = {
      parentId: b.id,
      parentAmount: l.amount,
      drawn: 0,
      smaller: 0,
      negative: sum(c.negatives),
      tooSmall: 0,
    };
    for (const z of c.zeros) tooSmall(z.amount);
    level.tooSmall += sum(c.zeros);
    for (const k of kids) {
      const kb = visit(k, b, l.amount);
      if (kb === null) level.tooSmall += k.data.amount;
      else if (kb.kind === 'smaller') level.smaller += kb.amount;
      else level.drawn += kb.amount;
    }
    model.levels.push(level);
    return b;
  };
  visit(laid, null, opts.parentAmount);
  return model;
}
