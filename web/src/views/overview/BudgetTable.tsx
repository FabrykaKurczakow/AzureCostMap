import { useBudget } from '@/hooks/useBudget';
import { budgetStatus } from '@/lib/budget';
import { fmtMoney, fmtPct } from '@/lib/format';
import type { BudgetFigures } from '@/types/api';

interface RowProps {
  label: string;
  figures: BudgetFigures;
  /** The in-progress month's estimate for this row; undefined = no estimate. */
  estimate: number | undefined;
  /** The response's billing currency (ISO code). */
  currency: string;
}

function Row({ label, figures, estimate, currency }: RowProps): React.JSX.Element {
  const money = (v: number): string => fmtMoney(v, currency);
  return (
    <tr>
      <th scope="row">
        <bdi>{label}</bdi>
      </th>
      <td className="num">{`${money(figures.forecast_amount)} ± ${money(figures.band_amount)}`}</td>
      <td className="num">{money(figures.suggested_amount)}</td>
      <td className="num">{estimate === undefined ? '—' : money(estimate)}</td>
      <td>{budgetStatus(estimate, figures.suggested_amount, currency)}</td>
    </tr>
  );
}

/**
 * The suggested budget for the month after the newest complete month (GET /api/budget),
 * under the Overview trend table. Its own query; no live region.
 */
export function BudgetTable(): React.JSX.Element {
  const { data, error, isPending } = useBudget();
  if (isPending) return <p className="note">Loading budget…</p>;
  if (error) return <p className="note">{`Budget failed to load: ${error.message}`}</p>;
  if (data.insufficient_history) {
    // The minimum (model.BudgetMinMonths) is not in the response, so it is not named.
    return (
      <p className="note">{`Budget suggestion needs more complete months of history (have ${data.months_used}).`}</p>
    );
  }
  const est = data.estimate;
  const currency = data.billing_currency;
  return (
    <>
      <div className="trend-table-wrap">
        <table className="trend-table">
          <caption>
            {`Suggested budget for ${data.month} (${currency}): forecast from ${data.months_used} complete months through ${data.basis_month}, plus ${fmtPct(data.headroom_pct)} headroom`}
          </caption>
          <thead>
            <tr>
              <th scope="col">Environment</th>
              <th scope="col" className="num">
                Forecast
              </th>
              <th scope="col" className="num">
                Suggested
              </th>
              <th scope="col" className="num">
                This month (est.)
              </th>
              <th scope="col">Status</th>
            </tr>
          </thead>
          <tbody>
            {data.environments.map((e) => (
              <Row
                key={e.environment}
                label={e.environment}
                figures={e}
                currency={currency}
                estimate={
                  // Own keys only: "constructor" etc. must not read Object.prototype.
                  est && Object.hasOwn(est.by_environment, e.environment)
                    ? est.by_environment[e.environment]
                    : undefined
                }
              />
            ))}
          </tbody>
          {data.total && (
            <tfoot>
              <Row
                label="Total"
                figures={data.total}
                estimate={est?.total_amount}
                currency={currency}
              />
            </tfoot>
          )}
        </table>
      </div>
      {data.reservation_note && <p className="note">{data.reservation_note}</p>}
      {data.month_note && <p className="note">{data.month_note}</p>}
    </>
  );
}
