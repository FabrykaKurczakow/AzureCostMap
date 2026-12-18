import { describe, expect, it } from 'vitest';
import { EXPLORE_ROOT, exploreHash, parseExplore } from '@/lib/exploreHash';
import type { ExploreLink } from '@/lib/exploreHash';

/** The raw (still-encoded) segments after `#/explore/`, as `parseHash` hands them over. */
function raw(hash: string): string[] {
  return hash.replace(/^#\/explore\/?/, '').split('/');
}

function roundTrip(link: ExploreLink): ReturnType<typeof parseExplore> {
  return parseExplore(raw(exploreHash(link)));
}

const ARM =
  '/subscriptions/00000000-0000-0000-0000-000000000001/resourcegroups/rg-web/providers/x/vm-1';

describe('exploreHash / parseExplore', () => {
  it('bare #/explore is the icicle root with no month and no reason', () => {
    expect(parseExplore([])).toEqual({ state: EXPLORE_ROOT });
    expect(parseExplore(['icicle'])).toEqual({ state: { view: 'icicle', path: [] } });
  });

  it('round-trips / % # and unicode in focus segments', () => {
    const link: ExploreLink = {
      view: 'icicle',
      month: '2026-11',
      path: ['prod', 'a/b', '100%', 'c#d', 'Ünïcödé-環境-العربية', ARM],
    };
    const hash = exploreHash(link);
    expect(hash).not.toMatch(/#d|%(?![0-9A-F]{2})/);
    // '#', 'explore', view, month, then one part per focus segment: no '/' leaks unencoded.
    expect(hash.split('/')).toHaveLength(4 + link.path.length);
    expect(roundTrip(link)).toEqual({ state: link });
  });

  it('round-trips the compare token (icicle)', () => {
    const cmp: ExploreLink = {
      view: 'icicle',
      month: '2026-11',
      compare: '2026-09',
      path: ['prod'],
    };
    expect(exploreHash(cmp)).toBe('#/explore/icicle/2026-11/2026-09/prod');
    expect(roundTrip(cmp)).toEqual({ state: cmp });
  });

  it('a list link carries the month and a focus path, never a compare month', () => {
    const list: ExploreLink = { view: 'list', month: '2026-11', path: ['prod', ARM] };
    expect(roundTrip(list)).toEqual({ state: list });
    expect(exploreHash({ view: 'list', month: '2026-11', compare: '2026-09', path: [] })).toBe(
      '#/explore/list/2026-11',
    );
    // A month-shaped second segment is a focus name in the list, not a compare month.
    expect(parseExplore(['list', '2026-11', '2026-09']).state).toEqual({
      view: 'list',
      month: '2026-11',
      path: ['2026-09'],
    });
  });

  it('escapes a first focus segment that reads as a month', () => {
    const link: ExploreLink = { view: 'icicle', month: '2026-11', path: ['2026-09', '2026-08'] };
    expect(exploreHash(link)).toBe('#/explore/icicle/2026-11/%32026-09/2026-08');
    expect(roundTrip(link)).toEqual({ state: link });
  });

  it('"change" is an ordinary focus name (the treemap token is gone)', () => {
    const link: ExploreLink = { view: 'icicle', month: '2026-11', path: ['change'] };
    expect(exploreHash(link)).toBe('#/explore/icicle/2026-11/change');
    expect(roundTrip(link)).toEqual({ state: link });
    expect(parseExplore(['treemap', '2026-11']).reason).toContain('Unknown view "treemap"');
  });

  it('a graph link names one node id', () => {
    const link: ExploreLink = { view: 'graph', month: '2026-11', path: [ARM] };
    expect(roundTrip(link)).toEqual({ state: link });
    expect(parseExplore(['graph', '2026-11', 'a', 'b']).state).toEqual(EXPLORE_ROOT);
  });

  it.each([
    ['a resource id with "/" and ":"', `resource:${ARM}`],
    ['a resource-group id', 'resource-group:/subscriptions/s/resourcegroups/rg:x'],
    ['a synthetic owner', 'resource:synthetic://reservations/s'],
  ])('a graph node id round-trips as one encoded segment: %s', (_, id) => {
    const link: ExploreLink = { view: 'graph', month: '2026-11', path: [id] };
    const hash = exploreHash(link);
    expect(raw(hash)).toHaveLength(3);
    expect(raw(hash)[2]).toBe(encodeURIComponent(id));
    expect(roundTrip(link)).toEqual({ state: link });
  });

  it.each([
    ['an unknown view', ['pie', '2026-11'], 'Unknown view "pie"'],
    ['an invalid percent-escape', ['icicle', '2026-11', '%E0%A4%A'], 'invalid percent-escape'],
    ['month 2026-13', ['icicle', '2026-13'], '"2026-13" is not a valid month'],
    [
      'an invalid compare month',
      ['icicle', '2026-11', '2026-00'],
      '"2026-00" is not a valid month',
    ],
    ['an empty segment', ['icicle', '', '2026-11'], 'empty segment'],
    ['a trailing empty segment', ['icicle', '2026-11', ''], 'empty segment'],
    ['a path with no month', ['icicle', 'prod'], 'Expected a month'],
  ])('%s falls back to the explorer root with a reason', (_, segs, reason) => {
    const parsed = parseExplore(segs);
    expect(parsed.state).toEqual(EXPLORE_ROOT);
    expect(parsed.reason).toContain(reason);
    expect(parsed.reason).toContain('showing the explorer root');
  });

  it('a compare pair with A = B opens month mode on B, keeping the path', () => {
    expect(parseExplore(['icicle', '2026-11', '2026-11', 'prod'])).toEqual({
      state: { view: 'icicle', month: '2026-11', path: ['prod'] },
      reason: 'Compare needs two different months',
    });
  });

  it('never throws on hostile input', () => {
    expect(() => parseExplore(['%', '%%', '%zz'])).not.toThrow();
    const xss = '<img src=x onerror=alert(1)>';
    const link: ExploreLink = { view: 'icicle', month: '2026-11', path: [xss] };
    expect(exploreHash(link)).not.toContain('<');
    expect(roundTrip(link)).toEqual({ state: link });
  });

  it('a lone-surrogate segment (untrusted meter name) ends the path at its parent, never throws', () => {
    const meter = 'meter\u001fS\u001f\uD800x';
    const link: ExploreLink = {
      view: 'icicle',
      month: '2026-11',
      path: ['prod', 'compute', meter],
    };
    expect(() => exploreHash(link)).not.toThrow();
    expect(exploreHash(link)).toBe('#/explore/icicle/2026-11/prod/compute');
    // Segments after it are dropped too: the link is the deepest encodable ancestor.
    expect(exploreHash({ ...link, path: ['\uD800', 'deeper'] })).toBe('#/explore/icicle/2026-11');
  });
});
