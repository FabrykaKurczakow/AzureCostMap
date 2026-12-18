// Per-check coverage lines. Check ids and skip codes: the `model.Check*` and `model.Skip*` constants.
import { fmtCount } from '@/lib/format';
import type { Kind } from '@/lib/optimization';
import type { CoverageRecord, RecommendationsEnvelope, UnifiedEnvelope } from '@/types/api';

export const CHECK_LABELS: Partial<Record<string, string>> = {
  'orphan-disk': 'Orphan disks',
  'orphan-public-ip': 'Orphan public IPs',
  'orphan-load-balancer': 'Orphan load balancers',
  'orphan-snapshot': 'Orphan snapshots',
  'disk-retier': 'Disk re-tier',
  'reservation-estimate': 'Reservation estimate',
  'reservation-waste': 'Reservation waste',
  'savings-plan-context': 'Savings-plan recommendations',
  advisor: 'Azure Advisor',
};

export const REASON_LABELS: Partial<Record<string, string>> = {
  'os-disk': 'OS disk',
  'no-metric': 'no metric',
  'not-premium-v1': 'not Premium SSD v1',
  'no-region': 'no region',
  bursting: 'bursting enabled',
  'host-cache': 'ReadWrite host cache',
  'no-tier': 'no P-tier',
  'unknown-iops': 'IOPS unknown',
  'reservation-covered': 'reservation-covered',
  'savings-plan-covered': 'savings-plan-covered',
  'no-cost': 'no cost',
  'no-retail-price': 'no retail price',
  'unsupported-sku': 'unsupported SKU',
  duplicate: 'duplicate row',
};

const ORPHAN_CHECKS = [
  'orphan-disk',
  'orphan-public-ip',
  'orphan-load-balancer',
  'orphan-snapshot',
] as const;

/**
 * The checks each view expects a record for (check → UI kind map). Hard-coded here
 * because a check that did not run sends no record, so nothing on the wire names it.
 */
export const EXPECTED_CHECKS: Record<Kind, readonly string[]> = {
  all: [
    ...ORPHAN_CHECKS,
    'disk-retier',
    'reservation-estimate',
    'reservation-waste',
    'savings-plan-context',
    'advisor',
  ],
  orphan: ORPHAN_CHECKS,
  'disk-retier': ['disk-retier'],
  'reservation-resource': ['reservation-estimate'],
  'reservation-waste': ['reservation-waste'],
};

/** An envelope's coverage records; missing (older fixtures) reads as none. */
export function coverageOf(body: RecommendationsEnvelope | UnifiedEnvelope): CoverageRecord[] {
  return body.coverage ?? [];
}

function checkLabel(check: string): string {
  return CHECK_LABELS[check] ?? check;
}

/** "Disk re-tier: 23 examined — 10 flagged, 6 passed, 7 skipped (no metric 2, OS disk 5)". */
export function coverageLine(c: CoverageRecord): string {
  const skipped = c.skipped.reduce((s, k) => s + k.count, 0);
  const reasons =
    c.skipped.length > 0
      ? ` (${c.skipped.map((k) => `${REASON_LABELS[k.reason] ?? k.reason} ${fmtCount(k.count)}`).join(', ')})`
      : '';
  return (
    `${checkLabel(c.check)}: ${fmtCount(c.examined)} examined — ${fmtCount(c.flagged)} flagged, ` +
    `${fmtCount(c.not_flagged)} passed, ${fmtCount(skipped)} skipped${reasons}`
  );
}

export interface CoverageLine {
  check: string;
  text: string;
}

/**
 * One line per expected check of the view, in that order: its record, or "not evaluated in the
 * latest sync" when the sync sent none. A record for a check outside the list is appended, not dropped.
 */
export function coverageLines(kind: Kind, coverage: CoverageRecord[]): CoverageLine[] {
  const byCheck = new Map(coverage.map((c) => [c.check, c]));
  const expected = EXPECTED_CHECKS[kind];
  const lines = expected.map((check) => {
    const c = byCheck.get(check);
    return {
      check,
      text: c ? coverageLine(c) : `${checkLabel(check)}: not evaluated in the latest sync`,
    };
  });
  const extras = coverage
    .filter((c) => !expected.includes(c.check))
    .map((c) => ({ check: c.check, text: coverageLine(c) }));
  return [...lines, ...extras];
}

/** The section's summary: "N of M evaluated", over the checks the view expects. */
export function coverageSummary(kind: Kind, coverage: CoverageRecord[]): string {
  const expected = EXPECTED_CHECKS[kind];
  const evaluated = expected.filter((check) => coverage.some((c) => c.check === check)).length;
  return `What was checked (${evaluated} of ${expected.length} evaluated)`;
}
