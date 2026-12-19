import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { chartTitle } from '@/lib/trend';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import BUDGET from '@/test/fixtures/budget.json';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import type { CostTrend } from '@/types/api';

const IMG = '<img src=x onerror=alert(1)>';
const LONG = 'Ünïcödé-環境-プロダクション-very-long-environment-name-العربية';
const NOTE =
  'estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced)';

function panel(): HTMLElement {
  return screen.getByRole('tabpanel', { name: 'Overview' });
}
function status(): HTMLElement {
  return within(panel()).getByRole('status');
}
function svg(): SVGElement {
  const el = panel().querySelector('svg');
  if (!el) throw new Error('no chart');
  return el;
}
function texts(selector: string): string[] {
  return [...svg().querySelectorAll(selector)].map((e) => e.textContent);
}
function trendCalls(fetch: ReturnType<typeof stubFetch>): number {
  return fetch.mock.calls.filter((c) => String(c[0]).startsWith('/api/trend')).length;
}
async function open(trend: FakeResponse = TREND): Promise<ReturnType<typeof stubFetch>> {
  const fetch = stubFetch((url) => (url.startsWith('/api/trend') ? trend : TREE));
  renderApp('#/overview');
  await waitFor(() => expect(status()).not.toHaveTextContent('Loading…'));
  return fetch;
}

beforeEach(() => {
  // Only Date is faked, so TanStack Query and Testing Library timers keep running.
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-04T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
});

