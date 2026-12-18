/**
 * Money display style: `exact` uses the currency's own fraction digits (ISO/CLDR: EUR 2, JPY 0);
 * `whole` drops the fraction; `compact` is "€12.3K"-style (chart ticks).
 */
export type MoneyStyle = 'exact' | 'whole' | 'compact';

const STYLE_OPTIONS: Record<MoneyStyle, Intl.NumberFormatOptions> = {
  exact: {},
  whole: { maximumFractionDigits: 0 },
  compact: { notation: 'compact', maximumFractionDigits: 1 },
};

// One formatter per currency and style, built on first use and kept for the session.
const MONEY_FMT = new Map<string, Intl.NumberFormat | null>();

/** null for a code Intl rejects (RangeError: not three letters). */
function moneyFormat(currency: string, style: MoneyStyle): Intl.NumberFormat | null {
  const key = `${currency}|${style}`;
  let f = MONEY_FMT.get(key);
  if (f === undefined) {
    try {
      // Fixed locale: the UI is English only and amounts must not change with the browser.
      f = new Intl.NumberFormat('en-IE', {
        style: 'currency',
        currency,
        currencyDisplay: 'symbol',
        signDisplay: 'negative',
        ...STYLE_OPTIONS[style],
      });
    } catch (e) {
      if (!(e instanceof RangeError)) throw e;
      f = null;
    }
    MONEY_FMT.set(key, f);
  }
  return f;
}

/**
 * Formats an amount in its own currency (ISO 4217 code; no FX). A missing or non-number amount
 * formats as zero. An amount that rounds to zero has no sign: −0.004 EUR is "€0.00", not
 * "-€0.00". A code Intl rejects prints "<amount> <code>" instead of throwing.
 */
export function fmtMoney(
  v: number | undefined,
  currency: string,
  style: MoneyStyle = 'exact',
): string {
  const n = typeof v === 'number' ? v : 0;
  const f = moneyFormat(currency, style);
  return f ? f.format(n) : `${n.toFixed(2)} ${currency}`;
}

/** The fraction digits `fmtMoney` shows for `currency` (EUR 2, JPY 0); 2 for a rejected code. */
export function fractionDigits(currency: string): number {
  return moneyFormat(currency, 'exact')?.resolvedOptions().maximumFractionDigits ?? 2;
}

/** True when `v` displays as zero in `currency` (below half its smallest shown unit). */
export function isZeroMoney(v: number, currency: string): boolean {
  return fmtMoney(Math.abs(v), currency) === fmtMoney(0, currency);
}

/**
 * "+€1.00", "−€1.00" (U+2212) or "€0.00": a change with an explicit sign. No sign on an amount
 * that displays as zero, so the change never disagrees with the amounts it is the difference of.
 */
export function fmtSignedMoney(v: number, currency: string): string {
  if (isZeroMoney(v, currency)) return fmtMoney(0, currency);
  return `${v > 0 ? '+' : v < 0 ? '−' : ''}${fmtMoney(Math.abs(v), currency)}`;
}

/** Formats a percentage with one decimal; a missing value is blank (Go omits pct when 0). */
export function fmtPct(v: number | undefined): string {
  return typeof v === 'number' ? `${v.toFixed(1)}%` : '';
}

const COUNT_FMT = new Intl.NumberFormat('en-IE', { maximumFractionDigits: 0 });

/** A count with thousands separators: 3667 → "3,667". */
export function fmtCount(n: number): string {
  return COUNT_FMT.format(n);
}

/** "as of Nm / Nh / Nd ago"; blank for a missing or non-positive age. */
export function fmtAge(seconds: number): string {
  if (seconds <= 0) return '';
  const m = Math.round(seconds / 60);
  if (m < 60) return `as of ${m}m ago`;
  const h = Math.round(m / 60);
  if (h < 48) return `as of ${h}h ago`;
  return `as of ${Math.round(h / 24)}d ago`;
}
