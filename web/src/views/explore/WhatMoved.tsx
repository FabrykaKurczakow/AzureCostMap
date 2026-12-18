import { useMemo } from 'react';
import { fmtCount, fmtSignedMoney } from '@/lib/format';
import { deltaText, fmtSignedPct } from '@/lib/icicleDiff';
import { byCategory, showOptimizationLink, topMovers } from '@/lib/whatMoved';
import type { GenericNode } from '@/lib/treeAdapter';
import type { Mover } from '@/lib/whatMoved';

export interface WhatMovedProps {
  /** The icicle focus, a `diffTrees` node. */
  focus: GenericNode;
  /** The trees' billing currency (ISO code). */
  currency: string;
}

/** One ranked list: name (+ tag), signed amount, signed % (blank when omitted). */
function moverTable(title: string, movers: Mover[], currency: string): React.JSX.Element {
  return (
    <>
      <h3>{title}</h3>
      <table className="movers" aria-label={title}>
        <colgroup>
          <col />
          <col className="col-delta" />
          <col className="col-dpct" />
        </colgroup>
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col" className="num">
              Δ {currency}
            </th>
            <th scope="col" className="num">
              Δ %
            </th>
          </tr>
        </thead>
        <tbody>
          {movers.map((m) => (
            <tr key={m.key}>
              <th scope="row">
                <bdi>{m.name}</bdi>
                {m.diff.tag !== null && <span className="tag"> {m.diff.tag}</span>}
              </th>
              <td className="num">{fmtSignedMoney(m.diff.delta, currency)}</td>
              <td className="num">{m.diff.pct === null ? '' : fmtSignedPct(m.diff.pct)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}

/**
 * The compare panel's "what moved": top movers and the category cut under
 * the focus, computed from the two loaded trees, plus the Optimization link when the reservation
 * category moved.
 */
export function WhatMoved({ focus, currency }: WhatMovedProps): React.JSX.Element {
  // Memoised: the tenant focus has thousands of resources and the icicle re-renders on hover.
  const { top, cats } = useMemo(
    () => ({ top: topMovers(focus), cats: byCategory(focus) }),
    [focus],
  );
  const reservation = cats.find((c) => c.name === 'reservation')?.diff;
  return (
    <section className="what-moved" aria-label="What moved">
      {moverTable('Top movers', top.listed, currency)}
      {top.more.count > 0 && (
        <p className="note">
          +{fmtCount(top.more.count)} more · Σ {fmtSignedMoney(top.more.delta, currency)}
        </p>
      )}
      {/* A meter focus has no category under it. */}
      {focus.meta.level !== 'meter' &&
        moverTable('By cost category under the focus', cats, currency)}
      {reservation !== undefined && showOptimizationLink(reservation) && (
        <p>
          <a href="#/optimization">
            Reservation category {deltaText(reservation, currency)} — see Optimization
          </a>
        </p>
      )}
    </section>
  );
}
