// Automated accessibility audit over every tab and explorer view. It
// does not replace the keyboard-only browser walk; it pins what jsdom can see: accessible names,
// one tab stop per composite, no focusable content under role="img", and a text twin per chart.
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import TENANT from '@/test/fixtures/graph/graph-tenant.json';
import SUB from '@/test/fixtures/graph/graph-subscription.json';
import RG from '@/test/fixtures/graph/graph-rg-of-vm.json';
import VM from '@/test/fixtures/graph/graph-vm.json';
import CHANGES from '@/test/fixtures/changes.json';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import UNIFIED from '@/test/fixtures/unified.json';

const HOODS: Record<string, FakeResponse> = {
  '': TENANT,
  [SUB.focus.id]: SUB,
  [RG.focus.id]: RG,
  [VM.focus.id]: VM,
};

function respond(url: string): FakeResponse {
  if (url.startsWith('/api/trend')) return TREND;
  if (url.startsWith('/api/tree')) return TREE;
  if (url.startsWith('/api/recommendations')) return UNIFIED;
  if (url.startsWith('/api/changes')) return CHANGES;
  if (url.startsWith('/api/graph')) {
    const node = new URLSearchParams(url.slice(url.indexOf('?') + 1)).get('node') ?? '';
    return HOODS[node] ?? { status: 404, body: '{"error":"node not found"}' };
  }
  return { status: 500, body: '{"error":"unexpected"}' };
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
  stubFetch(respond);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const INTERACTIVE = [
  'button',
  'link',
  'radio',
  'checkbox',
  'combobox',
  'textbox',
  'tab',
  'treeitem',
];
const FOCUSABLE = 'a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])';

function shownPanel(): HTMLElement {
  const p = screen.getAllByRole('tabpanel').find((el) => !el.hidden);
  if (!p) throw new Error('no shown panel');
  return p;
}

/** The checks every view passes. */
function audit(): void {
  // 1. Every control has an accessible name.
  for (const role of INTERACTIVE)
    for (const el of screen.queryAllByRole(role)) expect(el).toHaveAccessibleName();
  // 2. One tab stop in the tablist (WAI-ARIA tabs).
  const tabs = screen.getAllByRole('tab');
  expect(tabs.filter((t) => t.tabIndex === 0)).toHaveLength(1);
  // 3. A role="img" never hides focusable children.
  for (const img of screen.queryAllByRole('img')) expect(img.querySelector(FOCUSABLE)).toBeNull();
  // 4. Exactly one role="status" per panel.
  expect(within(shownPanel()).getAllByRole('status')).toHaveLength(1);
}

describe('accessibility audit', () => {
  it('Explore list: names, one tab stop, the tree is a text table', async () => {
    renderApp('#/explore/list/2026-11');
    await screen.findByText(/^Root total/);
    audit();
    expect(
      within(shownPanel()).getAllByRole('button', { name: /^Toggle / }).length,
    ).toBeGreaterThan(0);
    // Fully expanded, down to the meter rows.
    await userEvent.click(screen.getByRole('button', { name: 'Expand all' }));
    expect(shownPanel().querySelectorAll('.row[data-level="meter"]').length).toBeGreaterThan(0);
    audit();
  });

  it('Explore icicle at a category focus: the meters, one tab stop, a table twin', async () => {
    renderApp(
      `#/explore/icicle/2026-11/prod/web/frontend/${encodeURIComponent(TREE.children[0]?.children[0]?.children[0]?.children[0]?.id ?? '')}/compute`,
    );
    const chart = await within(shownPanel()).findByRole('group', { name: /^Icicle of compute/ });
    const stops = [...chart.querySelectorAll<HTMLElement>('[tabindex]')].filter(
      (e) => e.tabIndex === 0,
    );
    expect(stops).toHaveLength(1);
    const table = within(shownPanel()).getByRole('table', { name: 'Nodes at this level' });
    expect(within(table).getByRole('link', { name: 'D2s v5' })).toBeInTheDocument();
    // The untrusted meter name is literal text in the explorer too.
    expect(
      within(table).getByRole('link', { name: '<img src=x onerror=alert(1)>' }),
    ).toBeInTheDocument();
    expect(shownPanel().querySelector('img')).toBeNull();
    audit();
  });

  it('Optimization: names and one status line', async () => {
    renderApp('#/optimization');
    await waitFor(() =>
      expect(within(shownPanel()).getByRole('status')).not.toHaveTextContent(/^Loading/),
    );
    audit();
  });

  it('Overview: the static chart is role="img" with a table twin', async () => {
    renderApp('#/overview');
    const img = await within(shownPanel()).findByRole('img');
    expect(img).toHaveAccessibleName();
    expect(within(shownPanel()).getByRole('table')).toBeInTheDocument();
    audit();
  });

  it('Explore icicle: one roving tab stop, a level table twin', async () => {
    renderApp('#/explore/icicle/2026-11');
    const chart = await within(shownPanel()).findByRole('group', { name: /^Icicle of/ });
    const stops = [...chart.querySelectorAll<HTMLElement>('[tabindex]')].filter(
      (e) => e.tabIndex === 0,
    );
    expect(stops).toHaveLength(1);
    expect(
      within(shownPanel()).getByRole('table', { name: 'Nodes at this level' }),
    ).toBeInTheDocument();
    audit();
  });

  it('Explore graph: the outline is a tree with one tab stop; the canvas is keyboard-inert', async () => {
    renderApp('#/explore/graph/2026-11');
    const tree = await within(shownPanel()).findByRole('tree', { name: 'Containment' });
    const items = within(tree).getAllByRole('treeitem');
    expect(items.filter((i) => i.tabIndex === 0)).toHaveLength(1);
    const canvas = within(shownPanel()).getByRole('group', { name: 'Graph canvas' });
    // Only React Flow's own zoom buttons are focusable in the canvas (nodes and edges are not).
    for (const el of canvas.querySelectorAll<HTMLElement>(FOCUSABLE))
      expect(el.closest('.react-flow__controls, .react-flow__attribution')).not.toBeNull();
    audit();
  });
});

/** One line per tree item: indent by aria-level, then role, name and state. */
function a11yTree(tree: HTMLElement): string {
  return within(tree)
    .getAllByRole('treeitem')
    .map((i) => {
      const level = Number(i.getAttribute('aria-level'));
      const exp = i.getAttribute('aria-expanded');
      const state = [
        exp === null ? null : exp === 'true' ? 'expanded' : 'collapsed',
        i.getAttribute('aria-selected') === 'true' ? 'selected' : null,
        i.tabIndex === 0 ? 'tabstop' : null,
      ]
        .filter(Boolean)
        .join(', ');
      const name = i.getAttribute('aria-label') ?? i.textContent ?? '';
      return `${'  '.repeat(level - 1)}treeitem "${name}"${state ? ` [${state}]` : ''}`;
    })
    .join('\n');
}

describe('graph outline accessibility tree', () => {
  it('every item has a level, a name and, when expandable, aria-expanded; the dump is recorded', async () => {
    renderApp('#/explore/graph/2026-11');
    const tree = await within(shownPanel()).findByRole('tree', { name: 'Containment' });
    const tenant = within(tree).getAllByRole('treeitem')[0];
    if (!tenant) throw new Error('no tenant item');
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await within(tree).findByRole('treeitem', { name: new RegExp(`^${RG.focus.name},`) });
    const items = within(tree).getAllByRole('treeitem');
    for (const i of items) {
      expect(Number(i.getAttribute('aria-level'))).toBeGreaterThanOrEqual(1);
      expect(i).toHaveAccessibleName();
    }
    expect(items.filter((i) => i.tabIndex === 0)).toHaveLength(1);
    const dump = a11yTree(tree);
    // The shape: tenant at level 1 expanded, its subscriptions at level 2, the expanded one's RGs
    // at level 3.
    expect(dump.split('\n')[0]).toMatch(/^treeitem ".+" \[expanded/);
    expect(dump).toMatch(/\n {2}treeitem ".+" \[expanded, selected, tabstop\]/);
    expect(dump).toMatch(/\n {4}treeitem "/);
    expect(dump.split('\n')).toHaveLength(items.length);
    expect(dump).toMatchSnapshot();
  });
});
