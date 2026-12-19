import { useId } from 'react';
import { topRoundedPath } from '@/lib/trend';
import type { ChartModel } from '@/lib/trend';

export interface TrendChartProps {
  model: ChartModel;
}

/** The 2 px top edge of every segment; the glow starts under it. */
const EDGE = 2;

interface Shape {
  top: number;
  h: number;
  rounded: boolean;
}

/** One column shape: a rect, or a top-rounded path for the column's topmost shape. */
function mark(s: Shape, x: number, w: number, cls?: string, fill?: string): React.JSX.Element {
  return s.rounded ? (
    <path className={cls} fill={fill} d={topRoundedPath(x, s.top, w, s.h)} />
  ) : (
    <rect className={cls} fill={fill} x={x} y={s.top} width={w} height={s.h} />
  );
}

/**
 * The legend and the stacked column chart. Static, no focusable children, so `role="img"` is allowed.
 */
export function TrendChart({ model }: TrendChartProps): React.JSX.Element {
  const { width, height, barW } = model;
  // One glow gradient per series, not per segment.
  const glowId = useId();
  return (
    <>
      <div className="trend-legend">
        {model.names.map((name, i) => (
          <span key={name} className="legend-item">
            <span className={`swatch swatch-env series-${i + 1}`} aria-hidden="true" />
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
          <defs>
            {model.names.map((name, i) => (
              <linearGradient
                key={name}
                id={`${glowId}series-${i + 1}`}
                className={`series-${i + 1}`}
                x1="0"
                y1="0"
                x2="0"
                y2="1"
              >
                <stop className="glow-top" offset="0" />
                <stop className="glow-end" offset="1" />
              </linearGradient>
            ))}
            {/* 45° light hatch ("\", as the legend's CSS 45deg stripes), drawn over the glow. */}
            <pattern
              id="trend-hatch"
              patternUnits="userSpaceOnUse"
              width={7}
              height={7}
              patternTransform="rotate(-45)"
            >
              <line className="hatch-line" x1={3.5} y1={0} x2={3.5} y2={7} />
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
              <g className={b.est ? 'col est' : 'col'}>
                {b.segs.map((s) => (
                  // The series class sets the edge's fill: the shape drawn first, in full colour.
                  <g key={s.slot} className={`seg series-${s.slot}`}>
                    {mark(s, b.x, barW)}
                    {s.h > EDGE && (
                      <>
                        {mark({ ...s, top: s.top + EDGE, h: s.h - EDGE }, b.x, barW, 'tile')}
                        {mark(
                          { ...s, top: s.top + EDGE, h: s.h - EDGE },
                          b.x,
                          barW,
                          undefined,
                          `url(#${glowId}series-${s.slot})`,
                        )}
                      </>
                    )}
                  </g>
                ))}
                {b.parts.map((p) => (
                  <g key={p.key}>
                    <title>{p.title}</title>
                    {/* No class on the overlay: a CSS fill would override the pattern. The
                        on-demand part is a transparent hit area that carries its tooltip. */}
                    {mark(p, b.x, barW, undefined, p.res ? 'url(#trend-hatch)' : 'transparent')}
                  </g>
                ))}
              </g>
              {b.outline && (
                <path
                  className="est-outline"
                  d={topRoundedPath(b.x, b.outline.y, barW, b.outline.h)}
                >
                  <title>{b.outline.title}</title>
                </path>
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
