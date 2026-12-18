import { QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createQueryClient } from '@/queryClient';
import UTILISATION from '@/test/fixtures/utilisation.json';
import { stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import { UtilisationTable } from '@/views/optimization/UtilisationTable';

const IMG = '<img src=x onerror=alert(1)>';

function renderTable(body: FakeResponse): ReturnType<typeof render> {
  stubFetch(() => body);
  return render(
    <QueryClientProvider client={createQueryClient(0)}>
      <UtilisationTable />
    </QueryClientProvider>,
  );
}

/** Each body row's cell texts, SKU header rows included (`hidden`: the disclosure is closed). */
function rowTexts(table: HTMLElement): string[][] {
  return within(table)
    .getAllByRole('row', { hidden: true })
    .slice(1)
    .map((r) =>
      [
        ...within(r).getAllByRole('rowheader', { hidden: true }),
        ...within(r).queryAllByRole('cell', { hidden: true }),
      ].map((c) => c.textContent),
    );
}

describe('UtilisationTable', () => {
  it('is a collapsed "Utilisation by month" disclosure', async () => {
    renderTable(UTILISATION);
    const summary = await screen.findByText('Utilisation by month');
    expect(summary.closest('details')).not.toHaveAttribute('open');
    expect(screen.getByRole('table', { hidden: true })).toBeInTheDocument();
  });

  it('groups orders by SKU, one column per month, percent text and "—" when not held', async () => {
    renderTable(UTILISATION);
    const table = await screen.findByRole('table', { hidden: true });
    expect(within(table).getByText('Reservation utilisation by month')).toBeInTheDocument();
    expect(
      within(table)
        .getAllByRole('columnheader', { hidden: true })
        .map((h) => h.textContent),
    ).toEqual(['Order', '2026-09', '2026-10', '2026-11']);
    expect(rowTexts(table)).toEqual([
      ['Standard_D4s_v5'],
      ['1a2b3c4d', '100.0%', '—', '75.0%'],
      ['5e6f7a8b', '—', '—', '0.0%'],
      ['Standard_E8s_v5'],
      ['9c0d1e2f', '—', '99.9%', '—'],
    ]);
  });

  it('empty orders: one line, no table', async () => {
    renderTable({ orders: [] });
    expect(await screen.findByText('No reservation utilisation recorded yet.')).toBeInTheDocument();
    expect(screen.queryByRole('table', { hidden: true })).toBeNull();
  });

  it('loading, then the HTTP error text, visible outside any closed disclosure; never a live region', async () => {
    renderTable({ status: 500, body: '{"error":"reading reservation utilisation"}' });
    const loading = screen.getByText('Utilisation by month: Loading…');
    expect(loading.closest('details')).toBeNull();
    const failed = await screen.findByText(
      /^Utilisation by month: Failed to load: HTTP 500: reading reservation utilisation$/,
    );
    expect(failed.closest('details')).toBeNull();
    expect(screen.queryByRole('status')).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('an untrusted SKU renders as literal text', async () => {
    const order = { ...UTILISATION.orders[0], sku: IMG };
    const { container } = renderTable({ orders: [order] });
    const table = await screen.findByRole('table', { hidden: true });
    expect(within(table).getByText(IMG)).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
  });
});
