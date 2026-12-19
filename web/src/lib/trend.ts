// Trends tab logic. Pure: no React, DOM or network. The chart and table components only render these models.
import { fmtCount, fmtMoney, fmtSignedMoney, isZeroMoney } from '@/lib/format';
import type { CostTrend, MonthTrend, TrendFigures } from '@/types/api';

/** Eight validated colour slots (`.series-1..8`); a 9th environment folds into "Other". */
export const MAX_SERIES = 8;
export const OTHER = 'Other';

/** The chart's accessible name, naming the billing currency (ISO code). */
export function chartTitle(currency: string): string {
  return `Monthly amortized cost by environment, stacked, in ${currency}; the hatched lower part of each environment is reservation cost. A faded bar with a dashed outline is a full-month estimate for a month still in progress. Values are listed in the table below.`;
}

/** A 1/2/2.5/5×10ⁿ tick step giving roughly `count` intervals. */
export function niceStep(max: number, count: number): number {
  const raw = max / count;
  const pow = Math.pow(10, Math.floor(Math.log10(raw)));
  for (const m of [1, 2, 2.5, 5, 10]) {
    if (raw <= m * pow) return m * pow;
  }
  return 10 * pow;
}

type Field = 'by_environment' | 'by_environment_reservation_amount';

export interface ChartSeries {
  names: string[];
  valueOf: (m: TrendFigures, name: string) => number;
  resOf: (m: TrendFigures, name: string) => number;
}

/**
 * Maps the server's environment order onto at most 8 slots, folding the tail into "Other".
 * Slot order is stack order, bottom-up.
 */
export function chartSeries(envs: string[]): ChartSeries {
  const kept = envs.length <= MAX_SERIES ? envs : envs.slice(0, MAX_SERIES - 1);
  const keptSet = new Set(kept);
  const read =
    (field: Field) =>
    (m: TrendFigures, name: string): number => {
      const byEnv = m[field];
      if (name !== OTHER) return byEnv[name] ?? 0;
      let s = 0;
      for (const [env, v] of Object.entries(byEnv)) if (!keptSet.has(env)) s += v ?? 0;
      return s;
    };
  return {
    names: envs.length <= MAX_SERIES ? envs : [...kept, OTHER],
    valueOf: read('by_environment'),
    resOf: read('by_environment_reservation_amount'),
  };
}

/** What a month renders: its full-month estimate when it has one, else its actuals. */
export function trendView(s: MonthTrend): TrendFigures {
  return s.estimate ?? s;
}

/**
 * "est." for an estimate; "MTD, partial" for the current calendar month (`nowMonth`, UTC
 * `YYYY-MM`) when no estimate could be made; else "".
 */
export function monthSuffix(s: MonthTrend, nowMonth: string): string {
  if (s.estimate) return 'est.';
  return s.month === nowMonth ? 'MTD, partial' : '';
}

export function monthLabel(s: MonthTrend, nowMonth: string): string {
  const suffix = monthSuffix(s, nowMonth);
  return suffix ? `${s.month} (${suffix})` : s.month;
}

/** How far an estimate's data runs, and whether pending reservations are excluded. */
export function estimateNote(s: MonthTrend): string {
  const e = s.estimate;
  if (!e) return '';
  const [y = 0, mo = 1] = s.month.split('-').map(Number);
  const through = new Date(Date.UTC(y, mo - 1, e.data_through_day)).toLocaleDateString('en-US', {
    month: 'short',
    day: 'numeric',
    timeZone: 'UTC',
  });
  let note = `estimate, data through ${through}`;
  if (e.pending_reservation_status !== 'ok') {
    note += '; excludes reservations not yet billed (previous month not synced)';
  }
  return note;
}

/** A column segment with 6px-rounded top corners, square at the base. */
export function topRoundedPath(x: number, y: number, w: number, h: number): string {
  const r = Math.min(6, w / 2, h);
  return (
    `M${x},${y + h}V${y + r}Q${x},${y} ${x + r},${y}` +
    `H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + h}Z`
  );
}

/**
 * Signed change and %, the % omitted when `prev` displays as zero in `currency`.
 * A change that displays as zero has no sign.
 */
