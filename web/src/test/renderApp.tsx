import { QueryClientProvider } from '@tanstack/react-query';
import { render } from '@testing-library/react';
import type { RenderResult } from '@testing-library/react';
import { vi } from 'vitest';
import { App } from '@/App';
import { KEYS as BUDGET_KEYS } from '@/hooks/useBudget';
import { createQueryClient } from '@/queryClient';
import type { Budget } from '@/types/api';

/** Responds to one fetch: a JSON value, or a raw body with a status. */
export type FakeResponse = unknown | { status: number; body: string; statusText?: string };

function isRaw(r: unknown): r is { status: number; body: string; statusText?: string } {
  return typeof r === 'object' && r !== null && 'status' in r && 'body' in r;
}

/** Stubs fetch: each call gets `respond(url)`, as JSON with 200 unless raw. */
export function stubFetch(respond: (url: string) => FakeResponse): ReturnType<typeof vi.fn> {
  const fn = vi.fn((url: string) => {
    const r = respond(url);
    const res = isRaw(r)
      ? new Response(r.body, { status: r.status, statusText: r.statusText ?? '' })
      : new Response(JSON.stringify(r), { status: 200 });
    return Promise.resolve(res);
  });
  vi.stubGlobal('fetch', fn);
  return fn;
}

/** A budget with too little history: Overview shows one line and no budget table. */
export const NO_BUDGET: Budget = {
  billing_currency: 'EUR',
  insufficient_history: true,
  months_used: 0,
  month: '',
  basis_month: '',
  environments: [],
  total: null,
  headroom_pct: 10,
  estimate: null,
  reservation_note: '',
  month_note: '',
  backtest: [],
};

/**
 * Renders the app at `hash` with the production QueryClient (no retry delay). The budget query
 * is seeded with `budget` (never fetched), so a fetch stub need not answer /api/budget;
 * BudgetTable.test.tsx covers its fetch and states.
 */
export function renderApp(hash: string, budget: Budget = NO_BUDGET): RenderResult {
  window.location.hash = hash;
  const client = createQueryClient(0);
  client.setQueryData(BUDGET_KEYS.all, budget);
  return render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>,
  );
}
