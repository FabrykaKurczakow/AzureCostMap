// Hash navigation codec: `#/overview`, `#/optimization/...`,
// `#/explore/...`. An empty or unknown hash opens Overview, the main page.

export const TABS = ['overview', 'optimization', 'explore'] as const;
export type Tab = (typeof TABS)[number];

export interface Route {
  tab: Tab;
  /**
   * Decoded segments, empties dropped. For `explore` they stay raw (still percent-encoded,
   * empties kept): `lib/exploreHash.ts` decides month vs focus on the raw text.
   */
  segments: string[];
}

const FALLBACK: Route = { tab: 'overview', segments: [] };

function isTab(s: string | undefined): s is Tab {
  return TABS.some((t) => t === s);
}

/** Parses `#/<tab>/<seg>...`. Anything malformed falls back to `#/overview`; it never throws. */
export function parseHash(hash: string): Route {
  if (!hash.startsWith('#/')) return FALLBACK;
  const [rawTab, ...raw] = hash.slice(2).split('/');
  // A malformed `#/explore/...` is the explorer's to report (root + reason), not a fallback.
  if (rawTab === 'explore') return { tab: 'explore', segments: raw };
  let parts: string[];
  try {
    parts = [rawTab ?? '', ...raw].map(decodeURIComponent);
  } catch {
    return FALLBACK;
  }
  const [tab, ...segments] = parts;
  if (!isTab(tab)) return FALLBACK;
  return { tab, segments: segments.filter((s) => s !== '') };
}

/** Builds `#/<tab>/<seg>...`, encoding each segment (explore segments are already encoded). */
export function formatHash(route: Route): string {
  if (route.tab === 'explore') return ['#/explore', ...route.segments].join('/');
  return '#/' + [route.tab, ...route.segments].map(encodeURIComponent).join('/');
}

const MONTH_RE = /^\d{4}-(0[1-9]|1[0-2])$/;

/** Returns `s` when it is a valid `YYYY-MM`, else undefined. */
export function validMonth(s: string | null | undefined): string | undefined {
  return s && MONTH_RE.test(s) ? s : undefined;
}
