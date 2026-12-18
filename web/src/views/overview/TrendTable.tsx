import type { TableModel, TableRow } from '@/lib/trend';

export interface TrendTableProps {
  model: TableModel;
  /** The explorer hash for an environment row; absent = no Explore links. */
  exploreHref?: ((env: string) => string) | undefined;
}

interface RowProps {
  row: TableRow;
  hasDelta: boolean;
  /** The environment's Explore link, when it has one. */
  explore?: string | undefined;
}

function Row({ row, hasDelta, explore }: RowProps): React.JSX.Element {
  // An "of which" sub-row's accessible name keeps its parent environment; a row with an
  // Explore link keeps the environment alone as its name.
  let name: string | undefined;
  if (row.ofEnv) name = `${row.ofEnv}, ${row.label}`;
  else if (explore !== undefined) name = row.label;
  return (
    <tr className={row.ofEnv ? 'sub' : undefined}>
      <th scope="row" aria-label={name}>
        <bdi>{row.label}</bdi>
        {explore !== undefined && (
          <>
            {' '}
            <a className="explore-link" href={explore} aria-label={`Explore ${row.label}`}>
              Explore
            </a>
          </>
        )}
      </th>
      {row.cells.map((c) => (
        <td key={c.month} className="num" title={c.title}>
          {c.text}
          {c.mtd && <span className="mtd">{c.mtd}</span>}
        </td>
      ))}
      {hasDelta && <td className="num delta">{row.delta}</td>}
    </tr>
  );
}

/** The chart's table twin. */
export function TrendTable({ model, exploreHref }: TrendTableProps): React.JSX.Element {
  const hasDelta = model.change !== undefined;
  return (
    <div className="trend-table-wrap">
      <table className="trend-table">
        <caption>{model.caption}</caption>
        <thead>
          <tr>
            <th scope="col">Environment</th>
            {model.head.map((h) => (
              <th key={h.key} scope="col" className="num" title={h.note || undefined}>
                {h.label}
                {h.note && <span className="est-note">{` ${h.note}`}</span>}
              </th>
            ))}
            {hasDelta && (
              <th scope="col" className="num">
                {model.change}
              </th>
            )}
          </tr>
        </thead>
        <tbody>
          {model.body.map((r) => (
            <Row
              key={r.key}
              row={r}
              hasDelta={hasDelta}
              explore={r.ofEnv === undefined ? exploreHref?.(r.label) : undefined}
            />
          ))}
        </tbody>
        <tfoot>
          {model.foot.map((r) => (
            <Row key={r.key} row={r} hasDelta={hasDelta} />
          ))}
        </tfoot>
      </table>
    </div>
  );
}
