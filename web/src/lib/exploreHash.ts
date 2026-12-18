// Explorer hash codec. This module is the
// only producer and parser of `#/explore/...` state; the icicle, list and graph views build on it.
//
//   #/explore                                     icicle, newest complete month, root
//   #/explore/<view>                              that view, newest complete month, root
//   #/explore/icicle/<monthB>[/<monthA>]/<seg>…   month mode, or compare B vs A
//   #/explore/list/<month>/<seg>…                 cost table, the focus path expanded
//   #/explore/graph/<month>[/<nodeId>]            node graph focused on one node id
//
// Focus segments are cost-tree keys (`nodeKey`: a resource's ARM id, a meter's raw fields joined by
// U+001F, otherwise the name), each `encodeURIComponent`-encoded. A first focus segment shaped like
// a month has its first character percent-encoded (`%32026-09`). The parser decides token vs focus
// on the raw, still-encoded text, so the escaped form always reads as focus and decodes back to the
// original name.
import { validMonth } from '@/lib/hash';

export const VIEWS = ['icicle', 'list', 'graph'] as const;
export type ExploreView = (typeof VIEWS)[number];

export interface ExploreState {
  view: ExploreView;
  /** Month B (the only month outside an icicle compare); absent = the newest complete month. */
  month?: string;
  /** Month A of an icicle compare; never equal to `month`. */
  compare?: string;
  /** Focus keys below the root (the root is `[]`); a graph path holds at most one node id. */
  path: string[];
}

/** A state with its month resolved: the input of `exploreHash`. */
export type ExploreLink = ExploreState & { month: string };

export interface ParsedExplore {
  state: ExploreState;
  /** Why the link was not opened as written; shown in the explorer's live region. */
  reason?: string;
}

export const EXPLORE_ROOT: ExploreState = { view: 'icicle', path: [] };

const MONTH_TOKEN = /^\d{4}-\d{2}$/;

function isView(s: string | undefined): s is ExploreView {
  return VIEWS.some((v) => v === s);
}

function malformed(problem: string): ParsedExplore {
  return { state: EXPLORE_ROOT, reason: `${problem}; showing the explorer root` };
}

function encodeFocus(seg: string, i: number): string {
  if (i === 0 && MONTH_TOKEN.test(seg)) {
    // The first char is an ASCII digit: one byte, so one %XX escape.
    const hex = seg.charCodeAt(0).toString(16).toUpperCase().padStart(2, '0');
    return `%${hex}${encodeURIComponent(seg.slice(1))}`;
  }
  return encodeURIComponent(seg);
}

/**
 * Builds the explorer hash for a resolved state. The only producer of `#/explore/...` links. A
 * focus segment that cannot be encoded (an untrusted name with a lone surrogate makes
 * `encodeURIComponent` throw) ends the path there, so the link opens its deepest encodable
 * ancestor instead of throwing during render.
 */
export function exploreHash(link: ExploreLink): string {
  const segs = [link.view, link.month];
  if (link.view === 'icicle' && link.compare !== undefined) segs.push(link.compare);
  const head = segs.map(encodeURIComponent);
  const focus: string[] = [];
  for (const [i, seg] of link.path.entries()) {
    try {
      focus.push(encodeFocus(seg, i));
    } catch {
      break;
    }
  }
  return ['#/explore', ...head, ...focus].join('/');
}

/**
 * Parses the raw (still percent-encoded) segments after `#/explore`. A malformed link opens the
 * explorer root with a reason; it never throws.
 */
export function parseExplore(raw: readonly string[]): ParsedExplore {
  if (raw.length === 0) return { state: EXPLORE_ROOT };
  if (raw.some((s) => s === '')) return malformed('The link has an empty segment');
  const [view, ...rest] = raw;
  if (!isView(view)) return malformed(`Unknown view "${view ?? ''}"`);

  let decoded: string[];
  try {
    decoded = rest.map(decodeURIComponent);
  } catch {
    return malformed('The link has an invalid percent-escape');
  }
  if (rest.length === 0) return { state: { view, path: [] } };

  const monthRaw = rest[0] ?? '';
  if (!MONTH_TOKEN.test(monthRaw)) return malformed(`Expected a month after "${view}"`);
  const month = validMonth(monthRaw);
  if (!month) return malformed(`"${monthRaw}" is not a valid month`);

  let i = 1;
  const state: ExploreState = { view, month, path: [] };
  let reason: string | undefined;
  const next = rest[1];
  if (view === 'icicle' && next !== undefined && MONTH_TOKEN.test(next)) {
    const compare = validMonth(next);
    if (!compare) return malformed(`"${next}" is not a valid month`);
    if (compare === month) reason = 'Compare needs two different months';
    else state.compare = compare;
    i = 2;
  }

  state.path = decoded.slice(i);
  if (view === 'graph' && state.path.length > 1) return malformed('A graph link names one node');
  return reason === undefined ? { state } : { state, reason };
}
