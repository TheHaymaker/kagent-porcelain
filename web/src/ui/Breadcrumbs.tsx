import { Fragment } from "react";
import { Link } from "react-router";

export interface Crumb {
  label: string;
  /** Leave out for the current page, which is the last crumb. */
  to?: string;
}

/** A trail such as Board › goal › Dependencies (P2.25). The last crumb is the current page. */
export function Breadcrumbs({ items }: { items: Crumb[] }) {
  return (
    <nav aria-label="Breadcrumb" className="crumbs">
      <ol>
        {items.map((c, i) => {
          const last = i === items.length - 1;
          return (
            <Fragment key={`${i}-${c.label}`}>
              {i > 0 && (
                <li aria-hidden className="crumb-sep">
                  ›
                </li>
              )}
              <li>
                {c.to && !last ? (
                  <Link to={c.to}>{c.label}</Link>
                ) : (
                  <span aria-current={last ? "page" : undefined}>{c.label}</span>
                )}
              </li>
            </Fragment>
          );
        })}
      </ol>
    </nav>
  );
}
