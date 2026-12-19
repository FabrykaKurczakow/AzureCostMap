import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { exploreHash } from '@/lib/exploreHash';
import { fmtPct } from '@/lib/format';
import { nodeKey } from '@/lib/treeAdapter';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import TREE from '@/test/fixtures/icicle-tree.json';
import TREND from '@/test/fixtures/trend.json';

// icicle-tree.json (2026-11, root €1,200.00) holds every not-drawn bucket at the
// tenant level (2 smaller, €0, a negative) and a negative leaf two levels below "dev".
const XSS = '<img src=x onerror=alert(1)>';
// A pass-through spy: counts how often the level table's % column is formatted.
vi.mock('@/lib/format', async (importOriginal) => {
  const m = await importOriginal<typeof import('@/lib/format')>();
  return { ...m, fmtPct: vi.fn(m.fmtPct) };
});

const LONG =
  'Хранилище-東京-مخزن-a-very-long-storage-account-name-that-keeps-going-and-going-beyond-the-column';

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const link = (path: string[]): string => exploreHash({ view: 'icicle', month: '2026-11', path });
const ok = (url: string): FakeResponse => (url.startsWith('/api/trend') ? TREND : TREE);

function panel(): HTMLElement {
  const el = document.getElementById('panel-explore');
  if (!el) throw new Error('no explore panel');
  return el;
}
const p = () => within(panel());
const heading = () =>
  within(p().getByRole('complementary', { name: 'Details' })).getByRole('heading', { level: 2 });
const block = (name: RegExp | string) => p().getByRole('button', { name });
/** The level table's row for a child of the focus. */
function levelRow(name: string): HTMLElement {
  const tr = within(p().getByRole('table')).getByRole('rowheader', { name }).closest('tr');
  if (!tr) throw new Error(`no level row ${name}`);
  return tr;
}

async function open(hash: string): Promise<void> {
  stubFetch(ok);
  renderApp(hash);
  await p().findByRole('group', { name: /^Icicle of/ });
}

