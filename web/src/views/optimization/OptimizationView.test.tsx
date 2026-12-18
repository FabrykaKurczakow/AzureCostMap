import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import AKS from '@/test/fixtures/aks.json';
import CHANGES from '@/test/fixtures/changes.json';
import EVIDENCE from '@/test/fixtures/evidence.json';
import FINDINGS from '@/test/fixtures/findings.json';
import RETIER from '@/test/fixtures/retier.json';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';
import UNIFIED from '@/test/fixtures/unified.json';
import UTILISATION from '@/test/fixtures/utilisation.json';

const IMG = '<img src=x onerror=alert(1)>';
const SUB1 = '00000000-0000-0000-0000-000000000001';
const SUB2 = '00000000-0000-0000-0000-000000000002';
const VM = `/subscriptions/${SUB1}/resourceGroups/rg-web/providers/Microsoft.Compute/virtualMachines/${IMG}`;
const DISKS = `/subscriptions/${SUB1}/resourceGroups/rg-01/providers/Microsoft.Compute/disks`;
const EMPTY = { unevaluated: false, items: [] };

/** Routes /api/tree to the tree fixture and every recommendations URL to `recs(url)`. */
function stub(recs: (url: string) => FakeResponse = () => UNIFIED): ReturnType<typeof stubFetch> {
  return stubFetch((url) => {
    if (url.startsWith('/api/tree')) return TREE;
    if (url.startsWith('/api/trend')) return TREND;
    if (url.startsWith('/api/reservations/utilisation')) return UTILISATION;
    if (url.startsWith('/api/changes')) return CHANGES;
    return recs(url);
  });
}
/**
 * The unified fixture for the unified route, `body` for every per-kind route: an EUR envelope
 * whose foreign and context buckets are [] unless `body` sets them.
 */
function kinds(body: Record<string, unknown>): (url: string) => FakeResponse {
  const kind = { billing_currency: 'EUR', foreign_items: [], context_items: [], ...body };
  return (url) => (url.startsWith('/api/recommendations/unified') ? UNIFIED : kind);
}
function recCalls(fetch: ReturnType<typeof stubFetch>): string[] {
  return fetch.mock.calls.map((c) => String(c[0])).filter((u) => u.startsWith('/api/rec'));
}
function panel(): HTMLElement {
  return screen.getByRole('tabpanel', { name: 'Optimization' });
}
function status(): HTMLElement {
  return within(panel()).getByRole('status');
}
function age(): HTMLElement | null {
  return document.querySelector('.controls .age');
}
function rowOf(name: string): HTMLElement {
  const row = screen.getByText(name, { selector: '.label' }).closest('.row');
  if (!(row instanceof HTMLElement)) throw new Error(`no row for ${name}`);
  return row;
}
function findingOf(name: string): HTMLElement {
  const row = within(panel()).getByText(name, { selector: '.f-name' }).closest('.finding');
  if (!(row instanceof HTMLElement)) throw new Error(`no finding for ${name}`);
  return row;
}
async function open(
  hash: string,
  recs?: (url: string) => FakeResponse,
): Promise<ReturnType<typeof stubFetch>> {
  const fetch = stub(recs);
  renderApp(hash);
  await waitFor(() => expect(status()).not.toHaveTextContent('Loading…'));
  await waitFor(() => expect(recCalls(fetch).length).toBeGreaterThan(0));
  return fetch;
}
function goTo(hash: string): void {
  act(() => {
    window.location.hash = hash;
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  });
}

