import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { notSynced } from '@/test/notSynced';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import type { TreeNode } from '@/types/api';

// The List view is the former Cost tab, moved into the explorer. Month, loading and error states are the explorer's
// (ExploreView.test.tsx); this file covers the table itself.
const IMG = '<img src=x onerror=alert(1)>';
const LONG = TREE.children[1]?.children[0]?.children[0]?.children[0]?.name ?? '';

const respond =
  (tree: unknown = TREE) =>
  (url: string): FakeResponse =>
    url.startsWith('/api/trend') ? TREND : tree;

function listPanel(): HTMLElement {
  return screen.getByRole('tabpanel', { name: 'Explore' });
}
function rowOf(name: string, index = 0): HTMLElement {
  const label = screen.getAllByText(name, { selector: '.label' })[index];
  const row = label?.closest('.row');
  if (!(row instanceof HTMLElement)) throw new Error(`no row for ${name}`);
  return row;
}
function twisty(name: string, index = 0): HTMLElement {
  const b = screen.getAllByRole('button', { name: `Toggle ${name}` })[index];
  if (!b) throw new Error(`no twisty for ${name}`);
  return b;
}
async function loaded(month = '2026-11', tree: unknown = TREE): Promise<void> {
  stubFetch(respond(tree));
  renderApp(`#/explore/list/${month}`);
  await screen.findByText(/^Root total/);
}
async function expandAll(): Promise<void> {
  await userEvent.click(screen.getByRole('button', { name: 'Expand all' }));
}

describe('fixture', () => {
  it('conserves: Σ children = parent at every level', () => {
    const walk = (n: TreeNode): void => {
      const kids = n.children ?? [];
      if (kids.length === 0) return;
      const sum = kids.reduce((s, k) => s + k.amount, 0);
      expect(Math.abs(sum - n.amount)).toBeLessThanOrEqual(0.01);
      kids.forEach(walk);
    };
    walk(TREE);
  });
});

