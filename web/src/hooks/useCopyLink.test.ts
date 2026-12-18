import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { COPY_FEEDBACK_MS, useCopyLink } from '@/hooks/useCopyLink';

function mockClipboard(write: () => Promise<void>): ReturnType<typeof vi.fn> {
  const writeText = vi.fn(write);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  return writeText;
}

afterEach(() => {
  Reflect.deleteProperty(navigator, 'clipboard');
  vi.useRealTimers();
});

describe('useCopyLink', () => {
  it('a copy announces "Link copied" and reads "Copied" for a moment, then reverts', async () => {
    const writeText = mockClipboard(() => Promise.resolve());
    const announce = vi.fn();
    const { result } = renderHook(() => useCopyLink(announce));
    vi.useFakeTimers();
    act(() => result.current.copy('https://x/#/explore'));
    await act(async () => {
      await Promise.resolve();
    });
    expect(writeText).toHaveBeenCalledWith('https://x/#/explore');
    expect(announce).toHaveBeenCalledWith('Link copied');
    expect(result.current.label).toBe('Copied');
    expect(result.current.error).toBeNull();
    act(() => vi.advanceTimersByTime(COPY_FEEDBACK_MS));
    expect(result.current.label).toBeNull();
  });

  it('a failure is announced, flips the label to "Copy failed" and keeps the error', async () => {
    mockClipboard(() => Promise.reject(new Error('denied')));
    const announce = vi.fn();
    const { result } = renderHook(() => useCopyLink(announce));
    act(() => result.current.copy('u'));
    await waitFor(() => expect(result.current.label).toBe('Copy failed'));
    expect(announce).toHaveBeenCalledWith('Copy failed: denied');
    expect(result.current.error).toBe('Copy failed: denied');
  });

  it('no clipboard API: a failure, not an exception', () => {
    const announce = vi.fn();
    const { result } = renderHook(() => useCopyLink(announce));
    act(() => result.current.copy('u'));
    expect(result.current.error).toBe('Copy failed: clipboard not available');
  });
});
