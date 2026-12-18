import { getJSON } from '@/services/apiClient';
import { endpointFor } from '@/lib/optimization';
import type { OptResult, OptRoute } from '@/lib/optimization';
import type { RecommendationsEnvelope, UnifiedEnvelope } from '@/types/api';

export const recommendationService = {
  get: async ({ kind, stale }: OptRoute): Promise<OptResult> => {
    const { path, params } = endpointFor(kind, stale);
    if (kind === 'all') return { kind, body: await getJSON<UnifiedEnvelope>(path, params) };
    return { kind, body: await getJSON<RecommendationsEnvelope>(path, params) };
  },
};