describe('List view (the former Cost tab)', () => {
  it('"Loading M…", then the root total equal to /api/tree root', async () => {
    stubFetch(respond());
    renderApp('#/explore/list/2026-11');
    expect(await within(listPanel()).findByText('Loading 2026-11…')).toBeInTheDocument();
    expect(await screen.findByText('Root total €135.50 — 2026-11')).toBeInTheDocument();
    expect(within(rowOf('Tenant')).getByText('€135.50')).toBeInTheDocument();
  });

  it('row fields, level chips and % of parent', async () => {
    await loaded();
    const root = rowOf('Tenant');
    expect(root.querySelector('.lvl')).toBeNull(); // no chip on tenant
    expect(root.querySelector('.pct')).toHaveTextContent(/^$/); // blank on the root
    const env = rowOf('prod');
    expect(within(env).getByText('environment')).toHaveClass('lvl');
    expect(env.querySelector('.pct')).toHaveTextContent('84.9%');
    expect(rowOf('unknown').querySelector('.lvl')).toHaveClass('lvl-unknown');

    await expandAll();
    const vm = rowOf(IMG);
    expect(vm.querySelector('.lvl')).toBeNull(); // no chip on resource
    expect(vm.querySelector('.type')).toHaveTextContent('microsoft.compute/virtualmachines');
    expect(vm.querySelector('.rg')).toHaveTextContent('rg-web');
    expect(vm.querySelector('.amount')).toHaveTextContent('€100.00');
    expect(vm.querySelector('.pct')).toHaveTextContent('87.0%');
    const cat = rowOf('compute');
    expect(within(cat).getByText('category')).toHaveClass('lvl', 'lvl-category');
    expect(cat.querySelector('.type')).toHaveTextContent(/^$/);
    // A €0 category has no pct on the wire (Go omitempty): blank.
    expect(rowOf('storage').querySelector('.pct')).toHaveTextContent(/^$/);
  });

  it('label, type and RG tooltips', async () => {
    await loaded();
    await expandAll();
    expect(rowOf(IMG).querySelector('.label')).toHaveAttribute(
      'title',
      `${IMG}  (microsoft.compute/virtualmachines)`,
    );
    expect(rowOf('prod').querySelector('.label')).toHaveAttribute('title', 'prod');
    expect(rowOf(IMG).querySelector('.type')).toHaveAttribute(
      'title',
      'microsoft.compute/virtualmachines',
    );
    expect(rowOf(IMG).querySelector('.rg')).toHaveAttribute('title', 'rg-web');
    expect(rowOf('prod').querySelector('.rg')).toHaveAttribute('title', '');
  });

  it('root expanded, depth ≥ 1 collapsed, twisty button, aria-hidden leaf', async () => {
    await loaded();
    expect(twisty('Tenant')).toHaveAttribute('aria-expanded', 'true');
    expect(twisty('Tenant')).toHaveTextContent('▾');
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
    expect(twisty('prod')).toHaveTextContent('▸');
    expect(screen.queryByText('web', { selector: '.label' })).toBeNull();
    await expandAll();
    // A meter is the leaf; its category now has a twisty.
    expect(twisty('compute')).toHaveAttribute('aria-expanded', 'true');
    const leaf = rowOf('D2s v5').querySelector('.twisty');
    expect(leaf?.tagName).toBe('SPAN');
    expect(leaf).toHaveAttribute('aria-hidden', 'true');
    expect(leaf).toHaveTextContent('•');
  });

  it('a row click toggles; a twisty click toggles exactly once', async () => {
    await loaded();
    await userEvent.click(rowOf('prod'));
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText('web', { selector: '.label' })).toBeInTheDocument();
    await userEvent.click(twisty('prod'));
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
    await userEvent.click(twisty('prod'));
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'true');
    // Keyboard path: the twisty is a real button.
    twisty('prod').focus();
    await userEvent.keyboard('{Enter}');
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
  });

  it("Expand all / Collapse all; collapse never folds the root's children", async () => {
    await loaded();
    await expandAll();
    expect(screen.getAllByText('compute', { selector: '.label' })).toHaveLength(1);
    expect(twisty('web')).toHaveAttribute('aria-expanded', 'true');
    await userEvent.click(screen.getByRole('button', { name: 'Collapse all' }));
    expect(twisty('Tenant')).toHaveAttribute('aria-expanded', 'true');
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByText('web', { selector: '.label' })).toBeNull();
  });

  it('a €0 category leaf is muted', async () => {
    await loaded();
    await expandAll();
    expect(rowOf('storage')).toHaveClass('zero');
    expect(rowOf('compute')).not.toHaveClass('zero');
  });

  it('a month change (toolbar picker) resets expansion, also back to a cached month', async () => {
    await loaded('2026-11');
    await userEvent.click(twisty('prod'));
    const month = within(listPanel()).getByRole('combobox', { name: 'Month' });
    await userEvent.selectOptions(month, '2026-10');
    expect(await screen.findByText('Root total €135.50 — 2026-10')).toBeInTheDocument();
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
    await userEvent.click(twisty('prod'));
    await userEvent.selectOptions(month, '2026-11');
    expect(await screen.findByText('Root total €135.50 — 2026-11')).toBeInTheDocument();
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
  });

  it('static texts, column headers and page title', async () => {
    await loaded();
    expect(
      screen.getByText(
        'Amortized view — reservation cost is spread onto its consumers; each resource expands into its cost categories (compute / storage / network / other / reservation), and each category into its meters.',
      ),
    ).toBeInTheDocument();
    const head = listPanel().querySelector('.tree-head');
    expect([...(head?.children ?? [])].map((c) => c.textContent)).toEqual([
      'Node',
      'Type',
      'Resource group',
      'EUR',
      '% of parent',
    ]);
    expect(document.title).toBe('Explore · List · 2026-11');
  });

  it('an untrusted name renders as literal text, in the label and tooltips', async () => {
    await loaded();
    await expandAll();
    // The resource and, below its compute category, a meter of the same name.
    const labels = screen.getAllByText(IMG, { selector: '.label' });
    expect(labels.map((l) => l.closest('.row')?.getAttribute('data-level'))).toEqual([
      'resource',
      'meter',
    ]);
    expect(screen.getByRole('button', { name: `Toggle ${IMG}` })).toBeInTheDocument();
    expect(document.querySelector('img')).toBeNull();
  });

  it('a long unicode name renders in full (truncation is CSS only)', async () => {
    await loaded();
    await expandAll();
    const label = screen.getByText(LONG, { selector: '.label' });
    expect(label).toHaveAttribute('title', `${LONG}  (microsoft.storage/storageaccounts)`);
  });

  it('two same-name resources stay two rows, keyed by id', async () => {
    await loaded();
    await expandAll();
    const rows = screen.getAllByText('disk-shared', { selector: '.label' });
    expect(rows).toHaveLength(2);
    expect(rowOf('disk-shared', 0).querySelector('.rg')).toHaveTextContent('rg-web');
    expect(rowOf('disk-shared', 1).querySelector('.rg')).toHaveTextContent('rg-data');
    // Toggling one never toggles the other.
    await userEvent.click(twisty('disk-shared', 1));
    expect(twisty('disk-shared', 0)).toHaveAttribute('aria-expanded', 'true');
    expect(twisty('disk-shared', 1)).toHaveAttribute('aria-expanded', 'false');
  });
});

