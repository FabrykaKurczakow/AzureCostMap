import { describe, expect, it } from 'vitest';
import { classifyDiff, diffTrees } from '@/lib/icicleDiff';
import { toGeneric } from '@/lib/treeAdapter';
import type { GenericNode } from '@/lib/treeAdapter';
import { byCategory, showOptimizationLink, topMovers } from '@/lib/whatMoved';
import type { TreeNode } from '@/types/api';

// Placeholder ids only.
const id = (name: string): string =>
  `/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-x/providers/microsoft.compute/virtualmachines/${name}`;

/** A resource with category leaves (each [category, amount]); its amount is their sum. */
function res(name: string, cats: [string, number][], key = id(name)): TreeNode {
  return {
    name,
    id: key,
    level: 'resource',
    amount: cats.reduce((s, [, v]) => s + v, 0),
    children: cats.map(([c, v]) => ({ name: c, level: 'category', amount: v })),
  };
}

/** tenant → env → solution → component → resources; every amount is its children's sum. */
function tenant(resources: TreeNode[]): TreeNode {
  const amount = resources.reduce((s, r) => s + r.amount, 0);
  const comp: TreeNode = { name: 'comp', level: 'component', amount, children: resources };
  const sol: TreeNode = { name: 'sol', level: 'solution', amount, children: [comp] };
  const env: TreeNode = { name: 'prod', level: 'environment', amount, children: [sol] };
  return { name: 'Tenant', level: 'tenant', amount, children: [env] };
}

function merged(a: TreeNode[], b: TreeNode[]): GenericNode {
  return diffTrees(toGeneric(tenant(a)), toGeneric(tenant(b)));
}

const sumDelta = (xs: { diff: { delta: number } }[]): number =>
  xs.reduce((s, x) => s + x.diff.delta, 0);

describe('topMovers', () => {
  it('ranks |Δ| desc → name asc → id asc, grew and shrank together, with tags', () => {
    const root = merged(
      [
        res('up', [['compute', 10]]),
        res('down', [['compute', 50]]),
        res('gone', [['storage', 7]]),
        res('same', [['compute', 5]]),
        res('tie-b', [['compute', 10]]),
        res('tie-a', [['compute', 10]], id('tie-a-2')),
        res('tie-a', [['compute', 10]], id('tie-a-1')),
      ],
      [
        res('up', [['compute', 40]]),
        res('down', [['compute', 20]]),
        res('new', [['compute', 3]]),
        res('same', [['compute', 5]]),
        res('tie-b', [['compute', 13]]),
        res('tie-a', [['compute', 13]], id('tie-a-2')),
        res('tie-a', [['compute', 13]], id('tie-a-1')),
      ],
    );
    const { listed, more } = topMovers(root);
    expect(listed.map((m) => [m.name, m.diff.delta, m.diff.tag])).toEqual([
      ['down', -30, null],
      ['up', 30, null],
      ['gone', -7, 'gone'],
      ['new', 3, 'new'],
      ['tie-a', 3, null],
      ['tie-a', 3, null],
      ['tie-b', 3, null],
      ['same', 0, null],
    ]);
    // Same name: the id decides.
    expect(listed[4]?.key).toBe(id('tie-a-1'));
    expect(listed[5]?.key).toBe(id('tie-a-2'));
    expect(listed[0]?.diff.pct).toBeCloseTo(-60);
    expect(more).toEqual({ count: 0, delta: 0 });
    expect(sumDelta(listed)).toBeCloseTo(root.diff?.delta ?? NaN, 2);
  });

  it('lists 10, then the rest as "+N more"; listed + more = focus Δ ±€0.01', () => {
    const a = Array.from({ length: 25 }, (_, i) => res(`r${i}`, [['compute', 100 + i * 0.37]]));
    const b = Array.from({ length: 25 }, (_, i) =>
      res(`r${i}`, [['compute', 100 + i * 1.91 - (i % 3) * 7.13]]),
    );
    const root = merged(a, b);
    const { listed, more } = topMovers(root);
    expect(listed).toHaveLength(10);
    expect(more.count).toBe(15);
    const focusDelta = root.diff?.delta ?? NaN;
    expect(Math.abs(sumDelta(listed) + more.delta - focusDelta)).toBeLessThanOrEqual(0.01);
    // rootB − rootA from the two API roots.
    expect(focusDelta).toBeCloseTo(tenant(b).amount - tenant(a).amount, 6);
    // "more" is the remaining items' own deltas, not the focus Δ minus the listed ones.
    const rest = topMovers(root, 25).listed.slice(10);
    expect(more.delta).toBe(sumDelta(rest));
  });

  it('a resource focus ranks its category children; a meterless category lists itself', () => {
    const root = merged(
      [
        res('vm', [
          ['compute', 10],
          ['storage', 5],
        ]),
      ],
      [
        res('vm', [
          ['compute', 4],
          ['reservation', 9],
        ]),
      ],
    );
    const vm = root.children[0]?.children[0]?.children[0]?.children[0];
    if (!vm) throw new Error('no vm');
    expect(topMovers(vm).listed.map((m) => [m.name, m.diff.delta, m.diff.tag])).toEqual([
      ['reservation', 9, 'new'],
      ['compute', -6, null],
      ['storage', -5, 'gone'],
    ]);
    const compute = vm.children.find((c) => c.name === 'compute');
    if (!compute) throw new Error('no compute');
    expect(topMovers(compute).listed.map((m) => m.name)).toEqual(['compute']);
  });

  // Meters diff like any other node, keyed on (sub_category, meter, kind).
  it('a category focus ranks its meters; a prefix change is the same meter; a meter lists itself', () => {
    const meter = (name: string, sub: string, raw: string, amount: number): TreeNode => ({
      name,
      level: 'meter',
      amount,
      kind: 'meter',
      sub_category: sub,
      meter: raw,
    });
    const vm = (meters: TreeNode[]): TreeNode => ({
      name: 'vm',
      id: id('vm'),
      level: 'resource',
      amount: meters.reduce((s, m) => s + m.amount, 0),
      children: [
        {
          name: 'network',
          level: 'category',
          amount: meters.reduce((s, m) => s + m.amount, 0),
          children: meters,
        },
      ],
    });
    // A: "Rule" is the only meter of that name (bare). B: a second sub-category has one, so both
    // carry the prefix.
    const root = merged(
      [
        vm([
          meter('Rule', 'Standard', 'Rule', 10),
          meter('Data Processed', 'Standard', 'Data Processed', 4),
        ]),
      ],
      [
        vm([
          meter('Standard · Rule', 'Standard', 'Rule', 12),
          meter('Data Processed', 'Standard', 'Data Processed', 4),
          meter('Basic · Rule', 'Basic', 'Rule', 1),
        ]),
      ],
    );
    const cat = root.children[0]?.children[0]?.children[0]?.children[0]?.children[0];
    if (!cat) throw new Error('no category');
    expect(topMovers(cat).listed.map((m) => [m.name, m.diff.a, m.diff.b, m.diff.tag])).toEqual([
      ['Standard · Rule', 10, 12, null],
      ['Basic · Rule', 0, 1, 'new'],
      ['Data Processed', 4, 4, null],
    ]);
    expect(sumDelta(topMovers(cat).listed)).toBeCloseTo(cat.diff?.delta ?? NaN, 6);
    const rule = cat.children[0];
    if (!rule) throw new Error('no meter');
    expect(topMovers(rule).listed.map((m) => m.name)).toEqual(['Standard · Rule']);
    expect(byCategory(rule)).toEqual([]);
    // The category cut never descends into meters.
    expect(byCategory(root).map((m) => m.name)).toEqual(['network']);
  });

  it('empty focus: nothing listed', () => {
    const root = diffTrees(
      toGeneric({ name: 'Tenant', level: 'tenant', amount: 0 }),
      toGeneric({ name: 'Tenant', level: 'tenant', amount: 0 }),
    );
    expect(topMovers(root)).toEqual({ listed: [], more: { count: 0, delta: 0 } });
    expect(byCategory(root)).toEqual([]);
  });
});

