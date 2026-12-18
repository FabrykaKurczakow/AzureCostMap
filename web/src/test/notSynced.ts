import type { TreeNode } from '@/types/api';

/**
 * The not-synced variant of a tree fixture: a month stored before meter detail, so the
 * root says `meter_detail: "not_synced"` and no category has children.
 */
export function notSynced(root: TreeNode): TreeNode {
  const strip = (n: TreeNode): TreeNode => {
    const out = { ...n };
    if (n.level === 'category') delete out.children;
    else if (n.children) out.children = n.children.map(strip);
    return out;
  };
  return { ...strip(root), meter_detail: 'not_synced' };
}