describe('Overview tab (the former Trends tab)', () => {
  it('own live region, "Loading…", then "N month(s): first → last"', async () => {
    stubFetch((url) => (url.startsWith('/api/trend') ? TREND : TREE));
    renderApp('#/overview');
    expect(status()).toHaveTextContent('Loading…');
    expect(status()).toHaveAttribute('aria-live', 'polite');
    await waitFor(() => expect(status()).toHaveTextContent('3 month(s): 2026-10 → 2026-12'));
    expect(status()).toHaveClass('status');
    expect(status()).not.toHaveClass('error');
    expect(within(panel()).getAllByRole('status')).toHaveLength(1);
  });

  it('static note', async () => {
    await open();
    expect(
      within(panel()).getByText(/^Amortized cost per environment for every synced month/),
    ).toHaveTextContent(
      'Amortized cost per environment for every synced month — each month\'s total equals that month\'s cost tree root (Explore · List). The hatched part (and "of which reservation" rows) is amortized reservation cost: reservation spend spread over the resources it covered, plus unused reservation (waste), which has no covered resource and shows under "unknown".',
    );
  });

  it('HTTP error text with the server message', async () => {
    await open({ status: 500, body: '{"error":"computing trend"}' });
    expect(status()).toHaveTextContent('Failed to load: HTTP 500: computing trend');
    expect(status()).toHaveClass('error');
    expect(panel().querySelector('svg')).toBeNull();
    expect(within(panel()).queryByRole('table')).toBeNull();
  });

  it('a 200 with a non-JSON body', async () => {
    await open({ status: 200, body: 'not json' });
    expect(status()).toHaveTextContent('Failed to load: malformed response (expected JSON)');
    expect(status()).toHaveClass('error');
  });

  it('an empty series shows "No synced months yet." and nothing else', async () => {
    await open({ billing_currency: 'EUR', environments: [], series: [] });
    expect(status()).toHaveTextContent('No synced months yet.');
    expect(panel().querySelector('svg')).toBeNull();
    expect(within(panel()).queryByRole('table')).toBeNull();
  });

  it('role="img" labelled by its <title>, verbatim; document.title is the tab title', async () => {
    // The SVG <title> never becomes the page title; the tab sets its own title.
    document.title = 'AzureCostMap — where the money goes';
    await open();
    const img = within(panel()).getByRole('img', { name: chartTitle('EUR') });
    expect(img).toHaveAttribute('aria-labelledby', 'trend-svg-title');
    expect(chartTitle('EUR')).toBe(
      'Monthly amortized cost by environment, stacked, in EUR; the hatched lower part of each environment is reservation cost. A faded bar with a dashed outline is a full-month estimate for a month still in progress. Values are listed in the table below.',
    );
    expect(document.title).toBe('Overview · AzureCostMap');
  });

  it('compact ticks at axisMax ≥ €10,000, one axis line and grid lines', async () => {
    await open();
    expect(texts('text.tick').slice(0, 4)).toEqual(['€0', '€5K', '€10K', '€15K']);
    expect(svg().querySelectorAll('line.axis')).toHaveLength(1);
    expect(svg().querySelectorAll('line.grid')).toHaveLength(3);
  });

  it('totals equal the API; "≈ " on the estimate', async () => {
    await open();
    expect(texts('text.total')).toEqual(['€9,600.00', '€14,000.00', '≈ €14,500.00']);
  });

  it('month ticks with "(est.)"', async () => {
    await open();
    expect(texts('text.tick').slice(4)).toEqual(['2026-10', '2026-11', '2026-12', '(est.)']);
  });

  it('"(MTD, partial)" for the current month without an estimate, clock frozen', async () => {
    vi.setSystemTime(new Date('2026-11-20T08:00:00Z'));
    const body: CostTrend = { ...TREND, series: TREND.series.slice(0, 2) };
    await open(body);
    expect(texts('text.tick').slice(-3)).toEqual(['2026-10', '2026-11', '(MTD, partial)']);
    expect(
      screen.getByRole('columnheader', { name: '2026-11 (MTD, partial)' }),
    ).toBeInTheDocument();
  });

  it('hatch overlay without a series class; only the topmost segment of each bar rounded', async () => {
    await open();
    const hatches = [...svg().querySelectorAll('[fill="url(#trend-hatch)"]')];
    expect(hatches.length).toBeGreaterThan(0);
    for (const h of hatches) expect(h.getAttribute('class')).toBeNull();
    expect(svg().querySelector('pattern#trend-hatch line.hatch-line')).not.toBeNull();
    // One glow gradient per series, filling every segment of that series.
    const grads = [...svg().querySelectorAll('defs linearGradient')];
    expect(grads.map((g) => g.getAttribute('class'))).toEqual(
      [1, 2, 3, 4, 5, 6, 7, 8].map((i) => `series-${i}`),
    );
    const glow1 = `url(#${grads[0]?.id ?? ''})`;
    const seg1 = [...svg().querySelectorAll('g.seg.series-1')];
    expect(seg1).toHaveLength(3);
    for (const s of seg1) expect(s.querySelector(`[fill="${glow1}"]`)).not.toBeNull();
    // One top-rounded segment per bar: edge shape, tile and glow are paths there.
    const rounded = [...svg().querySelectorAll('g.seg')].filter((g) =>
      g.querySelector(':scope > path'),
    );
    expect(rounded).toHaveLength(3);
    // 2026-11 prod: reservation at the base (larger y), on-demand above.
    const own = (g: Element): string => g.querySelector(':scope > title')?.textContent ?? '';
    const prod = [...svg().querySelectorAll('g')].filter(
      (g) => own(g).startsWith('prod — ') && own(g).includes('2026-11:'),
    );
    const ys = prod.map((g) => Number(g.querySelector('rect')?.getAttribute('y')));
    expect(prod.map(own)).toEqual([
      'prod — reservation — 2026-11: €2,000.00',
      'prod — on-demand and other — 2026-11: €7,000.00',
    ]);
    expect((ys[0] ?? 0) > (ys[1] ?? 0)).toBe(true);
  });

  it('estimate parts faded, dashed outline, verbatim <title> texts', async () => {
    await open();
    const outlines = svg().querySelectorAll('.est-outline');
    expect(outlines).toHaveLength(1);
    expect(outlines[0]?.querySelector('title')?.textContent).toBe(
      `2026-12 ${NOTE}: €14,500.00; month-to-date actual €1,900.00`,
    );
    // The outline sits outside the faded column, so it keeps its full contrast.
    expect(outlines[0]?.closest('g.est')).toBeNull();
    const est = [...svg().querySelectorAll('g.est title')].map((t) => t.textContent);
    expect(est.length).toBeGreaterThan(0);
    for (const t of est) expect(t).toContain('; month-to-date actual ');
    expect(est[0]).toBe(
      `prod — reservation — 2026-12 (${NOTE}): €2,100.00; month-to-date actual €300.00`,
    );
  });

  it('legend in environment order, 9th+ folded into Other, hatch and estimate keys', async () => {
    await open();
    const items = [...panel().querySelectorAll('.trend-legend .legend-item')];
    expect(items.map((i) => i.textContent)).toEqual([
      'prod',
      'dev',
      IMG,
      'staging',
      'unknown',
      LONG,
      'test',
      'Other',
      'Hatched = reservation-covered',
      'Faded, dashed outline = full-month estimate',
    ]);
    expect(items[7]?.querySelector('.swatch')).toHaveClass('series-8');
    expect(items[8]?.querySelector('.swatch')).toHaveClass('swatch-hatch');
    for (const i of items)
      expect(i.querySelector('.swatch')).toHaveAttribute('aria-hidden', 'true');
    // The table keeps every environment (the fold is chart-only).
    expect(screen.getByRole('rowheader', { name: 'qa' })).toBeInTheDocument();
    expect(screen.getByRole('rowheader', { name: 'sandbox' })).toBeInTheDocument();
  });

  it('no estimate key when no month is an estimate', async () => {
    await open({ ...TREND, series: TREND.series.slice(0, 2) });
    expect(within(panel()).queryByText('Faded, dashed outline = full-month estimate')).toBeNull();
    expect(svg().querySelector('.est-outline')).toBeNull();
    expect(svg().querySelector('g.est')).toBeNull();
  });

  it('caption, header estimate note incl. the pending-reservation clause', async () => {
    await open();
    const table = screen.getByRole('table', {
      name: 'Monthly amortized cost by environment (EUR)',
    });
    const heads = within(table).getAllByRole('columnheader');
    expect(heads.map((h) => h.textContent)).toEqual([
      'Environment',
      '2026-10',
      '2026-11',
      `2026-12 (est.) ${NOTE}`,
      'Change 2026-11 → 2026-12 (est.)',
    ]);
    expect(heads[3]).toHaveAttribute('title', NOTE);
    expect(heads[3]?.querySelector('.est-note')?.textContent).toBe(` ${NOTE}`);
    expect(heads[2]).not.toHaveAttribute('title');
  });

  it('no pending-reservation clause when the status is "ok"', async () => {
    const [oct, nov, dec] = TREND.series;
    if (!oct || !nov || !dec?.estimate) throw new Error('fixture shape');
    const ok = { ...dec, estimate: { ...dec.estimate, pending_reservation_status: 'ok' } };
    await open({ ...TREND, series: [oct, nov, ok] });
    expect(screen.getByRole('columnheader', { name: /^2026-12 \(est\.\)/ })).toHaveAttribute(
      'title',
      'estimate, data through Dec 4',
    );
  });

  it('"≈ €X" with "MTD €Y" sub-line and title; signed change with %', async () => {
    await open();
    const row = screen.getByRole('rowheader', { name: 'prod' }).closest('tr');
    if (!row) throw new Error('no prod row');
    const cells = within(row).getAllByRole('cell');
    expect(cells.map((c) => c.textContent)).toEqual([
      '€6,000.00',
      '€9,000.00',
      '≈ €9,300.00 MTD €1,200.00',
      '+€300.00 (+3.3%)',
    ]);
    expect(cells[2]).toHaveAttribute('title', 'Month-to-date actual: €1,200.00');
    expect(cells[2]?.querySelector('.mtd')?.textContent).toBe(' MTD €1,200.00');
    expect(cells[3]).toHaveClass('num', 'delta');
  });

  it('no change column with a single month', async () => {
    await open({ ...TREND, series: TREND.series.slice(0, 1) });
    const heads = screen.getAllByRole('columnheader').map((h) => h.textContent);
    expect(heads).toEqual(['Environment', '2026-10']);
  });

  it('"of which reservation" sub-rows keep their environment in the name; footer always renders', async () => {
    await open();
    const sub = screen.getByRole('rowheader', { name: 'prod, of which reservation' });
    expect(sub.closest('tr')).toHaveClass('sub');
    expect(screen.queryByRole('rowheader', { name: 'test, of which reservation' })).toBeNull();
    expect(screen.queryByRole('rowheader', { name: 'qa, of which reservation' })).toBeNull();
    const table = screen.getByRole('table');
    const foot = table.querySelector('tfoot');
    if (!foot) throw new Error('no tfoot');
    const total = within(foot).getByRole('rowheader', { name: 'Total' }).closest('tr');
    expect(total?.textContent).toBe(
      'Total€9,600.00€14,000.00≈ €14,500.00 MTD €1,900.00+€500.00 (+3.6%)',
    );
    expect(
      within(foot).getByRole('rowheader', { name: 'Total, of which reservation' }),
    ).toBeInTheDocument();
  });

  it('a negative environment sum is drawn as 0 and listed in the table', async () => {
    await open();
    const row = screen.getByRole('rowheader', { name: 'test' }).closest('tr');
    expect(row?.textContent).toContain('-€20.00');
    const titles = texts('g > title');
    expect(titles.some((t) => t.startsWith('test — ') && t.includes('2026-11:'))).toBe(false);
    expect(titles.some((t) => t.startsWith('test — ') && t.includes('2026-10:'))).toBe(true);
  });

  it('untrusted environment names render as literal text', async () => {
    await open();
    expect(panel().querySelector('img')).toBeNull();
    expect(screen.getByRole('rowheader', { name: IMG })).toHaveTextContent(IMG);
    expect(
      screen.getByRole('rowheader', { name: `${IMG}, of which reservation` }),
    ).toBeInTheDocument();
    expect(screen.getByRole('rowheader', { name: LONG }).querySelector('bdi')).toHaveTextContent(
      LONG,
    );
    expect(texts('g > title').some((t) => t.startsWith(`${IMG} — reservation — `))).toBe(true);
  });

  it('the panel stays mounted across a tab switch and does not refetch', async () => {
    const fetch = await open();
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    await screen.findByRole('group', { name: /^Icicle of/ });
    const overview = document.getElementById('panel-overview');
    expect(overview).not.toBeVisible();
    expect(overview?.querySelector('svg')).not.toBeNull();
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    await waitFor(() => expect(overview).toBeVisible());
    expect(status()).toHaveTextContent('3 month(s): 2026-10 → 2026-12');
    expect(trendCalls(fetch)).toBe(1);
  });
});

