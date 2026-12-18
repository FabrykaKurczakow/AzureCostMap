import { fmtMoney } from '@/lib/format';
import { findingKey, isLowUse, kindLabel } from '@/lib/optimization';
import { FindingDetail } from '@/views/optimization/FindingDetail';
import type { Recommendation } from '@/types/api';

export interface FindingsListProps {
  items: Recommendation[];
  /** A link for a target, or null for none; absent = targets are plain text. */
  targetHref?: (target: string) => string | null;
  /** The rows are listed apart from the total (other currency, context): amounts are toned. */
  separate?: boolean;
}

/**
 * Flat finding rows; money in each row's own currency, never converted.
 * Targets are untrusted text. A full-width line under each row
 * carries the action and evidence (`FindingDetail`).
 */
export function FindingsList({
  items,
  targetHref,
  separate = false,
}: FindingsListProps): React.JSX.Element {
  return (
    <div className="findings">
      {items.map((it) => {
        const target = it.target_resource_id || '(no target)';
        const href = targetHref?.(it.target_resource_id) ?? null;
        return (
          <div key={findingKey(it)} className={it.stale ? 'finding stale' : 'finding'}>
            <div className="f-name" title={it.target_resource_id}>
              {href ? <a href={href}>{target}</a> : target}
            </div>
            <div className="f-meta">
              {it.kind && <span className="chip f-kind">{kindLabel(it.kind)}</span>}
              {isLowUse(it) && <span className="chip f-low-use">Low use</span>}
              {it.source && <span className="chip f-src">{it.source}</span>}
              {it.lookback && <span className="chip f-look">{it.lookback}</span>}
              {it.stale && <span className="chip f-stale">stale</span>}
            </div>
            <div className={separate ? 'f-amount separate' : 'f-amount'}>
              {fmtMoney(it.savings_amount, it.currency)}
            </div>
            <FindingDetail finding={it} />
          </div>
        );
      })}
    </div>
  );
}
