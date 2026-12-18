import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { useDocumentTitle } from '@/hooks/useDocumentTitle';

beforeEach(() => {
  document.title = 'AzureCostMap';
});

describe('useDocumentTitle', () => {
  it('sets the title while active and restores it on leaving', () => {
    const { rerender } = renderHook(
      ({ active }) => useDocumentTitle('Overview · AzureCostMap', active),
      { initialProps: { active: true } },
    );
    expect(document.title).toBe('Overview · AzureCostMap');
    rerender({ active: false });
    expect(document.title).toBe('AzureCostMap');
  });

  it('does nothing while inactive', () => {
    renderHook(() => useDocumentTitle('Explore · List · 2026-11', false));
    expect(document.title).toBe('AzureCostMap');
  });

  it('follows a title change and restores the original on unmount', () => {
    const { rerender, unmount } = renderHook(({ t }) => useDocumentTitle(t, true), {
      initialProps: { t: 'Explore · List · 2026-10' },
    });
    rerender({ t: 'Explore · List · 2026-11' });
    expect(document.title).toBe('Explore · List · 2026-11');
    unmount();
    expect(document.title).toBe('AzureCostMap');
  });
});
