import { useQuery } from '@tanstack/react-query';
import type { UseQueryResult } from '@tanstack/react-query';
import { reservationService } from '@/services/reservationService';
import type { UtilisationEnvelope } from '@/types/api';

export const KEYS = {
  all: ['utilisation'] as const,
};

/**
 * Every stored reservation order's utilisation by month. Rows only change on a
 * sync, like the trend, so `staleTime: Infinity`.
 */
export function useUtilisation(): UseQueryResult<UtilisationEnvelope> {
  return useQuery({
    queryKey: KEYS.all,
    queryFn: reservationService.utilisation,
    staleTime: Infinity,
  });
}
