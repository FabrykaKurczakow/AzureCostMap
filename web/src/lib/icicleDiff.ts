// Icicle compare mode. Pure: no React, DOM or network.
// Every delta is B − A; amounts come from the API (`amount`), never from a layout width.
import { fmtSignedMoney } from '@/lib/format';
import type { GenericNode } from '@/lib/treeAdapter';

/**
 * % change is shown only when A is above this (as in the trend table). Half a cent, the same for every
 * currency; a 0-decimal currency (JPY) can show a % on a base that displays as ¥0. Thread the
 * currency into `classifyDiff` if that ever matters.
 */
export const PCT_BASE_MIN = 0.005;

export type DiffStep =
  'same' | 'up1' | 'up2' | 'up3' | 'down1' | 'down2' | 'down3' | 'new' | 'gone';

export interface DiffInfo {
  a: number;
  b: number;
  /** B − A. */
  delta: number;
  /** Δ / A × 100, or null when it is omitted (A ≤ PCT_BASE_MIN, or a negative A or B). */
  pct: number | null;
  tag: 'new' | 'gone' | null;
  step: DiffStep;
}

/** The diverging scale in legend order: fill class (global.css `--diff-*`), label tone, text. */
export const DIFF_STEPS: readonly { step: DiffStep; light: boolean; text: string }[] = [
  { step: 'up3', light: false, text: 'grew > 50%' },
  { step: 'up2', light: false, text: 'grew 10–50%' },
  { step: 'up1', light: false, text: 'grew 1–10%' },
  { step: 'same', light: true, text: 'no change (within ±1%)' },
  { step: 'down1', light: false, text: 'shrank 1–10%' },
  { step: 'down2', light: false, text: 'shrank 10–50%' },
  { step: 'down3', light: false, text: 'shrank > 50%' },
  { step: 'new', light: false, text: 'new' },
  { step: 'gone', light: true, text: 'gone' },
];

const fin = (v: number): number => (Number.isFinite(v) ? v : 0);

/** The > 50% step of the delta's sign (used whenever % is omitted); Δ = 0 is no change. */
function signStep(delta: number): DiffStep {
  return delta > 0 ? 'up3' : delta < 0 ? 'down3' : 'same';
}

/** Bands on |%|: ≤ 1 no change, ≤ 10, ≤ 50, > 50. */
function pctStep(pct: number): DiffStep {
  const m = Math.abs(pct);
  if (m <= 1) return 'same';
  if (pct > 0) return m <= 10 ? 'up1' : m <= 50 ? 'up2' : 'up3';
  return m <= 10 ? 'down1' : m <= 50 ? 'down2' : 'down3';
}

/**
 * Classifies one node, in the AC order: a negative A or B → no tag, % omitted; A = B = 0 → no
 * change; A = 0 → new; B = 0 → gone; otherwise % when A > PCT_BASE_MIN, else the sign's > 50% step.
 * An absent month is 0; a non-number amount reads as 0.
 */
export function classifyDiff(aIn: number, bIn: number): DiffInfo {
  const a = fin(aIn);
  const b = fin(bIn);
  const delta = b - a;
  const base = { a, b, delta, pct: null, tag: null };
  if (a < 0 || b < 0) return { ...base, step: signStep(delta) };
  if (a === 0 && b === 0) return { ...base, step: 'same' };
  if (a === 0) return { ...base, tag: 'new', step: 'new' };
  if (b === 0) return { ...base, tag: 'gone', step: 'gone' };
  if (a <= PCT_BASE_MIN) return { ...base, step: signStep(delta) };
  const pct = (delta / a) * 100;
  return { ...base, pct, step: pctStep(pct) };
}

/** "+12.3%", "−4.0%", "0.0%". No sign on a value that rounds to 0.0% (no "−0.0%"). */
export function fmtSignedPct(v: number): string {
  const text = Math.abs(v).toFixed(1);
  const sign = text === '0.0' ? '' : v > 0 ? '+' : v < 0 ? '−' : '';
  return `${sign}${text}%`;
}

/** "±€Δ (±Y%)" in `currency`, the % left out when omitted. */
export function deltaText(d: DiffInfo, currency: string): string {
  const change = fmtSignedMoney(d.delta, currency);
  return d.pct === null ? change : `${change} (${fmtSignedPct(d.pct)})`;
}

/** `src` is B's node when present, else A's: name, group and meta come from it. */
function merge(
  a: GenericNode | undefined,
  b: GenericNode | undefined,
  src: GenericNode,
): GenericNode {
  const aKids = a?.children ?? [];
  const bKids = b?.children ?? [];
  const aByKey = new Map(aKids.map((c) => [c.key, c]));
  const bKeys = new Set(bKids.map((c) => c.key));
  const children = [
    ...bKids.map((c) => merge(aByKey.get(c.key), c, c)),
    ...aKids.filter((c) => !bKeys.has(c.key)).map((c) => merge(c, undefined, c)),
  ];
  const diff = classifyDiff(a?.amount ?? 0, b?.amount ?? 0);
  return { ...src, amount: diff.b, diff, children };
}

/**
 * Merges month A and month B by key path. Each merged node reads its own API amount in each
 * month (absent = 0), never a sum of children, so the root's A and B are the two `/api/tree`
 * roots. `amount` is B, so month-mode code (focus, panel, % of parent) runs unchanged on the result.
 */
export function diffTrees(a: GenericNode, b: GenericNode): GenericNode {
  return merge(a, b, b);
}