describe('billing currency', () => {
  it('a JPY estate: whole-yen totals, cells and ticks; caption and chart title name JPY', async () => {
    await open({ ...TREND, billing_currency: 'JPY' });
    expect(texts('text.total')).toEqual(['JP¥9,600', 'JP¥14,000', '≈ JP¥14,500']);
    expect(texts('text.tick').slice(0, 4)).toEqual(['JP¥0', 'JP¥5K', 'JP¥10K', 'JP¥15K']);
    expect(within(panel()).getByRole('img', { name: chartTitle('JPY') })).toBeInTheDocument();
    const table = screen.getByRole('table', {
      name: 'Monthly amortized cost by environment (JPY)',
    });
    const row = within(table).getByRole('rowheader', { name: 'prod' }).closest('tr');
    if (!row) throw new Error('no prod row');
    expect(
      within(row)
        .getAllByRole('cell')
        .map((c) => c.textContent),
    ).toEqual(['JP¥6,000', 'JP¥9,000', '≈ JP¥9,300 MTD JP¥1,200', '+JP¥300 (+3.3%)']);
  });

  it('no billing currency recorded (404 on every route): the empty state, no error, chart or budget', async () => {
    const msg = 'no billing currency recorded: run sync --month YYYY-MM';
    stubFetch(() => ({ status: 404, body: JSON.stringify({ error: msg, code: 'no_cost_data' }) }));
    renderApp('#/overview');
    await waitFor(() =>
      expect(status()).toHaveTextContent(
        'No cost data synced yet — run azurecostmap sync --month YYYY-MM',
      ),
    );
    expect(within(status()).getByText('azurecostmap sync --month YYYY-MM').tagName).toBe('CODE');
    expect(status()).not.toHaveClass('error');
    expect(within(panel()).queryByText(/failed to load/i)).toBeNull();
    expect(panel().querySelector('svg')).toBeNull();
    expect(within(panel()).queryByRole('table')).toBeNull();
  });
});

