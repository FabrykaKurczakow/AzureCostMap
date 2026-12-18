import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useTrend } from '@/hooks/useTrend';
import { createQueryClient } from '@/queryClient';
import TREND from '@/test/fixtures/trend.json';
import { stubFetch } from '@/test/renderApp';

describe('useTrend', () => {
  it('fetches /api/trend under the key ["trend"]', async () => {
    const fetch = stubFetch(() => TREND);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useTrend(), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.data?.series).toHaveLength(3));
    expect(fetch).toHaveBeenCalledWith('/api/trend');
    expect(KEYS.all).toEqual(['trend']);
    expect(client.getQueryData(KEYS.all)).toEqual(TREND);
  });
});
