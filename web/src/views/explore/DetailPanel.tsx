import { fmtMoney, fmtPct } from '@/lib/format';
import type { GenericNode } from '@/lib/treeAdapter';
import { untrackedLabel } from '@/lib/untracked';
import { CategoryList } from '@/views/explore/CategoryList';

/** A meter node's `kind` in words. */
const KIND_TEXT: Partial<Record<string, string>> = {
  meter: 'Azure meter',
  no_meter: 'Azure meter, no name reported',
  reservation: 'Amortized reservation, not a meter',
};

export interface DetailPanelProps {
  /** The selected node (the focus when nothing is selected); null while nothing is loaded. */
  node: GenericNode | null;
  /** The billing currency of the response the node came from (ISO code). */
  currency: string;
  /** % of parent, computed from `data.amount`; absent or null shows no row. */
  pct?: number | null;
  /** Members of a selected "N smaller" block. */
  members?: GenericNode[];
  /** Appended after the fields (compare mode: "what moved"). */
  children?: React.ReactNode;
  /** `#/explore/list/<month>` for the shown month (B in compare mode). */
  listHref?: string | undefined;
  /** Replaces the cost-tree rows (the graph's served fields). */
  fields?: [string, string][];
}

/** The 340 px detail panel: served fields only. */
export function DetailPanel({
  node,
  currency,
  pct,
  members = [],
  children,
  listHref,
  fields,
}: DetailPanelProps): React.JSX.Element {
  if (!node) {
    return <aside className="explore-panel" aria-label="Details" />;
  }
  const { level, type, resourceGroup, sku, kind, subCategory, untracked } = node.meta;
  const rows: [string, string][] = fields ?? [];
  if (!fields) {
    if (level !== undefined) rows.push(['Level', level]);
    const notCurrent = untrackedLabel(untracked);
    if (notCurrent !== undefined) rows.push(['Inventory', notCurrent]);
    if (kind !== undefined) rows.push(['Kind', KIND_TEXT[kind] ?? kind]);
    if (subCategory !== undefined) rows.push(['Sub-category', subCategory]);
    if (type !== undefined) rows.push(['Type', type]);
    if (resourceGroup !== undefined) rows.push(['Resource group', resourceGroup]);
    rows.push(['Amount', fmtMoney(node.amount, currency)]);
    if (pct !== undefined && pct !== null) rows.push(['% of parent', fmtPct(pct)]);
    if (sku !== undefined) rows.push(['SKU', sku]);
  }
  const categories = level === 'resource' ? node.children : [];

  return (
    <aside className="explore-panel" aria-label="Details">
      <h2>
        <bdi>{node.name}</bdi>
      </h2>
      <dl>
        {rows.map(([term, value]) => (
          <div key={term}>
            <dt>{term}</dt>
            <dd>
              <bdi>{value}</bdi>
            </dd>
          </div>
        ))}
      </dl>
      {listHref !== undefined && (
        <p>
          <a href={listHref}>Open in List</a>
        </p>
      )}
      {categories.length > 0 && <CategoryList categories={categories} currency={currency} />}
      {members.length > 0 && (
        <>
          <h3>Members</h3>
          <ul>
            {members.map((m) => (
              <li key={m.key}>
                <bdi>{m.name}</bdi> <span className="amount">{fmtMoney(m.amount, currency)}</span>
              </li>
            ))}
          </ul>
        </>
      )}
      {children}
    </aside>
  );
}
