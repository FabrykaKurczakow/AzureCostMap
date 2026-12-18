import { describe, expect, it } from 'vitest';
import { formatHash, parseHash, validMonth } from '@/lib/hash';

describe('parseHash', () => {
  it('reads the tab and its segments', () => {
    expect(parseHash('#/optimization/orphan/stale')).toEqual({
      tab: 'optimization',
      segments: ['orphan', 'stale'],
    });
    expect(parseHash('#/overview')).toEqual({ tab: 'overview', segments: [] });
  });

  it('an empty hash, #/ and anything malformed open #/overview and never throw', () => {
    for (const h of [
      '',
      '#',
      '#/',
      '#cost',
      '#/nope',
      '#/%E0%A4%A',
      '#/<img src=x onerror=alert(1)>',
    ]) {
      expect(parseHash(h)).toEqual({ tab: 'overview', segments: [] });
    }
  });

  it('the removed #/cost and #/trends routes open Overview (no redirect)', () => {
    expect(parseHash('#/cost/2026-11')).toEqual({ tab: 'overview', segments: [] });
    expect(parseHash('#/trends')).toEqual({ tab: 'overview', segments: [] });
  });

  it('round-trips encoded segments', () => {
    const route = { tab: 'optimization' as const, segments: ['a/b c'] };
    expect(parseHash(formatHash(route))).toEqual(route);
    expect(formatHash({ tab: 'overview', segments: [] })).toBe('#/overview');
  });

  it('keeps explore segments raw (still encoded, empties kept) for the explorer codec', () => {
    for (const h of [
      '#/explore',
      '#/explore/icicle/2026-11/%32026-09/a%2Fb',
      '#/explore/icicle//2026-11',
      '#/explore/icicle/2026-11/%E0%A4%A',
    ]) {
      const route = parseHash(h);
      expect(route.tab).toBe('explore');
      expect(formatHash(route)).toBe(h);
    }
    expect(parseHash('#/explore/icicle/2026-11/%32026-09').segments).toEqual([
      'icicle',
      '2026-11',
      '%32026-09',
    ]);
  });
});

describe('validMonth', () => {
  it('accepts YYYY-MM only', () => {
    expect(validMonth('2026-11')).toBe('2026-11');
    for (const m of ['2026-13', '2026-00', '2026-1', 'x', '', null, undefined]) {
      expect(validMonth(m)).toBeUndefined();
    }
  });
});
