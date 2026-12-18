import { queryOptions, skipToken, useQuery } from '@tanstack/react-query';
import type {
  QueryKeyWithDataTag,
  UnusedSkipTokenOptions,
  UseQueryResult,
} from '@tanstack/react-query';
import { treeService } from '@/services/treeService';
import type { TreeRoot } from '@/types/api';

export const KEYS = {
  month: (month: string | null) => ['tree', month] as const,
};

type TreeKey = ReturnType<typeof KEYS.month>;

/**
 * The cost-tree query for one month, shared by `useTree` and imperative reads (the graph-to-icicle
 * view switch's `ensureQueryData`). A synced month is immutable between syncs, so the data never
 * goes stale on its own; the "Load" button calls refetch().
 */
export function treeQueryOptions(
  month: string,
): UnusedSkipTokenOptions<TreeRoot, Error, TreeRoot, TreeKey> &
  QueryKeyWithDataTag<TreeKey, TreeRoot, Error> {
  return queryOptions({
    queryKey: KEYS.month(month),
    queryFn: () => treeService.get(month),
    staleTime: Infinity,
  });
}

/** The cost tree for one month; no request while `month` is null. */
export function useTree(month: string | null): UseQueryResult<TreeRoot> {
  return useQuery(
    month === null
      ? { queryKey: KEYS.month(null), queryFn: skipToken, staleTime: Infinity }
      : treeQueryOptions(month),
  );
}
