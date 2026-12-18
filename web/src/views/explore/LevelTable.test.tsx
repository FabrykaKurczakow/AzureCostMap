import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { classifyDiff } from '@/lib/icicleDiff';
import { LevelTable } from '@/views/explore/LevelTable';
import type { LevelTableProps } from '@/views/explore/LevelTable';

const ROW = {
  key: 'a',
  name: 'alpha',
  amount: 10,
  pct: 50,
  href: '#/explore/icicle/2026-11/alpha',
};
const base: LevelTableProps = {
  rows: [ROW],
  currency: 'EUR',
  open: true,
  onToggle: () => undefined,
};

describe('LevelTable', () => {
  it('an untracked row shows its label in the name cell', () => {
    render(
      <LevelTable
        {...base}
        rows={[ROW, { ...ROW, key: 'g', name: 'gone', note: 'Seen only in the bill' }]}
      />,
    );
    expect(screen.getByRole('rowheader', { name: 'gone Seen only in the bill' })).toBeVisible();
    expect(screen.getByRole('rowheader', { name: 'alpha' })).toBeVisible();
  });

  it('a compare row with no diff shows empty cells, never €0.00', () => {
    render(
      <LevelTable
        rows={[{ ...ROW, name: 'x' }]}
        currency="EUR"
        compare={{ a: '2026-10', b: '2026-11' }}
        open
        onToggle={() => undefined}
      />,
    );
    const row = screen.getByText('x').closest('tr');
    if (!row) throw new Error('no row');
    expect(
      within(row)
        .getAllByRole('cell')
        .map((c) => c.textContent),
    ).toEqual(['', '', '', '', '']);
  });

  it('lists the level rows only: no "Not drawn" section; Σ Δ of the rows is B − A', () => {
    const rows = [
      { ...ROW, diff: classifyDiff(10, 12) },
      { ...ROW, key: 'b', name: 'credit', amount: -3, diff: classifyDiff(-1, -3) },
    ];
    render(
      <LevelTable
        rows={rows}
        currency="EUR"
        compare={{ a: '2026-10', b: '2026-11' }}
        open
        onToggle={() => {}}
      />,
    );
    const table = screen.getByRole('table', { name: 'Nodes at this level' });
    expect(within(table).queryByText(/Not drawn/)).toBeNull();
    expect(within(table).getAllByRole('rowgroup')).toHaveLength(3); // thead, tbody, tfoot
    expect(within(table).getByText('Σ = €0.00 = B − A (2026-11 − 2026-10)')).toBeInTheDocument();
  });

  it('headers name the billing currency; cells use it', () => {
    render(<LevelTable {...base} currency="PLN" />);
    expect(screen.getByRole('columnheader', { name: 'PLN' })).toBeInTheDocument();
    // getByText normalises the cell's no-break space to a plain one.
    expect(screen.getByText('PLN 10.00')).toBeInTheDocument();
  });
});

// The memo compares props by value (`sameProps`). Every prop must be in that comparator, or a
// change to it leaves the table stale. This record fails typecheck when a prop is added, and each
// entry below re-renders with only that prop changed and checks the output follows.
const COVERED: Record<keyof LevelTableProps, true> = {
  rows: true,
  currency: true,
  open: true,
  onToggle: true,
  compare: true,
};

describe('LevelTable memo comparator', () => {
  it('covers every prop', () => {
    expect(Object.keys(COVERED).sort()).toEqual(
      ['compare', 'currency', 'onToggle', 'open', 'rows'].sort(),
    );
  });

  it('rows: a changed value re-renders', () => {
    const { rerender } = render(<LevelTable {...base} />);
    rerender(<LevelTable {...base} rows={[{ ...ROW, amount: 20 }]} />);
    expect(screen.getByText('€20.00')).toBeInTheDocument();
  });

  it('currency: a changed currency re-renders', () => {
    const { rerender } = render(<LevelTable {...base} />);
    rerender(<LevelTable {...base} currency="USD" />);
    expect(screen.getByText('US$10.00')).toBeInTheDocument();
  });

  it('open: the details element follows', () => {
    const { container, rerender } = render(<LevelTable {...base} />);
    rerender(<LevelTable {...base} open={false} />);
    expect(container.querySelector('details')).not.toHaveAttribute('open');
  });

  it('onToggle: the latest handler is called', () => {
    const first = vi.fn();
    const second = vi.fn();
    const { container, rerender } = render(<LevelTable {...base} onToggle={first} />);
    rerender(<LevelTable {...base} onToggle={second} />);
    const details = container.querySelector('details');
    if (!details) throw new Error('no details');
    fireEvent(details, new Event('toggle'));
    expect(second).toHaveBeenCalled();
    expect(first).not.toHaveBeenCalled();
  });

  it('compare: months and a new diff object (same rows otherwise) re-render', () => {
    const row = { ...ROW, diff: classifyDiff(10, 12) };
    const { rerender } = render(
      <LevelTable {...base} rows={[row]} compare={{ a: '2026-10', b: '2026-11' }} />,
    );
    expect(screen.getByRole('columnheader', { name: '2026-10 EUR' })).toBeInTheDocument();
    rerender(
      <LevelTable
        {...base}
        rows={[{ ...row, diff: classifyDiff(10, 15) }]}
        compare={{ a: '2026-09', b: '2026-11' }}
      />,
    );
    expect(screen.getByRole('columnheader', { name: '2026-09 EUR' })).toBeInTheDocument();
    expect(screen.getByText('+€5.00')).toBeInTheDocument();
  });
});
