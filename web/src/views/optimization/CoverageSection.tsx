import { coverageLines, coverageSummary } from '@/lib/coverage';
import type { Kind } from '@/lib/optimization';
import type { CoverageRecord } from '@/types/api';

export interface CoverageSectionProps {
  kind: Kind;
  /** The envelope's `coverage` (per-kind or unified envelope). */
  coverage: CoverageRecord[];
}

/**
 * "What was checked": collapsed, one line per check the view expects,
 * so "not evaluated" reads differently from "evaluated, 0 flagged". Outside the live region.
 */
export function CoverageSection({ kind, coverage }: CoverageSectionProps): React.JSX.Element {
  return (
    <div className="opt-coverage">
      <details className="check-coverage">
        <summary>{coverageSummary(kind, coverage)}</summary>
        <ul>
          {coverageLines(kind, coverage).map((line) => (
            <li key={line.check}>{line.text}</li>
          ))}
        </ul>
      </details>
    </div>
  );
}
