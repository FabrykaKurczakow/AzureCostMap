import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useRecommendations } from '@/hooks/useRecommendations';
import { createQueryClient } from '@/queryClient';
import FINDINGS from '@/test/fixtures/findings.json';
import UNIFIED from '@/test/fixtures/unified.json';
import { stubFetch } from '@/test/renderApp';
import type { OptRoute } from '@/lib/optimization';

function renderRecs(route: OptRoute) {
  const client = createQueryClient(0);
  return renderHook(() => useRecommendations(route), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  }).result;
}

describe('useRecommendations', () => {
  it('fetches the unified view under ["recommendations", kind, stale]', async () => {
    const fetch = stubFetch(() => UNIFIED);
    const result = renderRecs({ kind: 'all', stale: false });
    await waitFor(() =>
      expect(result.current).toMatchObject({ data: { kind: 'all', body: UNIFIED } }),
    );
    expect(fetch).toHaveBeenCalledWith('/api/recommendations/unified');
    expect(KEYS.view({ kind: 'all', stale: true })).toEqual(['recommendations', 'all', true]);
  });

  it('fetches one kind, with include_stale when stale', async () => {
    const fetch = stubFetch(() => FINDINGS);
    const result = renderRecs({ kind: 'orphan', stale: true });
    await waitFor(() =>
      expect(result.current).toMatchObject({ data: { kind: 'orphan', body: FINDINGS } }),
    );
    expect(fetch).toHaveBeenCalledWith('/api/recommendations?kind=orphan&include_stale=true');
  });
});