describe('meters under each category', () => {
  /** The meter rows directly under a category row, in order: [name, EUR, %, chip]. */
  function metersOf(category: HTMLElement): string[][] {
    const kids = category.nextElementSibling;
    if (!kids?.classList.contains('children')) return [];
    return [...kids.children].map((c) => {
      const row = c.querySelector('.row');
      return ['.label', '.amount', '.pct', '.lvl'].map(
        (s) => row?.querySelector(s)?.textContent ?? '',
      );
    });
  }

  it('a category expands to its meters: € desc, €0 last, prefix only on the repeated name', async () => {
    await loaded();
    await expandAll();
    expect(metersOf(rowOf('compute'))).toEqual([
      ['D2s v5', '€40.00', '66.7%', 'meter'],
      ['Standard · Data Transfer Out', '€12.00', '20.0%', 'meter'],
      ['Premium · Data Transfer Out', '€5.00', '8.3%', 'meter'],
      [IMG, '€3.00', '5.0%', 'meter'],
      ['IP Address Hours', '€0.00', '', 'meter'],
    ]);
    // The €0 meter is kept, muted like a €0 category.
    expect(rowOf('IP Address Hours')).toHaveClass('zero');
    expect(rowOf('D2s v5')).not.toHaveClass('zero');
  });

  it('conservation: the meters shown under every category sum to it', async () => {
    await loaded();
    await expandAll();
    const amount = (s: string): number => Number(s.replace(/[€,]/g, ''));
    const cats = [...document.querySelectorAll<HTMLElement>('.row[data-level="category"]')];
    expect(cats).toHaveLength(6);
    for (const cat of cats) {
      const sum = metersOf(cat).reduce((s, m) => s + amount(m[1] ?? ''), 0);
      expect(Math.abs(sum - amount(cat.querySelector('.amount')?.textContent ?? ''))).toBeLessThan(
        0.01,
      );
    }
  });

  it('a single meter, a no-meter row and the reservation child, said in text', async () => {
    await loaded();
    await expandAll();
    expect(metersOf(rowOf('reservation'))).toEqual([
      ['Reservation · Standard_D2s_v5', '€40.00', '100.0%', 'amortized reservation'],
    ]);
    expect(metersOf(rowOf('storage', 1))).toEqual([
      ['P10 LRS Disk', '€7.00', '70.0%', 'meter'],
      ['(no meter reported)', '€3.00', '30.0%', 'meter'],
    ]);
    expect(metersOf(rowOf('storage', 2))).toEqual([['P10 LRS Disk', '€5.00', '100.0%', 'meter']]);
  });

  it('the keyboard reaches a meter: Tab to the category twisty, Enter opens it', async () => {
    await loaded();
    for (const name of ['prod', 'web', 'frontend', IMG]) await userEvent.click(twisty(name));
    expect(screen.queryByText('D2s v5', { selector: '.label' })).toBeNull();
    twisty('compute').focus();
    await userEvent.keyboard('{Enter}');
    expect(twisty('compute')).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText('D2s v5', { selector: '.label' })).toBeVisible();
  });

  it('a meter row links to the explorer by its stable key, not its label', async () => {
    await loaded();
    await expandAll();
    const link = screen.getByRole('link', { name: 'Explore Standard · Data Transfer Out' });
    expect(link.getAttribute('href')).toMatch(
      /\/compute\/meter%1FStandard%1FData%20Transfer%20Out$/,
    );
  });

  it('a month stored before meter detail says so once; categories are leaves, no error', async () => {
    await loaded('2026-11', notSynced(TREE));
    expect(within(listPanel()).getAllByText(/Meter detail not synced for 2026-11/)).toHaveLength(1);
    expect(within(listPanel()).getByRole('status')).not.toHaveClass('error');
    await expandAll();
    expect(rowOf('compute').querySelector('.twisty')?.tagName).toBe('SPAN');
    expect(screen.queryByText('D2s v5', { selector: '.label' })).toBeNull();
  });

  it('a meter name with a lone surrogate renders; its Explore link opens the category', async () => {
    const bad = structuredClone(TREE) as TreeNode;
    const compute = bad.children?.[0]?.children?.[0]?.children?.[0]?.children?.[0]?.children?.[0];
    const first = compute?.children?.[0];
    if (!first) throw new Error('no meter');
    first.name = '\uD800x';
    first.meter = '\uD800x';
    await loaded('2026-11', bad);
    await expandAll();
    const link = screen.getByRole('link', { name: 'Explore \uD800x' });
    expect(link.getAttribute('href')).toMatch(/%2Fvm-1\/compute$/);
  });

  it('a synced month shows no note', async () => {
    await loaded();
    expect(screen.queryByText(/Meter detail not synced/)).toBeNull();
  });
});

