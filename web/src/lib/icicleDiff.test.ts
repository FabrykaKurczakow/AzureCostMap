// `node:fs` is typed by src/test/node-fs.d.ts (readFileSync only), not @types/node.
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { fmtMoney, fmtSignedMoney } from '@/lib/format';
import { icicleLayout } from '@/lib/icicle';
import { classifyDiff, deltaText, DIFF_STEPS, diffTrees, fmtSignedPct } from '@/lib/icicleDiff';
import type { GenericNode } from '@/lib/treeAdapter';

function n(key: string, amount: number, children: GenericNode[] = [], name = key): GenericNode {
  return { key, name, amount, group: null, meta: {}, children };
}

/** Every node of a tree, depth-first. */
function all(t: GenericNode): GenericNode[] {
  return [t, ...t.children.flatMap(all)];
}

function leaves(t: GenericNode): GenericNode[] {
  return t.children.length === 0 ? [t] : t.children.flatMap(leaves);
}

function find(t: GenericNode, key: string): GenericNode {
  const hit = all(t).find((x) => x.key === key);
  if (!hit) throw new Error(`no node ${key}`);
  return hit;
}

describe('classifyDiff (rule order and bands)', () => {
  it('a negative A or B: no tag, % omitted, the > 50% step of the sign', () => {
    expect(classifyDiff(-5, 10)).toMatchObject({ pct: null, tag: null, step: 'up3', delta: 15 });
    expect(classifyDiff(10, -5)).toMatchObject({ pct: null, tag: null, step: 'down3' });
    expect(classifyDiff(-5, 0)).toMatchObject({ pct: null, tag: null, step: 'up3' });
    expect(classifyDiff(-5, -5)).toMatchObject({ pct: null, tag: null, step: 'same' });
  });
  it('A = B = 0 is no change; A = 0 is new; B = 0 is gone', () => {
    expect(classifyDiff(0, 0)).toMatchObject({ pct: null, tag: null, step: 'same' });
    expect(classifyDiff(0, 7)).toMatchObject({ pct: null, tag: 'new', step: 'new' });
    expect(classifyDiff(7, 0)).toMatchObject({ pct: null, tag: 'gone', step: 'gone' });
  });
  it('A ≤ PCT_BASE_MIN (0.005): % omitted, the > 50% step of the sign', () => {
    expect(classifyDiff(0.005, 1)).toMatchObject({ pct: null, step: 'up3' });
    expect(classifyDiff(0.004, 0.001)).toMatchObject({ pct: null, step: 'down3' });
    expect(classifyDiff(0.004, 0.004)).toMatchObject({ pct: null, step: 'same' });
    expect(classifyDiff(0.006, 0.012).pct).toBeCloseTo(100);
  });
  it('band boundaries: ≤ 1 no change, ≤ 10, ≤ 50, > 50', () => {
    const step = (b: number): string => classifyDiff(100, b).step;
    expect([step(101), step(99), step(100)]).toEqual(['same', 'same', 'same']);
    expect([step(101.5), step(110), step(110.5), step(150), step(150.5)]).toEqual([
      'up1',
      'up1',
      'up2',
      'up2',
      'up3',
    ]);
    expect([step(98.5), step(90), step(89.5), step(50), step(49.5)]).toEqual([
      'down1',
      'down1',
      'down2',
      'down2',
      'down3',
    ]);
  });
  it('NaN reads as 0', () => {
    expect(classifyDiff(Number.NaN, 5)).toMatchObject({ a: 0, b: 5, tag: 'new' });
  });
  it('signed text', () => {
    const signed = (v: number): string => fmtSignedMoney(v, 'EUR');
    expect(signed(612.4)).toBe('+€612.40');
    expect(signed(-288.4)).toBe('−€288.40');
    expect(signed(0)).toBe('€0.00');
    // Under a cent, or float noise, rounds to €0.00 with no sign.
    expect(signed(-0.004)).toBe('€0.00');
    expect(signed(5.5e-17)).toBe('€0.00');
    expect(signed(0.006)).toBe('+€0.01');
    expect(signed(-0.006)).toBe('−€0.01');
    // Rounds exactly as fmtMoney does, so Δ matches the A and B cells.
    for (const v of [1.005, 1.115, 2.675, 0.285]) {
      expect(signed(v)).toBe(`+${fmtMoney(v, 'EUR')}`);
      expect(signed(-v)).toBe(`−${fmtMoney(v, 'EUR')}`);
    }
    expect(fmtSignedPct(-4)).toBe('−4.0%');
    // A value that rounds to 0.0% has no sign.
    expect(fmtSignedPct(-0.04)).toBe('0.0%');
    expect(fmtSignedPct(0.04)).toBe('0.0%');
    expect(fmtSignedPct(0.05)).toBe('+0.1%');
    expect(deltaText(classifyDiff(100, 112), 'EUR')).toBe('+€12.00 (+12.0%)');
    expect(deltaText(classifyDiff(0, 5), 'EUR')).toBe('+€5.00');
    expect(deltaText(classifyDiff(1000, 1120), 'JPY')).toBe('+JP¥120 (+12.0%)');
  });
});

