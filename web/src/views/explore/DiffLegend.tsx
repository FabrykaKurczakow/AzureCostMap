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
            <svg className="swatch" viewBox="0 0 14 14" aria-hidden="true">
              <rect
                className={s.step === 'same' || s.step === 'gone' ? 'neutral' : `diff-${s.step}`}
                x="0.5"
                y="0.5"
                width="13"
                height="13"
              />
              {s.step === 'gone' && (
                <path className="diff-hatch-line" d="M0 14 L14 0 M-4 6 L6 -4 M8 18 L18 8" />
              )}
            </svg>
            {s.text}
          </li>
        ))}
      </ul>
    </div>
  );
}