export function fmtDelta(cur: number, prev: number, currency: string): string {
  const d = cur - prev;
  const sign = isZeroMoney(d, currency) ? '' : d > 0 ? '+' : d < 0 ? '−' : '';
  let out = fmtSignedMoney(d, currency);
  if (!isZeroMoney(prev, currency)) out += ` (${sign}${Math.abs((d / prev) * 100).toFixed(1)}%)`;
  return out;
}

// ---- Chart model ----

export interface Tick {
  v: number;
  y: number;
  axis: boolean;
  label: string;
}

/** One drawn part of an environment segment: reservation (hatched) or on-demand and other. */
export interface BarPart {
  key: string;
  slot: number;
  res: boolean;
  rounded: boolean;
  top: number;
  h: number;
  amount: number;
  title: string;
}

/** One environment segment of a column (its parts together): the glow and top edge span it. */
export interface BarSeg {
  slot: number;
  top: number;
  h: number;
  /** The column's topmost segment: rounded top corners. */
  rounded: boolean;
}

export interface Bar {
  month: string;
  cx: number;
  x: number;
  est: boolean;
  segs: BarSeg[];
  parts: BarPart[];
  outline?: { y: number; h: number; title: string };
  totalY: number;
  totalText: string;
  suffix: string;
}

export interface ChartModel {
  /** The chart's accessible name (`chartTitle`). */
  title: string;
  names: string[];
  hasEstimate: boolean;
  width: number;
  height: number;
  barW: number;
  /** x of the plot's left and right edges (grid lines span them). */
  plotLeft: number;
  plotRight: number;
  tickY: number;
  suffixY: number;
  ticks: Tick[];
  bars: Bar[];
}

/** Minimum per-month slot: fits a "€12,345.67" total label. Wider when a label needs it. */
const MIN_BAND = 104;
const BAR_W = 24;
const GAP = 2;
/** `left` is the minimum: fits a "€10,000" tick. Wider when a tick label needs it. */
const M = { top: 24, right: 16, bottom: 42, left: 64 };
const PLOT_H = 260;
/** ~px per character of the 11 px chart labels; measure text if labels still clip. */
const CHAR_W = 7;

