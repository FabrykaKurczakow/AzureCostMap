import { getJSON } from '@/services/apiClient';
import type { Budget } from '@/types/api';

export const budgetService = {
  get: (): Promise<Budget> => getJSON<Budget>('/api/budget'),
};
