import { nodeKey } from '@/lib/treeAdapter';
import type { TreeNode } from '@/types/api';

// Unit separator: cannot appear in an Azure name, so name paths never collide.
const SEP = '\u001f';

/**
 * Stable row key: a resource's ARM `id`, otherwise the parent's key plus the name.
 * Two same-name resources stay two rows.
 */
export function rowKey(node: TreeNode, parentKey?: string): string {
  if (node.id) return node.id;
  return parentKey === undefined ? node.name : parentKey + SEP + node.name;
}

/** Keys of every node that has children, for "Expand all". */
export function expandableKeys(root: TreeNode): Set<string> {
  const keys = new Set<string>();
  const walk = (node: TreeNode, parentKey?: string): void => {
    const children = node.children ?? [];
    if (children.length === 0) return;
    const key = rowKey(node, parentKey);
    keys.add(key);
    for (const child of children) walk(child, key);
  };
  walk(root);
  return keys;
}

/**
 * Row keys of the nodes along an explorer focus path (`nodeKey`s below the root), root excluded.
 * Stops at the first key with no matching child.
 */
export function pathRowKeys(root: TreeNode, path: readonly string[]): string[] {
  const keys: string[] = [];
  let node = root;
  let key = rowKey(root);
  for (const k of path) {
    const child = (node.children ?? []).find((c) => nodeKey(c) === k);
    if (!child) break;
    key = rowKey(child, key);
    keys.push(key);
    node = child;
  }
  return keys;
}
