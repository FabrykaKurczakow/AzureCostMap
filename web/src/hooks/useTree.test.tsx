import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, treeQueryOptions, useTree } from '@/hooks/useTree';
import { createQueryClient } from '@/queryClient';
import TREE from '@/test/fixtures/tree.json';
import { stubFetch } from '@/test/renderApp';

describe('useTree', () => {
  it('fetches /api/tree for the month under the key ["tree", month]', async () => {
    const fetch = stubFetch(() => TREE);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useTree('2026-11'), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.data?.amount).toBe(135.5));
    expect(fetch).toHaveBeenCalledWith('/api/tree?month=2026-11');
    expect(KEYS.month('2026-11')).toEqual(['tree', '2026-11']);
    expect(client.getQueryData(KEYS.month('2026-11'))).toEqual(TREE);
  });

  it('requests nothing while the month is null', () => {
    const fetch = stubFetch(() => TREE);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useTree(null), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    expect(result.current.fetchStatus).toBe('idle');
    expect(fetch).not.toHaveBeenCalled();
  });

  it('treeQueryOptions: ensureQueryData fetches once into useTree’s cache entry, then answers from it', async () => {
    const fetch = stubFetch(() => TREE);
    const client = createQueryClient(0);
    expect((await client.ensureQueryData(treeQueryOptions('2026-11'))).amount).toBe(135.5);
    expect(await client.ensureQueryData(treeQueryOptions('2026-11'))).toEqual(TREE);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(client.getQueryData(KEYS.month('2026-11'))).toEqual(TREE);
  });
});