describe('Optimization tab', () => {
  it('kind options; disk-retier replaces the two old disk kinds', async () => {
    await open('#/optimization');
    const options = within(screen.getByLabelText('Kind')).getAllByRole('option');
    expect(options.map((o) => [o.getAttribute('value'), o.textContent])).toEqual([
      ['all', 'All (unified)'],
      ['reservation-waste', 'Reservation waste'],
      ['reservation-resource', 'Under-reserved'],
      ['orphan', 'Orphans'],
      ['disk-retier', 'Disk re-tier'],
    ]);
  });

  it('each kind fetches its endpoint; stale adds include_stale=true', async () => {
    const fetch = await open('#/optimization', kinds(EMPTY));
    const kind = screen.getByLabelText('Kind');
    for (const k of ['reservation-waste', 'reservation-resource', 'orphan', 'disk-retier']) {
      await userEvent.selectOptions(kind, k);
      await waitFor(() => expect(status()).toHaveTextContent('evaluated — no findings.'));
    }
    await userEvent.click(screen.getByLabelText('include stale'));
    await waitFor(() =>
      expect(window.location.hash).toBe('#/optimization/disk-retier/stale/nonzero'),
    );
    await userEvent.selectOptions(kind, 'orphan');
    await userEvent.selectOptions(kind, 'all');
    await waitFor(() => expect(recCalls(fetch)).toHaveLength(8));
    expect(recCalls(fetch)).toEqual([
      '/api/recommendations/unified',
      '/api/recommendations/reservation-waste',
      '/api/recommendations/reservation-resource',
      '/api/recommendations?kind=orphan',
      '/api/recommendations/disk-retier',
      '/api/recommendations/disk-retier?include_stale=true',
      '/api/recommendations?kind=orphan&include_stale=true',
      '/api/recommendations/unified?include_stale=true',
    ]);
  });

  it('reservation waste alone carries the utilisation disclosure, even with no findings', async () => {
    const fetch = await open('#/optimization/reservation-waste/current', kinds(EMPTY));
    await within(panel()).findByRole('table', { hidden: true, name: /utilisation by month/i });
    expect(
      within(panel()).getByText('Utilisation by month').closest('details'),
    ).not.toHaveAttribute('open');
    expect(fetch).toHaveBeenCalledWith('/api/reservations/utilisation');
    await userEvent.selectOptions(screen.getByLabelText('Kind'), 'orphan');
    await waitFor(() => expect(within(panel()).queryByText('Utilisation by month')).toBeNull());
  });

  it('reservation waste shows the summary line, untouched by the stale and €0 toggles, from one fetch', async () => {
    const fetch = await open('#/optimization/reservation-waste/current', kinds(EMPTY));
    const line = 'In 2026-11: 2 reservations · €180.00 bought · 50.0% used · €89.90 wasted';
    expect(await within(panel()).findByText(line)).toBeInTheDocument();
    await userEvent.click(screen.getByLabelText('include stale'));
    await userEvent.click(screen.getByLabelText('show zero-saving findings'));
    await waitFor(() =>
      expect(window.location.hash).toBe('#/optimization/reservation-waste/stale/all'),
    );
    await waitFor(() => expect(status()).toHaveTextContent('evaluated — no findings.'));
    expect(within(panel()).getByText(line)).toBeInTheDocument();
    // The summary and the utilisation table share one query.
    expect(
      fetch.mock.calls.filter((c) => String(c[0]) === '/api/reservations/utilisation'),
    ).toHaveLength(1);
    await userEvent.selectOptions(screen.getByLabelText('Kind'), 'orphan');
    await waitFor(() => expect(within(panel()).queryByText(line)).toBeNull());
  });

  it('low-use reservation waste rows carry a "Low use" chip; others and rows filed before the key none', async () => {
    const waste = EVIDENCE.items.find((i) => i.kind === 'reservation-waste');
    if (!waste) throw new Error('fixture');
    const id = waste.target_resource_id;
    const low = {
      ...waste,
      target_resource_id: `${id}-low`,
      detail: { ...waste.detail, low_use: true },
    };
    const ok = {
      ...waste,
      target_resource_id: `${id}-ok`,
      detail: { ...waste.detail, low_use: false },
    };
    const staleLow = { ...low, target_resource_id: `${id}-stale`, stale: true };
    await open(
      '#/optimization/reservation-waste/stale',
      kinds({ unevaluated: false, items: [low, ok, waste, staleLow] }),
    );
    const chips = (target: string): string[][] =>
      [...findingOf(target).querySelectorAll('.chip')].map((c) => [c.className, c.textContent]);
    expect(chips(low.target_resource_id)).toEqual([
      ['chip f-kind', 'Reservation waste'],
      ['chip f-low-use', 'Low use'],
      ['chip f-src', 'reservation-api'],
      ['chip f-look', '2026-12'],
    ]);
    expect(chips(ok.target_resource_id).map(([, t]) => t)).not.toContain('Low use');
    expect(chips(id).map(([, t]) => t)).not.toContain('Low use');
    // Both cues together, each its own chip and tone.
    expect(chips(staleLow.target_resource_id).map(([c]) => c)).toEqual([
      'chip f-kind',
      'chip f-low-use',
      'chip f-src',
      'chip f-look',
      'chip f-stale',
    ]);
  });

  it('unified tree leaves carry the "Low use" chip too', async () => {
    const [first, ...rest] = UNIFIED.items;
    if (!first) throw new Error('fixture');
    const items = [{ ...first, detail: { low_use: true } }, ...rest];
    stub(() => ({ ...UNIFIED, items }));
    renderApp('#/optimization/all/current');
    await userEvent.click(await screen.findByRole('button', { name: 'Toggle rg-web' }));
    const leaves = [...panel().querySelectorAll('.leaf-finding')].map((f) =>
      [...f.querySelectorAll('.chip')].map((c) => c.textContent),
    );
    expect(leaves).toContainEqual(['Reservation waste', 'Low use']);
    expect(leaves.filter((l) => l.includes('Low use'))).toHaveLength(1);
  });

  it('kind and stale come from #/optimization/<kind>/<current|stale>', async () => {
    const fetch = await open('#/optimization/orphan/stale', kinds(FINDINGS));
    expect(recCalls(fetch)).toEqual(['/api/recommendations?kind=orphan&include_stale=true']);
    expect(screen.getByLabelText('Kind')).toHaveValue('orphan');
    expect(screen.getByLabelText('include stale')).toBeChecked();
    await userEvent.selectOptions(screen.getByLabelText('Kind'), 'all');
    expect(window.location.hash).toBe('#/optimization/all/stale/nonzero');
  });

  it('an unknown kind (e.g. a retired disk kind) falls back to the unified view', async () => {
    const fetch = await open('#/optimization/disk-v1-to-v2/current');
    expect(recCalls(fetch)).toEqual(['/api/recommendations/unified']);
    expect(screen.getByLabelText('Kind')).toHaveValue('all');
  });

  it('unified age chip, blank status, headline total_amount; no "not yet summed" note', async () => {
    await open('#/optimization');
    expect(age()).toHaveTextContent('as of 25h ago');
    expect(status()).toHaveTextContent(/^$/);
    const head = within(panel()).getByText('Actionable savings / mo').closest('.headline');
    expect(head?.querySelector('.headline-val')).toHaveTextContent('€53.50');
    expect(within(panel()).queryByText(/not yet summed/i)).toBeNull();
  });

  it('unevaluated shows its status and still renders the headline', async () => {
    await open('#/optimization', () => ({
      ...UNIFIED,
      total_amount: 0,
      items: [],
      context_items: [],
      rollup: [],
      unevaluated: true,
    }));
    expect(status()).toHaveTextContent(
      'Not evaluated this run — no recommendation output in scope.',
    );
    expect(within(panel()).getByText('Actionable savings / mo')).toBeInTheDocument();
    // No "No findings in EUR." when unevaluated.
    expect(within(panel()).queryByText('No findings in EUR.')).toBeNull();
    expect(age()).toHaveTextContent(/^$/);
  });

  it('one depth-0 tree per subscription with name/id fallbacks', async () => {
    await open('#/optimization');
    const prod = rowOf('Production');
    expect(prod.querySelector('.label')).toHaveAttribute('title', SUB1);
    expect(within(prod).getByText('subscription')).toHaveClass('lvl');
    expect(prod.querySelector('.amount')).toHaveTextContent('€50.00');
    expect(prod.querySelector('.pct')).toHaveTextContent(/^$/);
    expect(screen.getByRole('button', { name: 'Toggle Production' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(rowOf(SUB2).querySelector('.label')).toHaveAttribute('title', SUB2);
    // RGs start collapsed.
    const rgWeb = screen.getByRole('button', { name: 'Toggle rg-web' });
    expect(rgWeb).toHaveAttribute('aria-expanded', 'false');
    expect(within(rowOf('(no resource group)')).getByText('resource-group')).toHaveClass('lvl');
    await userEvent.click(rgWeb);
    const res = rowOf(VM);
    expect(res.querySelector('.lvl')).toBeNull();
    expect(res.querySelector('.amount')).toHaveTextContent('€40.25');
  });

  it('"No findings in EUR." only when empty and evaluated', async () => {
    await open('#/optimization', () => ({ ...UNIFIED, rollup: [], items: [], total_amount: 0 }));
    expect(within(panel()).getByText('No findings in EUR.')).toBeInTheDocument();
  });

  it('context_items get their own section, in their own currency, outside the headline', async () => {
    await open('#/optimization');
    const head = within(panel()).getByText(
      'Savings-plan commitment projections — context, never summed into the total',
    );
    expect(head).toHaveClass('opt-section-head');
    const usd = findingOf(`/subscriptions/${SUB1}`);
    expect(usd.querySelector('.f-amount')).toHaveTextContent('US$1,234.50');
    expect(usd.querySelector('.f-amount')).toHaveClass('separate');
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€53.50');
    // No foreign-currency findings in the fixture: no such section.
    expect(within(panel()).queryByText(/^Other currencies/)).toBeNull();
  });

  it('no context section when context_items is empty', async () => {
    await open('#/optimization', () => ({ ...UNIFIED, context_items: [] }));
    expect(within(panel()).queryByText(/^Savings-plan commitment projections/)).toBeNull();
  });

  it('the degraded coverage line', async () => {
    await open('#/optimization');
    expect(
      within(panel()).getByText('Coverage: disk-retier · orphan — not confirmed this run.'),
    ).toHaveClass('coverage');
  });

  it('per-kind early returns render no headline', async () => {
    await open(
      '#/optimization/reservation-resource/current',
      kinds({ unevaluated: true, items: [] }),
    );
    expect(status()).toHaveTextContent('Under-reserved: not evaluated this run.');
    expect(panel().querySelector('.headline')).toBeNull();
    // The coverage note comes after the early returns.
    expect(panel().querySelector('.coverage')).toBeNull();
  });

  it('evaluated with no findings', async () => {
    await open('#/optimization/reservation-resource/current', kinds(EMPTY));
    expect(status()).toHaveTextContent('Under-reserved: evaluated — no findings.');
    expect(panel().querySelector('.headline')).toBeNull();
    expect(panel().querySelector('.coverage')).toBeNull();
  });

  it('N finding(s), subtotal of `items` only; no "not yet summed" note', async () => {
    await open('#/optimization/reservation-resource/current', kinds(FINDINGS));
    expect(status()).toHaveTextContent('Under-reserved: 3 finding(s).');
    // 120.40 + 30.10; the US$99 foreign-currency finding is listed apart, never summed.
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€150.50');
    expect(
      within(panel()).getByText(
        'Other currencies — shown in their own currency, never summed into the total',
      ),
    ).toHaveClass('opt-section-head');
    expect(panel().querySelector('.headline-lbl')).toHaveTextContent(
      'Under-reserved — savings / mo',
    );
    expect(within(panel()).queryByText(/not yet summed/i)).toBeNull();
    expect(panel().querySelector('.coverage')).toBeNull();
    expect(age()).toHaveTextContent('as of 2h ago');
  });

  it('other kinds carry no coverage note', async () => {
    await open('#/optimization/orphan/current', kinds(FINDINGS));
    expect(status()).toHaveTextContent('Orphans: 3 finding(s).');
    expect(panel().querySelector('.coverage')).toBeNull();
  });

  it('finding row name, chips, own-currency money and stale class', async () => {
    await open('#/optimization/reservation-resource/current', kinds(FINDINGS));
    const first = findingOf(VM);
    expect(first.querySelector('.f-name')).toHaveAttribute('title', VM);
    expect([...first.querySelectorAll('.chip')].map((c) => [c.className, c.textContent])).toEqual([
      ['chip f-kind', 'Under-reserved resource'],
      ['chip f-src', 'retail-estimate'],
      ['chip f-look', '2026-11'],
    ]);
    expect(first.querySelector('.f-amount')).toHaveTextContent('€120.40');
    expect(first).not.toHaveClass('stale');

    const stale = panel().querySelectorAll('.finding')[1];
    expect(stale).toHaveClass('finding', 'stale');
    // Empty lookback chip omitted; "stale" chip added.
    expect([...(stale?.querySelectorAll('.chip') ?? [])].map((c) => c.textContent)).toEqual([
      'Under-reserved resource',
      'retail-estimate',
      'stale',
    ]);

    const noTarget = findingOf('(no target)');
    expect(noTarget.querySelector('.f-name')).toHaveAttribute('title', '');
    expect(noTarget.querySelector('.f-amount')).toHaveTextContent('US$99.00');
    expect(noTarget.querySelector('.f-amount')).toHaveClass('separate');
  });

  it('disk-retier rows show target type and tier, the HDD caveat, and the candidates', async () => {
    stub(kinds(RETIER));
    const { container } = renderApp('#/optimization/disk-retier/current');
    await waitFor(() => expect(status()).toHaveTextContent('Disk re-tier: 3 finding(s).'));
    expect(panel().querySelector('.headline-lbl')).toHaveTextContent('Disk re-tier — savings / mo');

    const hdd = findingOf(`${DISKS}/disk-01`);
    expect(within(hdd).getByText('Target: Standard HDD S20')).toHaveClass('f-target');
    expect(
      within(hdd).getByText(
        /Standard HDD: reads up to 20 ms; not suited to transactional databases — verify the workload$/,
      ),
    ).toHaveClass('f-guidance');
    expect(hdd.querySelector('.f-amount')).toHaveTextContent('€21.40');
    // The saving's share of the bill; no coverage line at 0 counts.
    expect(hdd.querySelector('.f-trust')).toHaveTextContent(
      /^Saves 34\.2% of this resource's €62\.50 bill \(2026-11\)$/,
    );
    // Candidates sit in a closed native disclosure; opening it lists each with USD or why skipped.
    const summary = within(hdd).getByText('Candidates (USD / mo)');
    expect(summary.closest('details')).not.toHaveAttribute('open');
    await userEvent.click(summary);
    expect(summary.closest('details')).toHaveAttribute('open');
    expect(
      within(hdd)
        .getAllByRole('listitem')
        .map((li) => li.textContent),
    ).toEqual([
      'Premium SSD v1 P20: US$73.22 / mo',
      'Premium SSD v2 · 3,000 IOPS / 125 MB/s: US$41.50 / mo',
      'Standard SSD E20: US$38.40 / mo',
      'Standard HDD S20: US$24.18 / mo',
    ]);

    // v2: IOPS / MB/s instead of a tier; the ReadOnly-cache caveat; the untrusted id as text.
    const v2 = findingOf(`${DISKS}/${IMG}`);
    expect(
      within(v2).getByText('Target: Premium SSD v2 · 3,000 IOPS / 125 MB/s'),
    ).toBeInTheDocument();
    expect(within(v2).getByText(/Premium SSD v2 has none/)).toHaveClass('f-guidance');
    // A finding from an older run carries no bill keys: no trust line.
    expect(v2.querySelector('.f-trust')).toBeNull();
    expect(container.querySelector('img')).toBeNull();

    // No detail: the row still renders, with no target line.
    const bare = findingOf(`${DISKS}/disk-03`);
    expect(bare.querySelector('.f-detail')).toBeNull();
    expect(bare.querySelector('.f-amount')).toHaveTextContent('€4.00');
  });

  it('every finding shows its action line and evidence; "" shows none', async () => {
    stub(kinds(EVIDENCE));
    // Third segment `all`: the €0 Basic IP row is part of this fixture's 13 rows.
    const { container } = renderApp('#/optimization/orphan/current/all');
    await waitFor(() =>
      expect(status()).toHaveTextContent('Orphans: 13 finding(s), 1 at €0.00 shown.'),
    );
    const R = '/subscriptions/sub-a/resourcegroups';

    const disk = findingOf(`${R}/rg-import/providers/microsoft.compute/disks/disk-import-0`);
    expect(within(disk).getByText('Action: Delete')).toHaveClass('f-action');
    expect(within(disk).getByText('Unattached: 143 days · Disk state: Unattached')).toHaveClass(
      'f-facts',
    );
    expect(within(disk).getByText(/then delete \(irreversible\)$/)).toHaveClass('f-guidance');
    expect(disk.querySelector('.f-kind')).toHaveTextContent('Orphan');
    // An orphan's bill, only when above €0 (the Basic IP has no cost lines).
    expect(disk.querySelector('.f-trust')).toHaveTextContent(/^Bill €27\.40 \(2026-12\)$/);
    const pip = findingOf(`${R}/rg-db/providers/microsoft.network/publicipaddresses/pip-db`);
    expect(pip.querySelector('.f-trust')).toBeNull();

    const actions = [...panel().querySelectorAll('.finding')].map(
      (row) => row.querySelector('.f-action')?.textContent ?? null,
    );
    // Counted items first, then the foreign-currency and savings-plan context sections.
    expect(actions).toEqual([
      ...Array<string>(4).fill('Action: Delete'),
      'Action: Review reservation: exchange or rescope',
      ...Array<string>(4).fill('Action: Buy a reservation'),
      null,
      'Action: Delete',
      'Action: Buy a savings plan',
      'Action: Buy a savings plan',
    ]);

    const lb = findingOf(`${R}/rg-net/providers/microsoft.network/loadbalancers/lb-old`);
    expect(lb.querySelector('.f-facts')).toBeNull();
    expect(lb.querySelector('.f-guidance')).toHaveTextContent(/delete the load balancer$/);

    const sp = findingOf('synthetic://savings-plan/Shared/compute-savings-plan/P3Y');
    expect(sp.querySelector('.f-facts')).toHaveTextContent(
      'Term: P3Y · Lookback: Last60Days · Coverage: 18.3% · Utilisation: 100.0% · Savings: 8.8%',
    );
    expect(sp.querySelector('.f-amount')).toHaveTextContent('US$352.18');

    // Retired kind, action "": plain label, no action line, no evidence, no detail row.
    const retired = findingOf(`${R}/rg-search/providers/microsoft.compute/disks/disk-search-1`);
    expect(retired.querySelector('.f-kind')).toHaveTextContent('Disk v1 to v2 (retired)');
    expect(retired.querySelector('.f-detail')).toBeNull();

    // Malformed detail: the row and its action render, the evidence block does not, and
    // its untrusted guidance never reaches HTML.
    const bad = findingOf(`${R}/rg-import/providers/microsoft.compute/disks/disk-malformed`);
    expect(within(bad).getByText('Action: Delete')).toBeInTheDocument();
    expect(bad.querySelector('.f-evidence')).toBeNull();
    expect(bad.querySelector('.f-amount')).toHaveTextContent('€2.50');
    expect(container.querySelector('img')).toBeNull();
  });

  it('untrusted detail text in the evidence block renders as literal text', async () => {
    const [disk] = EVIDENCE.items;
    stub(
      kinds({
        unevaluated: false,
        items: [{ ...disk, detail: { ...disk?.detail, disk_state: IMG, guidance: IMG } }],
      }),
    );
    const { container } = renderApp('#/optimization/orphan/current');
    expect(await within(panel()).findByText(IMG, { selector: '.f-guidance' })).toBeInTheDocument();
    expect(
      within(panel()).getByText(`Unattached: 143 days · Disk state: ${IMG}`),
    ).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
  });

  it('AKS orphans: "Check in Kubernetes", cluster/PVC facts, kubectl line only with a PVC', async () => {
    const [disk, pip] = AKS.items;
    if (!disk || !pip) throw new Error('fixture');
    const [plain] = EVIDENCE.items;
    if (!plain) throw new Error('fixture');
    const bad = {
      ...disk,
      target_resource_id: disk.target_resource_id.replace('pvc-0000aaaa', 'pvc-0000cccc'),
      detail: { ...disk.detail, pvc_name: 'x; rm -rf ~' },
    };
    stub(kinds({ unevaluated: false, items: [disk, pip, plain, bad] }));
    renderApp('#/optimization/orphan/current');
    await within(panel()).findByText(disk.target_resource_id, { selector: '.f-name' });
    const aksDisk = findingOf(disk.target_resource_id);
    expect(within(aksDisk).getByText('Action: Check in Kubernetes (AKS-managed)')).toHaveClass(
      'f-action',
    );
    expect(aksDisk.querySelector('.f-trust')).toHaveTextContent(
      /^AKS cluster: aks-example · Namespace: team-a · Claim: data-db-0 · Bill €4\.61 \(2026-12\)$/,
    );
    const kubectl = within(aksDisk).getByText('kubectl get pvc -n team-a data-db-0');
    expect(kubectl.tagName).toBe('CODE');
    expect(aksDisk.querySelector('.f-guidance')).toHaveTextContent(
      /check the PersistentVolumeClaim in Kubernetes/,
    );

    const aksIP = findingOf(pip.target_resource_id);
    expect(
      within(aksIP).getByText('Action: Check in Kubernetes (AKS-managed)'),
    ).toBeInTheDocument();
    expect(aksIP.querySelector('.f-trust')).toHaveTextContent(
      /^AKS cluster: aks-example · Bill €3\.10 \(2026-12\)$/,
    );
    expect(aksIP.querySelector('code')).toBeNull();

    // A non-AKS orphan keeps its delete action and no AKS facts.
    const plainRow = findingOf(plain.target_resource_id);
    expect(within(plainRow).getByText('Action: Delete')).toBeInTheDocument();
    expect(plainRow.querySelector('.f-trust')).toHaveTextContent(/^Bill €27\.40 \(2026-12\)$/);
    expect(plainRow.querySelector('code')).toBeNull();

    // An invalid claim name: no PVC facts and no kubectl line.
    const badRow = findingOf(bad.target_resource_id);
    expect(badRow.querySelector('.f-trust')).toHaveTextContent(
      /^AKS cluster: aks-example · Bill €4\.61 \(2026-12\)$/,
    );
    expect(badRow.querySelector('code')).toBeNull();
  });

  it('an untrusted AKS cluster name renders as literal text', async () => {
    const [disk] = AKS.items;
    if (!disk) throw new Error('fixture');
    stub(kinds({ unevaluated: false, items: [{ ...disk, aks_cluster: IMG }] }));
    const { container } = renderApp('#/optimization/orphan/current');
    expect(
      await within(panel()).findByText((t) => t.startsWith(`AKS cluster: ${IMG} · `), {
        selector: '.f-trust',
      }),
    ).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
  });

  it('an AKS orphan with no detail still shows its action and cluster', async () => {
    const [disk] = AKS.items;
    if (!disk) throw new Error('fixture');
    stub(kinds({ unevaluated: false, items: [{ ...disk, detail: undefined }] }));
    renderApp('#/optimization/orphan/current');
    await within(panel()).findByText(disk.target_resource_id, { selector: '.f-name' });
    const row = findingOf(disk.target_resource_id);
    expect(within(row).getByText('Action: Check in Kubernetes (AKS-managed)')).toBeInTheDocument();
    expect(row.querySelector('.f-evidence')).toBeNull();
    expect(row.querySelector('.f-trust')).toHaveTextContent(/^AKS cluster: aks-example$/);
    expect(row.querySelector('code')).toBeNull();
  });

  it('non-AKS orphans: valid PVC keys show nothing; a malformed detail still shows the bill', async () => {
    const [disk] = EVIDENCE.items;
    if (!disk) throw new Error('fixture');
    const R = '/subscriptions/sub-a/resourcegroups/rg-import/providers/microsoft.compute/disks';
    const tagged = {
      ...disk,
      target_resource_id: `${R}/disk-pvc-tagged`,
      detail: { ...disk.detail, pvc_namespace: 'team-a', pvc_name: 'data-db-0' },
    };
    const malformed = {
      ...disk,
      target_resource_id: `${R}/disk-malformed-billed`,
      detail: { unattached_days: '143', guidance: 'g', bill_amount: 7.5 },
    };
    stub(kinds({ unevaluated: false, items: [tagged, malformed] }));
    renderApp('#/optimization/orphan/current');
    await within(panel()).findByText(tagged.target_resource_id, { selector: '.f-name' });

    const t = findingOf(tagged.target_resource_id);
    expect(within(t).getByText('Action: Delete')).toBeInTheDocument();
    expect(t.querySelector('.f-trust')).toHaveTextContent(/^Bill €27\.40 \(2026-12\)$/);
    expect(t.querySelector('code')).toBeNull();

    const m = findingOf(malformed.target_resource_id);
    expect(within(m).getByText('Action: Delete')).toBeInTheDocument();
    expect(m.querySelector('.f-evidence')).toBeNull();
    expect(m.querySelector('.f-trust')).toHaveTextContent(/^Bill €7\.50 \(2026-12\)$/);
  });

  it('unified tree leaves show each finding of the target: kind, action and evidence', async () => {
    const [disk] = EVIDENCE.items;
    if (!disk) throw new Error('fixture');
    const retier = { ...disk, kind: 'disk-retier', action: 'retier', detail: undefined };
    stub(() => ({
      billing_currency: 'EUR',
      total_amount: 27.4,
      items: [disk, retier],
      foreign_items: [],
      context_items: [],
      degraded: [],
      unevaluated: false,
      rollup: [
        {
          subscription: 'sub-a',
          subscription_name: 'Sub A',
          amount: 27.4,
          resource_groups: [
            {
              name: 'rg-import',
              amount: 27.4,
              resources: [{ resource_id: disk.target_resource_id, amount: 27.4 }],
            },
          ],
        },
      ],
    }));
    renderApp('#/optimization/all/current');
    await userEvent.click(await screen.findByRole('button', { name: 'Toggle rg-import' }));
    const leaf = rowOf(disk.target_resource_id).parentElement;
    if (!leaf) throw new Error('no leaf');
    expect(
      [...leaf.querySelectorAll('.leaf-finding')].map((f) => [
        f.querySelector('.f-kind')?.textContent,
        f.querySelector('.f-action')?.textContent,
        f.querySelector('.f-facts')?.textContent ?? null,
      ]),
    ).toEqual([
      ['Orphan', 'Action: Delete', 'Unattached: 143 days · Disk state: Unattached'],
      ['Disk re-tier', 'Action: Move to a cheaper disk type or tier', null],
    ]);
    // Non-leaf rows carry no finding detail.
    expect(rowOf('rg-import').parentElement?.querySelector(':scope > .leaf-detail')).toBeNull();
  });

  it('kind list hides €0 findings by default, counts them, and "show" brings them back', async () => {
    const PIP =
      '/subscriptions/sub-a/resourcegroups/rg-db/providers/microsoft.network/publicipaddresses/pip-db';
    const fetch = await open('#/optimization/orphan/current', kinds(EVIDENCE));
    // The status line still counts every finding, and each toggle flip changes its text so the
    // live region announces it.
    expect(status()).toHaveTextContent(/^Orphans: 13 finding\(s\), 1 at €0.00 hidden\.$/);
    expect(screen.getByLabelText('show zero-saving findings')).not.toBeChecked();
    expect(within(panel()).queryByText(PIP, { selector: '.f-name' })).toBeNull();
    expect(panel().querySelectorAll('.finding')).toHaveLength(12);
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '1 finding at €0.00 hidden: show',
    );

    await userEvent.click(within(panel()).getByRole('button', { name: 'show' }));
    expect(window.location.hash).toBe('#/optimization/orphan/current/all');
    expect(status()).toHaveTextContent(/^Orphans: 13 finding\(s\), 1 at €0.00 shown\.$/);
    expect(findingOf(PIP).querySelector('.f-amount')).toHaveTextContent('€0.00');
    expect(panel().querySelector('.zero-hidden')).toBeNull();
    expect(screen.getByLabelText('show zero-saving findings')).toBeChecked();
    expect(screen.getByLabelText('show zero-saving findings')).toHaveFocus();

    await userEvent.click(screen.getByLabelText('show zero-saving findings'));
    expect(window.location.hash).toBe('#/optimization/orphan/current/nonzero');
    expect(within(panel()).queryByText(PIP, { selector: '.f-name' })).toBeNull();
    // A view setting: toggling never refetches.
    expect(recCalls(fetch)).toHaveLength(1);
  });

  it('unified tree and USD list hide €0 findings and prune the groups they empty', async () => {
    const [disk] = EVIDENCE.items;
    if (!disk) throw new Error('fixture');
    const base = { ...disk, detail: undefined };
    const IP =
      '/subscriptions/sub-dev/resourcegroups/rg-dev-net/providers/microsoft.network/publicipaddresses/pip-dev-02';
    const RO = '/providers/microsoft.capacity/reservationorders/ro-1';
    const items = [
      { ...base, savings_amount: 0 },
      { ...base, kind: 'disk-retier', action: 'retier', savings_amount: 5 },
      { ...base, kind: 'reservation-waste', target_resource_id: RO, savings_amount: 0.003 },
      { ...base, target_resource_id: IP, savings_amount: 0 },
    ];
    const usd = { ...base, kind: 'savings-plan-context', currency: 'USD', savings_amount: 0 };
    const rg = (name: string, ids: [string, number][]) => ({
      name,
      amount: 5.003,
      resources: ids.map(([resource_id, amount]) => ({ resource_id, amount })),
    });
    const fetch = await open('#/optimization/all/current', () => ({
      billing_currency: 'EUR',
      total_amount: 5.003,
      items,
      foreign_items: [],
      context_items: [{ ...usd, target_resource_id: 'synthetic://savings-plan/x' }],
      degraded: [],
      unevaluated: false,
      rollup: [
        {
          subscription: 'sub-a',
          subscription_name: 'Sub A',
          amount: 5.003,
          resource_groups: [
            rg('rg-import', [
              [disk.target_resource_id, 5],
              [RO, 0.003],
            ]),
          ],
        },
        {
          subscription: 'sub-dev',
          subscription_name: 'Contoso Dev',
          amount: 0,
          resource_groups: [rg('rg-dev-net', [[IP, 0]])],
        },
      ],
    }));
    const leafKinds = (id: string): (string | null)[] => {
      const leaf = rowOf(id).parentElement;
      return [...(leaf?.querySelectorAll('.leaf-finding .f-kind') ?? [])].map((c) => c.textContent);
    };

    // The subscription whose only finding is a €0 IP is gone; the 0.003 row stays.
    expect(screen.queryByText('Contoso Dev', { selector: '.label' })).toBeNull();
    expect(rowOf('Sub A').querySelector('.amount')).toHaveTextContent('€5.00');
    await userEvent.click(screen.getByRole('button', { name: 'Toggle rg-import' }));
    expect(leafKinds(disk.target_resource_id)).toEqual(['Disk re-tier']);
    expect(rowOf(RO)).toBeInTheDocument();
    expect(within(panel()).queryByText(/^Savings-plan commitment projections/)).toBeNull();
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '3 findings at €0.00 hidden: show',
    );
    expect(status()).toHaveTextContent(/^5 finding\(s\), 3 at €0.00 hidden\.$/);

    await userEvent.click(within(panel()).getByRole('button', { name: 'show' }));
    expect(status()).toHaveTextContent(/^5 finding\(s\), 3 at €0.00 shown\.$/);
    expect(screen.getByRole('button', { name: 'Toggle Contoso Dev' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(leafKinds(disk.target_resource_id)).toEqual(['Orphan', 'Disk re-tier']);
    expect(within(panel()).getByText(/^Savings-plan commitment projections/)).toBeInTheDocument();
    // The rollup expansion survives the toggle, and nothing was refetched.
    expect(screen.getByRole('button', { name: 'Toggle rg-import' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(recCalls(fetch)).toHaveLength(1);
  });

  it('the Download CSV link follows the stale toggle and never fetches', async () => {
    const fetch = await open('#/optimization/orphan/current', kinds(EMPTY));
    const link = screen.getByRole('link', { name: 'Download CSV' });
    expect(link).toHaveAttribute('href', '/api/recommendations/export.csv');
    expect(link).toHaveAttribute('download');
    await userEvent.click(screen.getByLabelText('include stale'));
    expect(screen.getByRole('link', { name: 'Download CSV' })).toHaveAttribute(
      'href',
      '/api/recommendations/export.csv?include_stale=true',
    );
    // The €0 toggle does not change the export: it always includes €0 rows.
    await userEvent.click(screen.getByLabelText('show zero-saving findings'));
    expect(screen.getByRole('link', { name: 'Download CSV' })).toHaveAttribute(
      'href',
      '/api/recommendations/export.csv?include_stale=true',
    );
    expect(recCalls(fetch).some((u) => u.includes('export.csv'))).toBe(false);
  });

  it('no hidden-count line when nothing is €0', async () => {
    await open('#/optimization');
    expect(panel().querySelector('.zero-hidden')).toBeNull();
  });

  it('a kind whose findings are all €0 renders no headline or list while hidden', async () => {
    const [, pip] = EVIDENCE.items;
    await open('#/optimization/orphan/current', kinds({ unevaluated: false, items: [pip] }));
    expect(status()).toHaveTextContent(/^Orphans: 1 finding\(s\), 1 at €0.00 hidden\.$/);
    expect(panel().querySelector('.headline')).toBeNull();
    expect(panel().querySelector('.findings')).toBeNull();
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '1 finding at €0.00 hidden: show',
    );
    await userEvent.click(within(panel()).getByRole('button', { name: 'show' }));
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€0.00');
    expect(panel().querySelectorAll('.finding')).toHaveLength(1);
  });

  it('this tab has its own live region: "Loading…", then the result', async () => {
    stub();
    renderApp('#/optimization');
    expect(status()).toHaveAttribute('aria-live', 'polite');
    expect(status()).toHaveTextContent('Loading…');
    await waitFor(() => expect(age()).toHaveTextContent('as of 25h ago'));
  });

  it('HTTP error text, no retry on a 400', async () => {
    const fetch = await open('#/optimization/all/stale', () => ({
      status: 400,
      body: '{"error":"invalid include_stale (want true/false)"}',
    }));
    await waitFor(() =>
      expect(status()).toHaveTextContent(
        'Failed to load: HTTP 400: invalid include_stale (want true/false)',
      ),
    );
    expect(status()).toHaveClass('status', 'error');
    expect(recCalls(fetch)).toHaveLength(1);
    expect(panel().querySelector('.headline')).toBeNull();
  });

  it('a 200 with a non-JSON body', async () => {
    await open('#/optimization', () => ({ status: 200, body: 'not json' }));
    await waitFor(() =>
      expect(status()).toHaveTextContent('Failed to load: malformed response (expected JSON)'),
    );
  });

  it('refetches on every kind change, also back to a cached kind', async () => {
    const fetch = await open('#/optimization');
    const kind = screen.getByLabelText('Kind');
    await userEvent.selectOptions(kind, 'orphan');
    await userEvent.selectOptions(kind, 'all');
    await waitFor(() => expect(recCalls(fetch)).toHaveLength(3));
    await waitFor(() => expect(age()).toHaveTextContent('as of 25h ago'));
  });

  it('the kind and the rollup expansion survive a tab switch, with no refetch', async () => {
    const fetch = await open('#/optimization/all/current');
    await userEvent.click(screen.getByRole('button', { name: 'Toggle rg-web' }));
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    await screen.findByText('Monthly amortized cost by environment (EUR)');
    await userEvent.click(screen.getByRole('tab', { name: 'Optimization' }));
    expect(window.location.hash).toBe('#/optimization/all/current');
    expect(screen.getByRole('button', { name: 'Toggle rg-web' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
    expect(recCalls(fetch)).toHaveLength(1);
  });

  it('back/forward restore the kind', async () => {
    const fetch = await open('#/optimization/orphan/current', kinds(FINDINGS));
    goTo('#/optimization/disk-retier/stale');
    expect(screen.getByLabelText('Kind')).toHaveValue('disk-retier');
    expect(screen.getByLabelText('include stale')).toBeChecked();
    await waitFor(() =>
      expect(recCalls(fetch)).toContain('/api/recommendations/disk-retier?include_stale=true'),
    );
    goTo('#/optimization/orphan/current');
    expect(screen.getByLabelText('Kind')).toHaveValue('orphan');
    expect(screen.getByLabelText('include stale')).not.toBeChecked();
  });

  it('untrusted names in rollup and finding rows render as literal text', async () => {
    stub(kinds(FINDINGS));
    const { container } = renderApp('#/optimization');
    await userEvent.click(await screen.findByRole('button', { name: 'Toggle rg-web' }));
    expect(screen.getByText(VM, { selector: '.label' })).toHaveAttribute('title', VM);
    goTo('#/optimization/orphan/current');
    expect(await within(panel()).findByText(VM, { selector: '.f-name' })).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
  });

  it('static note', async () => {
    await open('#/optimization');
    expect(
      within(panel()).getByText(
        'Optimization — recommendation findings from the latest sync run (current-state, not month-scoped). Findings in another currency and savings-plan projections are shown separately and never summed into the total (no FX).',
      ),
    ).toHaveClass('note');
  });

  it('the tab owns document.title while shown', async () => {
    await open('#/optimization');
    expect(document.title).toBe('Optimization · AzureCostMap');
  });
});

describe('Kept by tag', () => {
  // The wire shape of a kept orphan (handler.go recommendationJSON; kept_items / kept_by_tag).
  const KEPT = {
    kind: 'orphan',
    action: 'delete',
    target_resource_id: `${DISKS}/disk-kept`,
    savings_amount: 12.5,
    currency: 'EUR',
    source: 'graph',
    as_of_run: 'run-0001',
    lookback: '',
    age_seconds: 0,
    stale: false,
    detail: { unattached_days: 40, disk_state: 'Unattached', guidance: 'Kept on purpose.' },
    kept_by_tag: true,
  };
  const KEPT_USD = {
    ...KEPT,
    target_resource_id: `${DISKS}/disk-kept-usd`,
    currency: 'USD',
    savings_amount: 4,
    stale: true,
  };
  const KEPT_ZERO = { ...KEPT, target_resource_id: `${DISKS}/disk-kept-zero`, savings_amount: 0 };

  function keptSection(): HTMLElement {
    const details = within(panel())
      .getByText(/^Kept by tag:/)
      .closest('details');
    if (!(details instanceof HTMLElement)) throw new Error('no kept section');
    return details;
  }

  it('unified: a collapsed section lists kept findings; headline and rollup leave them out', async () => {
    await open('#/optimization', () => ({ ...UNIFIED, kept_items: [KEPT] }));
    const summary = within(panel()).getByText(
      'Kept by tag: 1 finding, €12.50 not counted in the total',
    );
    expect(summary.tagName).toBe('SUMMARY');
    const details = keptSection();
    expect(details).not.toHaveAttribute('open');
    // Same rendering as counted findings: row, action line and evidence.
    const row = within(details).getByText(KEPT.target_resource_id, { selector: '.f-name' });
    expect(row.closest('.finding')?.querySelector('.f-amount')).toHaveTextContent('€12.50');
    expect(within(details).getByText('Action: Delete')).toBeInTheDocument();
    expect(within(details).getByText('Kept on purpose.')).toBeInTheDocument();
    // Not counted: the headline is still total_amount (Σ items), no rollup row for the kept disk.
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€53.50');
    expect(screen.queryByText(KEPT.target_resource_id, { selector: '.label' })).toBeNull();
    // The status line counts it; the section itself is outside the live region.
    expect(status()).toHaveTextContent(/^4 finding\(s\), 1 kept by tag \(€12\.50\)\.$/);
    expect(status()).not.toContainElement(details);
  });

  it('per kind: every orphan kept shows no headline but the section, each currency apart', async () => {
    await open(
      '#/optimization/orphan/current',
      kinds({ unevaluated: false, items: [], kept_items: [KEPT, KEPT_USD] }),
    );
    expect(status()).toHaveTextContent(
      /^Orphans: 0 finding\(s\), 2 kept by tag \(€12\.50 and US\$4\.00\)\.$/,
    );
    expect(panel().querySelector('.headline')).toBeNull();
    const details = keptSection();
    expect(within(details).getByText(/^Kept by tag:/)).toHaveTextContent(
      'Kept by tag: 2 findings, €12.50 and US$4.00 not counted in the total',
    );
    const usd = within(details)
      .getByText(KEPT_USD.target_resource_id, { selector: '.f-name' })
      .closest('.finding');
    expect(usd?.querySelector('.f-amount')).toHaveTextContent('US$4.00');
    // Kept rows are not toned: the section summary already says they are not counted.
    expect(usd?.querySelector('.f-amount')).not.toHaveClass('separate');
    // A stale kept finding is marked like a stale counted one.
    expect(usd).toHaveClass('stale');
  });

  it('per kind: the subtotal is Σ items only; kept findings are not added', async () => {
    await open('#/optimization/orphan/current', kinds({ ...FINDINGS, kept_items: [KEPT] }));
    expect(status()).toHaveTextContent(/^Orphans: 3 finding\(s\), 1 kept by tag \(€12\.50\)\.$/);
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€150.50');
    expect(within(keptSection()).getAllByText(/./, { selector: '.f-name' })).toHaveLength(1);
  });

  it('no section when kept_items is missing or empty', async () => {
    await open('#/optimization', kinds({ ...EMPTY, kept_items: [] }));
    expect(within(panel()).queryByText(/^Kept by tag:/)).toBeNull();
    goTo('#/optimization/orphan/current');
    await waitFor(() => expect(status()).toHaveTextContent('Orphans: evaluated — no findings.'));
    expect(within(panel()).queryByText(/^Kept by tag:/)).toBeNull();
  });

  it('a counted finding on a tagged resource stays in the counted list (array decides, not the flag)', async () => {
    const retier = { ...KEPT, kind: 'disk-retier', action: 'retier', detail: undefined };
    await open(
      '#/optimization/disk-retier/current',
      kinds({ unevaluated: false, items: [retier], kept_items: [] }),
    );
    expect(status()).toHaveTextContent(/^Disk re-tier: 1 finding\(s\)\.$/);
    expect(findingOf(KEPT.target_resource_id).closest('details')).toBeNull();
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€12.50');
    expect(within(panel()).queryByText(/^Kept by tag:/)).toBeNull();
  });

  it('the €0 toggle hides and shows kept €0 findings like counted ones', async () => {
    await open(
      '#/optimization/orphan/current',
      kinds({ unevaluated: false, items: [], kept_items: [KEPT, KEPT_ZERO] }),
    );
    // Status and section count the same (€0-filtered) kept list.
    expect(status()).toHaveTextContent(
      /^Orphans: 0 finding\(s\), 1 at €0.00 hidden, 1 kept by tag \(€12\.50\)\.$/,
    );
    expect(within(panel()).getByText(/^Kept by tag:/)).toHaveTextContent(
      'Kept by tag: 1 finding, €12.50 not counted in the total',
    );
    expect(within(panel()).queryByText(KEPT_ZERO.target_resource_id)).toBeNull();
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '1 finding at €0.00 hidden: show',
    );
    await userEvent.click(within(panel()).getByRole('button', { name: 'show' }));
    expect(status()).toHaveTextContent(
      /^Orphans: 0 finding\(s\), 1 at €0.00 shown, 2 kept by tag \(€12\.50\)\.$/,
    );
    expect(within(panel()).getByText(/^Kept by tag:/)).toHaveTextContent(
      'Kept by tag: 2 findings, €12.50 not counted in the total',
    );
    expect(
      within(keptSection()).getByText(KEPT_ZERO.target_resource_id, { selector: '.f-name' }),
    ).toBeInTheDocument();
  });

  it('no section while every kept finding is €0 and hidden', async () => {
    await open(
      '#/optimization/orphan/current',
      kinds({ unevaluated: false, items: [], kept_items: [KEPT_ZERO] }),
    );
    expect(within(panel()).queryByText(/^Kept by tag:/)).toBeNull();
    expect(status()).toHaveTextContent(/^Orphans: 0 finding\(s\), 1 at €0.00 hidden\.$/);
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '1 finding at €0.00 hidden: show',
    );
  });

  it('unified with no counted findings: section, status and age from the kept items', async () => {
    await open('#/optimization', () => ({
      ...UNIFIED,
      total_amount: 0,
      items: [],
      context_items: [],
      rollup: [],
      kept_items: [{ ...KEPT, age_seconds: 7200 }],
    }));
    expect(status()).toHaveTextContent(/^0 finding\(s\), 1 kept by tag \(€12\.50\)\.$/);
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€0.00');
    expect(within(keptSection()).getByText(/^Kept by tag:/)).toHaveTextContent(
      'Kept by tag: 1 finding, €12.50 not counted in the total',
    );
    expect(age()).toHaveTextContent('as of 2h ago');
  });

  it('a kept USD item stays out of the separate sections (foreign/context untouched)', async () => {
    await open('#/optimization', () => ({
      ...UNIFIED,
      context_items: [],
      kept_items: [{ ...KEPT_USD, stale: false }],
    }));
    expect(within(panel()).queryByText(/^Savings-plan commitment projections/)).toBeNull();
    const usd = within(keptSection())
      .getByText(KEPT_USD.target_resource_id, { selector: '.f-name' })
      .closest('.finding');
    expect(usd?.querySelector('.f-amount')).toHaveTextContent('US$4.00');
    expect(status()).toHaveTextContent(/^3 finding\(s\), 1 kept by tag \(US\$4\.00\)\.$/);
    expect(panel().querySelector('.headline-val')).toHaveTextContent('€53.50');
  });

  it('no section when the scope is unevaluated', async () => {
    await open(
      '#/optimization/orphan/current',
      kinds({ unevaluated: true, items: [], kept_items: [KEPT] }),
    );
    expect(status()).toHaveTextContent('Orphans: not evaluated this run.');
    expect(within(panel()).queryByText(/^Kept by tag:/)).toBeNull();
  });
});

describe('billing currency (any estate currency; buckets come from the server)', () => {
  // Synthetic findings; the target ids are placeholders.
  const T = `/subscriptions/${SUB1}/resourceGroups/rg-x/providers/Microsoft.Compute/disks`;
  const finding = (over: Record<string, unknown>): Record<string, unknown> => ({
    kind: 'orphan',
    action: 'delete',
    target_resource_id: `${T}/d1`,
    savings_amount: 10,
    currency: 'USD',
    source: 'graph',
    as_of_run: 'run-9',
    lookback: '',
    age_seconds: 0,
    stale: false,
    ...over,
  });
  const rollup = (amount: number, id: string): Record<string, unknown>[] => [
    {
      subscription: SUB1,
      subscription_name: 'Synthetic',
      amount,
      resource_groups: [{ name: 'rg-x', amount, resources: [{ resource_id: id, amount }] }],
    },
  ];

  it('a USD estate: USD retail findings count; USD savings-plan context is shown, never summed', async () => {
    const counted = finding({ kind: 'disk-retier', action: 'retier', savings_amount: 12.5 });
    const context = finding({
      kind: 'savings-plan-context',
      action: 'buy-savings-plan',
      target_resource_id: 'synthetic://savings-plan/Shared/compute-savings-plan/P1Y',
      savings_amount: 900,
      source: 'benefit-api',
    });
    await open('#/optimization', () => ({
      billing_currency: 'USD',
      total_amount: 12.5,
      items: [counted],
      foreign_items: [],
      context_items: [context],
      degraded: [],
      rollup: rollup(12.5, `${T}/d1`),
      unevaluated: false,
    }));
    // The headline is total_amount (Σ items), in USD; the US$900 context row is not in it.
    expect(panel().querySelector('.headline-val')).toHaveTextContent('US$12.50');
    expect(rowOf('Synthetic').querySelector('.amount')).toHaveTextContent('US$12.50');
    const sp = findingOf('synthetic://savings-plan/Shared/compute-savings-plan/P1Y');
    expect(sp.querySelector('.f-amount')).toHaveTextContent('US$900.00');
    expect(sp.closest('.opt-separate')).not.toBeNull();
    expect(within(panel()).queryByText(/^Other currencies/)).toBeNull();
  });

  it('a USD estate per kind: the subtotal is items only, never the same-currency context row', async () => {
    const counted = finding({
      kind: 'under-reserved-resource',
      action: 'buy-reservation',
      savings_amount: 40,
    });
    const context = finding({
      kind: 'savings-plan-context',
      target_resource_id: 'synthetic://savings-plan/x',
      savings_amount: 500,
    });
    await open(
      '#/optimization/reservation-resource/current',
      kinds({
        billing_currency: 'USD',
        unevaluated: false,
        items: [counted],
        context_items: [context],
      }),
    );
    expect(status()).toHaveTextContent('Under-reserved: 2 finding(s).');
    expect(panel().querySelector('.headline-val')).toHaveTextContent('US$40.00');
    expect(findingOf('synthetic://savings-plan/x').closest('.opt-separate')?.textContent).toContain(
      'Savings-plan commitment projections',
    );
  });

  it('a PLN estate with a USD finding: the USD row is listed apart and not summed', async () => {
    const counted = finding({ currency: 'PLN', savings_amount: 1234.5 });
    const foreign = finding({
      kind: 'under-reserved',
      action: 'buy-reservation',
      target_resource_id: `${T}/advisor-usd`,
      savings_amount: 75,
      source: 'advisor',
    });
    await open('#/optimization', () => ({
      billing_currency: 'PLN',
      total_amount: 1234.5,
      items: [counted],
      foreign_items: [foreign],
      context_items: [],
      degraded: [],
      rollup: rollup(1234.5, `${T}/d1`),
      unevaluated: false,
    }));
    // getByText-style matchers normalise the no-break space after "PLN".
    expect(panel().querySelector('.headline-val')).toHaveTextContent('PLN 1,234.50');
    expect(
      within(panel()).getByText(
        'Other currencies — shown in their own currency, never summed into the total',
      ),
    ).toBeInTheDocument();
    const usd = findingOf(`${T}/advisor-usd`);
    expect(usd.querySelector('.f-amount')).toHaveTextContent('US$75.00');
    expect(usd.querySelector('.f-amount')).toHaveClass('separate');
  });

  it('a JPY estate: zero-saving findings are counted "at JP¥0"', async () => {
    await open(
      '#/optimization/orphan/current',
      kinds({
        billing_currency: 'JPY',
        items: [
          finding({ currency: 'JPY', savings_amount: 0 }),
          finding({ currency: 'JPY', target_resource_id: `${T}/d2`, savings_amount: 1500 }),
        ],
      }),
    );
    expect(status()).toHaveTextContent('Orphans: 2 finding(s), 1 at JP¥0 hidden.');
    expect(panel().querySelector('.headline-val')).toHaveTextContent('JP¥1,500');
    expect(panel().querySelector('.zero-hidden')).toHaveTextContent(
      '1 finding at JP¥0 hidden: show',
    );
  });

  it('no billing currency recorded (404 on every route): the empty state, no section errors', async () => {
    const msg = 'no billing currency recorded: run sync --month YYYY-MM';
    stubFetch(() => ({ status: 404, body: JSON.stringify({ error: msg, code: 'no_cost_data' }) }));
    const EMPTY_STATE = 'No cost data synced yet — run azurecostmap sync --month YYYY-MM';
    // `all` mounts the changes section; reservation waste its summary and utilisation table.
    renderApp('#/optimization/all/current');
    await waitFor(() => expect(status()).toHaveTextContent(EMPTY_STATE));
    expect(status()).not.toHaveClass('error');
    expect(within(panel()).queryByText(/failed to load/i)).toBeNull();
    expect(panel().querySelector('.headline')).toBeNull();
    // The header's CSV link would download the same 404 body.
    expect(screen.queryByRole('link', { name: 'Download CSV' })).toBeNull();
    goTo('#/optimization/reservation-waste/current');
    await waitFor(() => expect(status()).toHaveTextContent(EMPTY_STATE));
    expect(within(panel()).queryByText(/failed to load/i)).toBeNull();
    expect(within(panel()).queryByRole('table')).toBeNull();
  });
});

describe('What was checked', () => {
  // The wire shape of `coverageJSON`; Go always sends `skipped`.
  const RETIER_COV = {
    check: 'disk-retier',
    ui_kind: 'disk-retier',
    examined: 23,
    flagged: 10,
    not_flagged: 6,
    skipped: [
      { reason: 'no-metric', count: 2 },
      { reason: 'os-disk', count: 5 },
    ],
  };
  const ORPHAN_DISK_COV = {
    check: 'orphan-disk',
    ui_kind: 'orphan',
    examined: 4,
    flagged: 1,
    not_flagged: 3,
    skipped: [],
  };

  function coverageSection(): HTMLElement {
    const details = within(panel())
      .getByText(/^What was checked/)
      .closest('details');
    if (!(details instanceof HTMLElement)) throw new Error('no coverage section');
    return details;
  }
  function lines(): string[] {
    return within(coverageSection())
      .getAllByRole('listitem', { hidden: true })
      .map((li) => li.textContent ?? '');
  }

  it('per kind: collapsed, its own check with skips, outside the live region, below kept', async () => {
    await open(
      '#/optimization/disk-retier/current',
      kinds({ ...EMPTY, coverage: [RETIER_COV], coverage_scope: 'tenant' }),
    );
    const details = coverageSection();
    expect(details).not.toHaveAttribute('open');
    // One .opt-coverage block per view, and it is this section's.
    expect(panel().querySelectorAll('.opt-coverage')).toHaveLength(1);
    expect(details.closest('.opt-coverage')).not.toBeNull();
    expect(within(details).getByText('What was checked (1 of 1 evaluated)').tagName).toBe(
      'SUMMARY',
    );
    expect(lines()).toEqual([
      'Disk re-tier: 23 examined — 10 flagged, 6 passed, 7 skipped (no metric 2, OS disk 5)',
    ]);
    expect(status()).not.toContainElement(details);
    // The UI has no subscription filter, so no tenant-wide note.
    expect(within(panel()).queryByText(/tenant/i)).toBeNull();
  });

  it('orphans: a check with no skips, the other three not evaluated', async () => {
    await open('#/optimization/orphan/current', kinds({ ...EMPTY, coverage: [ORPHAN_DISK_COV] }));
    expect(
      within(coverageSection()).getByText('What was checked (1 of 4 evaluated)'),
    ).toBeInTheDocument();
    expect(lines()).toEqual([
      'Orphan disks: 4 examined — 1 flagged, 3 passed, 0 skipped',
      'Orphan public IPs: not evaluated in the latest sync',
      'Orphan load balancers: not evaluated in the latest sync',
      'Orphan snapshots: not evaluated in the latest sync',
    ]);
  });

  it('coverage [] (no checks-ran sync): every expected check is not evaluated, also when unevaluated', async () => {
    await open(
      '#/optimization/reservation-resource/current',
      kinds({ unevaluated: true, items: [], coverage: [] }),
    );
    expect(
      within(coverageSection()).getByText('What was checked (0 of 1 evaluated)'),
    ).toBeInTheDocument();
    expect(lines()).toEqual(['Reservation estimate: not evaluated in the latest sync']);
  });

  it('unified with coverage []: all nine not evaluated, one .opt-coverage block', async () => {
    await open('#/optimization', () => ({ ...UNIFIED, coverage: [] }));
    expect(
      within(coverageSection()).getByText('What was checked (0 of 9 evaluated)'),
    ).toBeInTheDocument();
    expect(lines()).toEqual([
      'Orphan disks: not evaluated in the latest sync',
      'Orphan public IPs: not evaluated in the latest sync',
      'Orphan load balancers: not evaluated in the latest sync',
      'Orphan snapshots: not evaluated in the latest sync',
      'Disk re-tier: not evaluated in the latest sync',
      'Reservation estimate: not evaluated in the latest sync',
      'Reservation waste: not evaluated in the latest sync',
      'Savings-plan recommendations: not evaluated in the latest sync',
      'Azure Advisor: not evaluated in the latest sync',
    ]);
    // The degraded line (UNIFIED fixture) stays, outside the coverage block.
    expect(panel().querySelectorAll('.opt-coverage')).toHaveLength(1);
    expect(coverageSection()).not.toContainElement(panel().querySelector('.coverage'));
  });

  it('every reason label renders in the view', async () => {
    const codes: [string, string][] = [
      ['os-disk', 'OS disk'],
      ['no-metric', 'no metric'],
      ['not-premium-v1', 'not Premium SSD v1'],
      ['no-region', 'no region'],
      ['bursting', 'bursting enabled'],
      ['host-cache', 'ReadWrite host cache'],
      ['no-tier', 'no P-tier'],
      ['unknown-iops', 'IOPS unknown'],
      ['reservation-covered', 'reservation-covered'],
      ['savings-plan-covered', 'savings-plan-covered'],
      ['no-cost', 'no cost'],
      ['no-retail-price', 'no retail price'],
      ['unsupported-sku', 'unsupported SKU'],
      ['duplicate', 'duplicate row'],
    ];
    const all = {
      ...RETIER_COV,
      examined: 14,
      flagged: 0,
      not_flagged: 0,
      skipped: codes.map(([reason]) => ({ reason, count: 1 })),
    };
    await open('#/optimization/disk-retier/current', kinds({ ...EMPTY, coverage: [all] }));
    expect(lines()).toEqual([
      `Disk re-tier: 14 examined — 0 flagged, 0 passed, 14 skipped (${codes
        .map(([, label]) => `${label} 1`)
        .join(', ')})`,
    ]);
  });

  it('evaluated with 0 flagged reads differently from not evaluated', async () => {
    const waste = {
      check: 'reservation-waste',
      ui_kind: 'reservation-waste',
      examined: 3,
      flagged: 0,
      not_flagged: 3,
      skipped: [],
    };
    await open('#/optimization/reservation-waste/current', kinds({ ...EMPTY, coverage: [waste] }));
    expect(lines()).toEqual(['Reservation waste: 3 examined — 0 flagged, 3 passed, 0 skipped']);
  });

  it('unified: all nine checks, records filled in, an unknown reason code shown raw', async () => {
    const odd = { ...ORPHAN_DISK_COV, skipped: [{ reason: 'future-code', count: 1 }], examined: 5 };
    await open('#/optimization', () => ({ ...UNIFIED, coverage: [RETIER_COV, odd] }));
    expect(
      within(coverageSection()).getByText('What was checked (2 of 9 evaluated)'),
    ).toBeInTheDocument();
    expect(lines()).toEqual([
      'Orphan disks: 5 examined — 1 flagged, 3 passed, 1 skipped (future-code 1)',
      'Orphan public IPs: not evaluated in the latest sync',
      'Orphan load balancers: not evaluated in the latest sync',
      'Orphan snapshots: not evaluated in the latest sync',
      'Disk re-tier: 23 examined — 10 flagged, 6 passed, 7 skipped (no metric 2, OS disk 5)',
      'Reservation estimate: not evaluated in the latest sync',
      'Reservation waste: not evaluated in the latest sync',
      'Savings-plan recommendations: not evaluated in the latest sync',
      'Azure Advisor: not evaluated in the latest sync',
    ]);
  });

  it('sits below the kept section', async () => {
    await open('#/optimization', () => ({
      ...UNIFIED,
      kept_items: [
        {
          kind: 'orphan',
          action: 'delete',
          target_resource_id: `${DISKS}/disk-kept`,
          savings_amount: 12.5,
          currency: 'EUR',
          source: 'graph',
          as_of_run: 'run-0001',
          lookback: '',
          age_seconds: 0,
          stale: false,
          kept_by_tag: true,
        },
      ],
      coverage: [],
    }));
    const kept = within(panel()).getByText(/^Kept by tag:/);
    expect(
      kept.compareDocumentPosition(coverageSection()) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });
});