describe('diffTrees', () => {
  it('sibling shift 10→0 and 0→10 fits in the parent (width = Σ children)', () => {
    const a = n('root', 10, [n('p', 10, [n('x', 10), n('y', 0)])]);
    const b = n('root', 10, [n('p', 10, [n('x', 0), n('y', 10)])]);
    const m = diffTrees(a, b);
    const layout = icicleLayout(m, 'EUR');
    const p = layout.blocks.find((x) => x.name === 'p');
    const kids = layout.blocks.filter((x) => x.parentId === p?.id);
    expect(kids.map((k) => k.name)).toEqual(['x', 'y']);
    const [x, y] = kids;
    if (!p || !x || !y) throw new Error('layout');
    // Each child is 10 wide, the parent 20: the children stay inside its span.
    expect(x.w).toBeCloseTo(y.w);
    expect(x.x).toBeGreaterThanOrEqual(p.x - 1e-9);
    expect(y.x + y.w).toBeLessThanOrEqual(p.x + p.w + 1e-9);
    expect(x.diff).toMatchObject({ tag: 'gone', delta: -10 });
    expect(y.diff).toMatchObject({ tag: 'new', delta: 10 });
    expect(p.diff).toMatchObject({ delta: 0, step: 'same' });
  });

  it('leaf width = max(max(0, A), max(0, B)); a gone leaf is drawn at A', () => {
    const a = n('r', 30, [n('g', 20), n('s', 10)]);
    const b = n('r', 25, [n('s', 25)]);
    const layout = icicleLayout(diffTrees(a, b), 'EUR');
    const root = layout.blocks[0];
    const g = layout.blocks.find((x) => x.name === 'g');
    if (!root || !g) throw new Error('layout');
    // Widths 25 (s) + 20 (g) = 45 units of the root's 1000.
    expect(g.w).toBeCloseTo((20 / 45) * 1000);
    expect(g.amount).toBe(0);
    expect(g.ariaLabel).toBe('g, €0.00, −€20.00, gone');
  });

  it('Σ leaf Δ = rootB − rootA and Σ children Δ = parent Δ at every level', () => {
    const a = n('root', 100, [
      n('prod', 70, [n('vm1', 50), n('vm2', 20)]),
      n('dev', 30, [n('db', 30)]),
    ]);
    const b = n('root', 125.5, [
      n('prod', 95.5, [n('vm1', 60.25), n('vm3', 35.25)]),
      n('test', 30, [n('db', 30)]),
    ]);
    const m = diffTrees(a, b);
    expect(m.diff?.a).toBe(100);
    expect(m.diff?.b).toBe(125.5);
    const leafSum = leaves(m).reduce((s, x) => s + (x.diff?.delta ?? 0), 0);
    expect(Math.abs(leafSum - (125.5 - 100))).toBeLessThan(0.01);
    for (const x of all(m)) {
      if (x.children.length === 0) continue;
      const s = x.children.reduce((t, c) => t + (c.diff?.delta ?? 0), 0);
      expect(Math.abs(s - (x.diff?.delta ?? 0))).toBeLessThan(0.01);
    }
    expect(find(m, 'vm2').diff?.tag).toBe('gone');
    expect(find(m, 'vm3').diff?.tag).toBe('new');
    expect(find(m, 'dev').diff?.tag).toBe('gone');
    expect(find(m, 'test').diff?.tag).toBe('new');
  });

  it('negative and zero baselines: width ≥ 0, % omitted', () => {
    const a = n('r', 5, [n('neg', -5), n('zero', 0), n('ok', 10)]);
    const b = n('r', 20, [n('neg', 4), n('zero', 6), n('ok', 10)]);
    const m = diffTrees(a, b);
    expect(find(m, 'neg').diff).toMatchObject({ pct: null, tag: null, step: 'up3' });
    expect(find(m, 'zero').diff).toMatchObject({ pct: null, tag: 'new' });
    const layout = icicleLayout(m, 'EUR');
    for (const blk of layout.blocks) expect(blk.w).toBeGreaterThanOrEqual(0);
    expect(layout.blocks.find((x) => x.name === 'neg')?.ariaLabel).toBe('neg, €4.00, +€9.00');
    // Both months negative: width 0, counted as not drawn with its change.
    const both = icicleLayout(
      diffTrees(n('r', 5, [n('x', -1), n('y', 6)]), n('r', 4, [n('x', -2), n('y', 6)])),
      'EUR',
    );
    expect(both.negatives).toMatchObject({ count: 1, delta: -1, parents: ['r'] });
  });

  it('same-name resources stay distinct by id', () => {
    const vm = (id: string, amount: number): GenericNode => n(id, amount, [], 'vm-web');
    const a = n('r', 30, [vm('/sub/1/vm-web', 10), vm('/sub/2/vm-web', 20)]);
    const b = n('r', 35, [vm('/sub/1/vm-web', 15), vm('/sub/2/vm-web', 20)]);
    const m = diffTrees(a, b);
    expect(m.children.map((c) => [c.key, c.diff?.delta])).toEqual([
      ['/sub/1/vm-web', 5],
      ['/sub/2/vm-web', 0],
    ]);
  });

  it('the "N smaller" block carries the change of its members (groupSmall on width)', () => {
    const big = n('big', 1000);
    const a = n('r', 1001.5, [big, n('t1', 1), n('t2', 0.5)]);
    const b = n('r', 1002, [n('big', 1000), n('t1', 0.5), n('t2', 1.5)]);
    const layout = icicleLayout(diffTrees(a, b), 'EUR');
    const smaller = layout.blocks.find((x) => x.kind === 'smaller');
    expect(smaller?.diff).toMatchObject({ a: 1.5, b: 2, delta: 0.5 });
  });

  it('labels: name + delta, else delta only, else none', () => {
    const a = n('r', 100, [n('wide-block', 80), n('w', 20)]);
    const b = n('r', 110, [n('wide-block', 88), n('w', 22)]);
    const layout = icicleLayout(diffTrees(a, b), 'EUR', { width: 300 });
    expect(layout.blocks.find((x) => x.name === 'wide-block')?.label).toBe('wide-block · +€8.00');
    expect(layout.blocks.find((x) => x.name === 'w')?.label).toBe('+€2.00');
    const narrow = icicleLayout(diffTrees(a, b), 'EUR', { width: 100 });
    expect(narrow.blocks.find((x) => x.name === 'w')?.label).toBeNull();
  });

  it('empty input: a childless root', () => {
    const m = diffTrees(n('r', 0), n('r', 0));
    expect(m.diff).toMatchObject({ delta: 0, step: 'same' });
    expect(icicleLayout(m, 'EUR').blocks).toEqual([]);
  });
});

