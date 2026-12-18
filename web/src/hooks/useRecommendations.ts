import { useQuery } from '@tanstack/react-query';
import type { UseQueryResult } from '@tanstack/react-query';
import { recommendationService } from '@/services/recommendationService';
import type { OptResult, OptRoute } from '@/lib/optimization';

export const KEYS = {
  view: ({ kind, stale }: OptRoute) => ['recommendations', kind, stale] as const,
};

/**
 * One Optimization view. Findings come from the latest sync run (not month-scoped) and
 * the tab has no Load button, so every kind/stale change refetches:
 * `staleTime: 0`. A tab switch does not refetch, because
 * the panel stays mounted and window-focus refetch is off. Reconnect refetch is
 * off too: with `staleTime: 0` a network flap would reload the view.
 */
export function useRecommendations(route: OptRoute): UseQueryResult<OptResult> {
  return useQuery({
    queryKey: KEYS.view(route),
    queryFn: () => recommendationService.get(route),
    staleTime: 0,
    refetchOnReconnect: false,
  });
}
