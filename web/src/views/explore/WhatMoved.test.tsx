import { within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { exploreHash } from '@/lib/exploreHash';
import { renderApp, stubFetch } from '@/test/renderApp';
import TREND from '@/test/fixtures/trend.json';
import type { TreeNode, TreeRoot } from '@/types/api';

// trend.json syncs 2026-10, 2026-11 and 2026-12; the clock is 2026-12-06.
// Placeholder ids only.
const XSS = '<img src=x onerror=alert(1)>';
const id = (name: string): string =>
  `/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-x/providers/microsoft.compute/virtualmachines/${name}`;

function res(name: string, cats: [string, number][], key = id(name)): TreeNode {
  return {
    name,
    id: key,
    level: 'resource',
    amount: cats.reduce((s, [, v]) => s + v, 0),
    children: cats.map(([c, v]) => ({ name: c, level: 'category', amount: v })),
  };
}

function tenant(resources: TreeNode[]): TreeRoot {
  const amount = resources.reduce((s, r) => s + r.amount, 0);
  return {
    billing_currency: 'EUR',
    name: 'Tenant',
    level: 'tenant',
    amount,
    children: [{ name: 'prod', level: 'environment', amount, children: resources }],
  };
}

// B − A: vm-a +€20 (+28.6%), the XSS-named VM new +€25, st-x −€15 (−50%); root +€30 (+30%).
// Categories: compute +€45, storage −€15, reservation €0.
const OCT = tenant([
  res('vm-a', [
    ['compute', 60],
    ['reservation', 10],
  ]),
  res('st-x', [['storage', 30]]),
]);
const NOV = tenant([
  res('vm-a', [
    ['compute', 80],
    ['reservation', 10],
  ]),
  res(XSS, [['compute', 25]], id('vm-new')),
  res('st-x', [['storage', 15]]),
]);

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function panel(): HTMLElement {
  const el = document.getElementById('panel-explore');
  if (!el) throw new Error('no explore panel');
  return el;
}
const p = () => within(panel());

async function open(path: string[], oct: TreeNode = OCT, nov: TreeNode = NOV): Promise<void> {
  stubFetch((url) => {
    if (url.startsWith('/api/trend')) return TREND;
    const month = new URLSearchParams(url.split('?')[1]).get('month');
    return month === '2026-10' ? oct : nov;
  });
  renderApp(exploreHash({ view: 'icicle', month: '2026-11', compare: '2026-10', path }));
  await p().findByRole('group', { name: /^Icicle of/ });
}

/** Each body row of a named table as [name, ...cells]. */
function rows(name: string): string[][] {
  const table = p().getByRole('table', { name });
  return [...table.querySelectorAll('tbody tr')].map((tr) =>
    [...tr.querySelectorAll('th, td')].map((c) => c.textContent ?? ''),
  );
}

describe('What moved', () => {
  it('status line "<B> vs <A>: ±€X (±Y%)" from the two tree roots', async () => {
    await open([]);
    expect(p().getByRole('status')).toHaveTextContent('2026-11 vs 2026-10: +€30.00 (+30.0%)');
  });

  it('top movers: ranked by |Δ|, signed € and %, new tag; untrusted names as text', async () => {
    await open([]);
    expect(rows('Top movers')).toEqual([
      [`${XSS} new`, '+€25.00', ''],
      ['vm-a', '+€20.00', '+28.6%'],
      ['st-x', '−€15.00', '−50.0%'],
    ]);
    expect(panel().querySelector('img')).toBeNull();
    expect(p().queryByText(/more · Σ/)).toBeNull();
  });

  it('by cost category under the focus; no Optimization link while reservation is unchanged', async () => {
    await open([]);
    expect(rows('By cost category under the focus')).toEqual([
      ['compute', '+€45.00', '+75.0%'],
      ['storage', '−€15.00', '−50.0%'],
      ['reservation', '€0.00', '0.0%'],
    ]);
    expect(p().queryByRole('link', { name: /Optimization/ })).toBeNull();
  });

  it('the Optimization link shows when the reservation Δ is outside the ±1% band', async () => {
    const nov = tenant([
      res('vm-a', [
        ['compute', 80],
        ['reservation', 12],
      ]),
    ]);
    await open([], OCT, nov);
    const link = p().getByRole('link', { name: /Optimization/ });
    expect(link).toHaveAttribute('href', '#/optimization');
    expect(link).toHaveTextContent('Reservation category +€2.00 (+20.0%) — see Optimization');
  });

  it('table footer "Σ = ±€X = B − A" equals rootB − rootA', async () => {
    await open([]);
    const table = p().getByRole('table', { name: 'Nodes at this level' });
    expect(table.querySelector('tfoot')).toHaveTextContent(
      'Σ = +€30.00 = B − A (2026-11 − 2026-10)',
    );
  });

  it('a resource focus ranks its categories', async () => {
    await open(['prod', id('vm-a')]);
    expect(rows('Top movers')).toEqual([
      ['compute', '+€20.00', '+33.3%'],
      ['reservation', '€0.00', '0.0%'],
    ]);
  });

  it('a category focus lists itself', async () => {
    await open(['prod', id('vm-a'), 'compute']);
    expect(rows('Top movers')).toEqual([['compute', '+€20.00', '+33.3%']]);
  });

  it('lists 10, then "+N more · Σ ±€X"; listed + more = focus Δ', async () => {
    const a = tenant(Array.from({ length: 12 }, (_, i) => res(`vm${i}`, [['compute', 10]])));
    const b = tenant(Array.from({ length: 12 }, (_, i) => res(`vm${i}`, [['compute', 10 + i]])));
    await open([], a, b);
    expect(rows('Top movers')).toHaveLength(10);
    // vm11..vm2 listed (+€11..+€2), vm1 +€1 and vm0 €0 are the rest.
    expect(p().getByText('+2 more · Σ +€1.00')).toBeInTheDocument();
    expect(p().getByRole('status')).toHaveTextContent('+€66.00');
  });
});
