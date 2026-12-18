import { fmtMoney, fmtPct } from '@/lib/format';
import { deltaText } from '@/lib/icicleDiff';
import type { DiffInfo } from '@/lib/icicleDiff';

export interface HoverCardProps {
  name: string;
  amount: number;
  /** The tree's billing currency (ISO code). */
  currency: string;
  /** % of parent from `data.amount`; null when the parent amount is ≤ 0. */
  pct: number | null;
  /** Compare mode: A, B and the signed change replace the amount and % of parent. */
  diff?: DiffInfo | null;
  /** A resource not in current inventory: its `untrackedLabel`. */
  note?: string | undefined;
  /** Position inside the canvas wrapper, in % of its width and height. */
  left: number;
  top: number;
  /** Shown for keyboard focus: carries the app-wide focus outline. */
  keyboard: boolean;
}

/**
 * The shared hover card: name, amount, % of parent; in compare mode A → B and the
 * change. The block's `aria-label` already says the same, so the card is hidden from assistive
 * tech.
 */
export function HoverCard({
  name,
  amount,
  currency,
  pct,
  diff,
  note,
  left,
  top,
  keyboard,
}: HoverCardProps): React.JSX.Element {
  return (
    <div
      className={keyboard ? 'hover-card kbd' : 'hover-card'}
      style={{ left: `${left}%`, top: `${top}%` }}
      aria-hidden="true"
    >
      <bdi className="hc-name">{name}</bdi>
      {note !== undefined && <span>{note}</span>}
      {diff ? (
        <>
          <span className="hc-amount">
            {fmtMoney(diff.a, currency)} → {fmtMoney(diff.b, currency)}
          </span>
          <span className="hc-amount">
            {deltaText(diff, currency)}
            {diff.tag === null ? '' : ` · ${diff.tag}`}
          </span>
        </>
      ) : (
        <>
          <span className="hc-amount">{fmtMoney(amount, currency)}</span>
          {pct !== null && <span className="hc-pct">{fmtPct(pct)} of parent</span>}
        </>
      )}
    </div>
  );
}
