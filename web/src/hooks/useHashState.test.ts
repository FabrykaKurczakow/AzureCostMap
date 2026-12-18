import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import { goToHash, useHashState } from '@/hooks/useHashState';
import { exploreHash, parseExplore } from '@/lib/exploreHash';

afterEach(() => {
  window.location.hash = '';
});

describe('useHashState', () => {
  it('parses the current hash and follows hashchange', async () => {
    window.location.hash = '#/overview';
    const { result } = renderHook(() => useHashState());
    expect(result.current[0]).toEqual({ tab: 'overview', segments: [] });

    act(() => {
      result.current[1]({ tab: 'optimization', segments: ['orphan'] });
    });
    expect(window.location.hash).toBe('#/optimization/orphan');
    await waitFor(() =>
      expect(result.current[0]).toEqual({ tab: 'optimization', segments: ['orphan'] }),
    );
  });

  it('an explorer codec hash survives location.hash raw (ARM id and an escaped month segment)', async () => {
    const hash = exploreHash({
      view: 'icicle',
      month: '2026-11',
      path: ['2026-09', '/subscriptions/00000000-0000-0000-0000-000000000001/x/vm 1'],
    });
    const { result } = renderHook(() => useHashState());
    act(() => goToHash(hash));
    await waitFor(() => expect(result.current[0].tab).toBe('explore'));
    expect(window.location.hash).toBe(hash);
    expect(parseExplore(result.current[0].segments).state.path).toEqual([
      '2026-09',
      '/subscriptions/00000000-0000-0000-0000-000000000001/x/vm 1',
    ]);
  });

  it('falls back to overview on a malformed hash', () => {
    window.location.hash = '#/bogus/%%';
    const { result } = renderHook(() => useHashState());
    expect(result.current[0]).toEqual({ tab: 'overview', segments: [] });
  });
});
