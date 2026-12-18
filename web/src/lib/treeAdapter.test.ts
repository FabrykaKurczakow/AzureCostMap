import { describe, expect, it } from 'vitest';
import {
  costPathOf,
  dropMeters,
  keyLabel,
  meterDetailMissing,
  nodeKey,
  resolveFocus,
  resourceOnPath,
  toGeneric,
} from '@/lib/treeAdapter';
import type { GenericNode } from '@/lib/treeAdapter';
import GTREE from '@/test/fixtures/graph/tree.json';
import TREE from '@/test/fixtures/tree.json';
import type { TreeNode } from '@/types/api';

const tree: TreeNode = TREE;
const VM =
  '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-web/providers/microsoft.compute/virtualmachines/vm-1';
const DISK_WEB =
  '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-web/providers/microsoft.compute/disks/disk-shared';
const DISK_DATA =
  '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-data/providers/microsoft.compute/disks/disk-shared';

describe('toGeneric', () => {
  const root = toGeneric(tree);

  it('keys resources by id and everything else by name', () => {
    expect(root.key).toBe('Tenant');
    const frontend = root.children[0]?.children[0]?.children[0];
    expect(frontend?.key).toBe('frontend');
    expect(frontend?.children.map((c) => c.key)).toEqual([VM, DISK_WEB, DISK_DATA]);
    expect(frontend?.children[0]?.children.map((c) => c.key)).toEqual([
      'compute',
      'reservation',
      'storage',
    ]);
  });

  it('keeps same-name resources distinct by id', () => {
    const frontend = root.children[0]?.children[0]?.children[0];
    const disks = frontend?.children.filter((c) => c.name === 'disk-shared') ?? [];
    expect(disks.map((d) => d.key)).toEqual([DISK_WEB, DISK_DATA]);
    expect(disks.map((d) => d.amount)).toEqual([10, 5]);
  });

  it('group is the depth-1 ancestor (environment); the root has none', () => {
    expect(root.group).toBeNull();
    expect(root.children.map((c) => c.group)).toEqual(['prod', 'unknown']);
    const vm = root.children[0]?.children[0]?.children[0]?.children[0];
    expect(vm?.group).toBe('prod');
    expect(vm?.children[0]?.group).toBe('prod');
  });

  it('carries the served fields as meta, and [] for a leaf', () => {
    const vm = root.children[0]?.children[0]?.children[0]?.children[0];
    expect(vm?.meta).toEqual({
      level: 'resource',
      type: 'microsoft.compute/virtualmachines',
      resourceGroup: 'rg-web',
      sku: 'Standard_D2s_v5',
      pct: 86.95652173913044,
    });
    // A meter is the leaf.
    expect(vm?.children[2]?.children[0]?.children).toEqual([]);
  });
});

// Meter keys survive the label's sub-category prefix changing between months.
describe('meter keys', () => {
  const root = toGeneric(tree);
  const vm = root.children[0]?.children[0]?.children[0]?.children[0];
  const compute = vm?.children[0];

  it('keys a meter on (kind, sub_category, meter); a reservation on its SKU label', () => {
    const keys = compute?.children.map((c) => c.key) ?? [];
    expect(new Set(keys).size).toBe(5);
    expect(keys[1]).toBe('meter\u001fStandard\u001fData Transfer Out');
    expect(keys[2]).toBe('meter\u001fPremium\u001fData Transfer Out');
    expect(vm?.children[1]?.children[0]?.key).toBe('Reservation · Standard_D2s_v5');
    expect(compute?.children[1]?.meta).toEqual({
      level: 'meter',
      pct: 20,
      kind: 'meter',
      subCategory: 'Standard',
    });
  });

  it('a prefixed and a bare label of the same meter get the same key', () => {
    const m = { level: 'meter', amount: 1, kind: 'meter', sub_category: 'S', meter: 'Rule' };
    expect(nodeKey({ ...m, name: 'S · Rule' })).toBe(nodeKey({ ...m, name: 'Rule' }));
    expect(nodeKey({ ...m, name: 'Rule', sub_category: 'T' })).not.toBe(
      nodeKey({ ...m, name: 'Rule' }),
    );
    // A no-meter row has no raw name; its sub-category tells two apart.
    const no = { name: '(no meter reported)', level: 'meter', amount: 1, kind: 'no_meter' };
    expect(nodeKey({ ...no, sub_category: 'A' })).not.toBe(nodeKey({ ...no, sub_category: 'B' }));
    // A meter key never equals a name key (the separator cannot appear in an Azure name).
    expect(nodeKey({ ...m, name: 'Rule' })).not.toBe('Rule');
  });

  it('keyLabel shows a meter key as its meter name', () => {
    expect(keyLabel('meter\u001fStandard\u001fData Transfer Out')).toBe('Data Transfer Out');
    expect(keyLabel('no_meter\u001fStandard\u001f')).toBe('(no meter reported)');
  });

  it('dropMeters makes every category a leaf and keeps everything else', () => {
    const d = dropMeters(root);
    const levels = new Set<string>();
    const walk = (n: GenericNode): void => {
      levels.add(n.meta.level ?? '');
      if (n.meta.level === 'category') expect(n.children).toEqual([]);
      n.children.forEach(walk);
    };
    walk(d);
    expect(levels.has('meter')).toBe(false);
    expect(d.amount).toBe(root.amount);
    // The input is not mutated.
    expect(compute?.children).toHaveLength(5);
  });

  it('meterDetailMissing is true only on an explicit "not_synced"', () => {
    expect(meterDetailMissing({ ...tree, meter_detail: 'not_synced' })).toBe(true);
    expect(meterDetailMissing(tree)).toBe(false);
    expect(meterDetailMissing({ name: 'T', amount: 0 })).toBe(false);
    expect(meterDetailMissing(undefined)).toBe(false);
  });
});