describe('Explore links on List rows', () => {
  const VM_SEG =
    '%2Fsubscriptions%2F00000000-0000-0000-0000-000000000001%2Fresourcegroups%2Frg-web%2Fproviders%2Fmicrosoft.compute%2Fvirtualmachines%2Fvm-1';

  function exploreLink(name: string, index = 0): HTMLElement {
    const a = screen.getAllByRole('link', { name: `Explore ${name}` })[index];
    if (!a) throw new Error(`no Explore link for ${name}`);
    return a;
  }

  it('each row links to the icicle for the same month, focused on that node by explorer key', async () => {
    await loaded();
    await expandAll();
    expect(exploreLink('Tenant')).toHaveAttribute('href', '#/explore/icicle/2026-11');
    expect(exploreLink('prod')).toHaveAttribute('href', '#/explore/icicle/2026-11/prod');
    // A resource segment is its ARM id, percent-encoded; its categories sit below it.
    expect(exploreLink(IMG)).toHaveAttribute(
      'href',
      `#/explore/icicle/2026-11/prod/web/frontend/${VM_SEG}`,
    );
    expect(exploreLink('compute')).toHaveAttribute(
      'href',
      `#/explore/icicle/2026-11/prod/web/frontend/${VM_SEG}/compute`,
    );
    // Same-name resources link to distinct ids.
    const disks = screen.getAllByRole('link', { name: 'Explore disk-shared' });
    expect(disks.map((a) => a.getAttribute('href')?.split('%2F')[4])).toEqual([
      'rg-web',
      'rg-data',
    ]);
    // Every row's link is its visible text "Explore" with the name in its accessible name.
    expect(exploreLink('prod')).toHaveTextContent(/^Explore$/);
  });

  it('the month follows the hash', async () => {
    await loaded('2026-10');
    expect(exploreLink('prod')).toHaveAttribute('href', '#/explore/icicle/2026-10/prod');
  });

  it('following a link opens the icicle on that node', async () => {
    await loaded();
    await userEvent.click(exploreLink('prod'));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11/prod'));
    expect(within(listPanel()).getByRole('radio', { name: 'Icicle' })).toBeChecked();
  });

  it('activating the link never toggles the row', async () => {
    await loaded();
    const onClick = vi.fn((e: MouseEvent) => e.preventDefault());
    const link = exploreLink('prod');
    link.addEventListener('click', onClick);
    link.focus();
    await userEvent.keyboard('{Enter}');
    expect(onClick).toHaveBeenCalledTimes(1);
    expect(twisty('prod')).toHaveAttribute('aria-expanded', 'false');
  });
});
