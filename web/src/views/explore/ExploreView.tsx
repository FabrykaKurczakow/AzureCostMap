import { Suspense, lazy, useEffect, useMemo, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { NoCostData } from '@/components/NoCostData';
import { useCopyLink } from '@/hooks/useCopyLink';
import { useDocumentTitle } from '@/hooks/useDocumentTitle';
import { useGraphNode } from '@/hooks/useGraph';
import { currentHash, goToHash } from '@/hooks/useHashState';
import { treeQueryOptions, useTree } from '@/hooks/useTree';
import { useTrend } from '@/hooks/useTrend';
import { monthOptions, newestCompleteMonth } from '@/lib/completeMonth';
import { exploreHash, parseExplore } from '@/lib/exploreHash';
import type { ExploreLink, ExploreState, ExploreView as ViewName } from '@/lib/exploreHash';
import { fmtMoney, fmtPct } from '@/lib/format';
import { idKeys } from '@/lib/icicle';
import { deltaText, diffTrees } from '@/lib/icicleDiff';
import {
  costPathOf,
  dropMeters,
  keyLabel,
  meterDetailMissing,
  resolveFocus,
  resourceOnPath,
  toGeneric,
} from '@/lib/treeAdapter';
import type { GenericNode } from '@/lib/treeAdapter';
import { chartSeries } from '@/lib/trend';
import { ApiError, isNoCostData } from '@/services/apiClient';
import { CostList } from '@/views/explore/CostList';
import { DetailPanel } from '@/views/explore/DetailPanel';
import { ExploreBreadcrumb } from '@/views/explore/ExploreBreadcrumb';
import { ExploreToolbar, VIEW_LABELS } from '@/views/explore/ExploreToolbar';
import type { CompareControl } from '@/views/explore/ExploreToolbar';
import { Icicle } from '@/views/explore/Icicle';
import { clearFocusRequest } from '@/views/explore/pendingFocus';

export interface ExploreViewProps {
  /** Raw (still percent-encoded) segments after `#/explore` (lib/hash.ts). */
  segments: string[];
  active: boolean;
}

const NO_COMPLETE_MONTH = (
  <>
    No complete month synced — run <code>azurecostmap sync --month YYYY-MM</code>
  </>
);

const NO_COST = 'No cost in the amortized view for';

/** A month with nothing to draw: root zero (or not a number) or no children. */
function noCost(root: GenericNode): boolean {
  return root.children.length === 0 || root.amount === 0 || !Number.isFinite(root.amount);
}

// The node graph is split out: it is only fetched when the graph view opens.
const GraphView = lazy(() =>
  import('@/views/explore/GraphView').then((m) => ({ default: m.GraphView })),
);

/**
 * The Explore tab: toolbar, breadcrumb, one live region, canvas and the
 * detail panel. Month and focus come from the hash only.
 */
export function ExploreView({ segments, active }: ExploreViewProps): React.JSX.Element {
  const parsed = parseExplore(segments);
  const state = parsed.state;
  const linkReason = parsed.reason;
  const graph = state.view === 'graph';

  const trend = useTrend();
  const series = trend.data?.series ?? [];
  // One clock read, so the default month and the MTD label cannot disagree at a month boundary.
  const now = new Date();
  const nowMonth = now.toISOString().slice(0, 7);
  const newest = trend.data ? newestCompleteMonth(series, now) : null;
  const months = monthOptions(series, nowMonth);
  const hashMonth = state.month ?? newest;
  const hashEntry = series.find((s) => s.month === hashMonth);
  // A graph link to an unsynced month (no trend entry, or the root's
  // "month not synced" 404, read from the graph's own cached root query) opens the tenant of the
  // newest complete month and says so. The newest month failing that way keeps its error + Retry.
  const graphRoot = useGraphNode(graph && hashEntry ? hashMonth : null, '');
  const rootError = graphRoot.error;
  const notSynced =
    graph &&
    hashMonth !== null &&
    // The root query names no node, so its 404 can only be the month.
    (!hashEntry || (rootError instanceof ApiError && rootError.status === 404));
  const graphFallback = notSynced && newest !== null && newest !== hashMonth;
  const month = graphFallback ? newest : hashMonth;
  const monthReason = graphFallback
    ? `${hashMonth ?? ''} is not synced; showing ${newest} (newest complete month)`
    : undefined;
  const entry = series.find((s) => s.month === month);
  // Off in the graph view, which reads /api/graph (its panel reads the tree for a selected resource).
  const tree = useTree(entry && !graph ? entry.month : null);
  // The tree's billing currency; "" before it loads, when no amount is shown.
  const currency = tree.data?.billing_currency ?? '';
  // Synced months before B, newest first: the compare options.
  const earlier = month === null ? [] : months.filter((m) => m.month < month);
  // Compare (icicle only): month A must be synced; otherwise month mode on B with a
  // reason. The one other month loaded.
  const compareA = state.compare;
  const aSynced = compareA !== undefined && series.some((s) => s.month === compareA);
  const aMonth = aSynced ? compareA : undefined;
  const treeA = useTree(entry && aMonth !== undefined ? aMonth : null);
  // Memoised: the live tree has thousands of nodes and is converted once per load.
  const root = useMemo(() => (tree.data ? toGeneric(tree.data) : null), [tree.data]);
  const rootA = useMemo(() => (treeA.data ? toGeneric(treeA.data) : null), [treeA.data]);
  const bReady = root !== null && !tree.isFetching && !tree.error;
  const aReady = rootA !== null && !treeA.isFetching && !treeA.error;
  const emptyB = bReady && noCost(root);
  const emptyA = aMonth !== undefined && aReady && noCost(rootA);
  const compareOn = aMonth !== undefined && !emptyA && !emptyB;
  // A month stored before meter detail has no meter level. Diffed against a synced
  // month, every meter would read as new or gone, so the diff drops the meter level from both
  // sides and the note names the month without it.
  const bNoMeters = bReady && meterDetailMissing(tree.data);
  const aNoMeters = compareOn && aReady && meterDetailMissing(treeA.data);
  const mixedMeters = compareOn && bReady && aReady && bNoMeters !== aNoMeters;
  const merged = useMemo(
    () =>
      compareOn && root && rootA
        ? mixedMeters
          ? diffTrees(dropMeters(rootA), dropMeters(root))
          : diffTrees(rootA, root)
        : null,
    [compareOn, mixedMeters, root, rootA],
  );
  const noMeterMonths = [bNoMeters && month, aNoMeters && aMonth].filter(Boolean);
  const meterNote =
    noMeterMonths.length > 0 ? `Meter detail not synced for ${noMeterMonths.join(' and ')}` : '';
  const shown = compareOn ? (aReady ? merged : null) : root;
  const focus = shown && bReady ? resolveFocus(shown, state.path) : null;
  const node = focus?.chain.at(-1) ?? null;
  const below = focus?.chain.slice(1) ?? [];
  const keys = below.map((n) => n.key);

  const [tableOpen, setTableOpen] = useState(true);
  // The graph's table of drawn nodes: off by default.
  const [graphTable, setGraphTable] = useState(false);
  // The toolbar's "Copy link" outcome, kept for the hash it was made under (transient region).
  const [copyNote, setCopyNote] = useState<{ hash: string; text: string; n: number } | null>(null);
  // The toolbar slot GraphView portals its "N / 400 nodes" chip into.
  const [chipEl, setChipEl] = useState<HTMLSpanElement | null>(null);
  // Selection is not in the hash but survives a view switch: it is kept per month and
  // focus, and a different scope simply reads as "nothing selected" (derived, no effect).
  const [selection, setSelection] = useState<{ scope: string; id: string } | null>(null);
  const scope = `${month ?? ''}|${JSON.stringify(keys)}`;
  const selectedId = selection?.scope === scope ? selection.id : null;
  const onSelect = (id: string): void => setSelection({ scope, id });
  // Set from the graph's expand/collapse handlers and its link landings. `n` counts
  // repeats of the same text: a repeat toggles a trailing zero-width space so the live region's
  // text changes and a screen reader reads it again. `hash`: a landing reason's
  // hash (it is shown only there); null for expand, collapse and reveal notes. `refusal`: an
  // over-budget refusal, which is also shown as visible text.
  const [graphNote, setGraphNote] = useState<{
    month: string;
    hash: string | null;
    refusal: boolean;
    text: string;
    n: number;
  } | null>(null);
  // The graph's selected node, kept for the hash it was made under (a view switch reads it).
  const [graphSel, setGraphSel] = useState<{ hash: string; id: string | null } | null>(null);
  // The graph's "Collapse siblings on expand" switch: on by default, and kept
  // across the month-keyed graph remount.
  const [collapseSiblings, setCollapseSiblings] = useState(true);
  // Graph → icicle/list with a resource selected waits for the cost tree: the view it opens.
  const [switching, setSwitching] = useState<string | null>(null);
  const here = ['#/explore', ...segments].join('/');
  const client = useQueryClient();
  const graphFocus = graphFallback ? null : (state.path[0] ?? null);
  // The graph's selection under this hash, else its focus (a resource crosses between views).
  const graphSelected = graphSel?.hash === here ? graphSel.id : graphFocus;
  /**
   * The resource on the focus path plus, in the icicle, the selected block (a category: its
   * resource), or null. The list has no selection: its focus path alone.
   */
  const selectedResource = (): string | null => {
    if (!shown) return null;
    const below = selectedId === null || state.view === 'list' ? [] : (idKeys(selectedId) ?? []);
    return resourceOnPath(shown, [...keys, ...below]);
  };

  // Links keep a synced compare month; an unsynced one is dropped from every link.
  const linkState: ExploreState = { ...state };
  if (!aSynced) delete linkState.compare;
  const link = (path: string[]): string | null =>
    month === null ? null : exploreHash({ ...linkState, month, path });
  const parentHref = keys.length > 0 ? link(keys.slice(0, -1)) : null;
  // "Open in List": the month only, B in compare mode.
  const listHref = entry ? exploreHash({ view: 'list', month: entry.month, path: [] }) : undefined;
  // A month change keeps the view and focus path; a missing path resolves to its ancestor.
  const goMonth = (m: string): void => {
    const next: ExploreLink = { ...state, month: m };
    if (next.compare === m) delete next.compare;
    goToHash(exploreHash(next));
  };
  // A view change keeps the month and the hash path; the selection is kept by scope.
  // Compare is icicle-only and is dropped.
  const goView =
    month === null
      ? undefined
      : (view: ViewName): void => {
          // Cost-tree keys and graph ids are different hierarchies: only a resource
          // crosses; anything else opens at the root.
          if (graph && view !== 'graph') {
            const id = graphSelected?.startsWith('resource:')
              ? graphSelected.slice('resource:'.length)
              : null;
            setGraphNote(null);
            const from = currentHash();
            const go = (path: string[]): void => {
              setSwitching(null);
              // The user may have moved on while the tree loaded.
              if (currentHash() === from) goToHash(exploreHash({ view, month, path }));
            };
            if (id === null) go([]);
            else {
              // The cost tree may take a moment to load: say so while it does (busy indicator).
              setSwitching(VIEW_LABELS[view]);
              client.ensureQueryData(treeQueryOptions(month)).then(
                (t) => go(costPathOf(toGeneric(t), id)),
                () => go([]),
              );
            }
            return;
          }
          const resource = view === 'graph' && !graph ? selectedResource() : null;
          const crossing = view === 'graph' || graph;
          const next: ExploreLink = {
            view,
            month,
            // Graph ids are lowercase (the server lowercases the `node` key); tree ids keep ARM case.
            path: crossing
              ? resource === null
                ? []
                : [`resource:${resource.toLowerCase()}`]
              : // Icicle ↔ list: the same cost-tree focus path.
                state.path,
          };
          setGraphNote(null);
          goToHash(exploreHash(next));
        };

  // The "Compare with" options: synced months before B, plus A itself when A is later (swap).
  const compareOptions =
    aSynced && month !== null && compareA > month
      ? [{ month: compareA, label: `${compareA} (later)` }, ...earlier]
      : earlier;
  const defaultA =
    month === null
      ? null
      : (newestCompleteMonth(
          series.filter((s) => s.month < month),
          now,
        ) ??
        earlier[0]?.month ??
        null);
  const goCompare = (a: string | null): void => {
    if (month === null) return;
    const next: ExploreLink = { ...state, month };
    if (a === null) delete next.compare;
    else next.compare = a;
    goToHash(exploreHash(next));
  };
  let compareDisabled: string | null = null;
  if (month !== null && compareOptions.length === 0)
    compareDisabled = `No synced month before ${month}`;
  else if (emptyB && month !== null) compareDisabled = `${NO_COST} ${month}`;
  else if (emptyA) compareDisabled = `${NO_COST} ${compareA}`;
  const compare: CompareControl | undefined =
    month === null || !entry
      ? undefined
      : {
          on: compareOn,
          value: (aSynced ? compareA : defaultA) ?? '',
          options: compareOptions,
          disabledReason: compareDisabled,
          note: compareA !== undefined && !aSynced ? `${compareA} is not synced` : null,
          onToggle: (on) => goCompare(on ? defaultA : null),
          onPick: (a) => goCompare(a),
          onSwap: () => {
            if (month !== null && compareA !== undefined)
              goToHash(exploreHash({ ...state, month: compareA, compare: month }));
          },
        };
  // Either month the current (MTD) one: the status line and legend say the compare is partial.
  const partial = compareOn && (month === nowMonth || compareA === nowMonth);

  // One flag for what is drawn and what is announced: compare only while it is really on.
  const monthText = month === null ? null : compareOn ? `${month} vs ${compareA}` : month;
  const title = ['Explore', VIEW_LABELS[state.view], monthText].filter(Boolean).join(' · ');
  // A meter link into a month without meter detail lands on its category; the meter note says
  // why, so "has no cost" (untrue) is not added.
  const meterMiss = meterNote !== '' && node?.meta.level === 'category';
  const focusReason =
    focus?.missing != null && node && month && !meterMiss
      ? `${keyLabel(focus.missing)} has no cost in ${compareOn ? `${month} or ${compareA}` : month}; showing ${node.name}`
      : undefined;

  useDocumentTitle(title, active);

  // Esc goes out by setting the parent hash, never history.back(). A window
  // listener: no single explorer element holds focus. Form controls keep their own Esc. Not in the
  // list: its path only sets the default expansion, and a parent hash would remount the table,
  // dropping the user's expansion and the focused twisty (the breadcrumb still steps out).
  const escOut = state.view === 'list' ? null : parentHref;
  useEffect(() => {
    if (!active || escOut === null) return;
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape' || e.defaultPrevented) return;
      const t = e.target;
      if (t instanceof HTMLSelectElement || t instanceof HTMLInputElement) return;
      goToHash(escOut);
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [active, escOut]);

  // Before the first cost sync /api/trend 404s: an empty state on the canvas, not a toolbar error.
  const noData = isNoCostData(trend.error);
  const trendFailed = trend.error !== null && !trend.isFetching && !noData;
  // Crumb i focuses keys[0..i); the root crumb is "Cost tree", the last one is the focus.
  const crumbs = ['Cost tree', ...below.map((n) => n.name)].map((label, i) => ({
    label,
    href: i === keys.length ? null : link(keys.slice(0, i)),
  }));

  const parent = focus?.chain.at(-2);
  const seriesNames = chartSeries(trend.data?.environments ?? []).names;
  let drawn: React.ReactNode = null;
  let canvas: React.ReactNode;
  if (noData)
    canvas = (
      <p className="status">
        <NoCostData />
      </p>
    );
  else if (!trend.data) canvas = <p className="status">Loading…</p>;
  else if (month === null || series.length === 0 || (notSynced && newest === null))
    canvas = <p className="status">{NO_COMPLETE_MONTH}</p>;
  else if (!entry) {
    // Newest first, so the range reads oldest → newest whatever the series order.
    const first = months.at(-1)?.month ?? '';
    const last = months[0]?.month ?? '';
    canvas = (
      <p className="status">
        No cost recorded for {month} — synced months: {first} → {last}
        {newest !== null && (
          <>
            {' '}
            <button type="button" onClick={() => goMonth(newest)}>
              Show newest complete month
            </button>
          </>
        )}
      </p>
    );
  } else if (tree.isFetching || (compareOn && treeA.isFetching)) {
    // Either month loading: neither is drawn alone.
    const loading = [tree.isFetching && month, compareOn && treeA.isFetching && aMonth];
    canvas = (
      <>
        <div className="icicle-skeleton" aria-hidden="true">
          <div />
          <div />
          <div />
        </div>
        <p className="status">Loading {loading.filter(Boolean).join(' and ')}…</p>
      </>
    );
  } else if (tree.error || (compareOn && treeA.error)) {
    // The error names the failed month when two are loaded; Retry refetches that month only.
    const failed = tree.error ? tree : treeA;
    const which = tree.error ? month : aMonth;
    canvas = (
      <p className="status error">
        Failed to load{aMonth !== undefined ? ` ${which}` : ''}: {failed.error?.message}{' '}
        <button type="button" onClick={() => void failed.refetch()}>
          Retry
        </button>
      </p>
    );
  } else if (node && root) {
    const estimate = month === nowMonth ? entry.estimate : undefined;
    const mtd = month === nowMonth && (
      <p className="note">
        {estimate
          ? `MTD — Overview shows estimate ${fmtMoney(estimate.total_amount, trend.data.billing_currency)}`
          : 'MTD'}
      </p>
    );
    if (noCost(root)) {
      canvas = (
        <>
          {mtd}
          <p className="status">
            {NO_COST} {month}
          </p>
        </>
      );
    } else if (state.view === 'list' && tree.data) {
      drawn = (
        <>
          {mtd}
          <CostList
            key={`${month}|${JSON.stringify(keys)}`}
            data={tree.data}
            month={month}
            path={keys}
          />
        </>
      );
    } else {
      drawn = (
        <Icicle
          key={`${month}|${compareOn ? compareA : ''}|${JSON.stringify(keys)}`}
          {...(compareOn && compareA !== undefined
            ? { compare: { a: compareA, b: month, partial } }
            : {})}
          root={node}
          currency={currency}
          keys={keys}
          {...(parent ? { parentAmount: parent.amount } : {})}
          seriesNames={seriesNames}
          hrefFor={(k) => link(k) ?? ''}
          onZoom={(k) => {
            const hash = link(k);
            if (hash !== null) goToHash(hash);
          }}
          tableOpen={tableOpen}
          onTable={setTableOpen}
          note={mtd}
          listHref={listHref}
          selectedId={selectedId}
          onSelect={onSelect}
        />
      );
    }
  }

  // A zoom or Esc that lands on a loading, failed or empty state mounts no layout to take its
  // focus request. Drop it, so a later unrelated remount (a month change) keeps the user's focus.
  const landed = drawn !== null;
  useEffect(() => {
    if (!landed) clearFocusRequest();
  }, [landed]);

  // The zoom announcement reads data.amount; arrow moves do not change it.
  const zoomText =
    drawn !== null && node && state.view !== 'list'
      ? `Zoomed to ${node.name}, ${fmtMoney(node.amount, currency)}${
          parent && parent.amount > 0
            ? `, ${fmtPct((node.amount / parent.amount) * 100)} of ${parent.name}`
            : ''
        }`
      : undefined;
  // "<B> vs <A>: ±€X (±Y%)" over the whole months (the two /api/tree roots).
  // Only while the diff is drawn: not over a loading or failed month.
  const headline =
    compareOn && drawn !== null && merged?.diff ? `: ${deltaText(merged.diff, currency)}` : '';
  const status = `${title}${partial ? ' (MTD, partial)' : ''}${headline}`;
  const graphEntry = graph && listHref !== undefined ? entry : undefined;
  const graphShown = graphEntry !== undefined;
  // The graph's announcement, kept only for the month it was made in (and a landing reason only
  // for its hash). A landing reason is standing text (status line); an expand, collapse, reveal
  // or refusal note is transient (the second region), so a screen reader does not re-read the
  // title and month note on every expand.
  const graphShownNote =
    graphNote &&
    graphNote.month === graphEntry?.month &&
    (graphNote.hash === null || graphNote.hash === here)
      ? graphNote
      : null;
  const landingText = graphShownNote?.hash != null ? graphShownNote.text : undefined;
  const liveText = [
    status,
    linkReason,
    monthReason,
    focusReason,
    // Graph view: its resource panel gives the note itself (GraphResourceCost).
    graph ? '' : meterNote,
    landingText,
  ]
    .filter(Boolean)
    .join('. ');
  // The repeat toggle: a second identical note adds a trailing zero-width space, so the region's
  // text changes and a screen reader reads it again.
  const transientNote =
    graphShownNote?.hash === null
      ? `${graphShownNote.text}${graphShownNote.n % 2 === 1 ? '\u{200B}' : ''}`
      : undefined;
  const copyText =
    copyNote?.hash === here ? `${copyNote.text}${copyNote.n % 2 === 1 ? '\u{200B}' : ''}` : '';
  const transientText = [zoomText, transientNote, copyText].filter(Boolean).join('. ');
  /** The graph's one announcement slot (the latest note wins), shared by its expand, collapse,
   * reveal, refusal and landing notes and by a copied link. */
  const announceGraph = (text: string, kind?: 'landing' | 'refusal'): void => {
    if (!graphEntry) return;
    setGraphNote((prev) => ({
      month: graphEntry.month,
      // A landing runs after its hash change, so `here` is the hash it landed on.
      hash: kind === 'landing' ? here : null,
      refusal: kind === 'refusal',
      text,
      n: prev?.text === text && prev.month === graphEntry.month ? prev.n + 1 : 0,
    }));
  };
  const from = here;
  const pageCopy = useCopyLink(
    // In the graph, through its slot, so the next expand replaces "Link copied".
    graphEntry
      ? (text) => announceGraph(text)
      : (text) =>
          setCopyNote((prev) => ({
            hash: from,
            text,
            n: prev?.hash === from && prev.text === text ? prev.n + 1 : 0,
          })),
  );
  const onCopyLink = (): void => pageCopy.copy(window.location.href);
  // In the graph the status region is read, not shown: its standing reasons (a link's landing, an
  // unsynced or malformed link) are also shown as plain text, like a refusal.
  const graphReasons = graph
    ? [linkReason, monthReason, focusReason, landingText].filter(Boolean).join('. ')
    : '';
  const refusalText =
    graphShownNote?.hash === null && graphShownNote.refusal ? graphShownNote.text : undefined;

  return (
    <div className="explore" aria-busy={switching !== null}>
      <ExploreToolbar
        view={state.view}
        months={months}
        month={month ?? ''}
        onMonth={goMonth}
        tableOpen={graph ? graphTable : tableOpen}
        onTable={graph ? setGraphTable : setTableOpen}
        trendError={trendFailed ? (trend.error?.message ?? '') : null}
        onRetry={() => void trend.refetch()}
        onCopyLink={onCopyLink}
        copyLabel={pageCopy.label}
        {...(goView ? { onView: goView } : {})}
        {...(compare ? { compare } : {})}
        {...(graph
          ? {
              siblings: { on: collapseSiblings, onChange: setCollapseSiblings },
              chipSlot: setChipEl,
            }
          : {})}
      />
      {/* The graph draws its own containment breadcrumb and visible status line. */}
      {!trendFailed &&
        !graphShown &&
        (graph ? (
          // The graph's look while its month resolves: the labelled crumb row, no node yet.
          <ExploreBreadcrumb crumbs={[]} label="Containment" hint="Esc · select parent" />
        ) : (
          <ExploreBreadcrumb crumbs={crumbs} />
        ))}
      {graph && !trend.data && !trendFailed && !noData && (
        <p className="explore-statusline">Loading…</p>
      )}
      {/* Two live regions, both mounted at a fixed position in every view and month, so a change is
          announced as a text change (a newly mounted region often is not). The status line holds
          the title and standing reasons; the visually hidden one carries only transient messages
          (zoom, expand, collapse, reveal, refusal), so those never re-read the title. */}
      {/* In the graph the line is read, not shown: its visible line is GraphView's status line.
          The class changes, the node does not, so nothing re-announces. */}
      <div className={graph ? 'status sr-only' : 'status'} role="status" aria-live="polite">
        {liveText}
      </div>
      <div className="sr-only" aria-live="polite" data-testid="explore-announce">
        {transientText}
      </div>
      {/* A refusal is also shown, as plain text with no live role, so sighted users see why the
          item did not open and a screen reader hears it once (from the region above). */}
      {refusalText !== undefined && <p className="note">{refusalText}</p>}
      {/* A failed copy stays visible as text (the button reverts after a moment). */}
      {pageCopy.error !== null && <p className="note">{pageCopy.error}</p>}
      {graphReasons !== '' && <p className="note">{graphReasons}</p>}
      {switching !== null && <p className="note">Opening {switching} on the selected resource…</p>}
      {graphEntry && listHref !== undefined ? (
        <Suspense fallback={<p className="status">Loading graph…</p>}>
          {/* Not keyed: a focus or month change keeps the expanded set by id. */}
          <GraphView
            month={graphEntry.month}
            focusId={graphFocus}
            onAnnounce={announceGraph}
            emptyText={`${NO_COST} ${graphEntry.month}`}
            listHref={listHref}
            collapseSiblings={collapseSiblings}
            onSelectNode={(id) => setGraphSel({ hash: here, id })}
            tableOpen={graphTable}
            chipEl={chipEl}
            // The explorer's view switch, so it lands where switching to Icicle would.
            {...(goView ? { onOpenIcicle: () => goView('icicle') } : {})}
          />
        </Suspense>
      ) : (
        !trendFailed && (
          // The list is a full-width table: no detail panel column.
          <div
            className={
              state.view === 'list' && drawn !== null ? 'explore-body list' : 'explore-body'
            }
          >
            {drawn ?? (
              <>
                <div className="explore-canvas">{canvas}</div>
                <DetailPanel node={node} currency={currency} listHref={listHref} />
              </>
            )}
          </div>
        )
      )}
    </div>
  );
}
