import { useState } from 'react';
import { TreeRow } from '@/components/TreeRow';
import { exploreHash } from '@/lib/exploreHash';
import { fmtMoney } from '@/lib/format';
import { expandableKeys, pathRowKeys, rowKey } from '@/lib/treeKeys';
import type { TreeRoot } from '@/types/api';

export interface CostListProps {
  /** The month's cost tree (`/api/tree`). */
  data: TreeRoot;
  month: string;
  /** Focus keys below the root (`nodeKey`s, resolved): expanded by default. */
  path: string[];
}

/**
 * The explorer's List view: the expandable cost table (formerly the Cost tab).
 * Mount with `key={month + path}`: the expansion starts from the
 * root and the focus path.
 */
export function CostList({ data, month, path }: CostListProps): React.JSX.Element {
  // null = the default: the root and the focus path open.
  const [keys, setKeys] = useState<ReadonlySet<string> | null>(null);
  const rootKey = rowKey(data);
  const expanded = keys ?? new Set([rootKey, ...pathRowKeys(data, path)]);
  const currency = data.billing_currency;

  const onToggle = (key: string): void => {
    const next = new Set(expanded);
    if (!next.delete(key)) next.add(key);
    setKeys(next);
  };
  // Collapse all never folds the root's own children.
  const collapseAll = (): void => setKeys(new Set(expanded.has(rootKey) ? [rootKey] : []));

  return (
    <div>
      <p className="note">
        Amortized view — reservation cost is spread onto its consumers; each resource expands into
        its cost categories (compute / storage / network / other / reservation), and each category
        into its meters.
      </p>
      <p>
        Root total {fmtMoney(data.amount, currency)} — {month}{' '}
        <button type="button" onClick={() => setKeys(expandableKeys(data))}>
          Expand all
        </button>{' '}
        <button type="button" onClick={collapseAll}>
          Collapse all
        </button>
      </p>
      <div className="tree-head">
        <span className="th-name">Node</span>
        <span className="th-type">Type</span>
        <span className="th-rg">Resource group</span>
        <span className="th-amount">{currency}</span>
        <span className="th-pct">% of parent</span>
      </div>
      <div className="tree">
        <TreeRow
          node={data}
          currency={currency}
          depth={0}
          expanded={expanded}
          onToggle={onToggle}
          exploreHref={(p) => exploreHash({ view: 'icicle', month, path: p })}
        />
      </div>
    </div>
  );
}
