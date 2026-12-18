import { memo } from 'react';
import { fmtCount, fmtMoney, fmtPct, fmtSignedMoney } from '@/lib/format';
import { fmtSignedPct } from '@/lib/icicleDiff';
import type { DiffInfo } from '@/lib/icicleDiff';

export interface LevelRow {
  /** Node key: unique among siblings. */
  key: string;
  name: string;
  amount: number;
  pct?: number;
  /** Codec-built hash that focuses this node. */
  href: string;
  /** Compare mode: A, B and the change. */
  diff?: DiffInfo;
  /** A resource not in current inventory: its `untrackedLabel`. */
  note?: string;
}

export interface LevelTableProps {
  rows: LevelRow[];
  /** The tree's billing currency (ISO code); headers name it, cells format in it. */
  currency: string;
  open: boolean;
  onToggle: (open: boolean) => void;
  /** Compare mode: columns Name · <A> · <B> · Δ · Δ % · tag, Σ Δ footer. */
  compare?: { a: string; b: string };
}

/** The compare cells of a row: A, B, Δ, Δ % (blank when omitted) and the new/gone tag; a row
 * with no diff is blank, never "€0.00". */
function diffCells(d: DiffInfo | undefined, currency: string): React.JSX.Element {
  return (
    <>
      <td className="num">{d ? fmtMoney(d.a, currency) : ''}</td>
      <td className="num">{d ? fmtMoney(d.b, currency) : ''}</td>
      <td className="num">{d ? fmtSignedMoney(d.delta, currency) : ''}</td>
      <td className="num">{d && d.pct !== null ? fmtSignedPct(d.pct) : ''}</td>
      <td>{d?.tag ?? ''}</td>
    </>
  );
}

/** Same own fields, same values (`===`), same order: the rows the views build are flat. */
function sameFields(a: object, b: object | undefined): boolean {
  if (b === undefined) return false;
  const ea = Object.entries(a);
  const eb = Object.entries(b);
  return ea.length === eb.length && ea.every(([k, v], i) => eb[i]?.[0] === k && eb[i]?.[1] === v);
}

function sameList(a: readonly object[] = [], b: readonly object[] = []): boolean {
  return a.length === b.length && a.every((r, i) => sameFields(r, b[i]));
}

/** The icicle rebuilds these props on every hover or selection; compare by value. */
function sameProps(p: LevelTableProps, n: LevelTableProps): boolean {
  return (
    p.open === n.open &&
    p.currency === n.currency &&
    p.onToggle === n.onToggle &&
    p.compare?.a === n.compare?.a &&
    p.compare?.b === n.compare?.b &&
    sameList(p.rows, n.rows)
  );
}

/**
 * Every node at the current level, values as text (the table fallback). Memoised
 * by value, so a hover or a selection move does not re-render every row.
 */
export const LevelTable = memo(function LevelTable({
  rows,
  currency,
  open,
  onToggle,
  compare,
}: LevelTableProps): React.JSX.Element {
  // Σ of the level rows' own deltas (every child of the focus, drawn or not), so at
  // the tenant focus it is rootB − rootA.
  const total = rows.reduce((s, r) => s + (r.diff?.delta ?? 0), 0);
  return (
    <details className="level-table" open={open} onToggle={(e) => onToggle(e.currentTarget.open)}>
      <summary>
        Table: {fmtCount(rows.length)} {rows.length === 1 ? 'node' : 'nodes'} at this level
      </summary>
      {/* Scrolls inside the canvas column so a long name never paints over the panel. */}
      <div className="trend-table-wrap">
        {/* Fixed layout: a long name or path wraps in its own column and never pushes the
            numeric columns out of view (level-grid in global.css). */}
        <table
          className={compare ? 'trend-table level-grid compare' : 'trend-table level-grid'}
          aria-label="Nodes at this level"
        >
          {compare ? (
            <colgroup>
              <col />
              <col className="col-amount" />
              <col className="col-amount" />
              <col className="col-amount" />
              <col className="col-pct" />
              <col className="col-tag" />
            </colgroup>
          ) : (
            <colgroup>
              <col />
              <col className="col-amount" />
              <col className="col-pct" />
            </colgroup>
          )}
          <thead>
            {compare ? (
              <tr>
                <th scope="col">Name</th>
                <th scope="col" className="num">
                  {compare.a} {currency}
                </th>
                <th scope="col" className="num">
                  {compare.b} {currency}
                </th>
                <th scope="col" className="num">
                  Δ {currency}
                </th>
                <th scope="col" className="num">
                  Δ %
                </th>
                <th scope="col">tag</th>
              </tr>
            ) : (
              <tr>
                <th scope="col">Name</th>
                <th scope="col" className="num">
                  {currency}
                </th>
                <th scope="col" className="num">
                  % of parent
                </th>
              </tr>
            )}
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.key}>
                <th scope="row">
                  <a href={r.href}>
                    <bdi>{r.name}</bdi>
                  </a>
                  {r.note !== undefined && (
                    <>
                      {' '}
                      <span className="lvl">{r.note}</span>
                    </>
                  )}
                </th>
                {compare ? (
                  diffCells(r.diff, currency)
                ) : (
                  <>
                    <td className="num">{fmtMoney(r.amount, currency)}</td>
                    <td className="num">{fmtPct(r.pct)}</td>
                  </>
                )}
              </tr>
            ))}
          </tbody>
          {compare && rows.length > 0 && (
            <tfoot>
              <tr>
                <th scope="row" colSpan={6}>
                  Σ = {fmtSignedMoney(total, currency)} = B − A ({compare.b} − {compare.a})
                </th>
              </tr>
            </tfoot>
          )}
        </table>
      </div>
    </details>
  );
}, sameProps);
