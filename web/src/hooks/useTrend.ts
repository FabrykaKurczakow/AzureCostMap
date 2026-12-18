import { useQuery } from '@tanstack/react-query';
import type { UseQueryResult } from '@tanstack/react-query';
import { trendService } from '@/services/trendService';
import type { CostTrend } from '@/types/api';

export const KEYS = {
  all: ['trend'] as const,
};

/**
 * Every synced month, loaded once: synced months only change on a sync, so
 * `staleTime: Infinity`.
 */
export function useTrend(): UseQueryResult<CostTrend> {
  return useQuery({
    queryKey: KEYS.all,
    queryFn: trendService.get,
    staleTime: Infinity,
  });
}
