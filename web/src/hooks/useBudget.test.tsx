import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useBudget } from '@/hooks/useBudget';
import { createQueryClient } from '@/queryClient';
import BUDGET from '@/test/fixtures/budget.json';
import { stubFetch } from '@/test/renderApp';

describe('useBudget', () => {
  it('fetches /api/budget under the key ["budget"]', async () => {
    const fetch = stubFetch(() => BUDGET);
    const client = createQueryClient(0);
    const { result } = renderHook(() => useBudget(), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.data?.environments).toHaveLength(3));
    expect(fetch).toHaveBeenCalledWith('/api/budget');
    expect(KEYS.all).toEqual(['budget']);
    expect(client.getQueryData(KEYS.all)).toEqual(BUDGET);
  });
});