export function chartModel(body: CostTrend, nowMonth: string): ChartModel {
  const currency = body.billing_currency;
  const money = (v: number): string => fmtMoney(v, currency);
  const { names, valueOf, resOf } = chartSeries(body.environments);
  const height = M.top + PLOT_H + M.bottom;

  // Negative env sums (credits) are drawn as 0; the table shows the real value.
  const maxTotal = Math.max(
    1,
    ...body.series.map((s) =>
      names.reduce((acc, n) => acc + Math.max(0, valueOf(trendView(s), n)), 0),
    ),
  );
  const step = niceStep(maxTotal, 4);
  const axisMax = Math.ceil(maxTotal / step) * step;
  const y = (v: number): number => M.top + PLOT_H - (v / axisMax) * PLOT_H;
  const tickStyle = axisMax >= 10000 ? 'compact' : 'whole';

  const ticks: Tick[] = [];
  for (let v = 0; v <= axisMax + step / 2; v += step) {
    ticks.push({ v, y: y(v), axis: v === 0, label: fmtMoney(v, currency, tickStyle) });
  }
  // Slot and margin widths follow the longest label, so "≈ PLN 12,345.67" or "¥1,234,568" fit.
  const longest = (texts: string[]): number => Math.max(0, ...texts.map((t) => t.length));
  const left = Math.max(M.left, longest(ticks.map((t) => t.label)) * CHAR_W + 16);
  const totalTexts = body.series.map(
    (s) => (s.estimate ? '≈ ' : '') + money(trendView(s).total_amount),
  );
  const band = Math.max(MIN_BAND, longest(totalTexts) * CHAR_W + 16);
  const width = left + body.series.length * band + M.right;

  const bars = body.series.map((s, mi): Bar => {
    const cx = left + mi * band + band / 2;
    const x = cx - BAR_W / 2;
    const view = trendView(s);
    const est = Boolean(s.estimate);
    const note = estimateNote(s);
    const label = monthLabel(s, nowMonth);
    let acc = 0;
    const segs: { name: string; si: number; v: number; r: number; top: number; h: number }[] = [];
    names.forEach((name, si) => {
      const v = Math.max(0, valueOf(view, name));
      if (v <= 0) return;
      const top = y(acc + v);
      // The 2px surface gap comes off the bottom of every segment above the first.
      const h = y(acc) - top - (acc > 0 ? GAP : 0);
      acc += v;
      // A negative reservation or on-demand remainder is clamped to [0, v].
      const r = Math.min(Math.max(0, resOf(view, name)), v);
      if (h > 0) segs.push({ name, si, v, r, top, h });
    });

    const parts: BarPart[] = [];
    segs.forEach((seg, k) => {
      const isTop = k === segs.length - 1;
      // Reservation at the segment's base, on-demand and other above, no inner gap.
      const hRes = (seg.h * seg.r) / seg.v;
      const split = [
        { res: true, amount: seg.r, top: seg.top + seg.h - hRes, h: hRes },
        { res: false, amount: seg.v - seg.r, top: seg.top, h: seg.h - hRes },
      ].filter((p) => p.h > 0);
      split.forEach((p, pi) => {
        const kind = p.res ? 'reservation' : 'on-demand and other';
        let title: string;
        if (est) {
          const envMTD = valueOf(s, seg.name);
          const resMTD = resOf(s, seg.name);
          title =
            `${seg.name} — ${kind} — ${s.month} (${note}): ${money(p.amount)}` +
            `; month-to-date actual ${money(p.res ? resMTD : envMTD - resMTD)}`;
        } else {
          title = `${seg.name} — ${kind} — ${label}: ${money(p.amount)}`;
        }
        parts.push({
          key: `${seg.si}|${p.res ? 'res' : 'rest'}`,
          slot: seg.si + 1,
          res: p.res,
          rounded: isTop && pi === split.length - 1,
          top: p.top,
          h: p.h,
          amount: p.amount,
          title,
        });
      });
    });

    return {
      month: s.month,
      cx,
      x,
      est,
      segs: segs.map((seg, k) => ({
        slot: seg.si + 1,
        top: seg.top,
        h: seg.h,
        rounded: k === segs.length - 1,
      })),
      parts,
      outline:
        est && acc > 0
          ? {
              y: y(acc),
              h: y(0) - y(acc),
              title:
                `${s.month} ${note}: ${money(view.total_amount)}` +
                `; month-to-date actual ${money(s.total_amount)}`,
            }
          : undefined,
      totalY: y(acc) - 6,
      totalText: totalTexts[mi] ?? '',
      suffix: monthSuffix(s, nowMonth),
    };
  });

  return {
    title: chartTitle(currency),
    names,
    hasEstimate: body.series.some((s) => s.estimate),
    width,
    height,
    barW: BAR_W,
    plotLeft: left,
    plotRight: width - M.right,
    tickY: M.top + PLOT_H + 18,
    suffixY: M.top + PLOT_H + 32,
    ticks,
    bars,
  };
}

// ---- Table model ----

export const OF_RES = 'of which reservation';
export const OF_UNTRACKED = 'of which not on a current resource';

export interface HeadCell {
  key: string;
  label: string;
  /** The estimate note, shown as a visually hidden span and the cell's `title`. */
  note: string;
}

export interface Cell {
  /** The month the cell belongs to (unique within a row). */
  month: string;
  text: string;
  /** Month-to-date sub-line of an estimated month, else undefined. */
  mtd?: string;
  title?: string;
}

export interface TableRow {
  key: string;
  label: string;
  /** Set on an "of which" sub-row: the parent the accessible name keeps. */
  ofEnv?: string;
  cells: Cell[];
  delta?: string;
}

export interface TableModel {
  /** The table caption, naming the billing currency. */
  caption: string;
  head: HeadCell[];
  change?: string;
  body: TableRow[];
  foot: TableRow[];
}

type FigureField = keyof TrendFigures;

