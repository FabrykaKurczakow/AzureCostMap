import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { exploreHash } from '@/lib/exploreHash';
import { nodeKey } from '@/lib/treeAdapter';
import { notSynced } from '@/test/notSynced';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import TREND from '@/test/fixtures/trend.json';
import type { TreeNode, TreeRoot } from '@/types/api';

// trend.json syncs 2026-10, 2026-11 and 2026-12 (MTD, estimate); the clock is
// 2026-12-06, so the default B is 2026-11 and its default A 2026-10. Placeholder ids only.
const XSS = '<img src=x onerror=alert(1)>';
const id = (name: string): string =>
  `/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-x/providers/microsoft.compute/virtualmachines/${name}`;

const OCT: TreeRoot = {
  billing_currency: 'EUR',
  name: 'Tenant',
  level: 'tenant',
  amount: 100,
  children: [
    {
      name: 'prod',
      level: 'environment',
      amount: 80,
      children: [{ name: 'vm-a', level: 'resource', amount: 80, id: id('vm-a') }],
    },
    {
      name: 'dev',
      level: 'environment',
      amount: 20,
      children: [{ name: 'st-x', level: 'resource', amount: 20, id: id('st-x') }],
    },
  ],
};
// B − A: Tenant +20 (+20%), prod +40 (+50%), vm-a +8 (+10%), the XSS-named VM new, dev gone.
const NOV: TreeRoot = {
  billing_currency: 'EUR',
  name: 'Tenant',
  level: 'tenant',
  amount: 120,
  children: [
    {
      name: 'prod',
      level: 'environment',
      amount: 120,
      children: [
        { name: 'vm-a', level: 'resource', amount: 88, id: id('vm-a') },
        { name: XSS, level: 'resource', amount: 32, id: id('vm-new') },
      ],
    },
  ],
};

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function byMonth(trees: Record<string, FakeResponse>): (url: string) => FakeResponse {
  return (url) => {
    if (url.startsWith('/api/trend')) return TREND;
    const month = new URLSearchParams(url.split('?')[1]).get('month') ?? '';
    const t = trees[month];
    if (t === undefined) throw new Error(`unexpected tree request ${url}`);
    return t;
  };
}

function panel(): HTMLElement {
  const el = document.getElementById('panel-explore');
  if (!el) throw new Error('no explore panel');
  return el;
}
const p = () => within(panel());
const block = (name: RegExp | string) => p().getByRole('button', { name });
const compareBox = () => p().getByRole('checkbox', { name: 'Compare with' });
const compareSelect = () => p().getByRole('combobox', { name: 'Month to compare with' });

async function open(hash: string, trees: Record<string, FakeResponse> = {}): Promise<void> {
  stubFetch(byMonth({ '2026-10': OCT, '2026-11': NOV, ...trees }));
  renderApp(hash);
  await p().findByRole('group', { name: /^Icicle of/ });
}

