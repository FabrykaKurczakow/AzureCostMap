import { describe, expect, it } from 'vitest';
import {
  clampForLayout,
  groupSmall,
  icicleLayout,
  idKeys,
  labelFits,
  negativeNote,
  seriesSlot,
} from '@/lib/icicle';
import type { Block, IcicleModel } from '@/lib/icicle';
import { diffTrees } from '@/lib/icicleDiff';
import { toGeneric } from '@/lib/treeAdapter';
import type { GenericNode } from '@/lib/treeAdapter';
import { chartSeries } from '@/lib/trend';
import type { TreeNode } from '@/types/api';
import TREE from '@/test/fixtures/icicle-tree.json';

function n(name: string, amount: number, children: GenericNode[] = []): GenericNode {
  return { key: name, name, amount, group: null, meta: {}, children };
}

const ROOT = toGeneric(TREE as TreeNode);

function byName(model: IcicleModel, name: string): Block {
  const b = model.blocks.find((x) => x.name === name);
  if (!b) throw new Error(`no block ${name}`);
  return b;
}

describe('clampForLayout', () => {
  it('excludes a negative child from the width and notes it', () => {
    const c = clampForLayout(n('p', 5, [n('a', 10), n('b', -5)]));
    expect(c.width).toBe(10);
    expect(c.children.map((k) => k.node.name)).toEqual(['a']);
    expect(c.negatives.map((k) => k.name)).toEqual(['b']);
  });

  it('draws a net-negative parent at its children width', () => {
    const c = clampForLayout(n('root', 5, [n('p', -5, [n('a', 10), n('b', -15)])]));
    expect(c.children[0]?.width).toBe(10);
    expect(c.children[0]?.node.amount).toBe(-5);
    expect(c.width).toBe(10);
  });

  it('NaN and zero amounts are width 0, never negatives', () => {
    const c = clampForLayout(n('p', 0, [n('nan', Number.NaN), n('zero', 0)]));
    expect(c.width).toBe(0);
    expect(c.zeros.map((k) => k.name)).toEqual(['nan', 'zero']);
    expect(c.negatives).toEqual([]);
    expect(clampForLayout(n('leaf', Number.NaN)).width).toBe(0);
    expect(clampForLayout(n('empty', 0)).width).toBe(0);
  });
});

describe('untracked resources in the icicle', () => {
  it("a block's aria-label carries the label; a current resource's does not", () => {
    const root = toGeneric({
      name: 'T',
      amount: 10,
      children: [
        { name: 'gone', level: 'resource', id: '/x/gone', amount: 6, untracked: 'purchase' },
        { name: 'live', level: 'resource', id: '/x/live', amount: 4 },
      ],
    });
    const m = icicleLayout(root, 'EUR');
    expect(byName(m, 'gone').ariaLabel).toBe(
      'gone, €6.00, 60.0% of parent, Purchase (not a resource)',
    );
    expect(byName(m, 'live').ariaLabel).toBe('live, €4.00, 40.0% of parent');
    // Compare mode (the Overview's Explore links): diffTrees keeps B's meta whole.
    const d = icicleLayout(diffTrees(root, root), 'EUR');
    expect(byName(d, 'gone').ariaLabel).toMatch(/, Purchase \(not a resource\)$/);
    expect(byName(d, 'live').ariaLabel).not.toMatch(/Purchase/);
  });
});

describe('groupSmall', () => {
  const kids = (widths: number[]) => widths.map((w, i) => clampForLayout(n(`c${i}`, w)));

  it('groups items under 0.5% of the clamped parent width', () => {
    const g = groupSmall(kids([1000, 2, 3]), 1005);
    expect(g.kept.map((k) => k.node.name)).toEqual(['c0']);
    expect(g.smaller.map((k) => k.node.name)).toEqual(['c1', 'c2']);
  });

  it('does not regroup a single small item', () => {
    const g = groupSmall(kids([1000, 2]), 1002);
    expect(g.kept).toHaveLength(2);
    expect(g.smaller).toEqual([]);
  });

  it('a parent with clamped width <= 0 groups nothing', () => {
    expect(groupSmall(kids([1, 2]), 0).smaller).toEqual([]);
    expect(groupSmall(kids([1, 2]), Number.NaN).smaller).toEqual([]);
  });

  it('empty input', () => {
    expect(groupSmall([], 10)).toEqual({ kept: [], smaller: [] });
  });
});

