import { useMemo } from 'react';
import { useTree } from '@/hooks/useTree';
import { costPathOf, meterDetailMissing, resolveFocus, toGeneric } from '@/lib/treeAdapter';
import { CategoryList } from '@/views/explore/CategoryList';

export interface GraphResourceCostProps {
  month: string;
  /** The resource's ARM id (the graph id without `resource:`; any case). */
  resourceId: string;
}

/**
 * A graph resource's cost categories and meters. `/api/graph` carries no category
 * breakdown, so this joins the month's `/api/tree` (the shared tree query) by resource id.
 */
export function GraphResourceCost({
  month,
  resourceId,
}: GraphResourceCostProps): React.JSX.Element {
  const tree = useTree(month);
  // Memoised: the live tree has thousands of nodes; the selection moves often.
  const root = useMemo(() => (tree.data ? toGeneric(tree.data) : null), [tree.data]);
  if (tree.error) return <p className="note">Categories failed to load: {tree.error.message}</p>;
  if (!root) return <p className="note">Loading categories…</p>;
  const path = costPathOf(root, resourceId);
  const resource = path.length > 0 ? resolveFocus(root, path).chain.at(-1) : undefined;
  if (!resource || resource.children.length === 0) {
    return <p className="note">No cost categories for this resource in {month}</p>;
  }
  return (
    <>
      <CategoryList categories={resource.children} currency={tree.data?.billing_currency ?? ''} />
      {meterDetailMissing(tree.data) && <p className="note">Meter detail not synced for {month}</p>}
    </>
  );
}
