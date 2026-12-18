import { QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createQueryClient } from '@/queryClient';
import BUDGET from '@/test/fixtures/budget.json';
import { stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import type { Budget } from '@/types/api';
import { BudgetTable } from '@/views/overview/BudgetTable';

const IMG = '<img src=x onerror=alert(1)>';
const CAPTION =
  'Suggested budget for 2026-12 (EUR): forecast from 5 complete months through 2026-11, plus 10.0% headroom';

function show(body: FakeResponse = BUDGET): void {
  stubFetch(() => body);
  render(
    <QueryClientProvider client={createQueryClient(0)}>
      <BudgetTable />
    </QueryClientProvider>,
  );
}
function cells(env: string): string[] {
  const row = screen.getByRole('rowheader', { name: env }).closest('tr');
  if (!row) throw new Error(`no ${env} row`);
  return within(row)
    .getAllByRole('cell')
    .map((c) => c.textContent);
}

describe('BudgetTable', () => {
  it('loading, outside any live region', () => {
    show();
    expect(screen.getByText('Loading budget…')).toBeInTheDocument();
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('error: HTTP status and server message, no table', async () => {
    show({ status: 500, body: '{"error":"computing budget"}' });
    expect(
      await screen.findByText('Budget failed to load: HTTP 500: computing budget'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('table')).toBeNull();
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('caption names month, basis month and headroom; column headers', async () => {
    show();
    const table = await screen.findByRole('table', { name: CAPTION });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((h) => h.textContent),
    ).toEqual(['Environment', 'Forecast', 'Suggested', 'This month (est.)', 'Status']);
  });

  it('rows: forecast ± band, suggested, estimate, on track / over by / no estimate', async () => {
    show();
    await screen.findByRole('table');
    expect(cells('prod')).toEqual([
      '€9,000.00 ± €400.00',
      '€9,900.00',
      '€9,300.00',
      'on track for €9,300.00 of €9,900.00',
    ]);
    expect(cells(IMG)).toEqual(['€1,000.00 ± €50.00', '€1,100.00', '€1,300.00', 'over by €200.00']);
    // dev is missing from estimate.by_environment: no estimate, not €0.
    expect(cells('dev')).toEqual(['€500.00 ± €25.50', '€550.00', '—', '—']);
  });

  it('total row in the footer from total and estimate.total_amount', async () => {
    show();
    const table = await screen.findByRole('table');
    const foot = table.querySelector('tfoot');
    if (!foot) throw new Error('no tfoot');
    expect(within(foot).getByRole('rowheader', { name: 'Total' })).toBeInTheDocument();
    expect(cells('Total')).toEqual([
      '€10,500.00 ± €420.00',
      '€11,550.00',
      '€10,600.00',
      'on track for €10,600.00 of €11,550.00',
    ]);
  });

  it('estimate null: This month and Status are "—" on every row', async () => {
    show({ ...BUDGET, estimate: null } satisfies Budget);
    await screen.findByRole('table');
    for (const env of ['prod', IMG, 'dev', 'Total'])
      expect(cells(env).slice(2)).toEqual(['—', '—']);
  });

  it('an environment named like an Object.prototype key, missing from the estimate, shows "—"', async () => {
    const [prod] = BUDGET.environments;
    if (!prod) throw new Error('fixture shape');
    const environments = ['constructor', 'toString'].map((environment) => ({
      ...prod,
      environment,
    }));
    show({ ...BUDGET, environments } satisfies Budget);
    await screen.findByRole('table');
    for (const env of ['constructor', 'toString']) expect(cells(env).slice(2)).toEqual(['—', '—']);
  });

  it('insufficient history: one line instead of the table', async () => {
    const body: Budget = {
      ...BUDGET,
      insufficient_history: true,
      months_used: 2,
      month: '',
      basis_month: '',
      environments: [],
      total: null,
      estimate: null,
      reservation_note: '',
      backtest: [],
    };
    show(body);
    expect(
      await screen.findByText('Budget suggestion needs more complete months of history (have 2).'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('reservation and month notes render as plain notes when non-empty', async () => {
    const monthNote = 'This budget is for 2026-12, before the current month 2027-01.';
    show({ ...BUDGET, month_note: monthNote } satisfies Budget);
    await screen.findByRole('table');
    expect(screen.getByText(BUDGET.reservation_note)).toHaveClass('note');
    expect(screen.getByText(monthNote)).toHaveClass('note');
  });

  it('empty notes render nothing', async () => {
    show({ ...BUDGET, reservation_note: '' } satisfies Budget);
    await screen.findByRole('table');
    expect(document.querySelectorAll('p.note')).toHaveLength(0);
  });

  it('untrusted environment names render as literal text', async () => {
    show();
    await screen.findByRole('table');
    expect(screen.getByRole('rowheader', { name: IMG })).toHaveTextContent(IMG);
    expect(document.querySelector('img')).toBeNull();
  });
});
