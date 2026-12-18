import { QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createQueryClient } from '@/queryClient';
import UTILISATION from '@/test/fixtures/utilisation.json';
import { stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import { ReservationSummary } from '@/views/optimization/ReservationSummary';
import { UtilisationTable } from '@/views/optimization/UtilisationTable';

const LINE = /^In \d{4}-\d{2}: /;

/** Rendered beside the table, as on the view: the table's text tells when the query settled. */
function renderSummary(body: FakeResponse): void {
  stubFetch(() => body);
  render(
    <QueryClientProvider client={createQueryClient(0)}>
      <ReservationSummary />
      <UtilisationTable />
    </QueryClientProvider>,
  );
}

describe('ReservationSummary', () => {
  it('one line per currency, never summed across currencies', async () => {
    renderSummary({
      orders: [],
      summary: {
        billing_period: '2026-11',
        by_currency: [
          {
            currency: 'EUR',
            orders: 16,
            purchase_amount: 3938.78,
            used_amount: 3356.65,
            waste_amount: 582.13,
            util_pct: 85.2203,
          },
          {
            currency: 'USD',
            orders: 2,
            purchase_amount: 50,
            used_amount: 40,
            waste_amount: 10,
            util_pct: 80,
          },
        ],
      },
    });
    expect(
      await screen.findByText(
        'In 2026-11: 16 reservations · €3,938.78 bought · 85.2% used · €582.13 wasted',
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'In 2026-11: 2 reservations · US$50.00 bought · 80.0% used · US$10.00 wasted',
      ),
    ).toBeInTheDocument();
    expect(screen.getAllByText(LINE)).toHaveLength(2);
  });

  it('no summary in the response: no line, while the orders still render', async () => {
    renderSummary({ orders: UTILISATION.orders });
    await screen.findByRole('table', { hidden: true });
    expect(screen.queryByText(LINE)).toBeNull();
  });

  it('loading and error draw no line (the utilisation table owns those messages)', async () => {
    renderSummary({ status: 500, body: '{"error":"boom"}' });
    expect(screen.getByText('Utilisation by month: Loading…')).toBeInTheDocument();
    expect(screen.queryByText(LINE)).toBeNull();
    await screen.findByText(/^Utilisation by month: Failed to load: HTTP 500: boom$/);
    expect(screen.queryByText(LINE)).toBeNull();
  });
});
