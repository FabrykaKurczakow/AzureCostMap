import { useRef } from 'react';
import {
  ATTACHES_DISK,
  diskLabel,
  isRoot,
  lunText,
  isShared,
  kindText,
  moreText,
  pinText,
  relationText,
  sharedText,
} from '@/lib/graph';
import type { OutlineItem } from '@/lib/graph';
import { fmtCount, fmtMoney } from '@/lib/format';
import { untrackedLabel } from '@/lib/untracked';
import type { LoadState } from '@/hooks/useGraph';
import { requestFocus, takeFocus } from '@/views/explore/pendingFocus';

export interface GraphOutlineProps {
  items: OutlineItem[];
  /** The roving-tabindex item (the selection). */
  activeKey: string;
  /** Per expanded node id: its neighbourhood query state. */
  states: ReadonlyMap<string, LoadState>;
  month: string;
  /** The graph's billing currency (ISO code). */
  currency: string;
  /** `#/explore/list/<month>`: the rest item's link. */
  listHref: string;
  /** Focus moved here (arrow keys, Home/End, click): selects, never touches the hash. */
  onSelect: (item: OutlineItem) => void;
  onOpen: (item: OutlineItem, open: boolean) => void;
  /** Enter, Space or click. */
  onActivate: (item: OutlineItem) => void;
  /** Esc on an item that is not expanded. */
  onEscape: (item: OutlineItem) => void;
}

function suffix(item: OutlineItem, states: ReadonlyMap<string, LoadState>): string {
  const state = item.expanded && item.node ? states.get(item.node.id) : undefined;
  if (state === 'loading') return ' — loading…';
  if (state === 'failed') return ' — failed — retry';
  return '';
}

/** One comma for screen readers between the visible parts of an item. */
function Sep(): React.JSX.Element {
  return (
    <>
      <span className="sr-only">,</span>{' '}
    </>
  );
}

/**
 * The graph's keyboard and screen-reader path (WAI-ARIA tree, flat with aria-level): one
 * tab stop, arrows inside, Enter/Space to activate, Esc to collapse or go out. Names are untrusted
 * and render as text inside `<bdi>`.
 */