describe('Icicle compare mode', () => {
  it('Compare on: hash B/A with the previous complete month; diff drawn with legend', async () => {
    await open('#/explore');
    expect(compareBox()).not.toBeChecked();
    expect(compareSelect()).toHaveValue('2026-10');
    await userEvent.click(compareBox());
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11/2026-10'));
    await waitFor(() =>
      expect(block(/^Tenant, /)).toHaveAccessibleName('Tenant, €120.00, +€20.00 (+20.0%)'),
    );
    expect(compareBox()).toBeChecked();
    expect(document.title).toBe('Explore · Icicle · 2026-11 vs 2026-10');
    expect(p().getByText(/Width = larger of the two months/)).toBeInTheDocument();
    for (const t of ['grew 1–10%', 'grew 10–50%', 'grew > 50%', 'shrank > 50%', 'new', 'gone'])
      expect(
        within(panel().querySelector('.diff-legend') as HTMLElement).getByText(t),
      ).toBeInTheDocument();
    await userEvent.click(compareBox());
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));
  });

  it('aria-label "name, €B, ±€Δ (±Y%)[, new|gone]"; colour step; signed delta as text', async () => {
    await open('#/explore/icicle/2026-11/2026-10');
    expect(block(/^prod, /)).toHaveAccessibleName('prod, €120.00, +€40.00 (+50.0%)');
    expect(block(/^vm-a, /)).toHaveAccessibleName('vm-a, €88.00, +€8.00 (+10.0%)');
    expect(block(/new$/)).toHaveAccessibleName(`${XSS}, €32.00, +€32.00, new`);
    expect(block(/^dev, /)).toHaveAccessibleName('dev, €0.00, −€20.00, gone');
    expect(block(/^prod, /)).toHaveClass('diff-up2');
    expect(block(/^vm-a, /)).toHaveClass('diff-up1');
    // Each band's glow is one shared gradient, referenced by the block.
    const glow =
      block(/^prod, /)
        .querySelector('rect.glow')
        ?.getAttribute('fill') ?? '';
    const glowId = /^url\(#(.+)\)$/.exec(glow)?.[1] ?? '';
    expect(glowId.endsWith('diff-up2')).toBe(true);
    const gradient = [...panel().querySelectorAll('linearGradient')].find((g) => g.id === glowId);
    expect(gradient).toHaveClass('diff-up2');
    expect(panel().querySelectorAll('linearGradient')).toHaveLength(9);
    // Gone: its own band plus the hatch, and "gone" as text.
    const dev = block(/^dev, /);
    expect(dev).toHaveClass('diff-gone');
    expect(dev.querySelector('rect.hatch')).toHaveAttribute('fill', 'url(#icicle-hatch)');
    expect(panel().querySelector('pattern#icicle-hatch')).not.toBeNull();
    expect(p().getByText('prod · +€40.00')).toBeInTheDocument();
    // The untrusted name stays literal text: no element is created from it.
    expect(panel().querySelector('img')).toBeNull();
  });

  it('table columns Name · <A> € · <B> € · Δ € · Δ % · tag, numeric columns fixed', async () => {
    await open('#/explore/icicle/2026-11/2026-10');
    const table = p().getByRole('table', { name: 'Nodes at this level' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((h) => h.textContent),
    ).toEqual(['Name', '2026-10 EUR', '2026-11 EUR', 'Δ EUR', 'Δ %', 'tag']);
    expect(table).toHaveClass('level-grid', 'compare');
    expect(table.querySelectorAll('col.col-amount')).toHaveLength(3);
    const cells = (name: string): (string | null)[] => {
      const row = within(table).getByRole('rowheader', { name }).closest('tr');
      return [...(row?.querySelectorAll('td') ?? [])].map((td) => td.textContent);
    };
    expect(cells('prod')).toEqual(['€80.00', '€120.00', '+€40.00', '+50.0%', '']);
    expect(cells('dev')).toEqual(['€20.00', '€0.00', '−€20.00', '', 'gone']);
  });

  it('negative note: an item negative in A and €0 in B reads its Δ, not "−€0.00"', async () => {
    await open('#/explore/icicle/2026-11/2026-10', {
      '2026-10': {
        ...OCT,
        amount: 95,
        children: [...(OCT.children ?? []), { name: 'credit', level: 'environment', amount: -5 }],
      },
    });
    expect(
      p().getByText('Not drawn: 1 item negative in 2026-10 or 2026-11, Δ +€5.00 (in Tenant)'),
    ).toBeInTheDocument();
    expect(p().queryByText(/−€0\.00/)).toBeNull();
  });

  it('hover card shows A → B and the change', async () => {
    await open('#/explore/icicle/2026-11/2026-10');
    await userEvent.hover(block(/^prod, /));
    const card = panel().querySelector('.hover-card');
    expect(card).toHaveTextContent('€80.00 → €120.00');
    expect(card).toHaveTextContent('+€40.00 (+50.0%)');
  });

  it('swap: the hash becomes A/B and restores as written; the select shows "<A> (later)"', async () => {
    await open('#/explore/icicle/2026-11/2026-10');
    await userEvent.click(p().getByRole('button', { name: 'Swap months' }));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-10/2026-11'));
    await waitFor(() =>
      expect(block(/^Tenant, /)).toHaveAccessibleName('Tenant, €100.00, −€20.00 (−16.7%)'),
    );
    expect(compareSelect()).toHaveValue('2026-11');
    expect(
      within(compareSelect()).getByRole('option', { name: '2026-11 (later)' }),
    ).toBeInTheDocument();
    expect(compareBox()).toBeChecked();
    expect(block(/^dev, /)).toHaveAccessibleName('dev, €20.00, +€20.00, new');
  });

  it('a link with A later than B restores as written', async () => {
    await open('#/explore/icicle/2026-10/2026-11/prod');
    expect(compareSelect()).toHaveValue('2026-11');
    expect(screen.getByRole('option', { name: '2026-11 (later)' })).toBeInTheDocument();
    expect(block(/^prod, /)).toHaveAccessibleName('prod, €80.00, −€40.00 (−33.3%)');
  });

  it('picking another month in the select sets it as A', async () => {
    await open('#/explore/icicle/2026-12/2026-11', { '2026-12': NOV });
    await userEvent.selectOptions(compareSelect(), '2026-10');
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-12/2026-10'));
  });

  it('A = B opens month mode on B with the reason', async () => {
    await open('#/explore/icicle/2026-11/2026-11');
    expect(compareBox()).not.toBeChecked();
    expect(p().getByRole('status')).toHaveTextContent('Compare needs two different months');
    expect(panel().querySelector('.diff-legend')).toBeNull();
  });

  it('no synced month before B: Compare disabled, "No synced month before <B>"', async () => {
    await open('#/explore/icicle/2026-10');
    expect(compareBox()).toBeDisabled();
    expect(compareSelect()).toBeDisabled();
    expect(compareBox()).toHaveAccessibleDescription('No synced month before 2026-10');
  });

  it('an unsynced A opens month mode on B with "<A> is not synced"; A is not requested', async () => {
    const fetch = stubFetch(byMonth({ '2026-11': NOV }));
    renderApp('#/explore/icicle/2026-11/2026-07');
    await p().findByRole('group', { name: /^Icicle of/ });
    expect(p().getByText('2026-07 is not synced')).toBeInTheDocument();
    expect(compareBox()).not.toBeChecked();
    expect(block(/^Tenant, /)).toHaveAccessibleName('Tenant, €120.00');
    expect(document.title).toBe('Explore · Icicle · 2026-11');
    expect(fetch.mock.calls.map(([u]) => String(u)).some((u) => u.includes('2026-07'))).toBe(false);
  });

  it('A with no cost: month mode on B, Compare disabled with the reason', async () => {
    await open('#/explore/icicle/2026-11/2026-10', {
      '2026-10': { billing_currency: 'EUR', name: 'Tenant', level: 'tenant', amount: 0 },
    });
    expect(block(/^Tenant, /)).toHaveAccessibleName('Tenant, €120.00');
    expect(document.title).toBe('Explore · Icicle · 2026-11');
    expect(compareBox()).toBeDisabled();
    expect(compareBox()).toHaveAccessibleDescription('No cost in the amortized view for 2026-10');
    // The way out: another A can still be picked.
    expect(compareSelect()).toBeEnabled();
  });

  it('one month failed: the error names it, offers Retry, and B is not drawn alone', async () => {
    stubFetch(
      byMonth({
        '2026-11': NOV,
        '2026-10': { status: 503, body: JSON.stringify({ error: 'down' }) },
      }),
    );
    renderApp('#/explore/icicle/2026-11/2026-10');
    expect(await p().findByText(/Failed to load 2026-10: HTTP 503: down/)).toBeInTheDocument();
    expect(p().getByRole('button', { name: 'Retry' })).toBeInTheDocument();
    expect(p().queryByRole('group', { name: /^Icicle of/ })).toBeNull();
  });

  it('while A loads the canvas shows the loading state, not B alone', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        url.includes('2026-10')
          ? new Promise<Response>(() => undefined)
          : Promise.resolve(
              new Response(JSON.stringify(url.startsWith('/api/trend') ? TREND : NOV), {
                status: 200,
              }),
            ),
      ),
    );
    renderApp('#/explore/icicle/2026-11/2026-10');
    expect(await p().findByText('Loading 2026-10…')).toBeInTheDocument();
    expect(p().queryByRole('group', { name: /^Icicle of/ })).toBeNull();
  });

  it('the current month on either side adds "(MTD, partial)" to the status line and legend', async () => {
    await open('#/explore/icicle/2026-12/2026-11', { '2026-12': NOV });
    expect(p().getByRole('status')).toHaveTextContent(
      'Explore · Icicle · 2026-12 vs 2026-11 (MTD, partial)',
    );
    expect(p().getByText(/Change 2026-12 vs 2026-11 \(MTD, partial\)/)).toBeInTheDocument();
  });
});

