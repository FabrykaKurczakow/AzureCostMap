import { topRoundedPath } from '@/lib/trend';
import type { BarPart, ChartModel } from '@/lib/trend';

export interface TrendChartProps {
  model: ChartModel;
}

/** One column part: a rect, or a top-rounded path for the bar's topmost part. */
function mark(p: BarPart, x: number, w: number, cls?: string, fill?: string): React.JSX.Element {
  return p.rounded ? (
    <path className={cls} fill={fill} d={topRoundedPath(x, p.top, w, p.h)} />
  ) : (
    <rect className={cls} fill={fill} x={x} y={p.top} width={w} height={p.h} />
  );
}

/**
 * The legend and the stacked column chart. Static, no focusable children, so `role="img"` is allowed.
 */
export function TrendChart({ model }: TrendChartProps): React.JSX.Element {
  const { width, height, barW } = model;
  return (
    <>
      <div className="trend-legend">
        {model.names.map((name, i) => (
          <span key={name} className="legend-item">
            <span className={`swatch series-${i + 1}`} aria-hidden="true" />
            <bdi>{name}</bdi>
          </span>
        ))}
        <span className="legend-item">
          <span className="swatch swatch-hatch" aria-hidden="true" />
          Hatched = reservation-covered
        </span>
        {model.hasEstimate && (
          <span className="legend-item">
            <span className="swatch swatch-est" aria-hidden="true" />
            Faded, dashed outline = full-month estimate
          </span>
        )}
      </div>
      <div className="trend-chart">
        <svg
          width={width}
          height={height}
          viewBox={`0 0 ${width} ${height}`}
          role="img"
          aria-labelledby="trend-svg-title"
        >
          <title id="trend-svg-title">{model.title}</title>
          {/* 45° tone-on-tone hatch, drawn over the environment fill. */}
          <defs>
            <pattern
              id="trend-hatch"
              patternUnits="userSpaceOnUse"
              width={6}
              height={6}
              patternTransform="rotate(45)"
            >
              <line className="hatch-line" x1={3} y1={0} x2={3} y2={6} />
            </pattern>
          </defs>
          {model.ticks.map((t) => (
            <g key={t.v}>
              <line
                className={t.axis ? 'axis' : 'grid'}
                x1={model.plotLeft}
                x2={model.plotRight}
                y1={t.y}
                y2={t.y}
              />
              <text
                className="tick"
                x={model.plotLeft - 8}
                y={t.y}
                textAnchor="end"
                dominantBaseline="middle"
              >
                {t.label}
              </text>
            </g>
          ))}
          {model.bars.map((b) => (
            <g key={b.month}>
              {b.parts.map((p) => (
                <g key={p.key} className={b.est ? 'est' : undefined}>
                  <title>{p.title}</title>
                  {mark(p, b.x, barW, `series-${p.slot}`)}
                  {/* No series class on the overlay: its CSS fill would override the pattern. */}
                  {p.res && mark(p, b.x, barW, undefined, 'url(#trend-hatch)')}
                </g>
              ))}
              {b.outline && (
                <rect
                  className="est-outline"
                  x={b.x}
                  y={b.outline.y}
                  width={barW}
                  height={b.outline.h}
                >
                  <title>{b.outline.title}</title>
                </rect>
              )}
              <text className="total" x={b.cx} y={b.totalY} textAnchor="middle">
                {b.totalText}
              </text>
              <text className="tick" x={b.cx} y={model.tickY} textAnchor="middle">
                {b.month}
              </text>
              {b.suffix && (
                <text className="tick" x={b.cx} y={model.suffixY} textAnchor="middle">
                  {`(${b.suffix})`}
                </text>
              )}
            </g>
          ))}
        </svg>
      </div>
    </>
  );
}
