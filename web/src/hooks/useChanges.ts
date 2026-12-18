import { useQuery } from '@tanstack/react-query';
import type { UseQueryResult } from '@tanstack/react-query';
import { changesService } from '@/services/changesService';
import type { ChangesEnvelope } from '@/types/api';

export const KEYS = {
  all: ['changes'] as const,
};

/**
 * The newest sync's change summary. Refetched whenever the unified view mounts,
 * like its findings (`useRecommendations`: `staleTime: 0`, no reconnect refetch), so the line's
 * "→ €B" never sits above a newer headline after a sync.
 */
export function useChanges(): UseQueryResult<ChangesEnvelope> {
  return useQuery({
    queryKey: KEYS.all,
    queryFn: changesService.get,
    staleTime: 0,
    refetchOnReconnect: false,
  });
}