describe('Icicle month mode', () => {
  it('root block = /api/tree root = List view total, to the cent', async () => {
    await open('#/explore');
    expect(block(/^Tenant, /)).toHaveAccessibleName('Tenant, €1,200.00');
    expect(p().getByText('Tenant · €1,200.00')).toBeInTheDocument();
    await userEvent.click(p().getByRole('radio', { name: 'List' }));
    expect(await screen.findByText('Root total €1,200.00 — 2026-11')).toBeInTheDocument();
  });

  it('keyboard walk: arrows move and select; the live region does not read the panel', async () => {
    await open('#/explore');
    const before = p().getByRole('status').textContent;
    // The icicle's single tab stop.
    block(/^Tenant, /).focus();
    expect(block(/^Tenant, /)).toHaveAttribute('tabindex', '0');
    await userEvent.keyboard('{ArrowDown}');
    expect(document.activeElement).toBe(block(/^prod, /));
    expect(heading()).toHaveTextContent('prod');
    expect(block(/^prod, /)).toHaveAttribute('tabindex', '0');
    expect(block(/^Tenant, /)).toHaveAttribute('tabindex', '-1');
    await userEvent.keyboard('{ArrowRight}');
    expect(document.activeElement).toBe(block(/^dev, /));
    expect(heading()).toHaveTextContent('dev');
    await userEvent.keyboard('{ArrowLeft}');
    expect(heading()).toHaveTextContent('prod');
    await userEvent.keyboard('{ArrowUp}');
    expect(heading()).toHaveTextContent('Tenant');
    expect(p().getByRole('status').textContent).toBe(before);
    expect(window.location.hash).toBe('#/explore');
  });

  it('Enter zooms (child hash), restores focus and announces; Esc zooms out', async () => {
    await open('#/explore');
    block(/^Tenant, /).focus();
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await waitFor(() => expect(window.location.hash).toBe(link(['prod'])));
    await waitFor(() => expect(document.activeElement).toBe(block(/^prod, /)));
    // The zoom goes to the transient region; the status line keeps the title only.
    const announce = (): HTMLElement => p().getByTestId('explore-announce');
    expect(announce()).toHaveTextContent('Zoomed to prod, €900.00, 75.0% of Tenant');
    expect(p().getByRole('status')).not.toHaveTextContent('Zoomed');
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));
    await waitFor(() => expect(document.activeElement).toBe(block(/^prod, /)));
    expect(announce()).toHaveTextContent('Zoomed to Tenant, €1,200.00');
  });

  it('Space zooms like Enter (role="button")', async () => {
    await open('#/explore');
    block(/^Tenant, /).focus();
    await userEvent.keyboard('{ArrowDown}[Space]');
    await waitFor(() => expect(window.location.hash).toBe(link(['prod'])));
  });

  it('hovering a block does not re-render the level table', async () => {
    await open('#/explore');
    vi.mocked(fmtPct).mockClear();
    await userEvent.hover(block(/^dev, /));
    // The hover card's % only; the table's per-row % are not recomputed.
    expect(vi.mocked(fmtPct).mock.calls).toEqual([[25]]);
  });

  it('moving the keyboard selection does not re-render the level table', async () => {
    await open('#/explore');
    block(/^Tenant, /).focus();
    vi.mocked(fmtPct).mockClear();
    await userEvent.keyboard('{ArrowDown}');
    expect(heading()).toHaveTextContent('prod');
    // The hover card's and the detail panel's % of prod only.
    expect(vi.mocked(fmtPct).mock.calls).toEqual([[75], [75]]);
  });

  it('Esc from a block that is not drawn at the parent level focuses the root block', async () => {
    await open(link(['tiny-a']));
    block(/^tiny-a, /).focus();
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));
    // tiny-a is inside "2 smaller" at the tenant level.
    await waitFor(() => expect(document.activeElement).toBe(block(/^Tenant, /)));
  });

  it('the icicle is one tab stop', async () => {
    await open('#/explore');
    const stops = p()
      .getAllByRole('button')
      .filter((b) => b.closest('svg') && b.getAttribute('tabindex') === '0');
    expect(stops).toHaveLength(1);
    expect(stops[0]).toHaveAccessibleName('Tenant, €1,200.00');
  });

  it('click selects (panel, no hash change); double-click zooms', async () => {
    await open('#/explore');
    await userEvent.click(block(/^dev, /));
    expect(heading()).toHaveTextContent('dev');
    expect(p().getByRole('complementary', { name: 'Details' })).toHaveTextContent('25.0%');
    expect(window.location.hash).toBe('#/explore');
    await userEvent.dblClick(block(/^dev, /));
    await waitFor(() => expect(window.location.hash).toBe(link(['dev'])));
  });

  it('the "N smaller" block lists its members in the panel; it does not zoom', async () => {
    await open('#/explore');
    const small = block(/^2 smaller, /);
    expect(small).toHaveAccessibleName('2 smaller, €5.00, 0.4% of parent');
    await userEvent.click(small);
    const details = p().getByRole('complementary', { name: 'Details' });
    expect(heading()).toHaveTextContent('2 smaller');
    expect(within(details).getByText('tiny-a')).toBeInTheDocument();
    expect(within(details).getByText('tiny-b')).toBeInTheDocument();
    await userEvent.dblClick(small);
    expect(window.location.hash).toBe('#/explore');
  });

  it('an environment block glows in its series colour; the root and "N smaller" do not', async () => {
    await open('#/explore');
    const dev = block(/^dev, /);
    expect(dev.getAttribute('class')).toMatch(/\bseries-[1-8]\b/);
    expect(dev.querySelector('rect.glow')?.getAttribute('fill')).toMatch(
      /^url\(#.+series-[1-8]\)$/,
    );
    expect(dev.querySelector('rect.edge')).not.toBeNull();
    for (const neutral of [block(/^Tenant, /), block(/^2 smaller, /)]) {
      expect(neutral).toHaveClass('neutral');
      expect(neutral.querySelector('rect.glow')).toBeNull();
      expect(neutral.querySelector('rect.edge')).toBeNull();
    }
    expect(panel().querySelectorAll('linearGradient')).toHaveLength(8);
  });

  it('notes name what is not drawn; the table lists the level only, no "Not drawn" section', async () => {
    await open('#/explore');
    expect(
      p().getByText('Not drawn: 2 items, −€15.00 (in 2 places) — see the List view'),
    ).toBeInTheDocument();
    expect(p().getByText('2 too small to draw · €0.50')).toBeInTheDocument();
    const table = p().getByRole('table');
    expect(within(table).queryByText(/Not drawn/)).toBeNull();
    // Every child of the focus, drawn or not, is a level row; nothing deeper is listed.
    expect(
      within(table)
        .getAllByRole('rowheader')
        .map((h) => h.textContent),
    ).toEqual(expect.arrayContaining(['refunds', 'idle', 'tiny-a', 'tiny-b']));
    expect(within(table).queryByText('credit')).toBeNull();
    expect(within(table).queryByText('vm-small')).toBeNull();
    expect(levelRow('refunds')).toHaveTextContent('-€5.00');
  });

  it('the level table keeps EUR and % in view: fixed columns, names wrap', async () => {
    await open('#/explore');
    const table = p().getByRole('table');
    expect(table).toHaveClass('level-grid');
    const cols = table.querySelectorAll('colgroup > col');
    expect([...cols].map((c) => c.className)).toEqual(['', 'col-amount', 'col-pct']);
    // jsdom has no layout and vitest stubs CSS, so the hooks the stylesheet's fixed-layout rules
    // (`.level-table .level-grid`, `.col-amount`, `.col-pct`, wrapping row headers) attach to are
    // asserted instead.
    expect(table.closest('details')).toHaveClass('level-table');
    for (const th of within(table).getAllByRole('rowheader')) {
      expect(th).toHaveAttribute('scope', 'row');
    }
  });

  it('a negative leaf two levels below the focus is named in the note', async () => {
    await open(link(['dev']));
    expect(
      p().getByText('Not drawn: 1 item, −€10.00 (in api) — see the List view'),
    ).toBeInTheDocument();
  });

  it('conservation: drawn children + smaller + negatives + too small = parent', async () => {
    const amount = (s: string): number =>
      Number((/-?€([\d,.]+)/.exec(s)?.[1] ?? '').replace(/,/g, ''));
    const signed = (s: string): number =>
      (s.includes('-€') || s.includes('−€') ? -1 : 1) * amount(s);
    await open('#/explore');
    const root = signed(block(/^Tenant, /).getAttribute('aria-label') ?? '');
    const drawn = ['prod', 'dev', '2 smaller'].map((n) =>
      signed(block(new RegExp(`^${n}, `)).getAttribute('aria-label') ?? ''),
    );
    // Not drawn at this level, read from the level table's EUR cell.
    const notDrawnAtLevel = ['refunds', 'idle'].map((name) =>
      signed(levelRow(name).querySelector('td')?.textContent ?? ''),
    );
    const sum = [...drawn, ...notDrawnAtLevel].reduce((a, b) => a + b, 0);
    expect(sum).toBeCloseTo(root, 2);
    expect(root).toBe(1200);
  });

  it('untrusted names render as text; a long name keeps its accessible name, label dropped', async () => {
    await open('#/explore');
    expect(p().getByText(`${XSS} · €899.50`)).toBeInTheDocument();
    expect(document.querySelector('img')).toBeNull();
    const long = block(new RegExp(`^${LONG}, `));
    expect(long).toHaveAccessibleName(`${LONG}, €310.00, 100.0% of parent`);
    expect(long.querySelector('text')).toBeNull();
    await userEvent.click(long);
    expect(heading().querySelector('bdi')).toHaveTextContent(LONG);
  });

  it('hover card: name in <bdi>, EUR and % of parent', async () => {
    await open('#/explore');
    await userEvent.hover(block(/^dev, /));
    const card = panel().querySelector('.hover-card');
    expect(card?.querySelector('bdi')).toHaveTextContent('dev');
    expect(card).toHaveTextContent('€300.00');
    expect(card).toHaveTextContent('25.0% of parent');
    await userEvent.unhover(block(/^dev, /));
    expect(panel().querySelector('.hover-card')).toBeNull();
  });

  it.each([
    [
      'a €0 root',
      { name: 'Tenant', level: 'tenant', amount: 0, children: [{ name: 'a', amount: 0 }] },
    ],
    ['a childless root', { name: 'Tenant', level: 'tenant', amount: 12 }],
  ])('%s shows the empty-month state with no NaN or %', async (_, tree) => {
    stubFetch((url) => (url.startsWith('/api/trend') ? TREND : tree));
    renderApp('#/explore');
    const msg = 'No cost in the amortized view for 2026-11';
    // On the canvas, and as the reason the Compare control is disabled.
    expect(await p().findByText(msg, { selector: 'p.status' })).toBeInTheDocument();
    expect(p().getByRole('checkbox', { name: 'Compare with' })).toBeDisabled();
    expect(p().getByText(msg, { selector: '.ctl-reason' })).toBeInTheDocument();
    expect(panel().textContent).not.toMatch(/NaN|%/);
    expect(p().queryByRole('group', { name: /^Icicle of/ })).toBeNull();
  });

  it('loading shows a row skeleton and "Loading <month>…"', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        url.startsWith('/api/trend')
          ? Promise.resolve(new Response(JSON.stringify(TREND), { status: 200 }))
          : new Promise<Response>(() => undefined),
      ),
    );
    renderApp('#/explore');
    expect(await p().findByText('Loading 2026-11…')).toBeInTheDocument();
    expect(panel().querySelector('.icicle-skeleton')).not.toBeNull();
  });
});

