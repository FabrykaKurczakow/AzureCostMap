/** The fields of a `/api/trend` series entry the rule reads. */
export interface TrendMonth {
  month: string;
  estimate?: unknown;
}

/**
 * The newest complete month, or null when none is. Mirrors Go `IsCompleteMonth`:
 * a month is complete iff `/api/trend` lists it, it carries no `estimate`, and it is before the
 * current UTC month. Months are `YYYY-MM`, so string order is calendar order.
 *
 * Known divergence: Go keeps a negative-MTD `:MonthForecast` that `/api/trend` shows with no
 * `estimate`; for such a past month Go says "not complete" and this says "complete".
 */
export function newestCompleteMonth(
  series: readonly TrendMonth[],
  now: Date = new Date(),
): string | null {
  const current = now.toISOString().slice(0, 7);
  let newest: string | null = null;
  for (const { month, estimate } of series) {
    if (estimate === undefined && month < current && (newest === null || month > newest)) {
      newest = month;
    }
  }
  return newest;
}

/** Every complete month (the `newestCompleteMonth` rule), newest first. */
export function completeMonths(series: readonly TrendMonth[], now: Date = new Date()): string[] {
  const current = now.toISOString().slice(0, 7);
  return series
    .filter(({ month, estimate }) => estimate === undefined && month < current)
    .map(({ month }) => month)
    .sort()
    .reverse();
}

export interface MonthOption {
  month: string;
  label: string;
}

/**
 * The explorer's month picker: synced months only, newest first, the current UTC
 * month (`nowMonth`, `YYYY-MM`) labelled "(MTD)". Estimates live on Trends, so never "(est.)".
 */
export function monthOptions(series: readonly TrendMonth[], nowMonth: string): MonthOption[] {
  return series
    .map(({ month }) => month)
    .sort()
    .reverse()
    .map((month) => ({ month, label: month === nowMonth ? `${month} (MTD)` : month }));
}
