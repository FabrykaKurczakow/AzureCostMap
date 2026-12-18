export interface Crumb {
  label: string;
  /** Codec-built `#/explore/...` hash; null for the current crumb. */
  href: string | null;
  /** The crumb's formatted amount, shown after its name (the graph's crumbs). */
  amount?: string;
}

export interface ExploreBreadcrumbProps {
  crumbs: Crumb[];
  /**
   * A static hierarchy label before the crumbs ("Containment"). With it, crumbs
   * are separated by " / " and every crumb is a node; without it the first crumb names the
   * hierarchy ("Cost tree").
   */
  label?: string;
  /** Right-aligned key hint ("Esc · select parent"). */
  hint?: string;
}

/**
 * The focus path. A crumb sets that ancestor's hash (never `history.back()`). Names are untrusted:
 * React text inside `<bdi>`.
 */
export function ExploreBreadcrumb({
  crumbs,
  label,
  hint,
}: ExploreBreadcrumbProps): React.JSX.Element {
  return (
    <div className="crumbs-row">
      <nav className={label === undefined ? 'crumbs' : 'crumbs labelled'} aria-label="Breadcrumb">
        <ol>
          {label !== undefined && <li className="crumb-label">{label}</li>}
          {crumbs.map((c, i) => (
            // The href is unique per depth even when names repeat (unknown → unknown); only the
            // current crumb has none.
            <li key={c.href ?? 'current'}>
              {label !== undefined && i > 0 && (
                <span className="crumb-sep" aria-hidden="true">
                  /
                </span>
              )}
              {c.href === null ? (
                <span aria-current="page">
                  <bdi>{c.label}</bdi>
                </span>
              ) : (
                <a href={c.href}>
                  <bdi>{c.label}</bdi>
                </a>
              )}
              {c.amount !== undefined && <span className="crumb-amount">{c.amount}</span>}
            </li>
          ))}
        </ol>
      </nav>
      {hint !== undefined && <span className="crumbs-hint">{hint}</span>}
    </div>
  );
}
