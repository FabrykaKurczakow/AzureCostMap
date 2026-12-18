import { describe, expect, it } from 'vitest';
import { expandableKeys, pathRowKeys, rowKey } from '@/lib/treeKeys';
import type { TreeNode } from '@/types/api';

describe('rowKey', () => {
  it('uses the resource id, else the name path', () => {
    expect(rowKey({ name: 'vm', amount: 1, id: '/x/vm' }, 'root')).toBe('/x/vm');
    expect(rowKey({ name: 'root', amount: 1 })).toBe('root');
    expect(rowKey({ name: 'rg', amount: 1 }, 'root')).toBe('root\u001frg');
  });

  it('keeps two same-name resources distinct', () => {
    const a = rowKey({ name: 'disk', amount: 1, id: '/a/disk' }, 'p');
    const b = rowKey({ name: 'disk', amount: 1, id: '/b/disk' }, 'p');
    expect(a).not.toBe(b);
  });
});

describe('expandableKeys', () => {
  it('lists every node with children and no leaf', () => {
    const tree: TreeNode = {
      name: 't',
      amount: 2,
      children: [
        { name: 's', amount: 2, children: [{ name: 'r', amount: 2, id: '/r', children: [] }] },
        { name: 'leaf', amount: 0 },
      ],
    };
    expect([...expandableKeys(tree)]).toEqual(['t', 't\u001fs']);
  });

  it('is empty for a childless root', () => {
    expect(expandableKeys({ name: 't', amount: 0 }).size).toBe(0);
  });
});

describe('pathRowKeys (List view focus)', () => {
  const tree: TreeNode = {
    name: 't',
    amount: 2,
    children: [
      {
        name: 's',
        amount: 2,
        children: [
          { name: 'vm', amount: 1, id: '/x/vm', children: [{ name: 'compute', amount: 1 }] },
          { name: 'vm', amount: 1, id: '/y/vm' },
        ],
      },
    ],
  };

  it('maps nodeKeys (ARM id, else name) to row keys along the path', () => {
    expect(pathRowKeys(tree, ['s', '/x/vm', 'compute'])).toEqual([
      't\u001fs',
      '/x/vm',
      '/x/vm\u001fcompute',
    ]);
    expect(pathRowKeys(tree, ['s', '/y/vm'])).toEqual(['t\u001fs', '/y/vm']);
  });

  it('stops at the first unknown key; an empty path gives none', () => {
    expect(pathRowKeys(tree, ['s', 'gone', 'compute'])).toEqual(['t\u001fs']);
    expect(pathRowKeys(tree, [])).toEqual([]);
  });
});
