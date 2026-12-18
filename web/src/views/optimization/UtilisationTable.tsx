import { useUtilisation } from '@/hooks/useUtilisation';
import { utilisationTable } from '@/lib/utilisation';

/**
 * Reservation waste view: each order's utilisation by month, from
 * GET /api/reservations/utilisation. Loading and error are plain paragraphs outside the
 * collapsed disclosure, so a failed fetch is visible; the tab's one live region belongs to
 * the findings.
 */
export function UtilisationTable(): React.JSX.Element {
  const { data, error, isPending } = useUtilisation();
  if (isPending) return <p className="note">Utilisation by month: Loading…</p>;
  if (error) return <p className="note">Utilisation by month: Failed to load: {error.message}</p>;
  let body: React.JSX.Element;
  if (data.orders.length === 0)
    body = <p className="note">No reservation utilisation recorded yet.</p>;
  else {
    const { months, groups } = utilisationTable(data.orders);
    body = (
      <div className="trend-table-wrap">
        <table className="trend-table">
          <caption>Reservation utilisation by month</caption>
          <thead>
            <tr>
              <th scope="col">Order</th>
              {months.map((m) => (
                <th key={m} scope="col" className="num">
                  {m}
                </th>
              ))}
            </tr>
          </thead>
          {groups.map((g) => (
            <tbody key={g.sku}>
              <tr>
                <th scope="rowgroup" colSpan={months.length + 1}>
                  <bdi>{g.sku}</bdi>
                </th>
              </tr>
              {g.rows.map((r) => (
                <tr key={r.orderId}>
                  <th scope="row" title={r.orderId}>
                    {r.shortId}
                  </th>
                  {r.cells.map((c, i) => (
                    <td key={months[i]} className="num">
                      {c}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          ))}
        </table>
      </div>
    );
  }
  return (
    <details className="util-table">
      <summary>Utilisation by month</summary>
      {body}
    </details>
  );
}
