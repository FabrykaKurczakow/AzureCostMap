import { useRef } from 'react';
import { createPortal } from 'react-dom';
import { NoCostData } from '@/components/NoCostData';
import { useDocumentTitle } from '@/hooks/useDocumentTitle';
import { navigate } from '@/hooks/useHashState';
import { useRecommendations } from '@/hooks/useRecommendations';
import { coverageOf } from '@/lib/coverage';
import { fmtMoney } from '@/lib/format';
import {
  KINDS,
  KIND_LABELS,
  exportHref,
  isKind,
  keptItems,
  optSegments,
  parseOptSegments,
  resultAge,
  resultStatus,
  zeroCount,
} from '@/lib/optimization';
import type { OptView } from '@/lib/optimization';
import { isNoCostData } from '@/services/apiClient';
import { ChangesSection } from '@/views/optimization/ChangesSection';
import { CoverageSection } from '@/views/optimization/CoverageSection';
import { KeptFindings } from '@/views/optimization/KeptFindings';
import { KindResult } from '@/views/optimization/KindResult';
import { ReservationSummary } from '@/views/optimization/ReservationSummary';
import { UnifiedResult } from '@/views/optimization/UnifiedResult';
import { UtilisationTable } from '@/views/optimization/UtilisationTable';

export interface OptimizationViewProps {
  /** Segments of the tab's hash (`#/optimization/<kind>/<current|stale>/<nonzero|all>`). */
  segments: string[];
  active: boolean;
  /** Header slot the tab's controls render into while the tab is active. */
  controlsEl: HTMLElement | null;
}

/** The Optimization tab. */
export function OptimizationView({
  segments,
  active,
  controlsEl,
}: OptimizationViewProps): React.JSX.Element {
  const route = parseOptSegments(segments);
  const { data, error, isFetching } = useRecommendations(route);
  useDocumentTitle('Optimization · AzureCostMap', active);
  const go = (next: OptView): void =>
    navigate({ tab: 'optimization', segments: optSegments(next) });
  const zeroBox = useRef<HTMLInputElement>(null);

  // Every section and the age chip clear while loading.
  const shown = isFetching || error ? undefined : data;
  // Before the first cost sync every money route 404s: an empty state, not an error.
  const noData = isNoCostData(error);
  let status: React.ReactNode = '';
  if (isFetching) status = 'Loading…';
  else if (noData) status = <NoCostData />;
  else if (error) status = `Failed to load: ${error.message}`;
  else if (data) status = resultStatus(data, route.showZero);
  // The status line keeps counting every finding; this line says how many the toggle hides.
  const hidden = shown && !route.showZero ? zeroCount(shown) : 0;

  return (
    <>
      {active &&
        controlsEl &&
        createPortal(
          <span className="ctl-group">
            <label htmlFor="kind">Kind</label>{' '}
            <select
              id="kind"
              value={route.kind}
              onChange={(e) => {
                if (isKind(e.target.value)) go({ ...route, kind: e.target.value });
              }}
            >
              {KINDS.map((k) => (
                <option key={k} value={k}>
                  {KIND_LABELS[k]}
                </option>
              ))}
            </select>{' '}
            <label className="chk">
              <input
                type="checkbox"
                checked={route.stale}
                onChange={(e) => go({ ...route, stale: e.target.checked })}
              />{' '}
              include stale
            </label>{' '}
            <label className="chk">
              <input
                ref={zeroBox}
                type="checkbox"
                checked={route.showZero}
                onChange={(e) => go({ ...route, showZero: e.target.checked })}
              />{' '}
              show zero-saving findings
            </label>{' '}
            {/* export.csv answers the same 404 before a cost sync: no link to an error body. */}
            {!noData && (
              <>
                <a className="download" href={exportHref(route.stale)} download>
                  Download CSV
                </a>{' '}
              </>
            )}
            <span className="age">{shown ? resultAge(shown) : ''}</span>
          </span>,
          controlsEl,
        )}
      <p className="note">
        Optimization — recommendation findings from the latest sync run (current-state, not
        month-scoped). Findings in another currency and savings-plan projections are shown
        separately and never summed into the total (no FX).
      </p>
      <div
        className={error && !noData && !isFetching ? 'status error' : 'status'}
        role="status"
        aria-live="polite"
      >
        {status}
      </div>
      {/* The sections with their own query answer the same 404 before a cost sync: hidden then,
          as the status line already says why. */}
      {/* Own query: shown while the findings load or fail. */}
      {route.kind === 'all' && !noData && <ChangesSection />}
      {/* Own query (shared with the table below): not filtered by the stale or zero toggles. */}
      {route.kind === 'reservation-waste' && !noData && <ReservationSummary />}
      {shown?.kind === 'all' && <UnifiedResult body={shown.body} showZero={route.showZero} />}
      {shown && shown.kind !== 'all' && (
        <KindResult kind={shown.kind} body={shown.body} showZero={route.showZero} />
      )}
      {/* Own query and lifecycle: shown even when the findings are empty or reloading. */}
      {route.kind === 'reservation-waste' && !noData && <UtilisationTable />}
      {shown && !shown.body.unevaluated && (
        <KeptFindings items={keptItems(shown.body)} showZero={route.showZero} />
      )}
      {/* Also when unevaluated: then every expected check reads "not evaluated this run". */}
      {shown && <CoverageSection kind={shown.kind} coverage={coverageOf(shown.body)} />}
      {hidden > 0 && (
        <p className="note zero-hidden">
          {hidden} {hidden === 1 ? 'finding' : 'findings'} at{' '}
          {fmtMoney(0, shown?.body.billing_currency ?? '')} hidden:{' '}
          <button
            type="button"
            onClick={() => {
              go({ ...route, showZero: true });
              // This button unmounts; hand focus to the toggle it flipped.
              zeroBox.current?.focus();
            }}
          >
            show
          </button>
        </p>
      )}
    </>
  );
}
