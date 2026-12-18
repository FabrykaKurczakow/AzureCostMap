import { fmtMoney, fmtPct } from '@/lib/format';
import { nodeKey } from '@/lib/treeAdapter';
import { rowKey } from '@/lib/treeKeys';
import { untrackedLabel } from '@/lib/untracked';
import type { TreeNode } from '@/types/api';

export interface TreeRowProps {
  node: TreeNode;
  /** The billing currency of the response the tree came from (ISO code). */
  currency: string;
  depth: number;
  /** Key of the parent row; absent on the root. */
  parentKey?: string;
  /** Keys of the expanded rows. */
  expanded: ReadonlySet<string>;
  onToggle: (key: string) => void;
  /** Overrides the label tooltip of this row only (the rollup subscription row). */
  title?: string;
  /** Explorer focus keys of this row below the root (`toGeneric` keys); the root is `[]`. */
  path?: string[];
  /** When set, each row gets an "Explore" link to this hash (List view only). */
  exploreHref?: (path: string[]) => string;
  /** Content shown under a leaf row (the unified rollup's findings). */
  leafDetail?: (node: TreeNode) => React.ReactNode;
}

/**
 * One cost-tree row plus, when expanded, its children.
 * Names are untrusted and rendered as text only.
 */
export function TreeRow({
  node,
  currency,
  depth,
  parentKey,
  expanded,
  onToggle,
  title,
  path = [],
  exploreHref,
  leafDetail,
}: TreeRowProps): React.JSX.Element {
  const key = rowKey(node, parentKey);
  const children = node.children ?? [];
  const hasChildren = children.length > 0;
  const open = hasChildren && expanded.has(key);
  // A zero category or meter stays in the breakdown but is muted.
  const zero =
    (node.level === 'category' || node.level === 'meter') &&
    (typeof node.amount !== 'number' || node.amount === 0);
  const toggle = (): void => onToggle(key);
  const untracked = untrackedLabel(node.untracked);

  const className = ['row', hasChildren && 'has-children', zero && 'zero']
    .filter(Boolean)
    .join(' ');
  const showLevel = node.level && node.level !== 'tenant' && node.level !== 'resource';
  // Amortized reservation cost is not an Azure meter: its chip says so, in text.
  const lvlText = node.kind === 'reservation' ? 'amortized reservation' : node.level;
  const lvlClass = [
    'lvl',
    node.name === 'unknown' && node.level !== 'meter' && 'lvl-unknown',
    node.level === 'category' && 'lvl-category',
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <div>
      {/* The row is a mouse shortcut for the twisty; the twisty <button> is the keyboard path. */}
      {/* eslint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-static-element-interactions */}
      <div
        className={className}
        data-level={node.level ?? ''}
        onClick={hasChildren ? toggle : undefined}
      >
        <div className="name">
          {depth > 0 && <span className="indent" style={{ width: `${depth * 1.35 - 0.35}rem` }} />}
          {hasChildren ? (
            <button
              type="button"
              className="twisty"
              aria-expanded={open}
              aria-label={`Toggle ${node.name}`}
              onClick={(e) => {
                // Stop the row handler from toggling a second time.
                e.stopPropagation();
                toggle();
              }}
            >
              {open ? '▾' : '▸'}
            </button>
          ) : (
            <span className="twisty leaf" aria-hidden="true">
              •
            </span>
          )}
          <span
            className="label"
            title={title ?? (node.type ? `${node.name}  (${node.type})` : node.name)}
          >
            {node.name}
          </span>
          {showLevel && <span className={lvlClass}>{lvlText}</span>}
          {untracked !== undefined && <span className="lvl">{untracked}</span>}
          {exploreHref && (
            <a
              className="explore-link"
              href={exploreHref(path)}
              aria-label={`Explore ${node.name}`}
              // A separate link: following it never toggles the row.
              onClick={(e) => e.stopPropagation()}
            >
              Explore
            </a>
          )}
        </div>
        <div className="type" title={node.type ?? ''}>
          {node.type ?? ''}
        </div>
        <div className="rg" title={node.resource_group ?? ''}>
          {node.resource_group ?? ''}
        </div>
        <div className="amount">{fmtMoney(node.amount, currency)}</div>
        <div className="pct">{depth === 0 ? '' : fmtPct(node.pct)}</div>
      </div>
      {!hasChildren && leafDetail && (
        <div className="leaf-detail" style={{ paddingLeft: `${depth * 1.35 + 1}rem` }}>
          {leafDetail(node)}
        </div>
      )}
      {open && (
        <div className="children">
          {children.map((child) => (
            <TreeRow
              key={rowKey(child, key)}
              node={child}
              currency={currency}
              depth={depth + 1}
              parentKey={key}
              expanded={expanded}
              onToggle={onToggle}
              // The explorer's focus key (treeAdapter `toGeneric`), not the row key.
              path={[...path, nodeKey(child)]}
              {...(exploreHref ? { exploreHref } : {})}
              {...(leafDetail ? { leafDetail } : {})}
            />
          ))}
        </div>
      )}
    </div>
  );
}
