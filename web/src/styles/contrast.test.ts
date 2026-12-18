// Every colour pair of the palette, measured from the
// shipped global.css. WCAG 2.x contrast; text ≥ 4.5:1, non-text fills ≥ 3:1 on --bg (1.4.11).
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

const CSS = readFileSync('src/styles/global.css', 'utf8');
const ROOT = CSS.slice(CSS.indexOf(':root {'), CSS.indexOf('\n}', CSS.indexOf(':root {')));

/** `--name: #hex;` and the first ratio noted after it (`/* 6.22 …`), from the :root block. */
const VARS = new Map(
  [...ROOT.matchAll(/(--[\w-]+):\s*(#[0-9a-fA-F]{6});(?:\s*\/\*\s*([\d.]+))?/g)].map((m) => [
    m[1] ?? '',
    { hex: m[2] ?? '', noted: m[3] === undefined ? null : Number(m[3]) },
  ]),
);

function hex(name: string): string {
  const v = VARS.get(`--${name}`);
  if (!v) throw new Error(`no --${name}`);
  return v.hex;
}
function rgb(h: string): number[] {
  return [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
}
function luminance(c: number[]): number {
  const [r = 0, g = 0, b = 0] = c.map((v) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function ratioRgb(x: number[], y: number[]): number {
  const [hi = 0, lo = 0] = [luminance(x), luminance(y)].sort((p, q) => q - p);
  return (hi + 0.05) / (lo + 0.05);
}
function ratio(x: string, y: string): number {
  return ratioRgb(rgb(hex(x)), rgb(hex(y)));
}
/** `fg` drawn at `alpha` over `bg` (the browser's straight alpha blend, rounded per channel). */
function blend(fg: string, alpha: number, bg: string): number[] {
  const b = rgb(hex(bg));
  return rgb(hex(fg)).map((c, i) => Math.round(c * alpha + (b[i] ?? 0) * (1 - alpha)));
}

const SURFACES = ['bg', 'panel', 'row-hover'];
const TEXT = ['text', 'muted', 'accent', 'error', 'warn', 'separate', 'zero'];
const SERIES = [1, 2, 3, 4, 5, 6, 7, 8].map((i) => `series-${i}`);
const DIFF = [
  'diff-up1',
  'diff-up2',
  'diff-up3',
  'diff-down1',
  'diff-down2',
  'diff-down3',
  'diff-new',
];
const AMBER = [1, 2, 3, 4, 5].map((i) => `amber-${i}`);
/** Every chart fill that carries a dark --bg label. */
const FILLS = [...SERIES, ...DIFF, ...AMBER];

describe('palette contrast (global.css)', () => {
  it('parses the palette', () => {
    expect(VARS.size).toBeGreaterThanOrEqual(38);
  });

  it('every ratio written next to a variable is its measured ratio on --bg (±0.01)', () => {
    const noted = [...VARS].filter(([, v]) => v.noted !== null);
    expect(noted.length).toBeGreaterThanOrEqual(30);
    for (const [name, v] of noted) {
      const measured = ratioRgb(rgb(v.hex), rgb(hex('bg')));
      expect({ name, ratio: Number(measured.toFixed(2)) }).toEqual({ name, ratio: v.noted });
    }
  });

  it.each(TEXT)('text --%s is ≥ 4.5:1 on --bg, --panel and --row-hover', (t) => {
    for (const s of SURFACES) expect(ratio(t, s)).toBeGreaterThanOrEqual(4.5);
  });

  it('--text is ≥ 4.5:1 on --input-bg, on the neutral fill and on the gone hatch line', () => {
    expect(ratio('text', 'input-bg')).toBeGreaterThanOrEqual(4.5);
    expect(ratio('text', 'neutral-fill')).toBeGreaterThanOrEqual(4.5);
    expect(ratio('text', 'diff-hatch')).toBeGreaterThanOrEqual(4.5);
  });

  it.each(FILLS)('label --bg on --%s is ≥ 4.5:1 (so the fill is ≥ 3:1 on --bg)', (f) => {
    expect(ratio('bg', f)).toBeGreaterThanOrEqual(4.5);
  });

  it('the outlined neutral fill #3a4656: its --muted outline is ≥ 3:1 on --bg and on the fill', () => {
    expect(hex('neutral-fill')).toBe('#3a4656');
    expect(ratio('neutral-fill', 'bg')).toBeLessThan(3); // why it needs the outline
    expect(ratio('muted', 'bg')).toBeGreaterThanOrEqual(3);
    expect(ratio('muted', 'neutral-fill')).toBeGreaterThanOrEqual(3);
  });

  it.each([...FILLS, 'neutral-fill', 'diff-hatch'])(
    'selection ring (white + --bg inner line) is visible on --%s',
    (f) => {
      expect(hex('select-ring')).toBe('#ffffff');
      // One of the ring's two lines reaches 3:1 against the fill.
      expect(Math.max(ratio('select-ring', f), ratio('bg', f))).toBeGreaterThanOrEqual(3);
    },
  );

  it('the ring is visible on the page itself', () => {
    expect(ratio('select-ring', 'bg')).toBeGreaterThanOrEqual(3);
  });

  it('estimate bars: the faded series fill stays ≥ 3:1 on --bg (was 2.09 at opacity 0.5)', () => {
    const m = /\.trend-chart g\.est\s*\{\s*opacity:\s*([\d.]+)/.exec(CSS);
    const alpha = Number(m?.[1]);
    expect(alpha).toBeGreaterThan(0);
    for (const s of SERIES)
      expect(ratioRgb(blend(s, alpha, 'bg'), rgb(hex('bg')))).toBeGreaterThanOrEqual(3);
  });

  it('the "Low use" chip is --accent text (≥ 4.5:1 on every surface), a tone apart from "stale"', () => {
    const color = (sel: string): string | undefined =>
      new RegExp(`\\.chip\\.${sel}\\s*\\{\\s*color:\\s*var\\(--([\\w-]+)\\)`).exec(CSS)?.[1];
    expect(color('f-low-use')).toBe('accent');
    expect(color('f-stale')).toBe('warn');
    expect(SURFACES.map((s) => Number(ratio('accent', s).toFixed(2)))).toEqual([7.03, 6.57, 5.88]);
  });

  it('stale findings are not faded (the "stale" chip is the cue; text keeps its ratio)', () => {
    expect(CSS).not.toMatch(/\.finding\.stale\s*\{[^}]*opacity/);
  });
});
