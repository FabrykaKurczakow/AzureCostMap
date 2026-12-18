import { getJSON } from '@/services/apiClient';
import type { CostTrend } from '@/types/api';

export const trendService = {
  get: (): Promise<CostTrend> => getJSON<CostTrend>('/api/trend'),
};
