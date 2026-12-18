import { useState } from 'react';
import { TreeRow } from '@/components/TreeRow';
import { fmtMoney } from '@/lib/format';
import {
  findingKey,
  findingsByTarget,
  hideZeroRollup,
  isLowUse,
  isZero,
  kindLabel,
  rollupToNode,
} from '@/lib/optimization';
import { rowKey } from '@/lib/treeKeys';
import { FindingDetail } from '@/views/optimization/FindingDetail';
import { SeparateFindings } from '@/views/optimization/SeparateFindings';
import type { TreeNode, UnifiedEnvelope } from '@/types/api';

export interface UnifiedResultProps {
  body: UnifiedEnvelope;
  /** Show findings that save exactly 0, in the tree and the separate lists. */
  showZero: boolean;
}

/**
 * The unified view: the headline (`total_amount`, billing currency), one rollup tree per
 * subscription, the findings listed apart (other currency, savings-plan context; never summed)
 * and the degraded-coverage line. Mounted once per load, so
 * expansion resets on every load and survives a tab switch.
 */
export function UnifiedResult({ body, showZero }: UnifiedResultProps): React.JSX.Element {
  const currency = body.billing_currency;
  // Rollup leaves carry only {resource_id, amount}; Go builds them and `items` from the same
  // counted survivors keyed by target (service/recommendation.go buildRollup), so join on the id.
  const byTarget = findingsByTarget(body.items);
  const subs = (showZero ? body.rollup : hideZeroRollup(body.rollup, byTarget)).map(rollupToNode);
  const leafDetail = (node: TreeNode): React.ReactNode =>
    (byTarget.get(node.id ?? '') ?? [])
      .filter((it) => showZero || !isZero(it))
      .map((it) => (
        <div key={findingKey(it)} className="leaf-finding">
          <span className="chip f-kind">{kindLabel(it.kind)}</span>
          {isLowUse(it) && <span className="chip f-low-use">Low use</span>}
          <FindingDetail finding={it} />
        </div>
      ));
  // Each subscription is its own depth-0 tree, rendered expanded.
  // Seeded from the full rollup, so a subscription revealed by "show zero" opens expanded too.
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(
    () => new Set(body.rollup.map((s) => rowKey(rollupToNode(s)))),
  );
  const onToggle = (key: string): void =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      return next;
    });

  return (
    <>
      <div className="opt-summary">
        <div className="headline">
          <span className="headline-val">{fmtMoney(body.total_amount, currency)}</span>
          <span className="headline-lbl">Actionable savings / mo</span>
        </div>
      </div>
      <div className="tree">
        {body.rollup.length === 0 && !body.unevaluated && (
          <p className="note">{`No findings in ${currency}.`}</p>
        )}
        {subs.map((node) => (
          <TreeRow
            key={rowKey(node)}
            node={node}
            currency={currency}
            depth={0}
            expanded={expanded}
            onToggle={onToggle}
            // The subscription id stays reachable through the tooltip.
            title={node.id || undefined}
            leafDetail={leafDetail}
          />
        ))}
      </div>
      <SeparateFindings
        foreign={body.foreign_items}
        context={body.context_items}
        showZero={showZero}
      />
      {/* The per-check "What was checked" block (.opt-coverage) follows in OptimizationView. */}
      {body.degraded.length > 0 && (
        <p className="coverage">Coverage: {body.degraded.join(' · ')} — not confirmed this run.</p>
      )}
    </>
  );
}
