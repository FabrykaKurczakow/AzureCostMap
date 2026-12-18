import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { exploreHash } from '@/lib/exploreHash';
import type { ExploreLink } from '@/lib/exploreHash';
import { fmtMoney } from '@/lib/format';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import GRAPH_TENANT from '@/test/fixtures/graph/graph-tenant.json';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import { requestFocus } from '@/views/explore/pendingFocus';

// The clock is frozen so trend.json (2026-10, 2026-11, 2026-12 with an estimate)
// always yields the default 2026-11 and the MTD month 2026-12.
const XSS = '<img src=x onerror=alert(1)>';
const VM =
  '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-web/providers/microsoft.compute/virtualmachines/vm-1';

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function link(path: string[], month = '2026-11', extra: Partial<ExploreLink> = {}): string {
  return exploreHash({ view: 'icicle', month, path, ...extra });
}

function panel(): HTMLElement {
  const el = document.getElementById('panel-explore');
  if (!el) throw new Error('no explore panel');
  return el;
}
function live(): HTMLElement {
  return within(panel()).getByRole('status');
}
function details(): HTMLElement {
  return within(panel()).getByRole('complementary', { name: 'Details' });
}
function crumbs(): string[] {
  const nav = within(panel()).getByRole('navigation', { name: 'Breadcrumb' });
  return within(nav)
    .getAllByRole('listitem')
    .map((li) => li.textContent ?? '');
}
function goTo(hash: string): void {
  act(() => {
    window.location.hash = hash;
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  });
}
function treeUrls(fetch: ReturnType<typeof stubFetch>): string[] {
  return fetch.mock.calls.map((c) => String(c[0])).filter((u) => u.startsWith('/api/tree'));
}

const ok = (url: string): FakeResponse => (url.startsWith('/api/trend') ? TREND : TREE);

/** Opens `hash` and waits until the focus is resolved (the panel has a heading). */
async function open(hash: string, respond = ok): Promise<ReturnType<typeof stubFetch>> {
  const fetch = stubFetch(respond);
  renderApp(hash);
  await within(panel()).findByRole('heading', { level: 2 });
  return fetch;
}

