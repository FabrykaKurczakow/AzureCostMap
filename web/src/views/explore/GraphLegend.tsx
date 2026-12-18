import { ATTACHES_DISK, RELATION_LABEL } from '@/lib/graph';
import { AMBER_STEPS } from '@/lib/graphCanvas';

export interface GraphLegendProps {
  /** The relation types drawn on the canvas (`presentRelations`): only these are listed. */
  relations: readonly string[];
}

/**
 * The node-graph legend: the measure, each amber step's range, the
 * zero hatch, the attached-disk line and the stub ring, then any other relation edge style drawn
 * (dash pattern plus its name: colour is never the only cue).
 */
export function GraphLegend({ relations }: GraphLegendProps): React.JSX.Element {
  const others = relations.filter((r) => r !== ATTACHES_DISK);
  return (
    <div className="graph-legend">
      <div>
        <div className="legend-title">Colour = share of parent cost · size = √cost</div>
        <div className="legend-steps">
          {AMBER_STEPS.map((s) => (
            <span key={s.step} className="legend-step">
              <span className={`legend-bar amber-${s.step}`} aria-hidden="true" />
              <span>{s.text}</span>
            </span>
          ))}
        </div>
      </div>
      <span className="legend-item">
        <svg width="12" height="12" aria-hidden="true">
          <rect className="hatch-fill" width="12" height="12" rx="2" />
          <path className="hatch-line" d="M0 12L12 0M-3 6L6 -3M6 15L15 6" />
        </svg>
        zero or negative (hatched)
      </span>
      <span className="legend-item">
        <svg className="swatch-edge disk" width="28" height="8" aria-hidden="true">
          <line x1="0" y1="4" x2="28" y2="4" />
        </svg>
        attached disk (LUN · caching)
      </span>
      <span className="legend-item">
        <svg width="14" height="14" aria-hidden="true">
          <circle className="stub-ring" cx="7" cy="7" r="5" />
        </svg>
        stub (lives elsewhere)
      </span>
      {others.length > 0 && (
        <ul aria-label="Relation edges">
          {others.map((r) => (
            <li key={r} className="legend-item">
              <svg className={`swatch-edge rel-${r}`} width="28" height="8" aria-hidden="true">
                <line x1="0" y1="4" x2="28" y2="4" />
              </svg>
              {RELATION_LABEL[r] ?? r}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
