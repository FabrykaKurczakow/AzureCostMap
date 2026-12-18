import { fmtMoney } from '@/lib/format';
import { KIND_LABELS, isZero, itemsSubtotal, listedItems } from '@/lib/optimization';
import type { Kind } from '@/lib/optimization';
import { FindingsList } from '@/views/optimization/FindingsList';
import { SeparateFindings } from '@/views/optimization/SeparateFindings';
import type { RecommendationsEnvelope } from '@/types/api';

export interface KindResultProps {
  kind: Exclude<Kind, 'all'>;
  body: RecommendationsEnvelope;
  /** Show findings that save exactly 0. */
  showZero: boolean;
}

/**
 * One kind's flat list: the counted findings under their subtotal (`items` only), then the ones
 * listed apart (other currency, savings-plan context). Unevaluated or empty returns early with no
 * headline and no note (the status line says which).
 */
export function KindResult({ kind, body, showZero }: KindResultProps): React.JSX.Element | null {
  const items = showZero ? body.items : body.items.filter((it) => !isZero(it));
  // All findings zero and hidden: nothing to list; the hidden-count line explains why.
  const anyShown = listedItems(body).some((it) => showZero || !isZero(it));
  if (body.unevaluated || !anyShown) return null;
  return (
    <>
      <div className="opt-summary">
        <div className="headline">
          <span className="headline-val">
            {fmtMoney(itemsSubtotal(body.items), body.billing_currency)}
          </span>
          <span className="headline-lbl">{KIND_LABELS[kind]} — savings / mo</span>
        </div>
      </div>
      <div className="tree">
        <FindingsList items={items} />
      </div>
      <SeparateFindings
        foreign={body.foreign_items}
        context={body.context_items}
        showZero={showZero}
      />
    </>
  );
}
