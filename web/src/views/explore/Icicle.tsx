import { useId, useMemo, useRef, useState } from 'react';
import { fmtCount, fmtMoney } from '@/lib/format';
import { fillClass, icicleLayout, LABEL_PAD, LAYOUT_WIDTH, negativeNote } from '@/lib/icicle';
import type { Block } from '@/lib/icicle';
import { DIFF_STEPS } from '@/lib/icicleDiff';
import type { GenericNode } from '@/lib/treeAdapter';
import { untrackedLabel } from '@/lib/untracked';
import { DetailPanel } from '@/views/explore/DetailPanel';
import { DiffLegend } from '@/views/explore/DiffLegend';
import { HoverCard } from '@/views/explore/HoverCard';
import { LevelTable } from '@/views/explore/LevelTable';
import { requestFocus, takeFocus } from '@/views/explore/pendingFocus';
import { WhatMoved } from '@/views/explore/WhatMoved';

const SERIES_BANDS = [1, 2, 3, 4, 5, 6, 7, 8].map((i) => `series-${i}`);

export interface IcicleProps {
  /** The focus node: the icicle's root block. */
  root: GenericNode;
  /** The tree's billing currency (ISO code). */
  currency: string;
  /** Focus keys below the tree root (the hash path). */
  keys: string[];
  /** The focus's parent amount, for the root block's % of parent. */
  parentAmount?: number;
  /** `chartSeries(environments).names`: the Trends colour slots. */
  seriesNames: string[];
  /** Codec-built hash for a key path below the tree root. */
  hrefFor: (keys: string[]) => string;
  onZoom: (keys: string[]) => void;
  tableOpen: boolean;
  onTable: (open: boolean) => void;
  /** Shown above the drawing (the MTD line). */
  note?: React.ReactNode;
  /** Compare mode: `root` is a `diffTrees` node; B − A, either may be MTD. */
  compare?: { a: string; b: string; partial: boolean };
  /** The detail panel's "Open in List" hash. */
  listHref?: string | undefined;
  /** The selected block id (`JSON` of its keys below the focus, "+" for "N smaller"); null = none. */
  selectedId: string | null;
  onSelect: (id: string) => void;
}

/**
 * Icicle month mode: click selects, double-click, Enter or Space zooms (sets the
 * child hash), Esc zooms out (ExploreView sets the parent hash). Roving tabindex over the blocks.
 * Mount with `key={month + path}`; the selection lives in ExploreView so a view switch keeps it.
 */
