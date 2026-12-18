import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useQueryClient } from '@tanstack/react-query';
import { useCopyLink } from '@/hooks/useCopyLink';
import { goToHash } from '@/hooks/useHashState';
import { KEYS, useGraphNeighbourhoods, useGraphNode } from '@/hooks/useGraph';
import type { LoadState } from '@/hooks/useGraph';
import { exploreHash } from '@/lib/exploreHash';
import {
  TOP_N,
  attachedOf,
  buildOutline,
  cachingText,
  childrenOf,
  expandable,
  graphStatusLine,
  graphTableRows,
  idLabel,
  isRoot,
  isShared,
  isStub,
  keepResource,
  kindWord,
  mergeNeighbourhoods,
  moreText,
  plural,
  shareOfParent,
  sharedText,
  whereText,
} from '@/lib/graph';
import type { MergedGraph, OutlineItem } from '@/lib/graph';
import { presentRelations, toCanvas } from '@/lib/graphCanvas';
import { BUDGET, layoutGraph, planLink, predictExpand } from '@/lib/graphLayout';
import { fmtCount, fmtMoney, fmtPct } from '@/lib/format';
import { untrackedLabel } from '@/lib/untracked';
import { ApiError } from '@/services/apiClient';
import type { GraphNode, GraphResponse } from '@/types/api';
import { AttachmentsPanel } from '@/views/explore/AttachmentsPanel';
import { ExploreBreadcrumb } from '@/views/explore/ExploreBreadcrumb';
import { GraphCanvas } from '@/views/explore/GraphCanvas';
import type { CanvasFlow } from '@/views/explore/GraphCanvas';
import { GraphDetailPanel } from '@/views/explore/GraphDetailPanel';
import type { AttachmentRow } from '@/views/explore/AttachmentList';
import { GraphLegend } from '@/views/explore/GraphLegend';
import { GraphOutline } from '@/views/explore/GraphOutline';
import { GraphResourceCost } from '@/views/explore/GraphResourceCost';
import { GraphTable } from '@/views/explore/GraphTable';
import { requestFocus } from '@/views/explore/pendingFocus';

export interface GraphViewProps {
  month: string;
  /** The focused node id from the hash; null = the tenant root. */
  focusId: string | null;
  /**
   * Puts an announcement into the explorer's live regions. `landing`: a link's landing reason, kept
   * only for the hash it landed on (expand, collapse and reveal notes are not tied to a hash).
   * `refusal`: an over-budget refusal, also shown as visible text.
   */
  onAnnounce: (text: string, kind?: 'landing' | 'refusal') => void;
  /** The explorer's empty-month text for this month. */
  emptyText: string;
  listHref: string;
  /** Expanding an RG collapses the other expanded RGs under the same subscription. */
  collapseSiblings: boolean;
  /** The node the user selected (null: a rest or more item), for a view switch. */
  onSelectNode: (id: string | null) => void;
  /** The toolbar's Table button: shows the drawn nodes as a table under the legend. */
  tableOpen: boolean;
  /** The toolbar slot for the "N / 400 nodes" chip (portalled there). */
  chipEl: HTMLElement | null;
  /** "Open in icicle (cost path)": the explorer's view switch, carrying the selection. */
  onOpenIcicle?: () => void;
}

/** The last resolved hash focus: the month it resolved in and its ancestor ids (tenant first). */
interface Trail {
  id: string;
  month: string;
  ancestors: string[];
}

/** A deep link waiting for its chain's parents to load (`ids`: ancestors, then the target). */
interface PendingChain {
  ids: string[];
  /** The reason the target itself is not drawn (absent from the month), if any. */
  note: string | null;
}

function is404(e: Error | null | undefined): boolean {
  return e instanceof ApiError && e.status === 404;
}

/** Ids whose parent (in the merged graph) is one of `parents`: pinned children to clear. */
function childrenIn(
  g: MergedGraph,
  ids: ReadonlySet<string>,
  parents: readonly string[],
): string[] {
  return [...ids].filter((id) => parents.includes(g.nodes.get(id)?.parent_id ?? ''));
}

/** `#/explore/graph/<month>[/<id>]`, through the one codec. */
function graphHash(month: string, id: string | null): string {
  return exploreHash({ view: 'graph', month, path: id === null ? [] : [id] });
}

/**
 * The nearest key in `keys` on the path of `key` (keys are `>`-joined id paths): the key itself,
 * else the longest existing key it extends. Only existing keys are tried, so an id holding `>` is
 * never cut into keys that do not exist.
 */