export function GraphOutline({
  items,
  activeKey,
  states,
  month,
  currency,
  listHref,
  onSelect,
  onOpen,
  onActivate,
  onEscape,
}: GraphOutlineProps): React.JSX.Element {
  const money = (v: number | undefined): string => fmtMoney(v, currency);
  const keys = items.map((i) => i.key);
  // Whether focus was in the tree when a re-render removed the focused item (focus then falls to
  // <body>, and the active item, now its nearest ancestor, takes it back).
  const hadFocus = useRef(false);

  const move = (to: OutlineItem | undefined): void => {
    if (!to) return;
    requestFocus(to.key);
    onSelect(to);
  };
  const onKeyDown = (e: React.KeyboardEvent, item: OutlineItem, i: number): void => {
    const next = items[i + 1];
    const handled = (): void => e.preventDefault();
    switch (e.key) {
      case 'ArrowDown':
        handled();
        move(next);
        break;
      case 'ArrowUp':
        handled();
        move(items[i - 1]);
        break;
      case 'Home':
        handled();
        move(items[0]);
        break;
      case 'End':
        handled();
        move(items.at(-1));
        break;
      case 'ArrowRight':
        handled();
        if (item.expandable && !item.expanded) onOpen(item, true);
        else if (item.expanded && next?.parentKey === item.key) move(next);
        break;
      case 'ArrowLeft':
        handled();
        if (item.expanded) onOpen(item, false);
        else move(items.find((x) => x.key === item.parentKey));
        break;
      case 'Enter':
      case ' ':
        handled();
        onActivate(item);
        break;
      case 'Escape':
        handled();
        if (item.expanded) onOpen(item, false);
        else onEscape(item);
        break;
    }
  };

  return (
    <nav className="graph-outline-card" aria-label="Graph outline">
      <div className="card-head" aria-hidden="true">
        Outline · keyboard path
      </div>
      <ul
        className="graph-outline"
        role="tree"
        aria-label="Containment"
        onFocus={() => {
          hadFocus.current = true;
        }}
        onBlur={(e) => {
          const tree = e.currentTarget;
          const left = e.target;
          // After the event: still inside, or the blurred item was removed (keep the claim).
          queueMicrotask(() => {
            hadFocus.current =
              tree.contains(document.activeElement) ||
              (left instanceof Element && !left.isConnected);
          });
        }}
      >
        {items.map((item, i) => {
          const active = item.key === activeKey;
          const n = item.node;
          // An attached disk (a VM's sub-item, or a root's reach): "LUN n" / "OS disk" on the right.
          const disk =
            item.edge ??
            (item.relation?.edge?.type === ATTACHES_DISK ? item.relation.edge : undefined);
          return (
            <li
              key={item.key}
              ref={(el) => {
                if (!el || !active) return;
                const lost = hadFocus.current && document.activeElement === document.body;
                if (takeFocus(item.key, keys) || lost) el.focus();
              }}
              role="treeitem"
              aria-level={item.level}
              aria-posinset={item.posinset}
              aria-setsize={item.setsize}
              aria-selected={active}
              {...(item.expandable ? { 'aria-expanded': item.expanded } : {})}
              tabIndex={active ? 0 : -1}
              className={`graph-item${item.stub ? ' stub' : ''}`}
              style={{ paddingLeft: `${6 + (item.level - 1) * 12}px` }}
              onFocus={(e) => {
                if (e.target === e.currentTarget) onSelect(item);
              }}
              onClick={(e) => {
                if (e.target instanceof HTMLAnchorElement) return;
                onActivate(item);
              }}
              onKeyDown={(e) => {
                if (e.target === e.currentTarget) onKeyDown(e, item, i);
              }}
            >
              <span className="graph-twisty" aria-hidden="true">
                {item.expandable ? (item.expanded ? '▾' : '▸') : ''}
              </span>
              {/* One visible line: name with ellipsis, a short right column. The
                rest of each item's name (kind, figures, notes) is read, not shown, so the
                accessible names are unchanged; text that is only visible is aria-hidden. */}
              {item.more ? (
                <>
                  <span className="graph-name graph-more">
                    <span aria-hidden="true">{fmtCount(item.more.count)} more loaded</span>
                    <span className="sr-only">{moreText(item.more, currency)}</span>
                  </span>
                  <span className="graph-amount" aria-hidden="true">
                    {money(item.more.amount)}
                  </span>
                </>
              ) : n === null ? (
                <>
                  <span className="graph-name">
                    <span aria-hidden="true">+{fmtCount(item.rest?.count ?? 0)} more (rest)</span>
                    <span className="sr-only">
                      +{fmtCount(item.rest?.count ?? 0)} more · {money(item.rest?.amount)}, not
                      listed
                    </span>
                  </span>
                  <span className="graph-amount" aria-hidden="true">
                    {money(item.rest?.amount)}
                  </span>{' '}
                  <a href={listHref} tabIndex={-1} className="sr-only">
                    Open {month} in List
                  </a>
                </>
              ) : (
                <>
                  <span className="graph-name">
                    <bdi>{n.name}</bdi>
                    {item.stub && (
                      <span className="graph-muted" aria-hidden="true">
                        {' '}
                        (stub)
                      </span>
                    )}
                    {/* Read at the end of the name (sr-only below), shown here. */}
                    {untrackedLabel(n.meta.untracked) !== undefined && (
                      <span className="graph-muted" aria-hidden="true">
                        {' · '}
                        {untrackedLabel(n.meta.untracked)}
                      </span>
                    )}
                  </span>
                  <Sep />
                  {disk ? (
                    <>
                      <span className="sr-only">{money(n.amount)}</span>
                      <span className="graph-amount" aria-hidden="true">
                        {lunText(disk)}
                      </span>
                    </>
                  ) : (
                    <span className="graph-amount">
                      {money(n.amount)}
                      {isRoot(n) && (
                        <>
                          {' '}
                          <span className="sr-only">own</span>
                        </>
                      )}
                    </span>
                  )}
                  <span className="sr-only">
                    {isRoot(n) && (
                      <>
                        <Sep />
                        {money(n.meta.with_attachments_amount ?? undefined)} with attachments
                      </>
                    )}
                    {isShared(n) && (
                      <>
                        <Sep />
                        {sharedText(n)}
                      </>
                    )}
                    <Sep />
                    {item.relation
                      ? relationText(item.relation)
                      : item.edge
                        ? `${item.edge.source === n.id ? 'VM' : 'attached disk'}, ${diskLabel(item.edge)}`
                        : kindText(n)}
                    {item.pinned ? (
                      <>
                        <Sep />
                        {pinText(item.pinned)}
                      </>
                    ) : (
                      item.stub && (
                        <>
                          <Sep />
                          in <bdi>{n.parent_name}</bdi>
                        </>
                      )
                    )}
                    {untrackedLabel(n.meta.untracked) !== undefined && (
                      <>
                        <Sep />
                        {untrackedLabel(n.meta.untracked)}
                      </>
                    )}
                  </span>
                  {/* Load state stays visible. */}
                  {suffix(item, states) !== '' && (
                    <span className="graph-state">{suffix(item, states)}</span>
                  )}
                </>
              )}
            </li>
          );
        })}
      </ul>
      <p className="card-foot">
        Arrows move, → / ← expand and collapse, Enter selects and pans the canvas. Same state as the
        canvas.
      </p>
    </nav>
  );
}