export function Icicle({
  root,
  currency,
  keys,
  parentAmount,
  seriesNames,
  hrefFor,
  onZoom,
  tableOpen,
  onTable,
  note,
  compare,
  listHref,
  selectedId,
  onSelect,
}: IcicleProps): React.JSX.Element {
  // Not timed: the live root has ~3,900 nodes, so the layout runs once per focus, not per hover.
  const model = useMemo(
    () => icicleLayout(root, currency, parentAmount === undefined ? {} : { parentAmount }),
    [root, currency, parentAmount],
  );
  const setSelectedId = onSelect;
  const [card, setCard] = useState<{ id: string; keyboard: boolean } | null>(null);
  const refs = useRef(new Map<string, SVGGElement>());
  // One glow gradient per band, not per block (the live tree has ~3,900 nodes).
  const glowId = useId();
  const bands = compare ? DIFF_STEPS.map((s) => `diff-${s.step}`) : SERIES_BANDS;

  const rootBlock = model.blocks[0] ?? null;
  const byId = new Map(model.blocks.map((b) => [b.id, b]));
  const selected = (selectedId !== null ? byId.get(selectedId) : undefined) ?? rootBlock;
  const abs = (b: Block): string[] => [...keys, ...(b.keys ?? [])];
  // Ids are relative to the focus; the pending focus is matched on absolute keys. A "smaller"
  // block is never a focus request, so its id only has to differ from every node's.
  const absId = (b: Block): string =>
    b.kind === 'smaller' ? `smaller:${b.id}` : JSON.stringify(abs(b));
  const absIds = model.blocks.map(absId);

  const move = (target: Block | undefined): void => {
    if (!target) return;
    setSelectedId(target.id);
    refs.current.get(target.id)?.focus();
  };
  const zoom = (b: Block): void => {
    if (b.kind !== 'node' || b === rootBlock) return;
    requestFocus(absId(b));
    onZoom(abs(b));
  };
  const onKeyDown = (e: React.KeyboardEvent, b: Block): void => {
    const siblings = model.blocks.filter((x) => x.parentId === b.parentId);
    const i = siblings.indexOf(b);
    if (e.key === 'ArrowLeft') move(siblings[i - 1]);
    else if (e.key === 'ArrowRight') move(siblings[i + 1]);
    else if (e.key === 'ArrowDown') move(model.blocks.find((x) => x.parentId === b.id));
    else if (e.key === 'ArrowUp') move(b.parentId === null ? undefined : byId.get(b.parentId));
    else if (e.key === 'Enter' || e.key === ' ') zoom(b);
    else if (e.key === 'Escape') {
      // ExploreView's window listener sets the parent hash; the old focus becomes a child block.
      if (keys.length > 0 && rootBlock) requestFocus(absId(rootBlock));
      return;
    } else return;
    e.preventDefault();
  };

  const negNote = negativeNote(model, currency, compare);
  const shown = card === null ? undefined : byId.get(card.id);
  // Follows the focus (`root`), not the selected block.
  const moved = compare ? <WhatMoved focus={root} currency={currency} /> : null;

  return (
    <>
      <div className="explore-canvas">
        {note}
        {model.blocks.length > 0 && (
          <div className="icicle">
            <svg
              viewBox={`0 0 ${LAYOUT_WIDTH} ${model.height}`}
              aria-label={`Icicle of ${root.name}`}
              role="group"
            >
              <defs>
                {bands.map((band) => (
                  <linearGradient
                    key={band}
                    id={`${glowId}${band}`}
                    className={band}
                    x1="0"
                    y1="0"
                    x2="0"
                    y2="1"
                  >
                    <stop className="glow-top" offset="0" />
                    <stop className="glow-end" offset="0.9" />
                  </linearGradient>
                ))}
                {compare && (
                  <pattern
                    id="icicle-hatch"
                    width="6"
                    height="6"
                    patternUnits="userSpaceOnUse"
                    patternTransform="rotate(45)"
                  >
                    <line className="diff-hatch-line" x1="0" y1="0" x2="0" y2="6" />
                  </pattern>
                )}
              </defs>
              {model.blocks.map((b) => {
                const fill = fillClass(b, seriesNames);
                // The drawn tile: inset 1 unit for a 2-unit gap, never under 1 unit wide.
                const tw = Math.max(1, b.w - 2);
                const tx = b.x + (b.w - tw) / 2;
                const ty = b.y + 1;
                const th = Math.max(1, b.h - 2);
                const rx = tw < 8 ? 1 : 4;
                const tile = { x: tx, y: ty, width: tw, height: th, rx };
                return (
                  <g
                    key={b.id}
                    ref={(el) => {
                      if (!el) {
                        refs.current.delete(b.id);
                        return;
                      }
                      refs.current.set(b.id, el);
                      if (takeFocus(absId(b), absIds)) el.focus();
                    }}
                    role="button"
                    aria-label={b.ariaLabel}
                    tabIndex={b === selected ? 0 : -1}
                    className={`blk ${fill}${b === selected ? ' selected' : ''}`}
                    onClick={() => setSelectedId(b.id)}
                    onDoubleClick={() => zoom(b)}
                    onKeyDown={(e) => onKeyDown(e, b)}
                    onFocus={() => {
                      setSelectedId(b.id);
                      setCard({ id: b.id, keyboard: true });
                    }}
                    onBlur={() => setCard((c) => (c?.id === b.id ? null : c))}
                    onMouseEnter={() => setCard({ id: b.id, keyboard: false })}
                    onMouseLeave={() => setCard((c) => (c?.id === b.id ? null : c))}
                  >
                    <rect className="tile" {...tile} />
                    {fill !== 'neutral' && (
                      <rect className="glow" fill={`url(#${glowId}${fill})`} {...tile} />
                    )}
                    {b.diff?.step === 'gone' && (
                      <rect className="hatch" fill="url(#icicle-hatch)" {...tile} />
                    )}
                    {fill !== 'neutral' && (
                      <rect
                        className="edge"
                        x={tx + rx / 2}
                        y={ty}
                        width={tw - rx}
                        height={Math.min(2, th)}
                        rx="1"
                      />
                    )}
                    {b.kind === 'smaller' && (
                      <line className="dotted" x1={tx} x2={tx + tw} y1={ty} y2={ty} />
                    )}
                    {b.label !== null && (
                      <text
                        className="lbl"
                        x={b.x + LABEL_PAD}
                        y={b.y + b.h / 2}
                        dominantBaseline="middle"
                      >
                        {b.label}
                      </text>
                    )}
                    {/* Inside the tile: the 1.5 px white ring on its edge, then the 1 px --bg line. */}
                    {b === selected && (
                      <>
                        <rect
                          className="ring-outer"
                          x={tx + 0.75}
                          y={ty + 0.75}
                          width={Math.max(0, tw - 1.5)}
                          height={Math.max(0, th - 1.5)}
                          rx={Math.max(0, rx - 0.75)}
                        />
                        <rect
                          className="ring-inner"
                          x={tx + 2}
                          y={ty + 2}
                          width={Math.max(0, tw - 4)}
                          height={Math.max(0, th - 4)}
                          rx={Math.max(0, rx - 2)}
                        />
                      </>
                    )}
                  </g>
                );
              })}
            </svg>
            {shown && (
              <HoverCard
                name={shown.name}
                amount={shown.amount}
                currency={currency}
                pct={shown.pct}
                diff={shown.diff}
                note={untrackedLabel(shown.node?.meta.untracked)}
                left={(shown.x / LAYOUT_WIDTH) * 100}
                top={((shown.y + shown.h) / model.height) * 100}
                keyboard={card?.keyboard ?? false}
              />
            )}
          </div>
        )}
        {compare && <DiffLegend a={compare.a} b={compare.b} partial={compare.partial} />}
        {negNote !== null && <p className="note">{negNote}</p>}
        {model.tooSmall.count > 0 && (
          <p className="note">
            {fmtCount(model.tooSmall.count)} too small to draw ·{' '}
            {fmtMoney(model.tooSmall.amount, currency)}
          </p>
        )}
        <LevelTable
          rows={root.children.map((c) => ({
            key: c.key,
            name: c.name,
            amount: c.amount,
            ...(root.amount > 0 ? { pct: (c.amount / root.amount) * 100 } : {}),
            href: hrefFor([...keys, c.key]),
            ...(c.diff ? { diff: c.diff } : {}),
            ...(c.meta.untracked ? { note: untrackedLabel(c.meta.untracked) } : {}),
          }))}
          currency={currency}
          {...(compare ? { compare: { a: compare.a, b: compare.b } } : {})}
          open={tableOpen}
          onToggle={onTable}
        />
      </div>
      {selected?.kind === 'smaller' ? (
        <DetailPanel
          node={{
            ...root,
            key: selected.id,
            name: selected.name,
            amount: selected.amount,
            meta: {},
            children: [],
          }}
          currency={currency}
          pct={selected.pct}
          members={selected.members}
          listHref={listHref}
        >
          {moved}
        </DetailPanel>
      ) : (
        <DetailPanel
          node={selected?.node ?? root}
          currency={currency}
          pct={selected?.pct ?? null}
          listHref={listHref}
        >
          {moved}
        </DetailPanel>
      )}
    </>
  );
}
