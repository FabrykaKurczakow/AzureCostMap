import { fmtMoney, fmtPct } from '@/lib/format';
import type { GraphTableRow } from '@/lib/graph';

export interface GraphTableProps {
  rows: GraphTableRow[];
  /** The graph's billing currency (ISO code). */
  currency: string;
}

/** The nodes drawn on the graph canvas as text, in outline order (the toolbar's Table button). */
export function GraphTable({ rows, currency }: GraphTableProps): React.JSX.Element {
  return (
    <div className="trend-table-wrap">
      <table className="trend-table graph-table" aria-label="Graph nodes">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Kind</th>
            <th scope="col" className="num">
              {currency}
            </th>
            <th scope="col" className="num">
              % of parent
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.key}>
              <th scope="row">
                <bdi>{r.name}</bdi>
              </th>
              <td>{r.kind}</td>
              <td className="num">{fmtMoney(r.amount, currency)}</td>
              <td className="num">{r.pct === null ? '' : fmtPct(r.pct)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
