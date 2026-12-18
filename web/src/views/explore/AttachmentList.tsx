export interface AttachmentRow {
  id: string;
  name: string;
  amount: string;
  /** The node's graph hash (codec-built); null when the node has no record to open. */
  href: string | null;
  /** "LUN 0 · caching ReadOnly · in this RG". */
  note: string;
}

export interface AttachmentListProps {
  /** "Attached disks", "Attached to", "Other attachments": the count is appended. */
  title: string;
  rows: AttachmentRow[];
}

/**
 * The details card's attachment list: an h3 with the count, then per item the
 * name as a link, its amount right-aligned in mono and a muted sub-line. Names are untrusted: React
 * text inside `<bdi>`.
 */
export function AttachmentList({ title, rows }: AttachmentListProps): React.JSX.Element | null {
  if (rows.length === 0) return null;
  return (
    <>
      <h3>
        {title} ({rows.length})
      </h3>
      <ul className="panel-disks">
        {rows.map((d) => (
          <li key={d.id}>
            <div className="panel-disk">
              {d.href === null ? (
                <bdi>{d.name}</bdi>
              ) : (
                <a href={d.href}>
                  <bdi>{d.name}</bdi>
                </a>
              )}
              <span className="amount">{d.amount}</span>
            </div>
            <div className="panel-disk-note">
              <bdi>{d.note}</bdi>
            </div>
          </li>
        ))}
      </ul>
    </>
  );
}