describe('resolveFocus', () => {
  const root = toGeneric(tree);

  it('resolves a full path, level by level', () => {
    const f = resolveFocus(root, ['prod', 'web', 'frontend', DISK_DATA, 'storage']);
    expect(f.missing).toBeNull();
    expect(f.chain.map((n) => n.key)).toEqual([
      'Tenant',
      'prod',
      'web',
      'frontend',
      DISK_DATA,
      'storage',
    ]);
    expect(f.chain.at(-1)?.amount).toBe(5);
  });

  it('walks repeated names down a chain (unknown → unknown)', () => {
    const f = resolveFocus(root, ['unknown', 'unknown', 'storage']);
    expect(f.missing).toBeNull();
    expect(f.chain.map((n) => n.meta.level)).toEqual([
      'tenant',
      'environment',
      'solution',
      'component',
    ]);
  });

  it('stops at the deepest existing ancestor and names the first missing key', () => {
    const f = resolveFocus(root, ['prod', 'web', 'gone', 'deeper']);
    expect(f.chain.map((n) => n.key)).toEqual(['Tenant', 'prod', 'web']);
    expect(f.missing).toBe('gone');
  });

  it('an empty path is the root', () => {
    expect(resolveFocus(root, [])).toEqual({ chain: [root], missing: null });
  });
});

describe('keyLabel', () => {
  it('shows an ARM id by its last segment and anything else verbatim', () => {
    expect(keyLabel(VM)).toBe('vm-1');
    expect(keyLabel('a/b')).toBe('a/b');
    expect(keyLabel('<img src=x onerror=alert(1)>')).toBe('<img src=x onerror=alert(1)>');
  });
});

// The resource tier is the only one the cost tree and the graph share.
describe('resourceOnPath / costPathOf', () => {
  const g = toGeneric(GTREE);
  const path: string[] = [];
  let res: ReturnType<typeof toGeneric> | undefined;
  for (let n = g; ;) {
    const c = n.children[0];
    if (!c) break;
    path.push(c.key);
    if (c.meta.level === 'resource') {
      res = c;
      break;
    }
    n = c;
  }

  it('finds the resource on a path; a category resolves to its parent resource', () => {
    expect(res).toBeDefined();
    const id = res?.key ?? '';
    expect(resourceOnPath(g, path)).toBe(id);
    const category = res?.children[0]?.key;
    expect(category).toBeDefined();
    expect(resourceOnPath(g, [...path, category ?? ''])).toBe(id);
    // Above the resource tier: none.
    expect(resourceOnPath(g, path.slice(0, -1))).toBeNull();
    expect(resourceOnPath(g, [])).toBeNull();
  });

  it('finds a resource’s cost path by id; an unknown id gives the root', () => {
    expect(costPathOf(g, res?.key ?? '')).toEqual(path);
    expect(costPathOf(g, '/subscriptions/none')).toEqual([]);
    // A category key is never a resource.
    expect(costPathOf(g, res?.children[0]?.key ?? '')).toEqual([]);
  });

  it('costPathOf ignores id case and returns the tree’s own keys', () => {
    const mixed: TreeNode = {
      name: 'Tenant',
      level: 'tenant',
      amount: 1,
      children: [
        {
          name: 'prod',
          level: 'environment',
          amount: 1,
          children: [{ name: 'VM-A', level: 'resource', amount: 1, id: '/subscriptions/S/VM-A' }],
        },
      ],
    };
    expect(costPathOf(toGeneric(mixed), '/subscriptions/s/vm-a')).toEqual([
      'prod',
      '/subscriptions/S/VM-A',
    ]);
  });
});
