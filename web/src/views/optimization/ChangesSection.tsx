import { useChanges } from '@/hooks/useChanges';
import { useTrend } from '@/hooks/useTrend';
import { FIRST_RUN_LINE, changeTargetHref, changesLine } from '@/lib/changes';
import { newestCompleteMonth } from '@/lib/completeMonth';
import { FindingsList } from '@/views/optimization/FindingsList';
import type { Recommendation } from '@/types/api';

/**
 * "Since last sync" at the top of the unified view, from GET /api/changes: a
 * collapsed disclosure whose summary is the CLI line, listing new, reopened and resolved findings.
 * Own query; loading and error are plain paragraphs outside the tab's one live region. New and
 * reopened resource targets open the Explore graph on the newest complete month; resolved targets
 * (often gone from that month's graph) and synthetic targets are plain text.
 */
export function ChangesSection(): React.JSX.Element {
  const { data, error, isPending } = useChanges();
  const trend = useTrend();
  const month = trend.data ? newestCompleteMonth(trend.data.series) : null;
  if (isPending) return <p className="note">Since last sync: Loading…</p>;
  // A failed background refetch keeps the data already shown.
  if (error && !data)
    return <p className="note">Since last sync: Failed to load: {error.message}</p>;
  if (!data) return <></>;
  const line = changesLine(data);
  if (line === FIRST_RUN_LINE) return <p className="note">{line}</p>;

  const href = (target: string): string | null => changeTargetHref(target, month);
  const list = (title: string, items: Recommendation[], linked: boolean): React.JSX.Element => (
    <>
      <div className="opt-section-head">
        {title} ({items.length})
      </div>
      {items.length === 0 ? (
        <p className="note">None.</p>
      ) : (
        <FindingsList items={items} targetHref={linked ? href : undefined} />
      )}
    </>
  );

  return (
    <details className="changes">
      <summary>{line}</summary>
      {list('New', data.new, true)}
      {list('Reopened', data.reopened, true)}
      {list('Resolved', data.resolved, false)}
    </details>
  );
}