describe('spend not on a current resource', () => {
  const NOTE_NOV =
    'Nov 2026: €412.60 on 1,235 resources no longer or never in inventory; €245.80 in purchases';

  it('a tfoot row "of which not on a current resource" under Total, MTD on the estimate month', async () => {
    await open();
    const foot = screen.getByRole('table').querySelector('tfoot');
    if (!foot) throw new Error('no tfoot');
    const row = within(foot)
      .getByRole('rowheader', { name: 'Total, of which not on a current resource' })
      .closest('tr');
    expect(row).toHaveClass('sub');
    const cells = within(row ?? foot).getAllByRole('cell');
    expect(cells.map((c) => c.textContent)).toEqual(['€120.00', '€412.60', 'MTD €15.00', '']);
    expect(cells[2]).toHaveAttribute(
      'title',
      'Month-to-date actual; not estimated for the full month',
    );
  });

  it('one note for the newest complete month (never the estimate month)', async () => {
    await open();
    expect(within(panel()).getByText(NOTE_NOV)).toHaveClass('note');
    expect(within(panel()).queryByText(/^Dec 2026:/)).toBeNull();
    expect(within(panel()).getAllByRole('status')).toHaveLength(1);
  });

  it('no complete month: no note', async () => {
    await open({ ...TREND, series: TREND.series.slice(2) });
    expect(within(panel()).queryByText(/no longer or never in inventory/)).toBeNull();
    for (const p of panel().querySelectorAll('p.note')) expect(p.textContent).not.toBe('');
  });
});

