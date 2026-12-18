import { act, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import CHANGES from '@/test/fixtures/changes.json';
import TREND from '@/test/fixtures/trend.json';
import UNIFIED from '@/test/fixtures/unified.json';
import UTILISATION from '@/test/fixtures/utilisation.json';

const IMG = '<img src=x onerror=alert(1)>';
const SENTENCE =
  'Since last sync: 1 new (€40.25) (+1 context), 0 reopened (€0.00), 1 resolved (€9.75), headline €1,200.00 → €1,234.56 (€4.06 from changed amounts and overlaps)';

function open(changes: FakeResponse, hash = '#/optimization'): void {
  stubFetch((url) => {
    if (url.startsWith('/api/changes')) return changes;
    if (url.startsWith('/api/trend')) return TREND;
    if (url.startsWith('/api/reservations/utilisation')) return UTILISATION;
    return UNIFIED;
  });
  renderApp(hash);
}
function panel(): HTMLElement {
  return screen.getByRole('tabpanel', { name: 'Optimization' });
}
async function section(): Promise<HTMLElement> {
  const summary = await within(panel()).findByText(/^Since last sync:/, { selector: 'summary' });
  const details = summary.closest('details');
  if (!details) throw new Error('no details');
  return details;
}

beforeEach(() => {
  // The trend fixture's newest complete month is 2026-11 at this date.
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe('Since last sync', () => {
  it('a collapsed disclosure whose summary is the CLI sentence (counts, +N context)', async () => {
    open(CHANGES);
    const details = await section();
    expect(details).not.toHaveAttribute('open');
    expect(within(details).getByText(SENTENCE, { selector: 'summary' })).toBeInTheDocument();
    // Outside the live region: the panel keeps its one status line.
    expect(within(panel()).getAllByRole('status')).toHaveLength(1);
    expect(within(panel()).getByRole('status')).not.toHaveTextContent('Since last sync');
  });

  it('a resource target links to the graph focus; a synthetic one is plain text; names stay text', async () => {
    open(CHANGES);
    const details = await section();
    const vm = CHANGES.new[0]?.target_resource_id ?? '';
    const link = within(details).getByRole('link', { hidden: true, name: vm });
    expect(link).toHaveAttribute(
      'href',
      `#/explore/graph/2026-11/${encodeURIComponent(`resource:${vm.toLowerCase()}`)}`,
    );
    expect(link).toHaveTextContent(IMG);
    expect(details.querySelector('img')).toBeNull();
    const sp = within(details).getByText(
      'synthetic://savings-plan/Shared/compute-savings-plan/P3Y',
    );
    expect(sp.closest('a')).toBeNull();
    // A resolved resource is often gone from the graph month: plain text, even for an ARM id.
    const disk = within(details).getByText(CHANGES.resolved[0]?.target_resource_id ?? '');
    expect(disk.closest('a')).toBeNull();
    // USD in its own currency, never as EUR.
    expect(within(details).getByText('US$1,234.50')).toBeInTheDocument();
  });

  it('lists New / Reopened / Resolved; an empty list says so', async () => {
    open(CHANGES);
    const details = await section();
    // Section heads match the USD section's (`div.opt-section-head`, UnifiedResult).
    const heads = [...details.querySelectorAll('.opt-section-head')];
    expect(heads.map((h) => h.textContent)).toEqual(['New (2)', 'Reopened (0)', 'Resolved (1)']);
    const reopened = heads[1]?.nextElementSibling;
    expect(reopened).toHaveTextContent('None.');
    expect(within(details).getByText('Action: Delete')).toBeInTheDocument();
  });

  it('first run reads "No previous sync to compare", with no lists', async () => {
    open({
      ...CHANGES,
      first_run: true,
      previous_run_id: null,
      headline_from: null,
      other_amount: null,
    });
    expect(await within(panel()).findByText('No previous sync to compare')).toBeInTheDocument();
    expect(panel().querySelector('details.changes')).toBeNull();
  });

  it('no summary yet (200, first_run, null run fields, empty lists) reads the same line', async () => {
    open({
      run_id: null,
      ts: null,
      previous_run_id: null,
      first_run: true,
      headline_from: null,
      headline_to: null,
      open_count: 0,
      new_amount: 0,
      reopened_amount: 0,
      resolved_amount: 0,
      other_amount: null,
      new_count: 0,
      reopened_count: 0,
      resolved_count: 0,
      billing_currency: 'EUR',
      new_foreign_count: 0,
      reopened_foreign_count: 0,
      resolved_foreign_count: 0,
      new_context_count: 0,
      reopened_context_count: 0,
      resolved_context_count: 0,
      new: [],
      reopened: [],
      resolved: [],
    });
    expect(await within(panel()).findByText('No previous sync to compare')).toBeInTheDocument();
  });

  it('no billing currency recorded (404): the server message says to run a cost sync', async () => {
    const msg = 'no billing currency recorded: run sync --month YYYY-MM';
    open({ status: 404, body: JSON.stringify({ error: msg, code: 'no_cost_data' }) });
    expect(
      await within(panel()).findByText(`Since last sync: Failed to load: HTTP 404: ${msg}`),
    ).toBeInTheDocument();
  });

  it('an error shows the status and server message, outside the live region', async () => {
    open({ status: 500, body: '{"error":"reading changes"}' });
    const err = await within(panel()).findByText(/^Since last sync: Failed to load:/);
    expect(err).toHaveTextContent('reading changes');
    expect(err.closest('[role="status"]')).toBeNull();
  });

  it('a failed refetch keeps the line already shown', async () => {
    let fail = false;
    stubFetch((url) => {
      if (url.startsWith('/api/changes'))
        return fail ? { status: 500, body: '{"error":"reading changes"}' } : CHANGES;
      if (url.startsWith('/api/trend')) return TREND;
      return UNIFIED;
    });
    renderApp('#/optimization');
    await section();
    fail = true;
    // Leaving and re-entering the unified view remounts the section (staleTime 0: refetch).
    act(() => {
      window.location.hash = '#/optimization/orphan/current';
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    });
    act(() => {
      window.location.hash = '#/optimization';
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    });
    await waitFor(() =>
      expect(vi.mocked(fetch).mock.calls.filter((c) => c[0] === '/api/changes')).toHaveLength(2),
    );
    expect(await section()).toBeInTheDocument();
    expect(within(panel()).queryByText(/Failed to load/)).toBeNull();
  });

  it('only on the unified view', async () => {
    open(CHANGES, '#/optimization/orphan/current');
    await waitFor(() =>
      expect(within(panel()).getByRole('status')).not.toHaveTextContent('Loading…'),
    );
    expect(within(panel()).queryByText(/Since last sync/)).toBeNull();
  });
});
