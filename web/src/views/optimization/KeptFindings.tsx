import { isZero, keptSummary } from '@/lib/optimization';
import { FindingsList } from '@/views/optimization/FindingsList';
import type { Recommendation } from '@/types/api';

export interface KeptFindingsProps {
  /** The envelope's `kept_items` (per-kind or unified envelope). */
  items: Recommendation[];
  /** Show findings that save exactly 0, as for counted findings. */
  showZero: boolean;
}

/**
 * Findings set aside by the `azurecostmap=keep` tag: collapsed, listed like
 * counted findings, never in any total. Nothing when none are left to list.
 */
export function KeptFindings({ items, showZero }: KeptFindingsProps): React.JSX.Element | null {
  const shown = showZero ? items : items.filter((it) => !isZero(it));
  if (shown.length === 0) return null;
  return (
    <details className="kept-findings">
      <summary>{keptSummary(shown)}</summary>
      <FindingsList items={shown} />
    </details>
  );
}
