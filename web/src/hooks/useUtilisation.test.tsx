import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useUtilisation } from '@/hooks/useUtilisation';
import { createQueryClient } from '@/queryClient';
import UTILISATION from '@/test/fixtures/utilisation.json';
import { stubFetch } from '@/test/renderApp';

describe('useUtilisation', () => {
  it('fetches /api/reservations/utilisation under the key ["utilisation"]', async () => {
    const fetch = stubFetch(() => UTILISATION);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useUtilisation(), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.data?.orders).toHaveLength(3));
    expect(fetch).toHaveBeenCalledWith('/api/reservations/utilisation');
    expect(KEYS.all).toEqual(['utilisation']);
    expect(client.getQueryData(KEYS.all)).toEqual(UTILISATION);
  });
});
