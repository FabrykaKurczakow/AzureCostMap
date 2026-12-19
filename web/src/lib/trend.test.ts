import { describe, expect, it } from 'vitest';
import {
  OTHER,
  chartModel,
  chartSeries,
  chartTitle,
  estimateNote,
  fmtDelta,
  monthLabel,
  monthSuffix,
  niceStep,
  tableModel,
  topRoundedPath,
  trendStatus,
  trendView,
  untrackedNote,
} from '@/lib/trend';
import TREND from '@/test/fixtures/trend.json';
import type { CostTrend, MonthTrend } from '@/types/api';

// Expected values are literals, never recomputed.
const BODY: CostTrend = TREND;
const NOW = '2026-12';
const [OCT, NOV, DEC] = BODY.series as [MonthTrend, MonthTrend, MonthTrend];

function month(
  m: string,
  envs: Record<string, number>,
  res: Record<string, number> = {},
): MonthTrend {
  const sum = (o: Record<string, number>): number => Object.values(o).reduce((a, v) => a + v, 0);
  return {
    month: m,
    total_amount: sum(envs),
    reservation_amount: sum(res),
    by_environment: envs,
    by_environment_reservation_amount: res,
    untracked: { count: 0, amount: 0, by_type: [] },
    purchases_amount: 0,
  };
}

/** A trend response; synthetic billing currency EUR unless given. */
function trend(environments: string[], series: MonthTrend[], currency = 'EUR'): CostTrend {
  return { billing_currency: currency, environments, series };
}

describe('niceStep', () => {
  it('picks 1/2/2.5/5/10 × 10ⁿ for ~count intervals', () => {
    expect(niceStep(14500, 4)).toBe(5000);
    expect(niceStep(4000, 4)).toBe(1000);
    expect(niceStep(7000, 4)).toBe(2000);
    expect(niceStep(9000, 4)).toBe(2500);
    expect(niceStep(1, 4)).toBe(0.25);
    expect(niceStep(39, 4)).toBe(10);
  });
});

describe('chartSeries', () => {
  it('keeps ≤ 8 environments as they are', () => {
    const s = chartSeries(['a', 'b']);
    expect(s.names).toEqual(['a', 'b']);
    expect(s.valueOf(month('m', { a: 3 }), 'b')).toBe(0);
  });

  it('the 9th+ environment folds into Other; kept + Other conserves the month', () => {
    const s = chartSeries(BODY.environments);
    expect(s.names).toEqual([
      'prod',
      'dev',
      '<img src=x onerror=alert(1)>',
      'staging',
      'unknown',
      'Ünïcödé-環境-プロダクション-very-long-environment-name-العربية',
      'test',
      OTHER,
    ]);
    expect(s.valueOf(NOV, OTHER)).toBe(160); // qa 100 + sandbox 60
    expect(s.resOf(NOV, OTHER)).toBe(6);
    for (const m of BODY.series) {
      const v = trendView(m);
      const all = s.names.reduce((a, n) => a + s.valueOf(v, n), 0);
      expect(all).toBeCloseTo(v.total_amount, 9);
      const res = s.names.reduce((a, n) => a + s.resOf(v, n), 0);
      expect(res).toBeCloseTo(v.reservation_amount, 9);
    }
  });

  it('an environment absent from a month reads as 0', () => {
    const s = chartSeries(BODY.environments);
    expect(s.valueOf(OCT, 'unknown')).toBe(0);
    expect(s.resOf(OCT, 'test')).toBe(0);
  });
});

describe('month labels and notes', () => {
  it('trendView shows the estimate when present, else the actuals', () => {
    expect(trendView(DEC).total_amount).toBe(14500);
    expect(trendView(NOV).total_amount).toBe(14000);
  });

  it('"est." for an estimate, "MTD, partial" for the current month without one', () => {
    expect(monthSuffix(DEC, NOW)).toBe('est.');
    expect(monthSuffix(NOV, NOW)).toBe('');
    expect(monthSuffix(NOV, '2026-11')).toBe('MTD, partial');
    expect(monthLabel(DEC, NOW)).toBe('2026-12 (est.)');
    expect(monthLabel(NOV, '2026-11')).toBe('2026-11 (MTD, partial)');
    expect(monthLabel(OCT, NOW)).toBe('2026-10');
  });

  it('estimateNote, with the pending-reservation clause only when status != ok', () => {
    expect(estimateNote(DEC)).toBe(
      'estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced)',
    );
    if (!DEC.estimate) throw new Error('fixture: 2026-12 carries an estimate');
    const ok: MonthTrend = {
      ...DEC,
      estimate: { ...DEC.estimate, pending_reservation_status: 'ok' },
    };
    expect(estimateNote(ok)).toBe('estimate, data through Dec 4');
    expect(estimateNote(NOV)).toBe('');
  });

  it('status text and the empty series', () => {
    expect(trendStatus(BODY)).toBe('3 month(s): 2026-10 → 2026-12');
    expect(trendStatus(trend([], []))).toBe('No synced months yet.');
  });
});