describe('Explore tab shell', () => {
  it('toolbar: view radiogroup, month select, table toggle; the page regions', async () => {
    await open('#/explore');
    const p = within(panel());
    const views = p.getByRole('radiogroup', { name: 'View' });
    expect(within(views).getByRole('radio', { name: 'Icicle' })).toBeChecked();
    // Icicle | List | Graph, in that order.
    expect(
      within(views)
        .getAllByRole('radio')
        .map((r) => r.closest('label')?.textContent),
    ).toEqual(['Icicle', 'List', 'Graph']);
    expect(within(views).getByRole('radio', { name: 'List' })).toBeEnabled();
    expect(within(views).getByRole('radio', { name: 'Graph' })).toBeEnabled();
    expect(p.getByRole('combobox', { name: 'Month' })).toBeInTheDocument();
    expect(p.getByRole('button', { name: 'Table' })).toHaveAttribute('aria-pressed', 'true');
    expect(p.getByRole('button', { name: 'Copy link' })).toBeInTheDocument();
    expect(crumbs()[0]).toBe('Cost tree');
    expect(details()).toBeInTheDocument();
    expect(p.getAllByRole('status')).toHaveLength(1);
  });

  it('Copy link copies the page URL in the icicle too and announces it', async () => {
    await open(link(['prod']));
    // fireEvent: user-event installs its own clipboard stub.
    const writeText = vi.fn<(text: string) => Promise<void>>(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    try {
      fireEvent.click(within(panel()).getByRole('button', { name: 'Copy link' }));
      expect(writeText).toHaveBeenCalledWith(window.location.href);
      await waitFor(() =>
        expect(within(panel()).getByTestId('explore-announce')).toHaveTextContent('Link copied'),
      );
    } finally {
      Reflect.deleteProperty(navigator, 'clipboard');
    }
  });

  it('bare #/explore: icicle, newest complete month, root; the hash is not rewritten', async () => {
    const fetch = await open('#/explore');
    expect(screen.getByRole('tab', { name: 'Explore' })).toHaveAttribute('aria-selected', 'true');
    expect(within(panel()).getByRole('combobox', { name: 'Month' })).toHaveValue('2026-11');
    expect(treeUrls(fetch)).toEqual(['/api/tree?month=2026-11']);
    expect(crumbs()).toEqual(['Cost tree']);
    expect(within(details()).getByRole('heading', { level: 2 })).toHaveTextContent('Tenant');
    expect(details()).toHaveTextContent('€135.50');
    expect(window.location.hash).toBe('#/explore');
  });

  it('clicking the Explore tab opens the same default view', async () => {
    stubFetch(ok);
    renderApp('#/overview');
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    expect(await within(details()).findByRole('heading', { level: 2 })).toHaveTextContent('Tenant');
    expect(window.location.hash).toBe('#/explore');
  });

  it('picker: synced months only, newest first, current month (MTD), never (est.)', async () => {
    await open('#/explore/icicle/2026-12');
    const select = within(panel()).getByRole('combobox', { name: 'Month' });
    expect(
      within(select)
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['2026-12 (MTD)', '2026-11', '2026-10']);
    expect(select).toHaveValue('2026-12');
    expect(panel()).toHaveTextContent('MTD — Overview shows estimate €14,500.00');
    expect(panel().textContent).not.toContain('(est.)');
  });

  it('a deep link restores month and focus; untrusted names render as text', async () => {
    const fetch = await open(link(['prod', 'web', 'frontend', VM], '2026-10'));
    expect(treeUrls(fetch)).toEqual(['/api/tree?month=2026-10']);
    expect(crumbs()).toEqual(['Cost tree', 'prod', 'web', 'frontend', XSS]);
    expect(within(details()).getByRole('heading', { level: 2 })).toHaveTextContent(XSS);
    expect(details()).toHaveTextContent('Standard_D2s_v5');
    expect(details()).toHaveTextContent('rg-web');
    expect(within(details()).getByText('reservation')).toBeInTheDocument();
    expect(document.querySelector('img')).toBeNull();
    const nav = within(panel()).getByRole('navigation', { name: 'Breadcrumb' });
    expect(within(nav).getByRole('link', { name: 'frontend' })).toHaveAttribute(
      'href',
      link(['prod', 'web', 'frontend'], '2026-10'),
    );
    expect(within(nav).getByRole('link', { name: 'Cost tree' })).toHaveAttribute(
      'href',
      '#/explore/icicle/2026-10',
    );
  });

  it('the level table lists the focus children as codec links', async () => {
    await open(link(['prod', 'web', 'frontend']));
    const table = within(panel()).getByRole('table');
    const rows = within(table).getAllByRole('link');
    expect(rows.map((a) => a.textContent)).toEqual([XSS, 'disk-shared', 'disk-shared']);
    expect(rows[0]).toHaveAttribute('href', link(['prod', 'web', 'frontend', VM]));
    expect(panel()).toHaveTextContent('Table: 3 nodes at this level');
    const toggle = within(panel()).getByRole('button', { name: 'Table' });
    await userEvent.click(toggle);
    expect(table).not.toBeVisible();
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    await userEvent.click(toggle);
    expect(table).toBeVisible();
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
  });

  it('Esc and a crumb set the parent hash and never call history.back()', async () => {
    const back = vi.spyOn(window.history, 'back');
    await open(link(['unknown', 'unknown', 'storage']));
    expect(crumbs()).toEqual(['Cost tree', 'unknown', 'unknown', 'storage']);
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(window.location.hash).toBe(link(['unknown', 'unknown'])));
    await waitFor(() => expect(crumbs()).toEqual(['Cost tree', 'unknown', 'unknown']));
    const nav = within(panel()).getByRole('navigation', { name: 'Breadcrumb' });
    await userEvent.click(within(nav).getByRole('link', { name: 'Cost tree' }));
    await waitFor(() => expect(crumbs()).toEqual(['Cost tree']));
    expect(window.location.hash).toBe('#/explore/icicle/2026-11');
    await userEvent.keyboard('{Escape}');
    expect(window.location.hash).toBe('#/explore/icicle/2026-11');
    expect(back).not.toHaveBeenCalled();
  });

  it('back and forward move between explorer states', async () => {
    await open(link(['prod']));
    goTo(link(['prod', 'web']));
    await waitFor(() => expect(crumbs()).toEqual(['Cost tree', 'prod', 'web']));
    goTo(link(['prod']));
    await waitFor(() => expect(crumbs()).toEqual(['Cost tree', 'prod']));
  });

  it('a month change keeps the focus path, sets document.title and announces it', async () => {
    await open(link(['prod']));
    expect(document.title).toBe('Explore · Icicle · 2026-11');
    expect(live()).toHaveTextContent('Explore · Icicle · 2026-11');
    await userEvent.selectOptions(
      within(panel()).getByRole('combobox', { name: 'Month' }),
      '2026-10',
    );
    await waitFor(() => expect(window.location.hash).toBe(link(['prod'], '2026-10')));
    await waitFor(() => expect(document.title).toBe('Explore · Icicle · 2026-10'));
    expect(live()).toHaveTextContent('Explore · Icicle · 2026-10');
  });

  it('compare mode titles "<B> vs <A>"', async () => {
    await open(link([], '2026-11', { compare: '2026-10' }));
    expect(document.title).toBe('Explore · Icicle · 2026-11 vs 2026-10');
    expect(live()).toHaveTextContent('Explore · Icicle · 2026-11 vs 2026-10');
  });

  it('an unsynced month offers the newest complete month and requests no tree', async () => {
    const fetch = stubFetch(ok);
    renderApp('#/explore/icicle/2026-04/prod');
    expect(
      await within(panel()).findByText(
        /No cost recorded for 2026-04 — synced months: 2026-10 → 2026-12/,
      ),
    ).toBeInTheDocument();
    expect(within(panel()).getByRole('combobox', { name: 'Month' })).toHaveValue('');
    expect(treeUrls(fetch)).toEqual([]);
    await userEvent.click(
      within(panel()).getByRole('button', { name: 'Show newest complete month' }),
    );
    await waitFor(() => expect(window.location.hash).toBe(link(['prod'])));
    expect(await within(details()).findByRole('heading', { level: 2 })).toHaveTextContent('prod');
  });

  it('an unknown path opens the deepest ancestor; a hostile segment stays literal text', async () => {
    await open(link(['prod', 'web', XSS]));
    expect(crumbs()).toEqual(['Cost tree', 'prod', 'web']);
    expect(within(details()).getByRole('heading', { level: 2 })).toHaveTextContent('web');
    expect(live()).toHaveTextContent(`${XSS} has no cost in 2026-11; showing web`);
    expect(document.querySelector('img')).toBeNull();
  });

  it('an unknown resource id is named by its resource name', async () => {
    await open(link(['prod', 'web', 'frontend', VM.replace('vm-1', 'vm-gone')]));
    expect(live()).toHaveTextContent('vm-gone has no cost in 2026-11; showing frontend');
  });

  it.each([
    ['#/explore/pie/2026-11', 'Unknown view "pie"; showing the explorer root'],
    ['#/explore/icicle/2026-11/%E0%A4%A', 'invalid percent-escape; showing the explorer root'],
    ['#/explore/icicle/2026-13', '"2026-13" is not a valid month; showing the explorer root'],
    ['#/explore/icicle//2026-11', 'empty segment; showing the explorer root'],
  ])('malformed %s opens the explorer root with a reason', async (hash, reason) => {
    await open(hash);
    expect(screen.getByRole('tab', { name: 'Explore' })).toHaveAttribute('aria-selected', 'true');
    expect(live()).toHaveTextContent(reason);
    expect(crumbs()).toEqual(['Cost tree']);
    expect(within(panel()).getByRole('combobox', { name: 'Month' })).toHaveValue('2026-11');
  });

  it('a compare pair with A = B opens month mode on B with a reason', async () => {
    await open('#/explore/icicle/2026-10/2026-10/prod');
    expect(live()).toHaveTextContent('Compare needs two different months');
    expect(document.title).toBe('Explore · Icicle · 2026-10');
    expect(crumbs()).toEqual(['Cost tree', 'prod']);
  });

  it('a graph link opens the graph view, not the cost tree', async () => {
    const fetch = stubFetch((url) => (url.startsWith('/api/graph') ? GRAPH_TENANT : ok(url)));
    renderApp('#/explore/graph/2026-11');
    expect(await within(panel()).findByRole('tree', { name: 'Containment' })).toBeInTheDocument();
    expect(within(panel()).getByRole('radio', { name: 'Graph' })).toBeChecked();
    expect(crumbs()).toEqual([
      'Containment',
      `${GRAPH_TENANT.focus.name}${fmtMoney(GRAPH_TENANT.focus.amount, 'EUR')}`,
    ]);
    expect(treeUrls(fetch)).toEqual([]);
  });

  it('no complete month: picker lists months with none selected; canvas states it', async () => {
    const onlyMtd = { environments: [], series: [TREND.series[2]] };
    const fetch = stubFetch((url) => (url.startsWith('/api/trend') ? onlyMtd : TREE));
    renderApp('#/explore');
    expect(await within(panel()).findByText(/No complete month synced — run/)).toHaveTextContent(
      'No complete month synced — run azurecostmap sync --month YYYY-MM',
    );
    const select = within(panel()).getByRole('combobox', { name: 'Month' });
    expect(select).toHaveValue('');
    expect(
      within(select)
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Select a month', '2026-12 (MTD)']);
    expect(treeUrls(fetch)).toEqual([]);
  });

  it('no complete month: an unsynced-month link has no "Show newest" button', async () => {
    const onlyMtd = { environments: [], series: [TREND.series[2]] };
    stubFetch((url) => (url.startsWith('/api/trend') ? onlyMtd : TREE));
    renderApp('#/explore/icicle/2026-04');
    expect(
      await within(panel()).findByText(
        /No cost recorded for 2026-04 — synced months: 2026-12 → 2026-12/,
      ),
    ).toBeInTheDocument();
    expect(
      within(panel()).queryByRole('button', { name: 'Show newest complete month' }),
    ).toBeNull();
  });

  it('no synced month: the picker is empty and the canvas states it', async () => {
    stubFetch((url) => (url.startsWith('/api/trend') ? { environments: [], series: [] } : TREE));
    renderApp('#/explore');
    expect(await within(panel()).findByText(/No complete month synced — run/)).toBeInTheDocument();
    const select = within(panel()).getByRole('combobox', { name: 'Month' });
    expect(within(select).queryAllByRole('option')).toEqual([]);
  });

  it('/api/trend failure: the toolbar shows the error with Retry; no canvas', async () => {
    let fail = true;
    stubFetch((url) => {
      if (url.startsWith('/api/trend') && fail) {
        return { status: 503, body: JSON.stringify({ error: 'neo4j unavailable' }) };
      }
      return ok(url);
    });
    renderApp('#/explore');
    expect(
      await within(panel()).findByText('Failed to load: HTTP 503: neo4j unavailable'),
    ).toBeInTheDocument();
    expect(within(panel()).queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull();
    expect(within(panel()).queryByRole('complementary', { name: 'Details' })).toBeNull();
    fail = false;
    await userEvent.click(within(panel()).getByRole('button', { name: 'Retry' }));
    expect(await within(details()).findByRole('heading', { level: 2 })).toHaveTextContent('Tenant');
  });

  it('no billing currency recorded (404 on every route): the empty state, no error or Retry', async () => {
    const msg = 'no billing currency recorded: run sync --month YYYY-MM';
    stubFetch(() => ({ status: 404, body: JSON.stringify({ error: msg, code: 'no_cost_data' }) }));
    renderApp('#/explore');
    expect(await within(panel()).findByText(/^No cost data synced yet — run/)).toHaveTextContent(
      'No cost data synced yet — run azurecostmap sync --month YYYY-MM',
    );
    expect(within(panel()).queryByText(/failed to load/i)).toBeNull();
    expect(within(panel()).queryByRole('button', { name: 'Retry' })).toBeNull();
    expect(within(panel()).queryByRole('group', { name: /^Icicle of/ })).toBeNull();
    // The graph view shows the same state, not a "Loading…" that never ends.
    goTo('#/explore/graph');
    expect(await within(panel()).findByText(/^No cost data synced yet — run/)).toBeInTheDocument();
    expect(within(panel()).queryByText('Loading…')).toBeNull();
  });

  it('a JPY tree: amounts in whole yen, the tree’s currency in the list header', async () => {
    stubFetch((url) =>
      url.startsWith('/api/tree') ? { ...TREE, billing_currency: 'JPY' } : ok(url),
    );
    renderApp('#/explore/list/2026-11');
    expect(await within(panel()).findByText('JPY', { selector: '.th-amount' })).toBeInTheDocument();
    expect(within(panel()).getByText(/^Root total JP¥[\d,]+ — 2026-11/)).toBeInTheDocument();
  });

  it('/api/tree failure: the canvas shows the error with Retry', async () => {
    stubFetch((url) =>
      url.startsWith('/api/tree')
        ? { status: 500, body: JSON.stringify({ error: 'boom' }) }
        : ok(url),
    );
    renderApp('#/explore');
    expect(await within(panel()).findByText(/Failed to load: HTTP 500: boom/)).toBeInTheDocument();
    expect(within(panel()).getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('leaving the tab hands the document title to the next tab', async () => {
    document.title = 'AzureCostMap';
    await open('#/explore');
    expect(document.title).toBe('Explore · Icicle · 2026-11');
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    await waitFor(() => expect(document.title).toBe('Overview · AzureCostMap'));
  });

  // The focus request is ExploreView's (`clearFocusRequest` when nothing is drawn).
  it('a zoom that lands without a drawing does not steal focus on the next month change', async () => {
    await open(link([]));
    // A zoom (request + hash) that lands on a state with no layout to take the focus.
    act(() => requestFocus(JSON.stringify(['prod'])));
    goTo(link(['prod'], '2026-08'));
    expect(await within(panel()).findByText(/No cost recorded for 2026-08/)).toBeInTheDocument();
    const select = within(panel()).getByRole('combobox', { name: 'Month' });
    select.focus();
    await userEvent.selectOptions(select, '2026-11');
    await waitFor(() => expect(window.location.hash).toBe(link(['prod'])));
    expect(
      await within(panel()).findByRole('group', { name: /^Icicle of prod/ }),
    ).toBeInTheDocument();
    expect(document.activeElement).toBe(select);
  });
});

describe('"Open in List" (formerly the Cost tab link)', () => {
  function listLink(): HTMLElement {
    return within(details()).getByRole('link', { name: 'Open in List' });
  }

  it('month mode: the List view on the same month (month only, not the node)', async () => {
    await open(link(['prod', 'web'], '2026-10'));
    expect(listLink()).toHaveAttribute('href', '#/explore/list/2026-10');
    await userEvent.click(listLink());
    await waitFor(() => expect(window.location.hash).toBe('#/explore/list/2026-10'));
    expect(screen.getByRole('tab', { name: 'Explore' })).toHaveAttribute('aria-selected', 'true');
    expect(within(panel()).getByRole('radio', { name: 'List' })).toBeChecked();
    expect(await within(panel()).findByText('Root total €135.50 — 2026-10')).toBeInTheDocument();
  });

  it('compare mode: the month is B', async () => {
    await open(link(['prod'], '2026-11', { compare: '2026-10' }));
    expect(listLink()).toHaveAttribute('href', '#/explore/list/2026-11');
  });

  it('a swapped compare (A later than B) still links B', async () => {
    await open(link([], '2026-10', { compare: '2026-11' }));
    expect(listLink()).toHaveAttribute('href', '#/explore/list/2026-10');
  });
});

describe('List view (the former Cost tab)', () => {
  const list = (path: string[] = [], month = '2026-11'): string =>
    exploreHash({ view: 'list', month, path });

  async function openList(hash: string): Promise<ReturnType<typeof stubFetch>> {
    const fetch = stubFetch(ok);
    renderApp(hash);
    await within(panel()).findByText(/^Root total/);
    return fetch;
  }

  it('#/explore/list/<month>: the cost table of the toolbar month; no Table toggle, no compare', async () => {
    const fetch = await openList(list([], '2026-10'));
    const p = within(panel());
    expect(treeUrls(fetch)).toEqual(['/api/tree?month=2026-10']);
    expect(p.getByRole('combobox', { name: 'Month' })).toHaveValue('2026-10');
    expect(p.getByText('Root total €135.50 — 2026-10')).toBeInTheDocument();
    expect(p.getByText('Resource group')).toBeInTheDocument();
    expect(p.getByRole('button', { name: 'Toggle Tenant' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(p.queryByRole('button', { name: 'Table' })).toBeNull();
    expect(p.queryByRole('checkbox', { name: 'Compare with' })).toBeNull();
    expect(p.getByRole('button', { name: 'Copy link' })).toBeInTheDocument();
    expect(p.queryByRole('complementary', { name: 'Details' })).toBeNull();
    expect(p.getAllByRole('status')).toHaveLength(1);
    expect(live()).toHaveTextContent('Explore · List · 2026-10');
    expect(document.title).toBe('Explore · List · 2026-10');
  });

  it('the toolbar month picker drives the list', async () => {
    const fetch = await openList(list([], '2026-10'));
    await userEvent.selectOptions(
      within(panel()).getByRole('combobox', { name: 'Month' }),
      '2026-11',
    );
    await waitFor(() => expect(window.location.hash).toBe(list([], '2026-11')));
    expect(await within(panel()).findByText('Root total €135.50 — 2026-11')).toBeInTheDocument();
    expect(treeUrls(fetch)).toContain('/api/tree?month=2026-11');
  });

  it('a focus path opens its rows expanded; names render as text', async () => {
    await openList(list(['prod', 'web', 'frontend', VM]));
    const p = within(panel());
    for (const name of ['prod', 'web', 'frontend']) {
      expect(p.getByRole('button', { name: `Toggle ${name}` })).toHaveAttribute(
        'aria-expanded',
        'true',
      );
    }
    expect(p.getByRole('link', { name: `Explore ${XSS}` })).toBeInTheDocument();
    expect(document.querySelector('img')).toBeNull();
    expect(crumbs()).toEqual(['Cost tree', 'prod', 'web', 'frontend', XSS]);
  });

  it('Esc does not leave the focus path: expansion and the focused twisty stay', async () => {
    await openList(list(['prod', 'web']));
    const frontend = within(panel()).getByRole('button', { name: 'Toggle frontend' });
    await userEvent.click(frontend);
    expect(frontend).toHaveAttribute('aria-expanded', 'true');
    frontend.focus();
    await userEvent.keyboard('{Escape}');
    expect(window.location.hash).toBe(list(['prod', 'web']));
    expect(document.activeElement).toBe(frontend);
    expect(frontend).toHaveAttribute('aria-expanded', 'true');
  });

  it('Expand all / Collapse all', async () => {
    await openList(list());
    const p = within(panel());
    await userEvent.click(p.getByRole('button', { name: 'Expand all' }));
    expect(p.getByRole('button', { name: 'Toggle frontend' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    await userEvent.click(p.getByRole('button', { name: 'Collapse all' }));
    expect(p.queryByRole('button', { name: 'Toggle frontend' })).toBeNull();
    expect(p.getByRole('button', { name: 'Toggle Tenant' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
  });

  it("a row's Explore link opens the icicle on that node", async () => {
    await openList(list(['prod']));
    expect(within(panel()).getByRole('link', { name: 'Explore web' })).toHaveAttribute(
      'href',
      link(['prod', 'web']),
    );
  });

  it('icicle → List keeps month and focus path; compare is dropped; List → Icicle keeps them', async () => {
    await open(link(['prod', 'web'], '2026-11', { compare: '2026-10' }));
    await userEvent.click(within(panel()).getByRole('radio', { name: 'List' }));
    await waitFor(() => expect(window.location.hash).toBe(list(['prod', 'web'])));
    expect(await within(panel()).findByRole('button', { name: 'Toggle web' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    await userEvent.click(within(panel()).getByRole('radio', { name: 'Icicle' }));
    await waitFor(() => expect(window.location.hash).toBe(link(['prod', 'web'])));
  });
});