// Meters diff like any other node, keyed on (sub_category, meter, kind), never on the
// label, whose sub-category prefix appears only in a month where the meter name repeats.
describe('compare mode, meter level', () => {
  const meter = (name: string, sub: string, raw: string, amount: number): TreeNode => ({
    name,
    level: 'meter',
    amount,
    kind: 'meter',
    sub_category: sub,
    meter: raw,
  });
  function metered(meters: TreeNode[]): TreeRoot {
    const amount = meters.reduce((s, m) => s + m.amount, 0);
    const cat: TreeNode = { name: 'network', level: 'category', amount, children: meters };
    const lb: TreeNode = {
      name: 'lb-1',
      level: 'resource',
      amount,
      id: id('lb-1'),
      children: [cat],
    };
    return {
      billing_currency: 'EUR',
      name: 'Tenant',
      level: 'tenant',
      amount,
      meter_detail: 'synced',
      children: [{ name: 'prod', level: 'environment', amount, children: [lb] }],
    };
  }
  // October: "Rule" occurs once, so its label is bare. November: a second sub-category has a
  // "Rule" too, so both labels carry the prefix.
  const M_OCT = metered([
    meter('Rule', 'Standard', 'Rule', 10),
    meter('Data Processed', 'Standard', 'Data Processed', 4),
  ]);
  const M_NOV = metered([
    meter('Standard · Rule', 'Standard', 'Rule', 12),
    meter('Data Processed', 'Standard', 'Data Processed', 4),
    meter('Basic · Rule', 'Basic', 'Rule', 1),
  ]);
  const CAT = ['prod', id('lb-1'), 'network'];
  const RULE = nodeKey(meter('Rule', 'Standard', 'Rule', 0));
  const cmp = (path: string[]): string =>
    exploreHash({ view: 'icicle', month: '2026-11', compare: '2026-10', path });
  const levelRows = (): (string | null)[][] =>
    within(p().getByRole('table', { name: 'Nodes at this level' }))
      .getAllByRole('row')
      .filter((r) => r.querySelector('a'))
      .map((r) => [...r.children].map((c) => c.textContent));

  it('a prefix that changes between months is the same meter, not a new/gone pair', async () => {
    await open(cmp(CAT), { '2026-10': M_OCT, '2026-11': M_NOV });
    expect(levelRows()).toEqual([
      ['Standard · Rule', '€10.00', '€12.00', '+€2.00', '+20.0%', ''],
      ['Data Processed', '€4.00', '€4.00', '€0.00', '0.0%', ''],
      ['Basic · Rule', '€0.00', '€1.00', '+€1.00', '', 'new'],
    ]);
    // Σ of the meter deltas = the category's B − A.
    expect(p().getByText('Σ = +€3.00 = B − A (2026-11 − 2026-10)')).toBeInTheDocument();
    expect(block(/^Standard · Rule, /)).toHaveAccessibleName(
      'Standard · Rule, €12.00, +€2.00 (+20.0%)',
    );
    // "What moved" ranks the category's meters.
    const top = p().getByRole('table', { name: 'Top movers' });
    expect(
      within(top)
        .getAllByRole('rowheader')
        .map((h) => h.textContent),
    ).toEqual(['Standard · Rule', 'Basic · Rule new', 'Data Processed']);
    expect(p().getByRole('status')).not.toHaveTextContent('Meter detail');
  });

  it('one month without meter detail: the meter level leaves the diff, the note names it', async () => {
    await open(cmp(CAT), { '2026-10': notSynced(M_OCT), '2026-11': M_NOV });
    expect(p().getByRole('status')).toHaveTextContent('Meter detail not synced for 2026-10');
    // The category is the leaf in both months: compared on its own amounts, no meter new/gone.
    expect(block(/^network, /)).toHaveAccessibleName('network, €17.00, +€3.00 (+21.4%)');
    expect(p().queryByRole('button', { name: /Rule/ })).toBeNull();
    expect(p().getByText('Table: 0 nodes at this level')).toBeInTheDocument();
  });

  it('a meter link into that compare lands on its category without a "no cost" claim', async () => {
    await open(cmp([...CAT, RULE]), { '2026-10': M_OCT, '2026-11': notSynced(M_NOV) });
    const status = p().getByRole('status');
    expect(status).toHaveTextContent('Meter detail not synced for 2026-11');
    expect(status).not.toHaveTextContent('has no cost');
    expect(block(/^network, /)).toBeInTheDocument();
  });

  it('month mode on a month without meter detail says so; a synced month does not', async () => {
    await open(exploreHash({ view: 'icicle', month: '2026-11', path: CAT }), {
      '2026-11': notSynced(M_NOV),
    });
    expect(p().getByRole('status')).toHaveTextContent('Meter detail not synced for 2026-11');
    expect(p().getByText('Table: 0 nodes at this level')).toBeInTheDocument();
  });
});
