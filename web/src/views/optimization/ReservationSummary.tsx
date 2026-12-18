import { useUtilisation } from '@/hooks/useUtilisation';
import { summaryLines } from '@/lib/utilisation';

/**
 * Reservation waste view: the newest complete month's reservations, one line per currency.
 * Same query as `UtilisationTable`, which owns the loading and error messages, so
 * this draws nothing until the summary arrives, and nothing when the API sends none.
 */
export function ReservationSummary(): React.JSX.Element {
  const { data } = useUtilisation();
  return (
    <>
      {summaryLines(data?.summary).map((l) => (
        <p key={l.currency} className="note util-summary">
          {l.text}
        </p>
      ))}
    </>
  );
}
