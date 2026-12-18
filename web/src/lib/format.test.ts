import { describe, expect, it } from 'vitest';
import {
  fmtAge,
  fmtCount,
  fmtMoney,
  fmtPct,
  fmtSignedMoney,
  fractionDigits,
  isZeroMoney,
} from '@/lib/format';

// Intl puts a no-break space (U+00A0) between a code-style symbol and the number.
const NBSP = ' ';

describe('fmtMoney (fixed en-IE locale, symbol display, the currency’s own decimals)', () => {
  it('EUR: symbol and two decimals', () => {
    expect(fmtMoney(1234.5, 'EUR')).toBe('€1,234.50');
    expect(fmtMoney(0, 'EUR')).toBe('€0.00');
  });
  it('USD: en-IE shows the US$ symbol, never converted', () => {
    expect(fmtMoney(1234.5, 'USD')).toBe('US$1,234.50');
  });
  it('PLN: the code as symbol, two decimals', () => {
    expect(fmtMoney(1234.5, 'PLN')).toBe(`PLN${NBSP}1,234.50`);
  });
  it('JPY: no decimals (ISO 4217: 0 minor units)', () => {
    expect(fmtMoney(123456.7, 'JPY')).toBe('JP¥123,457');
    expect(fractionDigits('JPY')).toBe(0);
    expect(fractionDigits('EUR')).toBe(2);
  });
  it('negatives carry a leading minus; an amount that rounds to zero has no sign', () => {
    expect(fmtMoney(-3.5, 'EUR')).toBe('-€3.50');
    expect(fmtMoney(-0.004, 'EUR')).toBe('€0.00');
    expect(fmtMoney(-0.4, 'JPY')).toBe('JP¥0');
    expect(fmtMoney(-0.6, 'JPY')).toBe('-JP¥1');
    expect(fmtMoney(-12.5, 'PLN')).toBe(`-PLN${NBSP}12.50`);
  });
  it('a missing amount formats as zero; NaN stays visible', () => {
    expect(fmtMoney(undefined, 'USD')).toBe('US$0.00');
    expect(fmtMoney(Number.NaN, 'EUR')).toBe('€NaN');
  });
  it('a code Intl rejects prints "<amount> <code>" instead of throwing', () => {
    expect(fmtMoney(12.5, 'EU1')).toBe('12.50 EU1');
    expect(fmtMoney(1, '')).toBe('1.00 ');
    expect(fractionDigits('EU1')).toBe(2);
  });
  it('a well-formed but unknown code still formats, with two decimals', () => {
    expect(fmtMoney(12.5, 'ZZZ')).toBe(`ZZZ${NBSP}12.50`);
  });
  it('whole and compact styles (chart ticks)', () => {
    expect(fmtMoney(7500, 'EUR', 'whole')).toBe('€7,500');
    expect(fmtMoney(12500, 'EUR', 'compact')).toBe('€12.5K');
    expect(fmtMoney(2500000, 'JPY', 'compact')).toBe('JP¥2.5M');
    expect(fmtMoney(7500, 'PLN', 'whole')).toBe(`PLN${NBSP}7,500`);
  });
});

describe('isZeroMoney / fmtSignedMoney', () => {
  it('zero means "displays as zero" in that currency', () => {
    expect(isZeroMoney(0.004, 'EUR')).toBe(true);
    expect(isZeroMoney(-0.004, 'EUR')).toBe(true);
    expect(isZeroMoney(0.005, 'EUR')).toBe(false);
    expect(isZeroMoney(0.4, 'JPY')).toBe(true);
    expect(isZeroMoney(0.5, 'JPY')).toBe(false);
  });
  it('an explicit sign (U+2212 for minus), none on a zero', () => {
    expect(fmtSignedMoney(1, 'EUR')).toBe('+€1.00');
    expect(fmtSignedMoney(-1, 'EUR')).toBe('−€1.00');
    expect(fmtSignedMoney(-0.004, 'EUR')).toBe('€0.00');
    expect(fmtSignedMoney(-1500, 'JPY')).toBe('−JP¥1,500');
    expect(fmtSignedMoney(0.3, 'JPY')).toBe('JP¥0');
    expect(fmtSignedMoney(2.5, 'USD')).toBe('+US$2.50');
    expect(fmtSignedMoney(-2.5, 'PLN')).toBe(`−PLN${NBSP}2.50`);
  });
});

describe('fmtCount', () => {
  it('adds thousands separators to counts', () => {
    expect(fmtCount(3667)).toBe('3,667');
    expect(fmtCount(780)).toBe('780');
    expect(fmtCount(0)).toBe('0');
    expect(fmtCount(1234567)).toBe('1,234,567');
  });
});

describe('fmtAge', () => {
  it('is blank for zero or negative ages', () => {
    expect(fmtAge(0)).toBe('');
    expect(fmtAge(-1)).toBe('');
  });
  it('rounds to minutes under 60, hours under 48, else days', () => {
    expect(fmtAge(29)).toBe('as of 0m ago');
    expect(fmtAge(1916.6)).toBe('as of 32m ago');
    expect(fmtAge(59 * 60)).toBe('as of 59m ago');
    expect(fmtAge(60 * 60)).toBe('as of 1h ago');
    expect(fmtAge(47 * 3600)).toBe('as of 47h ago');
    expect(fmtAge(48 * 3600)).toBe('as of 2d ago');
  });
});

describe('fmtPct', () => {
  it('formats one decimal and leaves a missing value blank', () => {
    expect(fmtPct(12.345)).toBe('12.3%');
    expect(fmtPct(0)).toBe('0.0%');
    expect(fmtPct(undefined)).toBe('');
  });
});
