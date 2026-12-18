import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { renderApp, stubFetch } from '@/test/renderApp';
import CHANGES from '@/test/fixtures/changes.json';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import UNIFIED from '@/test/fixtures/unified.json';
import indexHtml from '../index.html?raw';

const OVERVIEW_TABLE = 'Monthly amortized cost by environment (EUR)';

function tab(name: string): HTMLElement {
  return screen.getByRole('tab', { name });
}
/** Simulates back/forward: the browser changes the hash and fires hashchange. */
function goTo(hash: string): void {
  act(() => {
    window.location.hash = hash;
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  });
}
function stub(): ReturnType<typeof stubFetch> {
  return stubFetch((url) => {
    if (url.startsWith('/api/tree')) return TREE;
    if (url.startsWith('/api/trend')) return TREND;
    if (url.startsWith('/api/changes')) return CHANGES;
    return UNIFIED;
  });
}
/** Opens the List view of `month` and waits for its table. */
async function list(month = '2026-11'): Promise<ReturnType<typeof stubFetch>> {
  const fetch = stub();
  renderApp(`#/explore/list/${month}`);
  await screen.findByText(/^Root total/);
  return fetch;
}
async function overview(hash = '#/overview'): Promise<ReturnType<typeof stubFetch>> {
  const fetch = stub();
  renderApp(hash);
  await screen.findByText(OVERVIEW_TABLE);
  return fetch;
}
function treeCalls(fetch: ReturnType<typeof stubFetch>): number {
  return fetch.mock.calls.filter((c) => String(c[0]).startsWith('/api/tree')).length;
}

describe('App shell', () => {
  it.each(['', '#', '#/'])('an empty hash (%j) opens Overview, the main page', async (hash) => {
    await overview(hash);
    expect(tab('Overview')).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tabpanel', { name: 'Overview' })).toBeVisible();
    await waitFor(() => expect(document.title).toBe('Overview · AzureCostMap'));
  });

  it('a former #/cost link opens Overview; the Cost tab is gone', async () => {
    await overview('#/cost/2026-11');
    expect(tab('Overview')).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByRole('tab', { name: 'Cost' })).toBeNull();
    expect(screen.queryByRole('tab', { name: 'Trends' })).toBeNull();
  });

  it('WAI-ARIA tabs, one tab stop, arrows wrap', async () => {
    await overview();
    expect(screen.getAllByRole('tab').map((t) => t.textContent)).toEqual([
      'Overview',
      'Optimization',
      'Explore',
    ]);
    expect(tab('Overview')).toHaveAttribute('aria-selected', 'true');
    expect(tab('Overview')).toHaveAttribute('tabindex', '0');
    expect(tab('Optimization')).toHaveAttribute('tabindex', '-1');
    expect(tab('Explore')).toHaveAttribute('tabindex', '-1');
    expect(tab('Overview')).toHaveAttribute('aria-controls', 'panel-overview');

    tab('Overview').focus();
    await userEvent.keyboard('{ArrowLeft}');
    await waitFor(() => expect(tab('Explore')).toHaveAttribute('aria-selected', 'true'));
    expect(tab('Explore')).toHaveFocus();
    expect(tab('Explore')).toHaveAttribute('tabindex', '0');
    expect(tab('Overview')).toHaveAttribute('tabindex', '-1');
    await userEvent.keyboard('{ArrowRight}');
    await waitFor(() => expect(tab('Overview')).toHaveAttribute('aria-selected', 'true'));
    expect(tab('Overview')).toHaveFocus();
  });

  it("each tab's controls show only on that tab", async () => {
    await overview();
    expect(screen.queryByLabelText('Kind')).toBeNull();
    await userEvent.click(tab('Optimization'));
    expect(await screen.findByLabelText('Kind')).toBeInTheDocument();
    await userEvent.click(tab('Overview'));
    await waitFor(() => expect(screen.queryByLabelText('Kind')).toBeNull());
  });

  it('panels mount on first visit, then stay mounted and hidden; List expansion survives', async () => {
    const fetch = await list();
    // A hidden panel has no accessible name, so it is looked up by its static id.
    const opt = document.getElementById('panel-optimization');
    expect(opt).not.toBeVisible();
    expect(opt).toBeEmptyDOMElement();

    await userEvent.click(screen.getByRole('button', { name: 'Toggle prod' }));
    await userEvent.click(tab('Optimization'));
    await waitFor(() => expect(opt).toBeVisible());
    expect(opt).not.toBeEmptyDOMElement();
    const explore = document.getElementById('panel-explore');
    expect(explore).not.toBeVisible();

    await userEvent.click(tab('Explore'));
    await waitFor(() => expect(explore).toBeVisible());
    expect(opt).not.toBeVisible();
    expect(opt).not.toBeEmptyDOMElement();
    expect(screen.getByRole('button', { name: 'Toggle prod' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(treeCalls(fetch)).toBe(1);
    expect(fetch).toHaveBeenCalledWith('/api/recommendations/unified');
  });

  it('the List view announces through the explorer status line', async () => {
    await list();
    const live = within(screen.getByRole('tabpanel', { name: 'Explore' })).getByRole('status');
    expect(live).toHaveAttribute('aria-live', 'polite');
    expect(live).toHaveTextContent('Explore · List · 2026-11');
  });

  it('back/forward restore the tab and the month', async () => {
    const fetch = await list('2026-11');
    goTo('#/overview');
    expect(tab('Overview')).toHaveAttribute('aria-selected', 'true');
    goTo('#/explore/list/2026-10');
    expect(tab('Explore')).toHaveAttribute('aria-selected', 'true');
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/tree?month=2026-10'));
    expect(screen.getByLabelText('Month')).toHaveValue('2026-10');
    goTo('#/explore/list/2026-11');
    expect(screen.getByLabelText('Month')).toHaveValue('2026-11');
  });

  it('a malformed hash falls back to #/overview', async () => {
    await overview('#/no-such-tab/%%');
    expect(tab('Overview')).toHaveAttribute('aria-selected', 'true');
  });

  it('a deep-linked month survives a tab round-trip', async () => {
    const fetch = await list('2026-10');
    await userEvent.click(tab('Optimization'));
    await userEvent.click(tab('Explore'));
    expect(window.location.hash).toBe('#/explore/list/2026-10');
    expect(screen.getByLabelText('Month')).toHaveValue('2026-10');
    expect(treeCalls(fetch)).toBe(1);
  });

  it('index.html carries the data: favicon and the static shell title', () => {
    expect(indexHtml).toContain('<link rel="icon" href="data:," />');
    expect(indexHtml).toContain('<title>AzureCostMap — where the money goes</title>');
  });
});
