import { Suspense, lazy, useState } from 'react';
import { ErrorBoundary } from '@/components/ErrorBoundary';
import { navigate, useHashState } from '@/hooks/useHashState';
import { TABS, formatHash, parseHash } from '@/lib/hash';
import type { Tab } from '@/lib/hash';
import { OptimizationView } from '@/views/optimization/OptimizationView';
import { OverviewView } from '@/views/overview/OverviewView';

// The explorer is its own chunk; nothing else imports views/explore.
const ExploreView = lazy(() =>
  import('@/views/explore/ExploreView').then((m) => ({ default: m.ExploreView })),
);

const LABELS: Record<Tab, string> = {
  overview: 'Overview',
  optimization: 'Optimization',
  explore: 'Explore',
};

/**
 * App shell: header, WAI-ARIA tabs and one panel per tab.
 * A panel mounts on its first visit and then stays mounted, hidden.
 */
export function App(): React.JSX.Element {
  const [route] = useHashState();
  const current = formatHash(route);

  // Last hash seen per tab; a tab is "visited" once it has one. Clicking a tab returns to
  // its last hash, so a deep-linked explorer state survives a tab round-trip.
  const [lastHash, setLastHash] = useState<Partial<Record<Tab, string>>>({ [route.tab]: current });
  if (lastHash[route.tab] !== current) {
    setLastHash({ ...lastHash, [route.tab]: current });
  }

  const [controlsEl, setControlsEl] = useState<HTMLDivElement | null>(null);

  // The error boundary keeps every panel mounted across tab switches; only a tab change after a
  // caught error remounts it (new key), so switching tab clears the fallback. The remount mounts
  // only the new tab: a panel that crashes on its data would otherwise crash again while hidden
  // and take the new tab down with it. Other tabs mount again when visited.
  // `crashedAt` is the hash the crash happened under: any other hash (a tab, or Back inside the
  // same tab) resets the boundary.
  const [boundary, setBoundary] = useState<{ key: number; crashedAt: string | null }>({
    key: 0,
    crashedAt: null,
  });
  if (boundary.crashedAt !== null && boundary.crashedAt !== current) {
    setBoundary({ key: boundary.key + 1, crashedAt: null });
    setLastHash({ [route.tab]: current });
  }

  const select = (tab: Tab): void => navigate(parseHash(lastHash[tab] ?? `#/${tab}`));

  // Arrow keys move between tabs and wrap at the ends.
  const onTabKey = (e: React.KeyboardEvent, tab: Tab): void => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
    e.preventDefault();
    const i = TABS.indexOf(tab);
    const next = TABS[(i + (e.key === 'ArrowRight' ? 1 : TABS.length - 1)) % TABS.length] ?? tab;
    select(next);
    document.getElementById(`tab-${next}`)?.focus();
  };

  return (
    <>
      <header className="bar">
        <h1>AzureCostMap</h1>
        <div className="tabs" role="tablist" aria-label="Views">
          {TABS.map((tab) => {
            const on = tab === route.tab;
            return (
              <button
                key={tab}
                className="tab"
                role="tab"
                id={`tab-${tab}`}
                aria-controls={`panel-${tab}`}
                aria-selected={on}
                tabIndex={on ? 0 : -1}
                onClick={() => select(tab)}
                onKeyDown={(e) => onTabKey(e, tab)}
              >
                {LABELS[tab]}
              </button>
            );
          })}
        </div>
        <div className="controls" ref={setControlsEl} />
      </header>
      <main>
        <ErrorBoundary
          key={boundary.key}
          onError={() => setBoundary((b) => ({ ...b, crashedAt: current }))}
        >
          <section
            id="panel-overview"
            role="tabpanel"
            aria-labelledby="tab-overview"
            tabIndex={0}
            hidden={route.tab !== 'overview'}
          >
            {lastHash.overview && <OverviewView active={route.tab === 'overview'} />}
          </section>
          <section
            id="panel-optimization"
            role="tabpanel"
            aria-labelledby="tab-optimization"
            tabIndex={0}
            hidden={route.tab !== 'optimization'}
          >
            {lastHash.optimization && (
              <OptimizationView
                segments={parseHash(lastHash.optimization).segments}
                active={route.tab === 'optimization'}
                controlsEl={controlsEl}
              />
            )}
          </section>
          <section
            id="panel-explore"
            role="tabpanel"
            aria-labelledby="tab-explore"
            tabIndex={0}
            hidden={route.tab !== 'explore'}
          >
            {lastHash.explore && (
              <Suspense fallback={<p className="status">Loading explorer…</p>}>
                <ExploreView
                  segments={parseHash(lastHash.explore).segments}
                  active={route.tab === 'explore'}
                />
              </Suspense>
            )}
          </section>
        </ErrorBoundary>
      </main>
    </>
  );
}
