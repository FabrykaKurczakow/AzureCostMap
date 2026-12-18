import { getJSON } from '@/services/apiClient';
import type { GraphResponse } from '@/types/api';

export const graphService = {
  /** One neighbourhood; `node` '' means the tenant (the `node` param is omitted). */
  get: (month: string, node: string): Promise<GraphResponse> =>
    getJSON<GraphResponse>('/api/graph', node === '' ? { month } : { month, node }),
};
