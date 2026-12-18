import { describe, expect, it } from 'vitest';
import { summaryLines, utilisationTable } from '@/lib/utilisation';
import UTILISATION from '@/test/fixtures/utilisation.json';
import type { CurrencyUtilisation } from '@/types/api';

describe('summaryLines', () => {
  it('absent summary: no lines', () => {
    expect(summaryLines(undefined)).toEqual([]);
  });

  it('another currency keeps its own symbol; a code Intl rejects prints "<amount> <code>"', () => {
    const c = (currency: string): CurrencyUtilisation => ({
      currency,
      orders: 1,
      purchase_amount: 10,
      used_amount: 7.5,
      waste_amount: 2.5,
      util_pct: 75,
    });
    expect(
      summaryLines({ billing_period: '2026-11', by_currency: [c('GBP'), c('bad!')] }).map(
        (l) => l.text,
      ),
    ).toEqual([
      'In 2026-11: 1 reservation · £10.00 bought · 75.0% used · £2.50 wasted',
      'In 2026-11: 1 reservation · 10.00 bad! bought · 75.0% used · 2.50 bad! wasted',
    ]);
  });

  it('one line per currency, each in its own currency, util floored to one decimal', () => {
    expect(summaryLines(UTILISATION.summary)).toEqual([
      {
        currency: 'EUR',
        text: 'In 2026-11: 2 reservations · €180.00 bought · 50.0% used · €89.90 wasted',
      },
    ]);
    const lines = summaryLines({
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
          orders: 1,
          purchase_amount: 10,
          used_amount: 9.996,
          waste_amount: 0.004,
          util_pct: 99.96,
        },
      ],
    });
    expect(lines.map((l) => l.text)).toEqual([
      'In 2026-11: 16 reservations · €3,938.78 bought · 85.2% used · €582.13 wasted',
      // Singular; USD formatted as USD, never summed into EUR; 99.96 floors to 99.9%.
      'In 2026-11: 1 reservation · US$10.00 bought · 99.9% used · US$0.00 wasted',
    ]);
  });
});

describe('utilisationTable', () => {
  it('empty input: no months, no groups', () => {
    expect(utilisationTable([])).toEqual({ months: [], groups: [] });
  });

  it('columns are the months present, ascending; rows grouped by sku; absent months are "—"', () => {
    expect(utilisationTable(UTILISATION.orders)).toEqual({
      months: ['2026-09', '2026-10', '2026-11'],
      groups: [
        {
          sku: 'Standard_D4s_v5',
          rows: [
            {
              orderId: '1a2b3c4d-0000-4000-8000-000000000001',
              shortId: '1a2b3c4d',
              // Floored: 75.08325 reads 75.0%, and any waste keeps a cell below 100.0%.
              cells: ['100.0%', '—', '75.0%'],
            },
            {
              orderId: '5e6f7a8b-0000-4000-8000-000000000002',
              shortId: '5e6f7a8b',
              cells: ['—', '—', '0.0%'],
            },
          ],
        },
        {
          sku: 'Standard_E8s_v5',
          rows: [
            {
              orderId: '9c0d1e2f-0000-4000-8000-000000000003',
              shortId: '9c0d1e2f',
              cells: ['—', '99.9%', '—'],
            },
          ],
        },
      ],
    });
  });

  it('groups by sku even when orders of one sku are not adjacent', () => {
    const o = (id: string, sku: string): (typeof UTILISATION.orders)[number] => ({
      order_id: id,
      short_id: id,
      sku,
      currency: 'EUR',
      months: [
        {
          billing_period: '2026-01',
          purchase_amount: 1,
          used_amount: 1,
          waste_amount: 0,
          util_pct: 62.31,
        },
      ],
    });
    const t = utilisationTable([o('a', 'X'), o('b', 'Y'), o('c', 'X')]);
    expect(t.groups.map((g) => [g.sku, g.rows.map((r) => r.shortId)])).toEqual([
      ['X', ['a', 'c']],
      ['Y', ['b']],
    ]);
    expect(t.groups[0]?.rows[0]?.cells).toEqual(['62.3%']);
  });
});
