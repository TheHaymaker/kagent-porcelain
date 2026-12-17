import { Navigate, useLocation } from "react-router";

/** The path of a renamed screen: `from` swapped for `to`, keeping the rest, the query and the hash. */
export function renamedPath(pathname: string, from: string, to: string): string {
  if (pathname !== from && !pathname.startsWith(from + "/")) return to;
  return to + pathname.slice(from.length);
}

/** Sends an old URL to the screen's new name, e.g. /work-items/42?x=1 → /inbox/42?x=1. */
export function Renamed({ from, to }: { from: string; to: string }) {
  const { pathname, search, hash } = useLocation();
  return <Navigate to={renamedPath(pathname, from, to) + search + hash} replace />;
}
