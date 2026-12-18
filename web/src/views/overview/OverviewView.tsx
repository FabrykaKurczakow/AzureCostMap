import { NoCostData } from '@/components/NoCostData';
import { useDocumentTitle } from '@/hooks/useDocumentTitle';
import { useTrend } from '@/hooks/useTrend';
import { completeMonths } from '@/lib/completeMonth';
import { exploreHash } from '@/lib/exploreHash';
import { chartModel, tableModel, trendStatus, untrackedNote } from '@/lib/trend';
import { isNoCostData } from '@/services/apiClient';
import { BudgetTable } from '@/views/overview/BudgetTable';
import { TrendChart } from '@/views/overview/TrendChart';
import { TrendTable } from '@/views/overview/TrendTable';

export interface OverviewViewProps {
  /** The tab is shown: it owns `document.title`. */
  active: boolean;
}

/**
 * The Overview tab, the main page: the monthly trend of every synced month, no controls.
 */
export function OverviewView({ active }: OverviewViewProps): React.JSX.Element {
  const { data, error, isFetching, dataUpdatedAt } = useTrend();
  useDocumentTitle('Overview · AzureCostMap', active);
  const shown = isFetching || error ? undefined : data;
  // "MTD, partial" compares with the calendar month (UTC) at load time.
  const nowMonth = new Date(dataUpdatedAt).toISOString().slice(0, 7);

  // An environment opens the diff of the last two complete months, month
  // mode with one complete month, and no link with none. Never an estimate month.
  const [last, previous] = shown ? completeMonths(shown.series) : [];
  const exploreHref =
    last === undefined
      ? undefined
      : (env: string): string =>
          exploreHash({
            view: 'icicle',
            month: last,
            ...(previous === undefined ? {} : { compare: previous }),
            path: [env],
          });

  const untrackedLine = shown ? untrackedNote(shown, last) : '';

  // Before the first cost sync every money route 404s: an empty state, not an error.
  const noData = isNoCostData(error);
  let status: React.ReactNode = '';
  if (isFetching) status = 'Loading…';
  else if (noData) status = <NoCostData />;
  else if (error) status = `Failed to load: ${error.message}`;
  else if (data) status = trendStatus(data);

  return (
    <>
      <p className="note">
        Amortized cost per environment for every synced month — each month&apos;s total equals that
        month&apos;s cost tree root (Explore · List). The hatched part (and &quot;of which
        reservation&quot; rows) is amortized reservation cost: reservation spend spread over the
        resources it covered, plus unused reservation (waste), which has no covered resource and
        shows under &quot;unknown&quot;.
      </p>
      <div
        className={error && !noData && !isFetching ? 'status error' : 'status'}
        role="status"
        aria-live="polite"
      >
        {status}
      </div>
      {shown && shown.series.length > 0 && (
        <>
          <TrendChart model={chartModel(shown, nowMonth)} />
          <TrendTable model={tableModel(shown, nowMonth)} exploreHref={exploreHref} />
          {untrackedLine !== '' && <p className="note">{untrackedLine}</p>}
        </>
      )}
      {/* /api/budget answers the same 404; the status line already says why. */}
      {!noData && <BudgetTable />}
    </>
  );
}
