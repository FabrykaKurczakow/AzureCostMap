import { VIEWS } from '@/lib/exploreHash';
import type { ExploreView } from '@/lib/exploreHash';
import type { MonthOption } from '@/lib/completeMonth';

export const VIEW_LABELS: Record<ExploreView, string> = {
  icicle: 'Icicle',
  list: 'List',
  graph: 'Graph',
};

export interface ExploreToolbarProps {
  view: ExploreView;
  months: MonthOption[];
  /** The selected month, or '' for none (unresolved or not synced). */
  month: string;
  onMonth: (month: string) => void;
  tableOpen: boolean;
  onTable: (open: boolean) => void;
  /** "HTTP <status>: …" when /api/trend failed; the toolbar shows it with Retry. */
  trendError: string | null;
  onRetry: () => void;
  /** Switches the view; absent (radios disabled) while no month is resolved. */
  onView?: (view: ExploreView) => void;
  /** Icicle compare; absent while there is no month B. */
  compare?: CompareControl;
  /** The graph's "Collapse siblings on expand" switch; absent outside the graph. */
  siblings?: { on: boolean; onChange: (on: boolean) => void };
  /** Copies the page's link (the toolbar's "Copy link" button). */
  onCopyLink: () => void;
  /** "Copied" / "Copy failed" for a moment after a copy; null shows "Copy link". */
  copyLabel?: string | null;
  /** The graph's slot for its "N / 400 nodes" chip (GraphView portals it here). */
  chipSlot?: (el: HTMLSpanElement | null) => void;
}

function TableIcon(): React.JSX.Element {
  return (
    <svg
      aria-hidden="true"
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <rect x="3" y="4" width="18" height="16" rx="1" />
      <path d="M3 10h18M3 15h18M9 4v16" />
    </svg>
  );
}

function LinkIcon(): React.JSX.Element {
  return (
    <svg
      aria-hidden="true"
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M10 14a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-1 1" />
      <path d="M14 10a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l1-1" />
    </svg>
  );
}

export interface CompareControl {
  /** Compare is on (month A is in the hash, synced, and both months have cost). */
  on: boolean;
  /** The month the select shows: the current A, else the default (previous complete month). */
  value: string;
  /** Earlier synced months, newest first, plus "<A> (later)" when A is later than B. */
  options: MonthOption[];
  /** Why the Compare checkbox is disabled; the select stays usable unless `options` is empty. */
  disabledReason: string | null;
  /** Why a compare link did not open as written ("<A> is not synced"). */
  note: string | null;
  onToggle: (on: boolean) => void;
  onPick: (month: string) => void;
  onSwap: () => void;
}

/**
 * The explorer's toolbar row under the header: view switch, month picker,
 * the view's own controls, then right-aligned the graph's switch and node chip, the Table toggle
 * (not in the list, which is a table) and Copy link.
 */
export function ExploreToolbar({
  view,
  months,
  month,
  onMonth,
  tableOpen,
  onTable,
  trendError,
  onRetry,
  onView,
  compare,
  siblings,
  onCopyLink,
  copyLabel,
  chipSlot,
}: ExploreToolbarProps): React.JSX.Element {
  const listed = months.some((m) => m.month === month);
  const reasons = [compare?.disabledReason, compare?.note].filter(Boolean).join('. ');
  return (
    <div className="controls explore-toolbar">
      <span className="tool-label" aria-hidden="true">
        View
      </span>
      <div className="seg-group" role="radiogroup" aria-label="View">
        {VIEWS.map((v) => (
          <label key={v} className="seg">
            <input
              type="radio"
              name="explore-view"
              value={v}
              checked={v === view}
              disabled={onView === undefined}
              onChange={() => onView?.(v)}
            />
            {VIEW_LABELS[v]}
          </label>
        ))}
      </div>
      <span className="tool-divider" aria-hidden="true" />
      <span className="ctl-group">
        <label htmlFor="explore-month">Month</label>{' '}
        <select
          id="explore-month"
          value={listed ? month : ''}
          onChange={(e) => onMonth(e.target.value)}
        >
          {!listed && months.length > 0 && <option value="">Select a month</option>}
          {months.map((m) => (
            <option key={m.month} value={m.month}>
              {m.label}
            </option>
          ))}
        </select>
      </span>
      {compare && view === 'icicle' && (
        <span className="ctl-group">
          <label className="chk">
            <input
              type="checkbox"
              checked={compare.on}
              disabled={compare.disabledReason !== null}
              {...(reasons !== '' ? { 'aria-describedby': 'explore-compare-reason' } : {})}
              onChange={(e) => compare.onToggle(e.target.checked)}
            />
            Compare with
          </label>{' '}
          {/* The checkbox text is the visible label; the select names what it picks. */}
          <select
            id="explore-compare"
            aria-label="Month to compare with"
            value={compare.value}
            disabled={compare.options.length === 0}
            onChange={(e) => compare.onPick(e.target.value)}
          >
            {compare.options.map((m) => (
              <option key={m.month} value={m.month}>
                {m.label}
              </option>
            ))}
          </select>{' '}
          <button type="button" disabled={!compare.on} onClick={compare.onSwap}>
            Swap months
          </button>
          {reasons !== '' && (
            <span id="explore-compare-reason" className="ctl-reason">
              {reasons}
            </span>
          )}
        </span>
      )}
      {trendError !== null && (
        <span className="ctl-group">
          <span className="status error">Failed to load: {trendError}</span>{' '}
          <button type="button" onClick={onRetry}>
            Retry
          </button>
        </span>
      )}
      <div className="tool-right">
        {siblings && (
          <label className="chk">
            <input
              type="checkbox"
              checked={siblings.on}
              onChange={(e) => siblings.onChange(e.target.checked)}
            />
            Collapse siblings on expand
          </label>
        )}
        {chipSlot && <span ref={chipSlot} />}
        {view !== 'list' && (
          <button
            type="button"
            className="tool-btn"
            aria-pressed={tableOpen}
            onClick={() => onTable(!tableOpen)}
          >
            <TableIcon /> Table
          </button>
        )}
        <button type="button" className="tool-btn" onClick={onCopyLink}>
          <LinkIcon /> {copyLabel ?? 'Copy link'}
        </button>
      </div>
    </div>
  );
}