describe('icicleLayout', () => {
  const model = icicleLayout(ROOT, 'EUR');

  it('children stay within the parent span; rows step down by depth', () => {
    const byId = new Map(model.blocks.map((b) => [b.id, b]));
    for (const b of model.blocks) {
      if (b.parentId === null) continue;
      const p = byId.get(b.parentId);
      if (!p) throw new Error(`orphan ${b.id}`);
      expect(b.x).toBeGreaterThanOrEqual(p.x - 1e-9);
      expect(b.x + b.w).toBeLessThanOrEqual(p.x + p.w + 1e-9);
      expect(b.y).toBeGreaterThan(p.y);
    }
  });

  it('the root label shows data.amount when negatives make it differ from .value', () => {
    const root = model.blocks[0];
    expect(root?.name).toBe('Tenant');
    expect(root?.amount).toBe(1200);
    expect(root?.ariaLabel).toBe('Tenant, €1,200.00');
    expect(root?.label).toBe('Tenant · €1,200.00');
    expect(root?.w).toBe(1000);
  });

  it('draws the focus plus four levels; categories wait for a zoom', () => {
    expect(Math.max(...model.blocks.map((b) => b.depth))).toBe(4);
    expect(model.blocks.some((b) => b.node?.meta.level === 'category')).toBe(false);
  });

  it('groups small siblings into one "N smaller" block', () => {
    const s = byName(model, '2 smaller');
    expect(s.kind).toBe('smaller');
    expect(s.keys).toBeNull();
    expect(s.amount).toBe(5);
    expect(s.ariaLabel).toBe('2 smaller, €5.00, 0.4% of parent');
    expect(s.label).toBeNull(); // 4 units wide: too narrow for "2 smaller · €5.00"
    const wide = icicleLayout(n('p', 10, [n('a', 9.95), n('b', 0.02), n('c', 0.03)]), 'EUR', {
      width: 100000,
    });
    expect(byName(wide, '2 smaller').label).toBe('2 smaller · €0.05');
    expect(s.members.map((m) => m.name)).toEqual(['tiny-a', 'tiny-b']);
  });

  it('drops sub-pixel blocks and counts them', () => {
    expect(model.blocks.some((b) => b.name === 'vm-small')).toBe(false);
    expect(model.tooSmall.count).toBe(2); // vm-small (sub-pixel) and idle (€0)
    expect(model.tooSmall.amount).toBeCloseTo(0.5, 10);
  });

  it('counts the negatives at any depth, with their parents (refunds, dev › api › credit)', () => {
    expect(model.negatives).toEqual({
      count: 2,
      amount: -15,
      delta: 0,
      parents: ['Tenant', 'api'],
    });
    expect(negativeNote(model, 'EUR')).toBe(
      'Not drawn: 2 items, −€15.00 (in 2 places) — see the List view',
    );
    expect(negativeNote(model, 'JPY', { a: '2026-10', b: '2026-11' })).toBe(
      'Not drawn: 2 items negative in 2026-10 or 2026-11, Δ JP¥0 (in 2 places)',
    );
  });

  it('conserves data.amount at every level', () => {
    expect(model.levels.length).toBeGreaterThan(0);
    for (const l of model.levels) {
      expect(l.drawn + l.smaller + l.negative + l.tooSmall).toBeCloseTo(l.parentAmount, 2);
    }
  });

  it('% of parent reads data.amount; no % under a parent <= 0', () => {
    expect(byName(model, 'prod').ariaLabel).toBe('prod, €900.00, 75.0% of parent');
    const zero = icicleLayout(n('p', 0, [n('a', 0)]), 'EUR');
    expect(zero.blocks).toEqual([]);
    const neg = icicleLayout(n('p', -5, [n('a', 10), n('b', -15)]), 'EUR');
    expect(byName(neg, 'a').pct).toBeNull();
  });

  it('the focus block carries % of its own parent when given', () => {
    const prod = ROOT.children[0];
    if (!prod) throw new Error('no prod');
    const m = icicleLayout(prod, 'EUR', { parentAmount: 1200 });
    expect(m.blocks[0]?.ariaLabel).toBe('prod, €900.00, 75.0% of parent');
  });

  it('labels and names use the tree’s billing currency (JPY: whole yen)', () => {
    const jpy = icicleLayout(ROOT, 'JPY');
    expect(jpy.blocks[0]?.ariaLabel).toBe('Tenant, JP¥1,200');
    expect(jpy.blocks[0]?.label).toBe('Tenant · JP¥1,200');
    expect(byName(jpy, 'prod').ariaLabel).toBe('prod, JP¥900, 75.0% of parent');
  });

  it('drops a label that does not fit; the accessible name stays whole', () => {
    const long = model.blocks.find((b) => b.name.startsWith('Хранилище'));
    expect(long?.label).toBeNull();
    expect(long?.ariaLabel).toContain('beyond-the-column, €310.00');
  });

  it('empty input lays out nothing', () => {
    const m = icicleLayout(n('empty', 0), 'EUR');
    expect(m.blocks).toEqual([]);
    expect(m.negatives.count).toBe(0);
    expect(m.tooSmall.count).toBe(0);
  });
});

describe('idKeys', () => {
  it('reads a node id; a "smaller" id or junk is null', () => {
    expect(idKeys('["prod","web"]')).toEqual(['prod', 'web']);
    expect(idKeys('[]')).toEqual([]);
    expect(idKeys('[]+')).toBeNull();
    expect(idKeys('{"a":1}')).toBeNull();
    expect(idKeys('[1]')).toBeNull();
    expect(idKeys('not json')).toBeNull();
  });
});

describe('labelFits', () => {
  it('estimates 7 px per character', () => {
    expect(labelFits(100, 40, 'abcdefghij')).toBe(true);
    expect(labelFits(60, 40, 'abcdefghij')).toBe(false);
    // 10 chars × 6 + 8 padding on each side = 76.
    expect(labelFits(76, 40, 'abcdefghij')).toBe(true);
    expect(labelFits(75, 40, 'abcdefghij')).toBe(false);
    expect(labelFits(500, 10, 'a')).toBe(false);
  });
});

describe('seriesSlot', () => {
  const names = chartSeries(['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i']).names;
  it('matches the Trends slots; a folded environment takes "Other"', () => {
    expect(seriesSlot(names, 'a')).toBe(1);
    expect(seriesSlot(names, 'g')).toBe(7);
    expect(seriesSlot(names, 'i')).toBe(8);
    expect(seriesSlot(['a'], 'z')).toBeNull();
    expect(seriesSlot(names, null)).toBeNull();
  });
});