describe('fmtDelta', () => {
  it('signed amount and %, U+2212 for negatives', () => {
    expect(fmtDelta(14500, 14000, 'EUR')).toBe('+€500.00 (+3.6%)');
    expect(fmtDelta(9600, 14000, 'EUR')).toBe('−€4,400.00 (−31.4%)');
    expect(fmtDelta(5, 5, 'EUR')).toBe('€0.00 (0.0%)');
    expect(fmtDelta(14500, 14000, 'JPY')).toBe('+JP¥500 (+3.6%)');
  });

  it('the % is omitted when prev displays as zero in the currency', () => {
    expect(fmtDelta(10, 0.0022, 'EUR')).toBe('+€10.00');
    expect(fmtDelta(10, 0, 'EUR')).toBe('+€10.00');
    expect(fmtDelta(10, 0.005, 'EUR')).toBe('+€10.00 (+199900.0%)');
    // ¥0.4 displays as ¥0: no %; ¥0.5 rounds to ¥1: the % is shown.
    expect(fmtDelta(10, 0.4, 'JPY')).toBe('+JP¥10');
    expect(fmtDelta(10, 0.5, 'JPY')).toBe('+JP¥10 (+1900.0%)');
  });
  it('a change that displays as zero has no sign, nor does its %', () => {
    expect(fmtDelta(100.001, 100, 'EUR')).toBe('€0.00 (0.0%)');
  });
});

describe('topRoundedPath', () => {
  it('rounds the top corners by min(6, w/2, h)', () => {
    expect(topRoundedPath(10, 20, 24, 100)).toBe('M10,120V26Q10,20 16,20H28Q34,20 34,26V120Z');
    expect(topRoundedPath(0, 0, 24, 2)).toBe('M0,2V2Q0,0 2,0H22Q24,0 24,2V2Z');
  });
});

