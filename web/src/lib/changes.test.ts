import { describe, expect, it } from 'vitest';
import { changeTargetHref, changesLine } from '@/lib/changes';
import type { ChangesEnvelope } from '@/types/api';

const BASE: ChangesEnvelope = {
  billing_currency: 'EUR',
  run_id: 'run-2',
  ts: '2026-12-17T10:00:00Z',
  previous_run_id: 'run-1',
  first_run: false,
  headline_from: 1200,
  headline_to: 1234.56,
  open_count: 4,
  new_amount: 40,
  reopened_amount: 0,
  resolved_amount: 10,
  other_amount: 4.56,
  new_count: 2,
  reopened_count: 0,
  resolved_count: 1,
  new_foreign_count: 0,
  reopened_foreign_count: 0,
  resolved_foreign_count: 0,
  new_context_count: 0,
  reopened_context_count: 0,
  resolved_context_count: 0,
  new: [],
  reopened: [],
  resolved: [],
};

describe('changesLine', () => {
  it('builds the CLI sentence from the wire fields, in the billing currency', () => {
    expect(changesLine(BASE)).toBe(
      'Since last sync: 2 new (€40.00), 0 reopened (€0.00), 1 resolved (€10.00), headline €1,200.00 → €1,234.56 (€4.56 from changed amounts and overlaps)',
    );
  });

  it('a negative other amount carries a leading minus, never a plus; −0.001 has no sign', () => {
    expect(changesLine({ ...BASE, other_amount: -12.75 })).toContain(
      '(-€12.75 from changed amounts and overlaps)',
    );
    expect(changesLine({ ...BASE, other_amount: -0.001 })).toContain(
      '(€0.00 from changed amounts and overlaps)',
    );
  });

  it('counts are the server counts, not the list lengths; foreign and context counts apart', () => {
    const line = changesLine({
      ...BASE,
      new_count: 1,
      new_foreign_count: 1,
      new_context_count: 3,
      resolved_context_count: 2,
    });
    expect(line).toContain('1 new (€40.00) (+1 foreign-currency) (+3 context),');
    expect(line).toContain('0 reopened (€0.00),');
    expect(line).toContain('1 resolved (€10.00) (+2 context),');
  });

  it('a JPY estate: whole yen, the JP¥ symbol', () => {
    const line = changesLine({
      ...BASE,
      billing_currency: 'JPY',
      new_amount: 4000,
      resolved_amount: 1500,
      headline_from: 120000,
      headline_to: 125000.4,
      other_amount: 2500.4,
    });
    expect(line).toBe(
      'Since last sync: 2 new (JP¥4,000), 0 reopened (JP¥0), 1 resolved (JP¥1,500), headline JP¥120,000 → JP¥125,000 (JP¥2,500 from changed amounts and overlaps)',
    );
  });

  it('zero counts', () => {
    const line = changesLine({
      ...BASE,
      new_count: 0,
      resolved_count: 0,
      new_amount: 0,
      resolved_amount: 0,
      headline_from: 5,
      headline_to: 5,
      other_amount: 0,
    });
    expect(line).toBe(
      'Since last sync: 0 new (€0.00), 0 reopened (€0.00), 0 resolved (€0.00), headline €5.00 → €5.00 (€0.00 from changed amounts and overlaps)',
    );
  });

  it('first run, no summary at all, or a null headline read "No previous sync to compare"', () => {
    const first = {
      ...BASE,
      first_run: true,
      previous_run_id: null,
      headline_from: null,
      other_amount: null,
    };
    expect(changesLine(first)).toBe('No previous sync to compare');
    expect(changesLine({ ...first, run_id: null, ts: null, headline_to: null })).toBe(
      'No previous sync to compare',
    );
    expect(changesLine({ ...BASE, other_amount: null })).toBe('No previous sync to compare');
  });
});

describe('changeTargetHref', () => {
  const ARM = '/subscriptions/S/resourceGroups/RG/providers/X/y/Z';
  it('a resource-group resource opens the graph on its lower-cased resource node', () => {
    expect(changeTargetHref(ARM, '2026-11')).toBe(
      `#/explore/graph/2026-11/${encodeURIComponent(`resource:${ARM.toLowerCase()}`)}`,
    );
    expect(changeTargetHref(ARM.toUpperCase(), '2026-11')).toBe(changeTargetHref(ARM, '2026-11'));
  });
  it('synthetic, empty, subscription, RG or subscription-scope ids, or no month: no link', () => {
    expect(changeTargetHref('synthetic://savings-plan/x', '2026-11')).toBeNull();
    expect(changeTargetHref('', '2026-11')).toBeNull();
    expect(changeTargetHref('/subscriptions/S', '2026-11')).toBeNull();
    expect(changeTargetHref('/subscriptions/S/resourceGroups/RG', '2026-11')).toBeNull();
    expect(
      changeTargetHref(
        '/subscriptions/S/providers/Microsoft.Capacity/reservationOrders/o1',
        '2026-11',
      ),
    ).toBeNull();
    expect(changeTargetHref(ARM, null)).toBeNull();
  });
});
