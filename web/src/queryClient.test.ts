import { describe, expect, it } from 'vitest';
import { createQueryClient, shouldRetry } from '@/queryClient';
import { ApiError } from '@/services/apiClient';

describe('QueryClient defaults', () => {
  it('turns off the window-focus refetch and uses shouldRetry', () => {
    const q = createQueryClient().getDefaultOptions().queries;
    expect(q?.refetchOnWindowFocus).toBe(false);
    expect(q?.retry).toBe(shouldRetry);
  });

  it('never retries a 4xx or a malformed 200', () => {
    expect(shouldRetry(0, new ApiError(400, 'HTTP 400: x'))).toBe(false);
    expect(shouldRetry(0, new ApiError(404, 'HTTP 404: x'))).toBe(false);
    expect(shouldRetry(0, new ApiError(200, 'malformed response (expected JSON)'))).toBe(false);
  });

  it('retries a 5xx or a network error at most once', () => {
    expect(shouldRetry(0, new ApiError(502, 'HTTP 502: x'))).toBe(true);
    expect(shouldRetry(1, new ApiError(502, 'HTTP 502: x'))).toBe(false);
    expect(shouldRetry(0, new TypeError('Failed to fetch'))).toBe(true);
    expect(shouldRetry(1, new TypeError('Failed to fetch'))).toBe(false);
  });
});
