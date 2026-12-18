import { QueryClient } from '@tanstack/react-query';
import { ApiError } from '@/services/apiClient';

/** Retry policy: never on a status < 500, at most once otherwise. */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError && error.status < 500) return false;
  return failureCount < 1;
}

/** The app's one QueryClient. `retryDelay` is overridable so tests need not wait. */
export function createQueryClient(retryDelay?: number): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        refetchOnWindowFocus: false,
        retry: shouldRetry,
        ...(retryDelay === undefined ? {} : { retryDelay }),
      },
    },
  });
}
