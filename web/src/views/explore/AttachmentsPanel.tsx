import { exploreHash } from '@/lib/exploreHash';
import { fmtCount, fmtMoney } from '@/lib/format';
import {
  ATTACHES_DISK,
  EXCLUDED,
  RELATION_LABEL,
  asOfText,
  cachingText,
  idLabel,
  isShared,
  relationOf,
  whereText,
} from '@/lib/graph';
import type { GraphResponse } from '@/types/api';
import { AttachmentList } from '@/views/explore/AttachmentList';
import type { AttachmentRow } from '@/views/explore/AttachmentList';

export interface AttachmentsPanelProps {
  /** The viewed month. */
  month: string;
  /** The root's own `/api/graph` response; undefined while it loads. */
  hood: GraphResponse | undefined;
  error: Error | null;
}

/**
 * A selected root's cost with attachments, read
 * from its own response: every figure comes from the wire; nothing here is summed into any total.
 * Its reach is listed as "Attached disks" and "Other attachments", in the panel's list style.
 */
export function AttachmentsPanel({ month, hood, error }: AttachmentsPanelProps): React.JSX.Element {
  if (error) return <p className="status error">Attachments failed to load: {error.message}</p>;
  if (!hood) return <p className="status">Loading attachments…</p>;
  const att = hood.focus.attachments;
  if (!att) return <p className="status">No attachment figures served for this resource.</p>;
  const money = (v: number): string => fmtMoney(v, hood.billing_currency);

  // The middle term is Σ by_type (= with − own, K1); own and total are the wire fields.
  const attachments = Object.values(att.by_type).reduce((s, v) => s + v, 0);
  const home = hood.focus.parent_id;
  const href = (id: string): string => exploreHash({ view: 'graph', month, path: [id] });
  const disks: AttachmentRow[] = [];
  const others: AttachmentRow[] = [];
  const reach = hood.nodes.filter((n) => n.kind === 'resource');
  for (const n of reach) {
    const r = relationOf(hood.edges, n.id);
    // A root's exclusive reach is in its figure; a shared node is in none (whereText says so).
    const where = whereText(n, home, n.stub, !isShared(n));
    const row = { id: n.id, name: n.name, amount: money(n.amount), href: href(n.id) };
    if (r.edge?.type === ATTACHES_DISK)
      disks.push({ ...row, note: `${cachingText(r.edge)} · ${where}` });
    else
      others.push({
        ...row,
        note: `${RELATION_LABEL[r.type] ?? 'related'}${r.edge?.props.pool ? `, ${r.edge.props.pool}` : ''} · ${where}`,
      });
  }
  // A shared node the response does not list still has its line (no record to open).
  const listed = new Set(reach.map((n) => n.id));
  for (const s of att.shared.filter((x) => !listed.has(x.id))) {
    others.push({
      id: s.id,
      name: idLabel(s.id),
      amount: money(s.amount),
      href: null,
      note: `shared by ${fmtCount(s.shared_by)}, ${EXCLUDED}`,
    });
  }
  const asOf =
    att.as_of === null
      ? ['No attachments recorded at last sync']
      : [
          `attachments as of ${asOfText(att.as_of)}`,
          ...(att.as_of.slice(0, 7) !== month
            ? [`relations reflect the estate at last sync, not in ${month}`]
            : []),
        ];

  return (
    <section className="attachments" aria-label="Cost with attachments">
      <dl>
        <div>
          <dt>With attachments</dt>
          <dd>
            {money(att.with_attachments_amount)} = {money(att.own_amount)} own +{' '}
            {money(attachments)}
          </dd>
        </div>
      </dl>
      <p className="panel-note">{asOf.join(' · ')}</p>
      <AttachmentList title="Attached disks" rows={disks} />
      <AttachmentList title="Other attachments" rows={others} />
      {att.rest && (
        <p className="panel-note">
          +{fmtCount(att.rest.count)} more · {money(att.rest.amount)} (in the figure, not listed)
        </p>
      )}
    </section>
  );
}
