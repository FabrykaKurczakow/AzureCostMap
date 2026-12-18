import { AttachmentList } from '@/views/explore/AttachmentList';
import type { AttachmentRow } from '@/views/explore/AttachmentList';

export interface GraphDetailPanelProps {
  /** "tenant", "subscription", "resource group", "resource", "more", "rest". */
  kind: string;
  name: string;
  /** The formatted amount shown large. */
  amount: string;
  /** "15.4% of <parent>"; null leaves it out (the tenant). */
  share: string | null;
  fields: [string, string][];
  /** "Attached disks" (a VM) or "Attached to" (a disk), with its rows. */
  disks?: { title: string; rows: AttachmentRow[] };
  /** Further sections (cost with attachments, categories). */
  children?: React.ReactNode;
  month: string;
  listHref: string;
  /** Opens the icicle on this selection (the explorer's view switch). */
  onOpenIcicle?: () => void;
  /** Copies this node's link; absent for a more or rest item (no hash of its own). */
  onCopyLink?: () => void;
  /** "Copied" / "Copy failed" for a moment after a copy; null shows the action's name. */
  copyLabel?: string | null;
  /** The last failed copy, shown as a note. */
  copyError?: string | null;
}

function Arrow(): React.JSX.Element {
  return (
    <svg
      aria-hidden="true"
      width="13"
      height="13"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M5 12h14" />
      <path d="M13 6l6 6-6 6" />
    </svg>
  );
}

/**
 * The graph's 300 px details card: kind, name, amount and share of parent, the
 * served facts, attached disks, further sections and the "Go to" actions. Names are untrusted:
 * React text inside `<bdi>`.
 */
export function GraphDetailPanel({
  kind,
  name,
  amount,
  share,
  fields,
  disks,
  children,
  month,
  listHref,
  onOpenIcicle,
  onCopyLink,
  copyLabel,
  copyError,
}: GraphDetailPanelProps): React.JSX.Element {
  return (
    <aside className="explore-panel graph-panel" aria-label="Details">
      <div className="panel-kicker">Selected · {kind}</div>
      <h2>
        <bdi>{name}</bdi>
      </h2>
      <div className="panel-figure">
        <span className="panel-amount">{amount}</span>
        {share !== null && (
          <span className="panel-share">
            <bdi>{share}</bdi>
          </span>
        )}
      </div>
      {fields.length > 0 && (
        <dl>
          {fields.map(([term, value]) => (
            <div key={term}>
              <dt>{term}</dt>
              <dd>
                <bdi>{value}</bdi>
              </dd>
            </div>
          ))}
        </dl>
      )}
      {disks && <AttachmentList title={disks.title} rows={disks.rows} />}
      {children}
      <h3>Go to</h3>
      <div className="panel-goto">
        {onOpenIcicle && (
          <button type="button" onClick={onOpenIcicle}>
            <Arrow />
            Open in icicle (cost path)
          </button>
        )}
        <a href={listHref}>
          <Arrow />
          Open {month} in List
        </a>
        {onCopyLink && (
          <button type="button" onClick={onCopyLink}>
            <Arrow />
            {copyLabel ?? 'Copy link to this node'}
          </button>
        )}
      </div>
      {onCopyLink && copyError && <p className="note">{copyError}</p>}
    </aside>
  );
}