function nearest(key: string, keys: ReadonlySet<string>): string | null {
  if (keys.has(key)) return key;
  let best: string | null = null;
  for (const k of keys)
    if (key.startsWith(`${k}>`) && (best === null || k.length > best.length)) best = k;
  return best;
}

function without(s: ReadonlySet<string>, ids: readonly string[]): ReadonlySet<string> {
  if (!ids.some((id) => s.has(id))) return s;
  const next = new Set(s);
  ids.forEach((id) => next.delete(id));
  return next;
}

/** The panel's facts, empty rows skipped, then the graph's own extras. */
function nodeFields(n: GraphNode, stub: boolean): [string, string][] {
  const where = [n.meta.status, n.meta.location].filter((v) => v !== '').join(' · ');
  const rows: [string, string][] = [];
  for (const [label, v] of [
    ['Type', n.meta.type],
    ['SKU', n.meta.sku],
    ['Status · location', where],
    ['Parent', n.parent_name],
    // '' (no row) for a current resource.
    ['Inventory', untrackedLabel(n.meta.untracked) ?? ''],
  ] as const) {
    if (v !== '') rows.push([label, v]);
  }
  // A root's "With attachments" row comes from its own response (AttachmentsPanel).
  if (isShared(n)) rows.push(['Shared', sharedText(n)]);
  if (stub) rows.push(['Listed', `no, in ${n.parent_name}`]);
  return rows;
}

/**
 * The node graph: the containment outline (the keyboard path and text fallback),
 * breadcrumb and detail panel over merged `/api/graph` neighbourhoods, with the React Flow canvas
 * mirroring the outline: one expanded set and one selection drive both.
 */
