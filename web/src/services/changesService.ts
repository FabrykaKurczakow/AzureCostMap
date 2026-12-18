import { getJSON } from '@/services/apiClient';
import type { ChangesEnvelope } from '@/types/api';

export const changesService = {
  get: (): Promise<ChangesEnvelope> => getJSON<ChangesEnvelope>('/api/changes'),
};