describe('chartModel', () => {
  const m = chartModel(BODY, NOW);

  it('niceStep axis, compact ticks at axisMax ≥ €10,000, axis line at 0', () => {
    expect(m.ticks.map((t) => t.label)).toEqual(['€0', '€5K', '€10K', '€15K']);
    expect(m.ticks.map((t) => t.axis)).toEqual([true, false, false, false]);
    const ys = [284, 197.333, 110.667, 24];
    m.ticks.forEach((t, i) => expect(t.y).toBeCloseTo(ys[i] ?? NaN, 2));
    expect(m.width).toBe(64 + 3 * 104 + 16);
    expect(m.height).toBe(326);
  });

  it('full ticks below €10,000', () => {
    const small = chartModel(trend(['a'], [month('2026-01', { a: 3900 })]), NOW);
    expect(small.ticks.map((t) => t.label)).toEqual(['€0', '€1,000', '€2,000', '€3,000', '€4,000']);
  });

  it('"≈ " prefixes the estimate total only', () => {
    expect(m.bars.map((b) => b.totalText)).toEqual(['€9,600.00', '€14,000.00', '≈ €14,500.00']);
  });

  it('tick second line', () => {
    expect(m.bars.map((b) => b.suffix)).toEqual(['', '', 'est.']);
  });

  it('reservation part at the base, only the topmost part rounded, parts conserve the bar', () => {
    for (const b of m.bars) {
      expect(b.parts.filter((p) => p.rounded)).toHaveLength(1);
      expect(b.parts[b.parts.length - 1]?.rounded).toBe(true);
    }
    const prod = m.bars[1]?.parts.filter((p) => p.slot === 1) ?? [];
    expect(prod.map((p) => [p.res, p.amount])).toEqual([
      [true, 2000],
      [false, 7000],
    ]);
    // The reservation part sits below (larger y) the on-demand part.
    expect((prod[0]?.top ?? 0) > (prod[1]?.top ?? 0)).toBe(true);
    // Σ drawn EUR of a bar = its clamped total (test −20 is drawn as 0).
    const nov = m.bars[1]?.parts.reduce((a, p) => a + p.amount, 0);
    expect(nov).toBeCloseTo(14020, 9);
  });

  it('one segment per drawn environment spans its parts; only the topmost is rounded', () => {
    for (const b of m.bars) {
      expect(b.segs.map((s) => s.rounded)).toEqual(b.segs.map((_, k) => k === b.segs.length - 1));
      for (const s of b.segs) {
        const own = b.parts.filter((p) => p.slot === s.slot);
        expect(Math.min(...own.map((p) => p.top))).toBeCloseTo(s.top, 9);
        expect(Math.max(...own.map((p) => p.top + p.h))).toBeCloseTo(s.top + s.h, 9);
      }
      expect(new Set(b.parts.map((p) => p.slot))).toEqual(new Set(b.segs.map((s) => s.slot)));
    }
    // Stacked segments sit 2 px apart; the column top stays at the total's y.
    const nov = m.bars[1]?.segs ?? [];
    for (let k = 1; k < nov.length; k++) {
      expect((nov[k - 1]?.top ?? 0) - ((nov[k]?.top ?? 0) + (nov[k]?.h ?? 0))).toBeCloseTo(2, 9);
    }
    expect(nov[nov.length - 1]?.top).toBeCloseTo((m.bars[1]?.totalY ?? 0) + 6, 9);
  });

  it('a negative environment sum is drawn as 0 (no part for it)', () => {
    expect(m.bars[1]?.parts.some((p) => p.slot === 7)).toBe(false);
    expect(m.bars[0]?.parts.some((p) => p.slot === 7)).toBe(true);
  });

  it('estimate tooltips carry the month-to-date actual; the dashed outline only on estimates', () => {
    const dec = m.bars[2];
    expect(dec?.est).toBe(true);
    expect(dec?.outline?.title).toBe(
      '2026-12 estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced): €14,500.00; month-to-date actual €1,900.00',
    );
    expect(dec?.parts[0]?.title).toBe(
      'prod — reservation — 2026-12 (estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced)): €2,100.00; month-to-date actual €300.00',
    );
    expect(dec?.parts[1]?.title).toBe(
      'prod — on-demand and other — 2026-12 (estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced)): €7,200.00; month-to-date actual €900.00',
    );
    expect(m.bars[1]?.outline).toBeUndefined();
    expect(m.bars[1]?.parts[0]?.title).toBe('prod — reservation — 2026-11: €2,000.00');
  });

  it('an all-zero series draws nothing and does not divide by zero', () => {
    const z = chartModel(trend(['a'], [month('2026-01', { a: 0 })]), NOW);
    expect(z.ticks.map((t) => t.label)).toEqual(['€0', '€0', '€1', '€1', '€1']);
    expect(z.bars[0]?.parts).toEqual([]);
    expect(z.bars[0]?.totalText).toBe('€0.00');
  });

  it('the title names the billing currency', () => {
    expect(m.title).toBe(chartTitle('EUR'));
    expect(chartTitle('PLN')).toMatch(/^Monthly amortized cost by environment, stacked, in PLN;/);
  });

  it('JPY: whole-yen totals and ticks; slots and the tick margin widen for longer labels', () => {
    const big = 1234567890;
    const jpy = chartModel(
      trend(['a'], [month('2026-01', { a: big }), month('2026-02', { a: 3 })], 'JPY'),
      NOW,
    );
    expect(jpy.bars.map((b) => b.totalText)).toEqual(['JP¥1,234,567,890', 'JP¥3']);
    expect(jpy.ticks.map((t) => t.label)).toEqual(['JP¥0', 'JP¥500M', 'JP¥1B', 'JP¥1.5B']);
    // 16 characters at ~7 px + padding: wider than the 104 px EUR slot, and every bar spaced by it.
    const band = (jpy.bars[1]?.cx ?? 0) - (jpy.bars[0]?.cx ?? 0);
    expect(band).toBeGreaterThanOrEqual('JP¥1,234,567,890'.length * 7);
    expect(jpy.width).toBe(jpy.plotLeft + 2 * band + 16);
    // A long whole-unit tick (PLN under 10,000) widens the left margin past 64 px.
    const pln = chartModel(trend(['a'], [month('2026-01', { a: 3900 })], 'PLN'), NOW);
    expect(pln.ticks.at(-1)?.label).toBe('PLN 4,000');
    expect(pln.plotLeft).toBeGreaterThan(64);
    expect(pln.plotLeft).toBeGreaterThanOrEqual('PLN 4,000'.length * 7);
  });

  it('EUR keeps the minimum widths (the 104 px slot and 64 px margin)', () => {
    expect(m.plotLeft).toBe(64);
    expect((m.bars[1]?.cx ?? 0) - (m.bars[0]?.cx ?? 0)).toBe(104);
  });
});

