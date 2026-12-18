import { fmtMoney } from '@/lib/format';
import type { GenericNode } from '@/lib/treeAdapter';

export interface CategoryListProps {
  /** A resource's category nodes; each lists its meters when it has any. */
  categories: GenericNode[];
  /** The tree's billing currency (ISO code). */
  currency: string;
}

/**
 * A resource's cost categories, each with its meters nested below it. Names are Azure data:
 * text only, bidi-isolated. Amortized reservation cost is not a meter and says so in text.
 */
export function CategoryList({ categories, currency }: CategoryListProps): React.JSX.Element {
  return (
    <>
      <h3>Categories</h3>
      {/* The panel's list style: name left, amount right in mono; meters indented. */}
      <ul className="categories">
        {categories.map((c) => (
          <li key={c.key}>
            <div className="cat-row">
              <bdi>{c.name}</bdi> <span className="amount">{fmtMoney(c.amount, currency)}</span>
            </div>
            {c.children.length > 0 && (
              <ul aria-label={`Meters of ${c.name}`}>
                {c.children.map((m) => (
                  <li key={m.key} className="cat-row">
                    <span>
                      <bdi>{m.name}</bdi>
                      {m.meta.kind === 'reservation' && (
                        <span className="meter-kind"> (amortized reservation, not a meter)</span>
                      )}
                    </span>{' '}
                    <span className="amount">{fmtMoney(m.amount, currency)}</span>
                  </li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}
