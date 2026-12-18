import { useQuery } from '@tanstack/react-query';
import type { UseQueryResult } from '@tanstack/react-query';
import { budgetService } from '@/services/budgetService';
import type { Budget } from '@/types/api';

export const KEYS = {
  all: ['budget'] as const,
};

/** Next month's suggested budget. Built from synced months, which only change on a sync. */
export function useBudget(): UseQueryResult<Budget> {
  return useQuery({
    queryKey: KEYS.all,
    queryFn: budgetService.get,
    staleTime: Infinity,
  });
}
