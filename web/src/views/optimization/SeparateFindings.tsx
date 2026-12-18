import { isZero } from '@/lib/optimization';
import { FindingsList } from '@/views/optimization/FindingsList';
import type { Recommendation } from '@/types/api';

export interface SeparateFindingsProps {
  /** The envelope's `foreign_items`: findings in another currency than the billing currency. */
  foreign: Recommendation[];
  /** The envelope's `context_items`: savings-plan context, in any currency. */
  context: Recommendation[];
  /** Show findings that save exactly 0. */
  showZero: boolean;
}

/**
 * The findings listed apart from the total, as the server bucketed them: other-currency findings
 * and savings-plan context. Never summed. Nothing for an empty list.
 */
export function SeparateFindings({
  foreign,
  context,
  showZero,
}: SeparateFindingsProps): React.JSX.Element {
  const shown = (items: Recommendation[]): Recommendation[] =>
    showZero ? items : items.filter((it) => !isZero(it));
  const otherCurrency = shown(foreign);
  const plans = shown(context);
  return (
    <div className="opt-separate">
      {otherCurrency.length > 0 && (
        <>
          <div className="opt-section-head">
            Other currencies — shown in their own currency, never summed into the total
          </div>
          <FindingsList items={otherCurrency} separate />
        </>
      )}
      {plans.length > 0 && (
        <>
          <div className="opt-section-head">
            Savings-plan commitment projections — context, never summed into the total
          </div>
          <FindingsList items={plans} separate />
        </>
      )}
    </div>
  );
}
