import { describe, expect, it } from 'vitest';
import {
  CHECK_LABELS,
  EXPECTED_CHECKS,
  REASON_LABELS,
  coverageLine,
  coverageLines,
  coverageOf,
  coverageSummary,
} from '@/lib/coverage';
import type { CoverageRecord } from '@/types/api';

function rec(over: Partial<CoverageRecord>): CoverageRecord {
  return {
    check: 'orphan-disk',
    ui_kind: 'orphan',
    examined: 0,
    flagged: 0,
    not_flagged: 0,
    skipped: [],
    ...over,
  };
}

const RETIER = rec({
  check: 'disk-retier',
  ui_kind: 'disk-retier',
  examined: 23,
  flagged: 10,
  not_flagged: 6,
  skipped: [
    { reason: 'no-metric', count: 2 },
    { reason: 'os-disk', count: 5 },
  ],
});

describe('coverage labels', () => {
  it('label every check id and every skip code', () => {
    expect(Object.keys(CHECK_LABELS).sort()).toEqual(
      [
        'advisor',
        'disk-retier',
        'orphan-disk',
        'orphan-load-balancer',
        'orphan-public-ip',
        'orphan-snapshot',
        'reservation-estimate',
        'reservation-waste',
        'savings-plan-context',
      ].sort(),
    );
    expect(Object.keys(REASON_LABELS).sort()).toEqual(
      [
        'os-disk',
        'no-metric',
        'not-premium-v1',
        'no-region',
        'bursting',
        'host-cache',
        'no-tier',
        'unknown-iops',
        'reservation-covered',
        'savings-plan-covered',
        'no-cost',
        'no-retail-price',
        'unsupported-sku',
        'duplicate',
      ].sort(),
    );
  });

  it('expected checks per view: unified all nine, each kind its own', () => {
    expect(EXPECTED_CHECKS.all).toHaveLength(9);
    expect(new Set(EXPECTED_CHECKS.all)).toEqual(new Set(Object.keys(CHECK_LABELS)));
    expect(EXPECTED_CHECKS.orphan).toEqual([
      'orphan-disk',
      'orphan-public-ip',
      'orphan-load-balancer',
      'orphan-snapshot',
    ]);
    expect(EXPECTED_CHECKS['disk-retier']).toEqual(['disk-retier']);
    expect(EXPECTED_CHECKS['reservation-resource']).toEqual(['reservation-estimate']);
    expect(EXPECTED_CHECKS['reservation-waste']).toEqual(['reservation-waste']);
  });
});

describe('coverageLine', () => {
  it('with skips: counts, then each reason in wire order', () => {
    expect(coverageLine(RETIER)).toBe(
      'Disk re-tier: 23 examined — 10 flagged, 6 passed, 7 skipped (no metric 2, OS disk 5)',
    );
  });

  it('no skips: 0 skipped, no parenthesis', () => {
    expect(coverageLine(rec({ examined: 4, flagged: 1, not_flagged: 3 }))).toBe(
      'Orphan disks: 4 examined — 1 flagged, 3 passed, 0 skipped',
    );
  });

  it('evaluated over an empty population still reads as evaluated', () => {
    expect(coverageLine(rec({}))).toBe('Orphan disks: 0 examined — 0 flagged, 0 passed, 0 skipped');
  });

  it('unknown reason code and unknown check fall back to the raw code', () => {
    expect(
      coverageLine(
        rec({
          check: 'new-check',
          examined: 1234,
          skipped: [{ reason: 'odd-reason', count: 1234 }],
        }),
      ),
    ).toBe('new-check: 1,234 examined — 0 flagged, 0 passed, 1,234 skipped (odd-reason 1,234)');
  });

  it('renders every skip reason code with its label', () => {
    const codes = [
      'os-disk',
      'no-metric',
      'not-premium-v1',
      'no-region',
      'bursting',
      'host-cache',
      'no-tier',
      'unknown-iops',
      'reservation-covered',
      'savings-plan-covered',
      'no-cost',
      'no-retail-price',
      'unsupported-sku',
      'duplicate',
    ];
    const line = coverageLine(
      rec({ examined: 14, skipped: codes.map((reason) => ({ reason, count: 1 })) }),
    );
    expect(line).toBe(
      'Orphan disks: 14 examined — 0 flagged, 0 passed, 14 skipped (OS disk 1, no metric 1, ' +
        'not Premium SSD v1 1, no region 1, bursting enabled 1, ReadWrite host cache 1, no P-tier 1, ' +
        'IOPS unknown 1, reservation-covered 1, savings-plan-covered 1, no cost 1, ' +
        'no retail price 1, unsupported SKU 1, duplicate row 1)',
    );
  });
});

describe('coverageLines', () => {
  it('per kind: a record per expected check, a missing one is "not evaluated in the latest sync"', () => {
    const disk = rec({ examined: 2, not_flagged: 2 });
    expect(coverageLines('orphan', [disk]).map((l) => l.text)).toEqual([
      'Orphan disks: 2 examined — 0 flagged, 2 passed, 0 skipped',
      'Orphan public IPs: not evaluated in the latest sync',
      'Orphan load balancers: not evaluated in the latest sync',
      'Orphan snapshots: not evaluated in the latest sync',
    ]);
  });

  it('coverage [] → every expected check not evaluated; unified lists all nine', () => {
    expect(coverageLines('disk-retier', []).map((l) => l.text)).toEqual([
      'Disk re-tier: not evaluated in the latest sync',
    ]);
    const all = coverageLines('all', []);
    expect(all).toHaveLength(9);
    expect(all.every((l) => l.text.endsWith(': not evaluated in the latest sync'))).toBe(true);
  });

  it('unified: expected order, records filled in, an unexpected record appended', () => {
    const extra = rec({ check: 'new-check', ui_kind: '' });
    const lines = coverageLines('all', [extra, RETIER]);
    expect(lines.map((l) => l.check)).toEqual([...EXPECTED_CHECKS.all, 'new-check']);
    expect(lines[4]?.text).toBe(coverageLine(RETIER));
    expect(lines[9]?.text).toBe(coverageLine(extra));
  });
});

describe('coverageSummary / coverageOf', () => {
  it('N of M evaluated, over the expected checks only', () => {
    expect(coverageSummary('all', [])).toBe('What was checked (0 of 9 evaluated)');
    expect(coverageSummary('disk-retier', [RETIER])).toBe('What was checked (1 of 1 evaluated)');
    // A record outside the view's expected checks does not count.
    expect(coverageSummary('orphan', [RETIER, rec({})])).toBe(
      'What was checked (1 of 4 evaluated)',
    );
  });

  it('a missing coverage field reads as []', () => {
    const body = {
      billing_currency: 'EUR',
      unevaluated: false,
      items: [],
      foreign_items: [],
      context_items: [],
    };
    expect(coverageOf(body)).toEqual([]);
    expect(coverageOf({ ...body, coverage: [RETIER] })).toEqual([RETIER]);
  });
});
