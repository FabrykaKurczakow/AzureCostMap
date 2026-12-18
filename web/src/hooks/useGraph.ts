import { skipToken, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import type { QueryObserverResult, UseQueryResult } from '@tanstack/react-query';
import { graphService } from '@/services/graphService';
import type { GraphResponse } from '@/types/api';

/** `id` '' is the tenant root (no `node` param). */
export const KEYS = {
  node: (month: string, id: string) => ['graph', month, id] as const,
};

export type LoadState = 'loading' | 'failed' | 'ok';

export interface Neighbourhoods {
  /** One entry per requested id, in order; undefined until loaded. */
  data: (GraphResponse | undefined)[];
  state: LoadState[];
  errors: (Error | null)[];
}

// Module scope: a stable `combine` keeps the combined value (and `data`) referentially stable
// between renders, so the merge downstream is memoised on it (TanStack: replaceEqualDeep).
function combine(results: QueryObserverResult<GraphResponse>[]): Neighbourhoods {
  return {
    data: results.map((r) => r.data),
    state: results.map((r) =>
      r.isFetching || r.isPending ? 'loading' : r.isError ? 'failed' : 'ok',
    ),
    errors: results.map((r) => r.error),
  };
}

/**
 * One `['graph', month, id]` query per id (the root '' first, then each expanded id). A synced
 * month is immutable between syncs, so the data never goes stale on its own.
 */
export function useGraphNeighbourhoods(
  month: string,
  ids: readonly string[],
): Neighbourhoods & { refetch: (id: string) => void } {
  const client = useQueryClient();
  const combined = useQueries({
    queries: ids.map((id) => ({
      queryKey: KEYS.node(month, id),
      queryFn: () => graphService.get(month, id),
      staleTime: Infinity,
    })),
    combine,
  });
  const refetch = (id: string): void => {
    void client.refetchQueries({ queryKey: KEYS.node(month, id), exact: true });
  };
  return { ...combined, refetch };
}

/**
 * One neighbourhood, sharing the cache entry of `useGraphNeighbourhoods`; no request while
 * `month` is null. The explorer reads the root's "month not synced" 404 through it.
 */
export function useGraphNode(month: string | null, id: string): UseQueryResult<GraphResponse> {
  return useQuery({
    queryKey: KEYS.node(month ?? '', id),
    queryFn: month === null ? skipToken : () => graphService.get(month, id),
    staleTime: Infinity,
  });
}