describe('tableModel', () => {
  const t = tableModel(BODY, NOW);

  it('header labels, estimate note and the change column header', () => {
    expect(t.head.map((h) => [h.label, h.note])).toEqual([
      ['2026-10', ''],
      ['2026-11', ''],
      [
        '2026-12 (est.)',
        'estimate, data through Dec 4; excludes reservations not yet billed (previous month not synced)',
      ],
    ]);
    expect(t.change).toBe('Change 2026-11 → 2026-12 (est.)');
  });

  it('estimate cells "≈ €X" with an "MTD €Y" sub-line and title', () => {
    const prod = t.body[0];
    expect(prod?.cells).toEqual([
      { month: '2026-10', text: '€6,000.00' },
      { month: '2026-11', text: '€9,000.00' },
      {
        month: '2026-12',
        text: '≈ €9,300.00',
        mtd: ' MTD €1,200.00',
        title: 'Month-to-date actual: €1,200.00',
      },
    ]);
    expect(prod?.delta).toBe('+€300.00 (+3.3%)');
  });

  it('"of which reservation" sub-rows only for environments with any non-zero value', () => {
    expect(t.body.map((r) => [r.label, r.ofEnv])).toEqual([
      ['prod', undefined],
      ['of which reservation', 'prod'],
      ['dev', undefined],
      ['of which reservation', 'dev'],
      ['<img src=x onerror=alert(1)>', undefined],
      ['of which reservation', '<img src=x onerror=alert(1)>'],
      ['staging', undefined],
      ['of which reservation', 'staging'],
      ['unknown', undefined],
      ['of which reservation', 'unknown'],
      ['Ünïcödé-環境-プロダクション-very-long-environment-name-العربية', undefined],
      ['of which reservation', 'Ünïcödé-環境-プロダクション-very-long-environment-name-العربية'],
      ['test', undefined],
      ['qa', undefined],
      ['sandbox', undefined],
      ['of which reservation', 'sandbox'],
    ]);
    expect(t.body.find((r) => r.label === 'test')?.cells.map((c) => c.text)).toEqual([
      '€300.00',
      '-€20.00',
      '≈ €310.00',
    ]);
  });

  it('the footer always renders Total and its "of which reservation"; Σ env rows = Total', () => {
    expect(t.foot.map((r) => [r.label, r.ofEnv])).toEqual([
      ['Total', undefined],
      ['of which reservation', 'Total'],
      ['of which not on a current resource', 'Total'],
    ]);
    expect(t.foot[0]?.cells.map((c) => c.text)).toEqual([
      '€9,600.00',
      '€14,000.00',
      '≈ €14,500.00',
    ]);
    expect(t.foot[1]?.delta).toBe('+€127.00 (+4.8%)');
    // Fixture self-consistency: the Total row reads total_amount, so it only equals
    // Σ environment rows when the wire conserves; this keeps the fixture honest.
    BODY.series.forEach((s) => {
      const v = trendView(s);
      const envSum = BODY.environments.reduce((a, e) => a + (v.by_environment[e] ?? 0), 0);
      expect(envSum).toBeCloseTo(v.total_amount, 9);
      const resSum = BODY.environments.reduce(
        (a, e) => a + (v.by_environment_reservation_amount[e] ?? 0),
        0,
      );
      expect(resSum).toBeCloseTo(v.reservation_amount, 9);
    });
  });

  it('"of which not on a current resource" = deleted + bill-only actuals, purchases excluded', () => {
    const u = t.foot[2];
    // 2026-12 is an estimate: its MTD actual, never "≈", and no change against a full month.
    expect(u?.cells).toEqual([
      { month: '2026-10', text: '€120.00' },
      { month: '2026-11', text: '€412.60' },
      {
        month: '2026-12',
        text: 'MTD €15.00',
        title: 'Month-to-date actual; not estimated for the full month',
      },
    ]);
    expect(u?.delta).toBeUndefined();
    // Two complete months: a change figure like the other rows.
    const two = tableModel({ ...BODY, series: [OCT, NOV] }, NOW);
    expect(two.foot[2]?.cells[1]).toEqual({ month: '2026-11', text: '€412.60' });
    expect(two.foot[2]?.delta).toBe('+€292.60 (+243.8%)');
    // The current month with no estimate is still in progress: MTD, no change figure.
    const mtd = tableModel({ ...BODY, series: [OCT, NOV] }, '2026-11');
    expect(mtd.foot[2]?.cells[1]).toEqual({
      month: '2026-11',
      text: 'MTD €412.60',
      title: 'Month-to-date actual; not estimated for the full month',
    });
    expect(mtd.foot[2]?.delta).toBeUndefined();
    // Fixture self-consistency: Σ by_type = untracked totals (Go: `service.UntrackedSpend`).
    for (const s of BODY.series) {
      expect(s.untracked.by_type.reduce((a, b) => a + b.amount, 0)).toBeCloseTo(
        s.untracked.amount,
        9,
      );
      expect(s.untracked.by_type.reduce((a, b) => a + b.count, 0)).toBe(s.untracked.count);
    }
  });

  it('untrackedNote words the month, amount and count, and the purchases apart', () => {
    expect(untrackedNote(BODY, '2026-11')).toBe(
      'Nov 2026: €412.60 on 1,235 resources no longer or never in inventory; €245.80 in purchases',
    );
    const one: MonthTrend = { ...OCT, untracked: { count: 1, amount: 5, by_type: [] } };
    expect(untrackedNote(trend([], [one]), '2026-10')).toBe(
      'Oct 2026: €5.00 on 1 resource no longer or never in inventory; €0.00 in purchases',
    );
    expect(untrackedNote(trend([], [one], 'USD'), '2026-10')).toBe(
      'Oct 2026: US$5.00 on 1 resource no longer or never in inventory; US$0.00 in purchases',
    );
    expect(untrackedNote(BODY, '2026-09')).toBe('');
    expect(untrackedNote(BODY, undefined)).toBe('');
    expect(untrackedNote(trend([], []), '2026-11')).toBe('');
  });

  it('the caption names the billing currency; cells and change use it', () => {
    expect(t.caption).toBe('Monthly amortized cost by environment (EUR)');
    const pln = tableModel({ ...BODY, billing_currency: 'PLN', series: [OCT, NOV] }, NOW);
    expect(pln.caption).toBe('Monthly amortized cost by environment (PLN)');
    expect(pln.body[0]?.cells.map((c) => c.text)).toEqual(['PLN 6,000.00', 'PLN 9,000.00']);
    expect(pln.body[0]?.delta).toBe('+PLN 3,000.00 (+50.0%)');
  });

  it('an empty series: no columns, no env rows, footer still three rows; the chart has no bars', () => {
    const empty = trend([], []);
    const e = tableModel(empty, NOW);
    expect(e.head).toEqual([]);
    expect(e.change).toBeUndefined();
    expect(e.body).toEqual([]);
    expect(e.foot.map((r) => r.cells.length)).toEqual([0, 0, 0]);
    const c = chartModel(empty, NOW);
    expect(c.bars).toEqual([]);
    expect(c.ticks.map((t) => t.label)).toEqual(['€0', '€0', '€1', '€1', '€1']);
  });

  it('a NaN amount does not throw or loop (the axis collapses)', () => {
    // Unreachable on the wire: JSON has no NaN and Go's encoder refuses one. Math.max(0, NaN)
    // is NaN, so the axis has no ticks; the loop still terminates.
    const nan = month('2026-01', { a: NaN, b: 10 });
    const c = chartModel(trend(['a', 'b'], [nan]), NOW);
    expect(c.ticks).toEqual([]);
    expect(c.bars).toHaveLength(1);
    expect(tableModel(trend(['a'], [nan]), NOW).body[0]?.cells[0]?.text).toBe('€NaN');
  });

  it('no change column with a single month', () => {
    const one = tableModel(trend(['a'], [month('2026-01', { a: 1 })]), NOW);
    expect(one.change).toBeUndefined();
    expect(one.body[0]?.delta).toBeUndefined();
  });
});