export function tableModel(body: CostTrend, nowMonth: string): TableModel {
  const currency = body.billing_currency;
  const money = (v: number): string => fmtMoney(v, currency);
  const months = body.series.map((s) => s.month);
  const hasDelta = months.length >= 2;

  const head = body.series.map((s) => ({
    key: s.month,
    label: monthLabel(s, nowMonth),
    note: estimateNote(s),
  }));
  const last = body.series[body.series.length - 1];
  const change =
    hasDelta && last
      ? `Change ${months[months.length - 2]} → ${monthLabel(last, nowMonth)}`
      : undefined;

  // Shown value per month (its estimate when it has one) and the MTD actual (null otherwise).
  const cols = (f: FigureField, env?: string): [number[], (number | null)[]] => {
    const pick = (o: TrendFigures): number => {
      const v = o[f];
      return (typeof v === 'number' ? v : env === undefined ? 0 : v[env]) ?? 0;
    };
    return [
      body.series.map((s) => pick(trendView(s))),
      body.series.map((s) => (s.estimate ? pick(s) : null)),
    ];
  };
  const row = (
    key: string,
    label: string,
    [values, mtds]: [number[], (number | null)[]],
    ofEnv?: string,
  ): TableRow => ({
    key,
    label,
    ofEnv,
    cells: values.map((v, i) => {
      const mtd = mtds[i] ?? null;
      const month = months[i] ?? '';
      return mtd === null
        ? { month, text: money(v) }
        : {
            month,
            text: `≈ ${money(v)}`,
            mtd: ` MTD ${money(mtd)}`,
            title: `Month-to-date actual: ${money(mtd)}`,
          };
    }),
    delta: hasDelta
      ? fmtDelta(values[values.length - 1] ?? 0, values[values.length - 2] ?? 0, currency)
      : undefined,
  });

  const rows: TableRow[] = [];
  for (const env of body.environments) {
    rows.push(row(`env|${env}`, env, cols('by_environment', env)));
    const res = cols('by_environment_reservation_amount', env);
    // Environments with no reservation in any month get no sub-row.
    if (res[0].some((v) => v !== 0)) rows.push(row(`res|${env}`, OF_RES, res, env));
  }

  // Deleted + bill-only spend, purchases excluded. Go sends it as month-to-date
  // actuals only, so a month still in progress (the current UTC month or later, or one carrying an
  // estimate) shows "MTD €X" (never "≈") and the row gets no change figure when the newest is one.
  const inProgress = (s: MonthTrend | undefined): boolean =>
    s !== undefined && (s.month >= nowMonth || s.estimate !== undefined);
  const untracked: TableRow = {
    key: 'total-untracked',
    label: OF_UNTRACKED,
    ofEnv: 'Total',
    cells: body.series.map((s) =>
      inProgress(s)
        ? {
            month: s.month,
            text: `MTD ${money(s.untracked.amount)}`,
            title: 'Month-to-date actual; not estimated for the full month',
          }
        : { month: s.month, text: money(s.untracked.amount) },
    ),
    delta:
      hasDelta && !inProgress(last)
        ? fmtDelta(
            body.series[months.length - 1]?.untracked.amount ?? 0,
            body.series[months.length - 2]?.untracked.amount ?? 0,
            currency,
          )
        : undefined,
  };

  return {
    caption: `Monthly amortized cost by environment (${currency})`,
    head,
    change,
    body: rows,
    foot: [
      row('total', 'Total', cols('total_amount')),
      row('total-res', OF_RES, cols('reservation_amount'), 'Total'),
      untracked,
    ],
  };
}

/**
 * One line on `month`'s spend not on a current resource, e.g. "Nov 2026: €412.60 on
 * 1,235 resources no longer or never in inventory; €245.80 in purchases"; "" when the month is
 * not in the series.
 */
export function untrackedNote(body: CostTrend, month: string | undefined): string {
  const s = body.series.find((m) => m.month === month);
  const money = (v: number): string => fmtMoney(v, body.billing_currency);
  if (!s) return '';
  const [y = 0, mo = 1] = s.month.split('-').map(Number);
  const name = new Date(Date.UTC(y, mo - 1, 1)).toLocaleDateString('en-US', {
    month: 'short',
    year: 'numeric',
    timeZone: 'UTC',
  });
  const n = s.untracked.count;
  return (
    `${name}: ${money(s.untracked.amount)} on ${fmtCount(n)} ${n === 1 ? 'resource' : 'resources'}` +
    ` no longer or never in inventory; ${money(s.purchases_amount)} in purchases`
  );
}

/** "N month(s): first → last", or the empty-series text. */
export function trendStatus(body: CostTrend): string {
  const first = body.series[0];
  const last = body.series[body.series.length - 1];
  if (!first || !last) return 'No synced months yet.';
  return `${body.series.length} month(s): ${first.month} → ${last.month}`;
}