describe('byCategory', () => {
  it('sums each category over the focus; the cut sums to the focus Δ', () => {
    const root = merged(
      [
        res('vm1', [
          ['compute', 10],
          ['reservation', 2],
        ]),
        res('vm2', [
          ['compute', 5],
          ['storage', 1.5],
        ]),
      ],
      [
        res('vm1', [
          ['compute', 20],
          ['reservation', 2],
        ]),
        res('vm2', [['compute', 7]]),
        res('st', [['storage', 0.25]]),
      ],
    );
    const cut = byCategory(root);
    expect(cut.map((c) => [c.name, c.diff.a, c.diff.b, c.diff.delta])).toEqual([
      ['compute', 15, 27, 12],
      ['storage', 1.5, 0.25, -1.25],
      ['reservation', 2, 2, 0],
    ]);
    expect(sumDelta(cut)).toBeCloseTo(root.diff?.delta ?? NaN, 6);
  });

  it('a category focus is its own cut', () => {
    const root = merged([res('vm', [['compute', 1]])], [res('vm', [['compute', 3]])]);
    const leaf = root.children[0]?.children[0]?.children[0]?.children[0]?.children[0];
    if (!leaf) throw new Error('no leaf');
    expect(byCategory(leaf).map((c) => [c.name, c.diff.delta])).toEqual([['compute', 2]]);
  });
});

describe('showOptimizationLink', () => {
  it('with a %: only outside the ±1% no-change band', () => {
    expect(showOptimizationLink(classifyDiff(100, 101))).toBe(false);
    expect(showOptimizationLink(classifyDiff(100, 99))).toBe(false);
    expect(showOptimizationLink(classifyDiff(100, 101.5))).toBe(true);
    expect(showOptimizationLink(classifyDiff(100, 98))).toBe(true);
  });

  it('% omitted (A ≤ €0.005 or negative): |Δ| > €0.005 or tagged', () => {
    expect(showOptimizationLink(classifyDiff(0.002, 0.006))).toBe(false); // Δ 0.004
    expect(showOptimizationLink(classifyDiff(0.002, 0.01))).toBe(true);
    expect(showOptimizationLink(classifyDiff(-5, -5.004))).toBe(false);
    expect(showOptimizationLink(classifyDiff(-5, 0))).toBe(true);
    expect(showOptimizationLink(classifyDiff(0, 0.003))).toBe(true); // new
    expect(showOptimizationLink(classifyDiff(0.004, 0))).toBe(true); // gone
    expect(showOptimizationLink(classifyDiff(0, 0))).toBe(false);
  });

  it('no reservation category: no link', () => {
    expect(showOptimizationLink(undefined)).toBe(false);
  });
});
