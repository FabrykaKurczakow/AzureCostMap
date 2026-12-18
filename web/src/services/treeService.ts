import { getJSON } from '@/services/apiClient';
import type { TreeRoot } from '@/types/api';

export const treeService = {
  get: (month: string): Promise<TreeRoot> => getJSON<TreeRoot>('/api/tree', { month }),
};