// The fills live in global.css. Vitest stubs CSS imports (also `?raw`),
// so the file is read from disk (Vitest runs from web/) and the shipped values are checked.
const CSS = readFileSync('src/styles/global.css', 'utf8');
function cssVar(name: string): string {
  const m = new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6})`).exec(CSS);
  if (!m?.[1]) throw new Error(`no --${name}`);
  return m[1];
}
function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const v = parseInt(hex.slice(i, i + 2), 16) / 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function contrast(x: string, y: string): number {
  const [hi, lo] = [luminance(x), luminance(y)].sort((p, q) => q - p);
  return ((hi ?? 0) + 0.05) / ((lo ?? 0) + 0.05);
}

describe('diverging scale contrast (global.css)', () => {
  const bg = cssVar('bg');
  const text = cssVar('text');
  it.each(DIFF_STEPS)('$text: label ≥ 4.5:1', ({ step, light }) => {
    const fill =
      step === 'same' || step === 'gone' ? cssVar('neutral-fill') : cssVar(`diff-${step}`);
    expect(contrast(fill, light ? text : bg)).toBeGreaterThanOrEqual(4.5);
  });
  it('the neutral fill carries a ≥ 3:1 outline; the hatch keeps the label ≥ 4.5:1', () => {
    expect(contrast(cssVar('muted'), bg)).toBeGreaterThanOrEqual(3);
    expect(contrast(cssVar('diff-hatch'), text)).toBeGreaterThanOrEqual(4.5);
  });
  it('the fills match the palette', () => {
    expect(
      ['up1', 'up2', 'up3', 'down1', 'down2', 'down3', 'new'].map((s) => cssVar(`diff-${s}`)),
    ).toEqual(['#f5b49a', '#f0845f', '#e8503a', '#9cc4f0', '#5fa2ee', '#3b86e0', '#c9b2f5']);
    expect(cssVar('neutral-fill')).toBe('#3a4656');
  });
});
