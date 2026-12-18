import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { completeMonths, monthOptions, newestCompleteMonth } from '@/lib/completeMonth';

const EST = { estimate: {} };

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
});

describe('newestCompleteMonth (mirrors Go IsCompleteMonth)', () => {
  it('none when nothing is synced', () => {
    expect(newestCompleteMonth([])).toBeNull();
  });

  it('none when only the current UTC month is synced', () => {
    expect(newestCompleteMonth([{ month: '2026-12', ...EST }])).toBeNull();
  });

  it('none when the only past month carries an estimate', () => {
    expect(newestCompleteMonth([{ month: '2026-11', ...EST }])).toBeNull();
  });

  it('the current month listed with no estimate is not complete', () => {
    expect(newestCompleteMonth([{ month: '2026-10' }, { month: '2026-12' }])).toBe('2026-10');
  });

  it('the newest past month wins over a newer estimate month, whatever the order', () => {
    const series = [{ month: '2026-11' }, { month: '2026-12', ...EST }, { month: '2026-09' }];
    expect(newestCompleteMonth(series)).toBe('2026-11');
  });

  it('skips a past month with an estimate in favour of an older complete one', () => {
    expect(newestCompleteMonth([{ month: '2026-10' }, { month: '2026-11', ...EST }])).toBe(
      '2026-10',
    );
  });

  it('a future month is not complete', () => {
    expect(newestCompleteMonth([{ month: '2026-11' }, { month: '2027-01' }])).toBe('2026-11');
  });

  it('takes the month in UTC: local Dec 1 00:30 at UTC+2 is still November in UTC', () => {
    vi.setSystemTime(new Date('2026-12-01T00:30:00+02:00'));
    expect(newestCompleteMonth([{ month: '2026-10' }, { month: '2026-11' }])).toBe('2026-10');
  });
});

describe('completeMonths (Trends drill-down)', () => {
  it('lists complete months newest first, skipping estimate, current and future months', () => {
    const series = [
      { month: '2026-09' },
      { month: '2026-12' },
      { month: '2026-11' },
      { month: '2026-10', ...EST },
      { month: '2027-01' },
    ];
    expect(completeMonths(series)).toEqual(['2026-11', '2026-09']);
  });

  it('is empty when no month is complete', () => {
    expect(completeMonths([])).toEqual([]);
    expect(completeMonths([{ month: '2026-12', ...EST }])).toEqual([]);
  });

  it('its first month is newestCompleteMonth', () => {
    const series = [{ month: '2026-10' }, { month: '2026-11' }, { month: '2026-12', ...EST }];
    expect(completeMonths(series)[0]).toBe(newestCompleteMonth(series));
  });
});

describe('monthOptions (explorer picker)', () => {
  it('lists synced months newest first and labels the current UTC month MTD, never est.', () => {
    const series = [{ month: '2026-10' }, { month: '2026-12', ...EST }, { month: '2026-11' }];
    expect(monthOptions(series, '2026-12')).toEqual([
      { month: '2026-12', label: '2026-12 (MTD)' },
      { month: '2026-11', label: '2026-11' },
      { month: '2026-10', label: '2026-10' },
    ]);
  });

  it('is empty when nothing is synced', () => {
    expect(monthOptions([], '2026-12')).toEqual([]);
  });
});