// Meters are the deepest level, below each category.
describe('Icicle meter level', () => {
  const VM_PATH = [
    'prod',
    'web',
    'frontend',
    '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-web/providers/microsoft.compute/virtualmachines/vm-1',
  ];
  const D2S = nodeKey({
    name: 'D2s v5',
    level: 'meter',
    amount: 899,
    kind: 'meter',
    sub_category: 'Dsv5 Series',
    meter: 'D2s v5',
  });

  it('arrow keys reach a meter; Enter zooms into it and announces', async () => {
    await open(link(VM_PATH));
    block(new RegExp(`^${XSS.replace(/[()]/g, '\\$&')}, `)).focus();
    await userEvent.keyboard('{ArrowDown}');
    expect(document.activeElement).toBe(block(/^compute, /));
    await userEvent.keyboard('{ArrowDown}');
    expect(document.activeElement).toBe(block(/^D2s v5, /));
    expect(heading()).toHaveTextContent('D2s v5');
    expect(block(/^D2s v5, /)).toHaveAccessibleName('D2s v5, €899.00, 99.9% of parent');
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(window.location.hash).toBe(link([...VM_PATH, 'compute', D2S])));
    await waitFor(() =>
      expect(p().getByTestId('explore-announce')).toHaveTextContent(
        'Zoomed to D2s v5, €899.00, 99.9% of compute',
      ),
    );
    // A meter is a leaf: nothing below it, and the panel names its kind.
    expect(
      within(p().getByRole('complementary', { name: 'Details' })).getByText('Azure meter'),
    ).toBeInTheDocument();
  });

  it('table twin at a category focus lists every meter; Σ = category', async () => {
    await open(link([...VM_PATH, 'compute']));
    const table = p().getByRole('table', { name: 'Nodes at this level' });
    const rows = within(table)
      .getAllByRole('row')
      .slice(1)
      .filter((r) => r.querySelector('a'))
      .map((r) => [...r.children].map((c) => c.textContent));
    expect(rows).toEqual([
      ['D2s v5', '€899.00', '99.9%'],
      ['Data Transfer Out', '€0.50', '0.1%'],
    ]);
    const amount = (s: string | null | undefined): number => Number((s ?? '').replace(/[€,]/g, ''));
    const sum = rows.reduce((s, r) => s + amount(r[1]), 0);
    expect(block(/^compute, /)).toHaveAccessibleName(/^compute, €899\.50/);
    expect(Math.abs(sum - 899.5)).toBeLessThan(0.01);
    // The €0.50 meter is under one unit wide: not drawn, but counted and listed as a level row.
    expect(p().getByText('1 too small to draw · €0.50')).toBeInTheDocument();
  });
});