export function GraphView({
  month,
  focusId,
  onAnnounce,
  emptyText,
  listHref,
  collapseSiblings,
  onSelectNode,
  tableOpen,
  chipEl,
  onOpenIcicle,
}: GraphViewProps): React.JSX.Element {
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(new Set());
  const [rootClosed, setRootClosed] = useState(false);
  // Containers whose "11–50 · N more loaded" chip was activated.
  const [revealed, setRevealed] = useState<ReadonlySet<string>>(new Set());
  // Link targets (and ancestors) in their parent's `rest`, drawn as pinned extras.
  const [pinned, setPinned] = useState<ReadonlySet<string>>(new Set());
  // The selected item, remembered for the month and hash focus it was made under: a hash change
  // from elsewhere (Esc, a crumb, back/forward) selects that focus instead (derived, no effect).
  const [sel, setSel] = useState<{ month: string; focus: string | null; key: string } | null>(null);
  // Month change: the expanded set is kept by id; the ids it carried are checked once.
  const [seen, setSeen] = useState(month);
  const [carried, setCarried] = useState<ReadonlySet<string>>(new Set());
  // Deep links: applied once per `<month>|<focus>`.
  const [handled, setHandled] = useState<string | null>(null);
  const [trail, setTrail] = useState<Trail | null>(null);
  const [chain, setChain] = useState<PendingChain | null>(null);
  const [landing, setLanding] = useState<{ n: number; text: string | null } | null>(null);

  // The focus is fetched even when not expanded: its response carries its `ancestors`.
  const ids = useMemo(
    () =>
      focusId === null || expanded.has(focusId) ? ['', ...expanded] : ['', ...expanded, focusId],
    [expanded, focusId],
  );
  const hoods = useGraphNeighbourhoods(month, ids);
  // The panel's "Copy link to this node" (visible feedback + the live region).
  const nodeCopy = useCopyLink((text) => onAnnounce(text));
  const client = useQueryClient();
  // A focus fetched only as a probe, and absent from the month by the resource filter, adds nothing to the graph
  // (its disk edges would otherwise draw it beside its RG).
  const merged = useMemo(
    () =>
      mergeNeighbourhoods(
        hoods.data.map((d, i) =>
          ids[i] === focusId &&
          focusId !== null &&
          !expanded.has(focusId) &&
          d &&
          !keepResource(d.focus)
            ? undefined
            : d,
        ),
      ),
    [hoods.data, ids, focusId, expanded],
  );
  const rootId = merged.rootId;
  const currency = merged.currency;
  const money = (v: number | undefined): string => fmtMoney(v, currency);
  const open = useMemo(() => {
    const s = new Set(expanded);
    if (rootId !== null && !rootClosed) s.add(rootId);
    return s;
  }, [expanded, rootClosed, rootId]);
  const items = useMemo(
    () => buildOutline(merged, open, revealed, pinned),
    [merged, open, revealed, pinned],
  );
  const canvas = useMemo(
    () => toCanvas(layoutGraph(merged, open, revealed, pinned), merged, open),
    [merged, open, revealed, pinned],
  );
  const flow = useRef<CanvasFlow | null>(null);
  // A pan asked for before React Flow's onInit, applied on init (the latest one wins).
  const pendingPan = useRef<{ x: number; y: number } | null>(null);
  // The canvas unmounts while a month loads, and its React Flow instance with it: pans then wait
  // for the next onInit. Stable, so the cleanup runs on unmount only.
  const dropFlow = useCallback(
    () => () => {
      flow.current = null;
    },
    [],
  );
  const byKey = new Map(items.map((i) => [i.key, i]));
  // Memoised: the canvas context (and so every node component) re-renders when it changes.
  const states = useMemo(() => {
    const m = new Map<string, LoadState>();
    ids.forEach((id, i) => m.set(id === '' ? (rootId ?? '') : id, hoods.state[i] ?? 'loading'));
    return m;
  }, [ids, hoods.state, rootId]);
  /** The query index of an id; the tenant is the root query. */
  const at = (id: string): number => (id.startsWith('tenant:') ? 0 : ids.indexOf(id));

  // ---- Render-time adjustments (React's "storing information from previous renders"): each is
  // guarded so it runs once and converges; none touches the hash or anything outside this view.
  // At most one of them runs per pass (React re-renders at once), and each uses functional
  // updates, so one never overwrites what another just set.
  let adjusted = false;
  if (seen !== month) {
    adjusted = true;
    setSeen(month);
    setCarried(expanded);
  } else if (carried.size > 0) {
    // A carried id absent from the new month (404, or a resource failing the resource filter) is dropped
    // silently; any other answer settles it (a 5xx keeps "failed — retry").
    const drop: string[] = [];
    const settled: string[] = [];
    for (const id of carried) {
      const i = ids.indexOf(id);
      const d = hoods.data[i];
      if (i === -1) settled.push(id);
      else if (hoods.state[i] === 'failed') (is404(hoods.errors[i]) ? drop : settled).push(id);
      else if (hoods.state[i] === 'ok' && d) (keepResource(d.focus) ? settled : drop).push(id);
    }
    if (drop.length + settled.length > 0) {
      adjusted = true;
      setCarried((prev) => without(prev, [...drop, ...settled]));
    }
    if (drop.length > 0) {
      setExpanded((prev) => without(prev, drop));
      setRevealed((prev) => without(prev, drop));
      setPinned((prev) => without(prev, childrenIn(merged, prev, drop)));
    }
  }

  const linkKey = focusId === null ? null : `${month}|${focusId}`;
  if (!adjusted && focusId === null && handled !== null) {
    // At the tenant (a crumb, Back, a month fallback): land there, so the canvas pans to it; a
    // later return to a focus (Back) is a link again.
    adjusted = true;
    setHandled(null);
    setLanding((prev) => ({ n: (prev?.n ?? 0) + 1, text: null }));
  }
  if (!adjusted && focusId !== null && linkKey !== null && handled !== linkKey) {
    const i = ids.indexOf(focusId);
    const target = hoods.data[i];
    // The name, read from the cache of the month the trail was made in (not copied into state).
    const label =
      (trail?.id === focusId
        ? client.getQueryData<GraphResponse>(KEYS.node(trail.month, focusId))?.focus.name
        : undefined) ?? idLabel(focusId);
    const own = sel !== null && sel.month === month && sel.focus === focusId;
    const shown = items.find((x) => x.node?.id === focusId && x.type === 'node');
    if (own && shown) {
      // Our own push (Enter, a click, Esc): nothing to open; remember its path.
      adjusted = true;
      setHandled(linkKey);
      // Ancestor ids by walking parent items, never by splitting the key (an id may hold `>`).
      const ancestors: string[] = [];
      for (let p = shown.parentKey; p !== null; p = byKey.get(p)?.parentKey ?? null) {
        const id = byKey.get(p)?.node?.id;
        if (id !== undefined) ancestors.unshift(id);
      }
      setTrail({ id: focusId, month, ancestors });
    } else if (hoods.state[i] === 'failed') {
      adjusted = true;
      setHandled(linkKey);
      const why = is404(hoods.errors[i])
        ? `is not in ${month}`
        : `failed to load (${hoods.errors[i]?.message ?? 'error'})`;
      // Month change: its nearest loaded ancestor; otherwise the tenant.
      const where = trail?.id === focusId ? 'its nearest loaded ancestor' : 'the tenant';
      setLanding((prev) => ({ n: (prev?.n ?? 0) + 1, text: `${label} ${why}; showing ${where}` }));
    } else if (hoods.state[i] === 'ok' && target) {
      adjusted = true;
      setHandled(linkKey);
      const absent = !keepResource(target.focus);
      const fresh = trail?.id !== focusId;
      const add = target.ancestors.filter((a) => !a.startsWith('tenant:'));
      if (fresh && !absent && expandable(target.focus)) add.push(focusId);
      if (add.some((a) => !expanded.has(a))) setExpanded((prev) => new Set([...prev, ...add]));
      setRootClosed(false);
      setTrail({ id: focusId, month, ancestors: target.ancestors });
      setChain({
        ids: absent ? target.ancestors : [...target.ancestors, focusId],
        note: absent
          ? `${target.focus.name} has no cost in ${month} and is not live inventory; showing its nearest loaded ancestor`
          : null,
      });
    }
  }
  if (
    !adjusted &&
    chain !== null &&
    chain.ids.slice(0, -1).every((id) => hoods.state[at(id)] !== 'loading')
  ) {
    // Every parent on the chain answered: one rule for the target and each ancestor.
    const plan = planLink(merged, chain.ids, open, revealed, pinned);
    if (plan.reveal.length > 0) setRevealed((prev) => new Set([...prev, ...plan.reveal]));
    if (plan.pin.length > 0) setPinned((prev) => new Set([...prev, ...plan.pin]));
    const p = plan.refused;
    const parent = p && merged.nodes.get(p.parentId);
    const refusal =
      p && parent
        ? `Not shown: ${fmtCount(p.count)} more in ${parent.name} would show ${fmtCount(p.drawn)} nodes, over the ${BUDGET}-node budget; showing the deepest drawn ancestor`
        : null;
    setChain(null);
    const text = [chain.note, refusal].filter(Boolean).join('. ') || null;
    setLanding((prev) => ({ n: (prev?.n ?? 0) + 1, text }));
  }

  // Where the graph lands: the focus item, else (absent, refused, not loaded) the deepest drawn
  // ancestor on its trail, else the tenant.
  const focusItem =
    focusId === null
      ? undefined
      : (items.find((i) => i.node?.id === focusId && i.type === 'node') ??
        items.find((i) => i.node?.id === focusId));
  const trailItem =
    focusItem || trail?.id !== focusId
      ? undefined
      : [...trail.ancestors]
          .reverse()
          .map((a) => items.find((i) => i.node?.id === a && i.type === 'node'))
          .find((i) => i !== undefined);
  const landItem = focusItem ?? trailItem;
  const wanted =
    sel !== null && sel.focus === focusId ? sel.key : (landItem?.key ?? items[0]?.key ?? '');
  const activeKey = nearest(wanted, new Set(byKey.keys())) ?? items[0]?.key ?? '';
  const active = byKey.get(activeKey);

  // Canvas ↔ outline: layout keys and outline keys are the same id paths; the layout draws a disk
  // once where the outline may list it twice, so a miss falls back to the node id.
  const drawnOf = (item: OutlineItem | undefined): (typeof canvas.nodes)[number] | undefined =>
    item &&
    (canvas.nodes.find((c) => c.key === item.key) ??
      (item.node ? canvas.nodes.find((c) => c.node?.id === item.node?.id) : undefined));
  // Not animated (layout and view changes are never animated).
  const centre = (f: CanvasFlow, at: { x: number; y: number }): void =>
    void f.setCenter(at.x, at.y, { zoom: f.getZoom() });
  const pan = (item: OutlineItem | undefined): void => {
    const c = drawnOf(item);
    if (!c) return;
    const at = { x: c.x + c.diameter / 2, y: c.y };
    if (flow.current) centre(flow.current, at);
    else pendingPan.current = at;
  };

  // The one effect: a link's landing is announced in the explorer's live region (a parent's
  // state, so not during render) and the canvas pans to where it landed (React Flow's
  // imperative API). It never touches the hash.
  const land = useEffectEvent((text: string | null) => {
    if (text !== null) onAnnounce(text, 'landing');
    // An unknown id or the tenant has no land item: the active item (the tenant) is where it is.
    const to = landItem ?? active;
    // Where the graph landed is its selection, so a view switch carries that node.
    onSelectNode(to?.node?.id ?? null);
    pan(to);
  });
  useEffect(() => {
    if (landing !== null) land(landing.text);
  }, [landing]);

  const hashFocus = (id: string | null): string | null => (id === rootId ? null : id);
  const choose = (key: string, focus: string | null, node: GraphNode | null): void => {
    setSel({ month, focus, key });
    onSelectNode(node?.id ?? null);
  };
  const select = (item: OutlineItem): void => choose(item.key, focusId, item.node);
  const over = (drawn: number, bound = false): string =>
    `would show ${bound ? 'up to ' : ''}${fmtCount(drawn)} nodes, over the ${BUDGET}-node budget. Collapse something first.`;
  /** Expands or collapses; false when an expansion is refused (over the budget). */
  const setOpen = (item: OutlineItem, on: boolean): boolean => {
    const n = item.node;
    if (!n || !item.expandable) return false;
    if (!on) {
      if (n.id === rootId) setRootClosed(true);
      else setExpanded((prev) => without(prev, [n.id]));
      setRevealed((prev) => without(prev, [n.id]));
      setPinned((prev) => without(prev, childrenIn(merged, prev, [n.id])));
      onAnnounce(`${n.name} collapsed`);
      choose(item.key, focusId, n);
      return true;
    }
    // Collapse siblings: the other expanded RGs under the same subscription.
    const siblings =
      collapseSiblings && n.kind === 'resource-group'
        ? [...expanded].filter((id) => {
            const s = merged.nodes.get(id);
            return id !== n.id && s?.kind === 'resource-group' && s.parent_id === n.parent_id;
          })
        : [];
    const nextExpanded = without(expanded, siblings);
    const nextRevealed = without(revealed, siblings);
    const nextPinned = without(pinned, childrenIn(merged, pinned, siblings));
    const base = new Set(nextExpanded);
    if (rootId !== null && !rootClosed) base.add(rootId);
    // The budget counts drawn nodes; a neighbourhood not loaded yet adds its bound.
    const drawn = predictExpand(merged, base, nextRevealed, n, nextPinned);
    if (drawn > BUDGET) {
      // Not loaded yet: the count includes an estimate (an upper bound), so it reads "up to".
      onAnnounce(`Not expanded: ${n.name} ${over(drawn, !merged.loaded.has(n.id))}`, 'refusal');
      return false;
    }
    if (n.id === rootId) setRootClosed(false);
    else setExpanded(new Set(nextExpanded).add(n.id));
    setRevealed(nextRevealed);
    setPinned(nextPinned);
    // Announce only the collapses the user can see (an expanded RG under a closed or cut parent
    // is dropped from the set too, silently).
    const shut = siblings.filter((id) => items.some((i) => i.node?.id === id && i.expanded)).length;
    const collapsed =
      shut > 0
        ? `. Collapsed ${plural(shut, 'other resource group', 'other resource groups')}`
        : '';
    // A root's sub-items are its reach (its child_count is its disk count, 0 for a cluster).
    const reach = merged.loaded.get(n.id);
    const what =
      n.kind !== 'resource' || !isRoot(n)
        ? plural(n.child_count, 'child', 'children')
        : reach?.attachments
          ? plural(reach.listed.length + (reach.rest?.count ?? 0), 'attachment', 'attachments')
          : 'loading attachments';
    onAnnounce(`${n.name} expanded, ${what}${collapsed}`);
    choose(item.key, focusId, n);
    return true;
  };
  /** Shows a container's loaded children 11–N; returns the 11th child's key, or null if refused. */
  const reveal = (item: OutlineItem): string | null => {
    const id = item.parentId;
    const parent = id === null ? undefined : merged.nodes.get(id);
    const eleventh = id === null ? undefined : childrenOf(merged, id)?.listed[TOP_N];
    if (!parent || !eleventh || !item.more || item.parentKey === null) return null;
    const next = new Set(revealed).add(parent.id);
    const drawn = layoutGraph(merged, open, next, pinned).length;
    const what = `${fmtCount(item.more.count)} more in ${parent.name}`;
    if (drawn > BUDGET) {
      onAnnounce(`Not shown: ${what} ${over(drawn)}`, 'refusal');
      return null;
    }
    setRevealed(next);
    onAnnounce(`Showing ${what}, ${fmtCount(item.more.from)}–${fmtCount(item.more.to)}`);
    const key = `${item.parentKey}>${eleventh.id}`;
    choose(key, focusId, eleventh);
    return key;
  };
  const activate = (item: OutlineItem): void => {
    if (item.type === 'rest') {
      goToHash(listHref);
      return;
    }
    if (item.type === 'more') {
      reveal(item);
      return;
    }
    const n = item.node;
    if (!n) return;
    if (item.expanded && states.get(n.id) === 'failed') {
      hoods.refetch(n.id === rootId ? '' : n.id);
      return;
    }
    // A leaf (a reach node, a shared node, a childless resource) has nothing to open: a click on
    // the canvas selects it, so its panel shows.
    if (!item.expandable) {
      select(item);
      return;
    }
    if (!setOpen(item, !item.expanded)) return;
    // Only Enter, Space or a click writes the focus to the hash (a history push).
    const focus = hashFocus(n.id);
    choose(item.key, focus, n);
    if (focus !== focusId) goToHash(graphHash(month, focus));
  };
  const escape = (item: OutlineItem): void => {
    const parent = item.parentKey === null ? undefined : byKey.get(item.parentKey);
    if (!parent?.node) return;
    const focus = hashFocus(parent.node.id);
    requestFocus(parent.key);
    choose(parent.key, focus, parent.node);
    goToHash(graphHash(month, focus));
    pan(parent);
  };

  const canvasClick = (key: string): void => {
    // Every drawn position is an outline position (the layout is a subset of the outline).
    const item = byKey.get(key);
    if (!item) return;
    // The rest pill is never expanded: a click selects it; its link is the action.
    if (item.type === 'rest') select(item);
    else activate(item);
  };

  // Breadcrumb: the tenant down to where the graph landed (the "Containment" label is static).
  const crumbChain: OutlineItem[] = [];
  for (
    let it: OutlineItem | undefined = landItem?.type === 'node' ? landItem : items[0];
    it;
    it = it.parentKey === null ? undefined : byKey.get(it.parentKey)
  )
    crumbChain.unshift(it);
  const crumbs = crumbChain.map((c, i) => ({
    label: c.node?.name ?? '',
    href: i === crumbChain.length - 1 ? null : graphHash(month, hashFocus(c.node?.id ?? null)),
    amount: money(c.node?.amount),
  }));

  const root = rootId === null ? undefined : merged.nodes.get(rootId);
  const rootHood = rootId === null ? undefined : merged.loaded.get(rootId);
  const rootState = hoods.state[0];
  let body: React.ReactNode;
  if (!root) {
    const error = hoods.errors[0];
    body =
      rootState === 'failed' && error ? (
        <p className="status error">
          Failed to load: {error.message}{' '}
          <button type="button" onClick={() => hoods.refetch('')}>
            Retry
          </button>
        </p>
      ) : (
        <p className="status">Loading {month}…</p>
      );
  } else if (root.amount === 0 && (rootHood?.listed.length ?? 0) === 0 && !rootHood?.rest) {
    body = <p className="status">{emptyText}</p>;
  }

  // A selected root's own response carries its figures and lists. It shares the
  // neighbourhood cache entry, and enters the merge only when the root is expanded.
  const selected = active?.node;
  const selectedRoot =
    selected && selected.kind === 'resource' && isRoot(selected) ? selected.id : null;
  const rootQuery = useGraphNode(selectedRoot === null ? null : month, selectedRoot ?? '');

  const parentOf = (item: OutlineItem): GraphNode | undefined =>
    item.parentId === null ? undefined : merged.nodes.get(item.parentId);
  /** "x.x% of <parent>" for an amount under `parent`; null without a parent to divide by. */
  const shareText = (amount: number, parent: GraphNode | undefined): string | null =>
    parent && parent.amount > 0
      ? `${fmtPct((amount / parent.amount) * 100)} of ${parent.name}`
      : null;
  const goTo = {
    month,
    listHref,
    ...(onOpenIcicle ? { onOpenIcicle } : {}),
  };
  let panel: React.ReactNode = <aside className="explore-panel graph-panel" aria-label="Details" />;
  if (active?.more) {
    panel = (
      <GraphDetailPanel
        kind="more"
        name={moreText(active.more, currency)}
        amount={money(active.more.amount)}
        share={shareText(active.more.amount, parentOf(active))}
        fields={[
          ['Items', fmtCount(active.more.count)],
          ['Listed', 'loaded, not shown yet (Enter shows them)'],
        ]}
        {...goTo}
      />
    );
  } else if (active?.type === 'rest' && active.rest) {
    panel = (
      <GraphDetailPanel
        kind="rest"
        name={`+${fmtCount(active.rest.count)} more · ${money(active.rest.amount)}`}
        amount={money(active.rest.amount)}
        share={shareText(active.rest.amount, parentOf(active))}
        fields={[
          ['Items', fmtCount(active.rest.count)],
          ['Listed', 'no, not listed in the graph'],
        ]}
        {...goTo}
      />
    );
  } else if (active?.node) {
    const n = active.node;
    const share = shareOfParent(merged, n);
    const attached = selectedRoot === null ? attachedOf(merged, n.id) : [];
    const rows = attached.map((d): AttachmentRow => ({
      id: d.node.id,
      name: d.node.name,
      amount: money(d.node.amount),
      href: graphHash(month, d.node.id),
      note: `${cachingText(d.edge)} · ${whereText(d.node, n.parent_id, isStub(merged, d.node.id))}`,
    }));
    panel = (
      <GraphDetailPanel
        kind={kindWord(n)}
        name={n.name}
        amount={money(n.amount)}
        share={share ? `${fmtPct(share.pct)} of ${share.parent.name}` : null}
        fields={nodeFields(n, isStub(merged, n.id))}
        {...(rows.length > 0
          ? { disks: { title: attached[0]?.outgoing ? 'Attached disks' : 'Attached to', rows } }
          : {})}
        onCopyLink={() =>
          nodeCopy.copy(new URL(graphHash(month, hashFocus(n.id)), window.location.href).href)
        }
        copyLabel={nodeCopy.label}
        copyError={nodeCopy.error}
        {...goTo}
      >
        {selectedRoot !== null && (
          <AttachmentsPanel month={month} hood={rootQuery.data} error={rootQuery.error} />
        )}
        {n.kind === 'resource' && (
          <GraphResourceCost month={month} resourceId={n.id.slice('resource:'.length)} />
        )}
      </GraphDetailPanel>
    );
  }

  const drawnKeys = new Set(canvas.nodes.map((c) => c.key));
  const statusLine = graphStatusLine(merged, month, expanded, items, active, revealed, pinned);

  return (
    <>
      <ExploreBreadcrumb crumbs={crumbs} label="Containment" hint="Esc · select parent" />
      {/* Visible only: the live region (ExploreView) reads the announcements. */}
      {!body && <p className="explore-statusline">{statusLine}</p>}
      {!body &&
        chipEl &&
        createPortal(
          <span className="node-chip">
            {canvas.nodes.length} / {BUDGET} nodes
          </span>,
          chipEl,
        )}
      <div className={`explore-body graph${body ? '' : ' with-canvas'}`}>
        {body ?? (
          <>
            <GraphOutline
              items={items}
              activeKey={activeKey}
              states={states}
              month={month}
              currency={currency}
              listHref={listHref}
              onSelect={(item) => {
                select(item);
                pan(item);
              }}
              onOpen={setOpen}
              onActivate={(item) => {
                // The chip disappears on reveal: focus goes to the first child it revealed, and
                // its focus selects and pans there (onSelect).
                const key = item.type === 'more' ? reveal(item) : undefined;
                if (key) {
                  requestFocus(key);
                  return;
                }
                if (item.type !== 'more') activate(item);
                pan(item);
              }}
              onEscape={escape}
            />
            <div className="explore-canvas" ref={dropFlow}>
              <GraphCanvas
                canvas={canvas}
                selectedKey={drawnOf(active)?.key ?? ''}
                states={states}
                month={month}
                currency={currency}
                listHref={listHref}
                onNodeClick={canvasClick}
                onInit={(f) => {
                  flow.current = f;
                  if (pendingPan.current) centre(f, pendingPan.current);
                  pendingPan.current = null;
                }}
              />
              <GraphLegend relations={presentRelations(canvas)} />
              {tableOpen && (
                <GraphTable rows={graphTableRows(merged, items, drawnKeys)} currency={currency} />
              )}
            </div>
          </>
        )}
        {panel}
      </div>
    </>
  );
}