describe('suggested budget on Overview', () => {
  it('the budget table follows the trend table, outside the one live region', async () => {
    stubFetch((url) => (url.startsWith('/api/trend') ? TREND : TREE));
    renderApp('#/overview', BUDGET);
    await waitFor(() => expect(status()).not.toHaveTextContent('Loading…'));
    const tables = within(panel()).getAllByRole('table');
    expect(tables.map((t) => t.querySelector('caption')?.textContent)).toEqual([
      'Monthly amortized cost by environment (EUR)',
      expect.stringMatching(/^Suggested budget for 2026-12 \(EUR\)/),
    ]);
    expect(within(panel()).getAllByRole('status')).toHaveLength(1);
    expect(status()).not.toContainElement(tables[1] ?? null);
  });

  it('too little history: one line, no budget table', async () => {
    await open();
    expect(
      within(panel()).getByText(
        'Budget suggestion needs more complete months of history (have 0).',
      ),
    ).toBeInTheDocument();
    expect(within(panel()).getAllByRole('table')).toHaveLength(1);
  });
});

describe('Explore links on Overview environment rows', () => {
  it('compare the last two complete months (never the estimate month), focused on the environment', async () => {
    await open();
    expect(screen.getByRole('link', { name: 'Explore prod' })).toHaveAttribute(
      'href',
      '#/explore/icicle/2026-11/2026-10/prod',
    );
    // An untrusted name is a percent-encoded segment and literal text in the accessible name.
    expect(screen.getByRole('link', { name: `Explore ${IMG}` })).toHaveAttribute(
      'href',
      '#/explore/icicle/2026-11/2026-10/%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E',
    );
    expect(panel().querySelector('img')).toBeNull();
  });

  it('environment rows only: no link on "of which" sub-rows or the footer', async () => {
    await open();
    const links = within(panel()).getAllByRole('link');
    expect(links.map((a) => a.getAttribute('aria-label'))).toEqual(
      TREND.environments.map((env) => `Explore ${env}`),
    );
    const foot = screen.getByRole('table').querySelector('tfoot');
    expect(foot?.querySelector('a')).toBeNull();
  });

  it('exactly one complete month: month mode, and the explorer says why Compare is off', async () => {
    const one = { ...TREND, series: TREND.series.slice(1) }; // 2026-11, 2026-12 (estimate)
    await open(one);
    const link = screen.getByRole('link', { name: 'Explore prod' });
    expect(link).toHaveAttribute('href', '#/explore/icicle/2026-11/prod');
    await userEvent.click(link);
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11/prod'));
    const explore = document.getElementById('panel-explore');
    if (!explore) throw new Error('no explore panel');
    expect(await within(explore).findByText('No synced month before 2026-11')).toBeInTheDocument();
  });

  it('no complete month: no Explore link', async () => {
    await open({ ...TREND, series: TREND.series.slice(2) }); // 2026-12 (estimate) only
    expect(screen.getByRole('rowheader', { name: 'prod' })).toBeInTheDocument();
    expect(within(panel()).queryAllByRole('link')).toEqual([]);
  });
});
