import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { KEYS, useGraphNeighbourhoods, useGraphNode } from '@/hooks/useGraph';
import { createQueryClient } from '@/queryClient';
import SUB from '@/test/fixtures/graph/graph-subscription.json';
import TENANT from '@/test/fixtures/graph/graph-tenant.json';
import { stubFetch } from '@/test/renderApp';

describe('useGraphNeighbourhoods', () => {
  it('one ["graph", month, id] query per id; the root omits node=; data stays stable', async () => {
    const fetch = stubFetch((url) => (url.includes('node=') ? SUB : TENANT));
    const client = createQueryClient(0);
    const ids = ['', SUB.focus.id];
    const { result, rerender } = renderHook(() => useGraphNeighbourhoods('2026-11', ids), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    expect(result.current.state).toEqual(['loading', 'loading']);
    await waitFor(() => expect(result.current.state).toEqual(['ok', 'ok']));
    expect(fetch.mock.calls.map((c) => String(c[0]))).toEqual([
      '/api/graph?month=2026-11',
      `/api/graph?month=2026-11&node=${encodeURIComponent(SUB.focus.id)}`,
    ]);
    expect(client.getQueryData(KEYS.node('2026-11', SUB.focus.id))).toEqual(SUB);
    const { data, state } = result.current;
    rerender();
    expect(result.current.data).toBe(data);
    // GraphView memoises its load-state map on `state`.
    expect(result.current.state).toBe(state);
  });

  it('a failed neighbourhood reads "failed" with its error, the others stay', async () => {
    stubFetch((url) =>
      url.includes('node=') ? { status: 404, body: '{"error":"node not found"}' } : TENANT,
    );
    const client = createQueryClient(0);
    const { result } = renderHook(() => useGraphNeighbourhoods('2026-11', ['', 'resource:x']), {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() => expect(result.current.state).toEqual(['ok', 'failed']));
    expect(result.current.errors[1]?.message).toBe('HTTP 404: node not found');
  });
});

describe('useGraphNode', () => {
  it('reads one neighbourhood under the shared key; nothing while the month is null', async () => {
    const fetch = stubFetch(() => ({ status: 404, body: '{"error":"month not synced: 2026-10"}' }));
    const client = createQueryClient(0);
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const idle = renderHook(() => useGraphNode(null, ''), { wrapper });
    expect(idle.result.current.fetchStatus).toBe('idle');
    expect(fetch).not.toHaveBeenCalled();
    const { result } = renderHook(() => useGraphNode('2026-10', ''), { wrapper });
    await waitFor(() => expect(result.current.error?.message).toMatch(/month not synced/));
    expect(fetch).toHaveBeenCalledWith('/api/graph?month=2026-10');
    expect(client.getQueryState(KEYS.node('2026-10', ''))?.status).toBe('error');
  });
});
