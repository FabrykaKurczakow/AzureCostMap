import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useChanges } from '@/hooks/useChanges';
import { createQueryClient } from '@/queryClient';
import CHANGES from '@/test/fixtures/changes.json';
import { stubFetch } from '@/test/renderApp';

describe('useChanges', () => {
  it('fetches /api/changes under the key ["changes"]', async () => {
    const fetch = stubFetch(() => CHANGES);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useChanges(), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.data?.new).toHaveLength(2));
    expect(fetch).toHaveBeenCalledWith('/api/changes');
    expect(KEYS.all).toEqual(['changes']);
    expect(client.getQueryData(KEYS.all)).toEqual(CHANGES);
  });
});
