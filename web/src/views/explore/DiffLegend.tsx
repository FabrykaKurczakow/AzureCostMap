import { DIFF_STEPS } from '@/lib/icicleDiff';

export interface DiffLegendProps {
  a: string;
  b: string;
  /** Either month is the current (MTD) one. */
  partial: boolean;
}

/** The diff legend: every drawn diverging step with its text range. */
export function DiffLegend({ a, b, partial }: DiffLegendProps): React.JSX.Element {
  const mtd = partial ? ' (MTD, partial)' : '';
  return (
    <div className="diff-legend">
      <p className="note">{`Change ${b} vs ${a}${mtd} · Width = larger of the two months`}</p>
      <ul>
        {DIFF_STEPS.map((s) => (
          <li key={s.step}>
            <span className={`swatch diff-${s.step}`} aria-hidden="true" />
            {s.text}
          </li>
        ))}
      </ul>
    </div>
  );
}
