import { useMemo, useRef, useState } from 'react';
import { fmtCount, fmtMoney } from '@/lib/format';
import { fillClass, icicleLayout, LAYOUT_WIDTH, negativeNote } from '@/lib/icicle';
import type { Block } from '@/lib/icicle';
import type { GenericNode } from '@/lib/treeAdapter';
import { untrackedLabel } from '@/lib/untracked';
import { DetailPanel } from '@/views/explore/DetailPanel';
import { DiffLegend } from '@/views/explore/DiffLegend';
import { HoverCard } from '@/views/explore/HoverCard';
import { LevelTable } from '@/views/explore/LevelTable';
import { requestFocus, takeFocus } from '@/views/explore/pendingFocus';
import { WhatMoved } from '@/views/explore/WhatMoved';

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
              {compare && (
                <defs>
                  <pattern
                    id="icicle-hatch"
                    width="6"
                    height="6"
                    patternUnits="userSpaceOnUse"
                    patternTransform="rotate(45)"
                  >
                    <line className="diff-hatch-line" x1="0" y1="0" x2="0" y2="6" />
                  </pattern>
                </defs>
              )}
              {model.blocks.map((b) => {
                const fill = fillClass(b, seriesNames);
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
                    className={b === selected ? 'blk selected' : 'blk'}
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
                    <rect className={fill} x={b.x} y={b.y} width={b.w} height={b.h} />
                    {b.diff?.step === 'gone' && (
                      <rect
                        className="hatch"
                        fill="url(#icicle-hatch)"
                        x={b.x}
                        y={b.y}
                        width={b.w}
                        height={b.h}
                      />
                    )}
                    {b.kind === 'smaller' && (
                      <line className="dotted" x1={b.x} x2={b.x + b.w} y1={b.y + 1} y2={b.y + 1} />
                    )}
                    {b.label !== null && (
                      <text
                        className={fill === 'neutral' ? 'lbl light' : 'lbl'}
                        x={b.x + 4}
                        y={b.y + b.h / 2}
                        dominantBaseline="middle"
                      >
                        {b.label}
                      </text>
                    )}
                    {b === selected && (
                      <>
                        <rect
                          className="ring-outer"
                          x={b.x + 2.25}
                          y={b.y + 2.25}
                          width={Math.max(0, b.w - 4.5)}
                          height={Math.max(0, b.h - 4.5)}
                        />
                        <rect
                          className="ring-inner"
                          x={b.x + 4}
                          y={b.y + 4}
                          width={Math.max(0, b.w - 8)}
                          height={Math.max(0, b.h - 8)}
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
