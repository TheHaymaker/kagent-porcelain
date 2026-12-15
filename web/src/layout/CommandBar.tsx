import { useEffect, useId, useMemo, useState, type KeyboardEvent } from "react";
import { useNavigate } from "react-router";
import { Search } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { SearchResultKind, type SearchResult } from "@/gen/workbench/v1/search_pb";
import { Dialog } from "@/ui/Dialog";
import type { NavItem } from "./AppShell";
import { useWorkspace } from "./Workspace";

/** One row of the command bar: a page, or something the search found. */
interface Hit {
  key: string;
  group: string;
  title: string;
  detail?: string;
  to: string;
}

const GROUP: Record<SearchResultKind, string> = {
  [SearchResultKind.UNSPECIFIED]: "Other",
  [SearchResultKind.GOAL]: "Goals",
  [SearchResultKind.BOT]: "Bots",
  [SearchResultKind.LIBRARY_ENTRY]: "Library",
};

function hitFor(r: SearchResult): Hit {
  const to =
    r.kind === SearchResultKind.GOAL
      ? `/board?goal=${encodeURIComponent(r.id)}`
      : r.kind === SearchResultKind.BOT
        ? `/bots/${encodeURIComponent(r.id)}`
        : `/library/${encodeURIComponent(r.id)}`;
  return { key: `${r.kind}:${r.id}`, group: GROUP[r.kind], title: r.title, detail: r.detail, to };
}

/** Ctrl+K on Windows and Linux, Cmd+K on a Mac. */
export function isSearchShortcut(e: { key: string; metaKey: boolean; ctrlKey: boolean; altKey: boolean; shiftKey: boolean }): boolean {
  return e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey;
}

const DEBOUNCE_MS = 150;

/**
 * Search and Cmd+K (P2.21). It opens from the rail's Search button or the
 * shortcut, matches the pages in the rail (already filtered by role and
 * mode), the person's own conversations and the things they made as they
 * type, and asks SearchService for goals, bots and Library entries in the
 * crew they're working in. Maker mode leaves out
 * bots and the Library, as it leaves out their pages. Arrows move, Enter
 * opens, Esc closes.
 */
export function CommandBar({ pages, compact = false }: { pages: NavItem[]; compact?: boolean }) {
  const [open, setOpen] = useState(false);

  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (!isSearchShortcut(e)) return;
      e.preventDefault();
      setOpen(true);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);
  return (
    <>
      <button type="button" className={compact ? "icon-btn search-trigger-compact" : "search-trigger"} onClick={() => setOpen(true)} aria-label="Search" aria-keyshortcuts="Control+K Meta+K">
        <Search size={16} aria-hidden />
        {!compact && (
          <>
            <span className="search-trigger-label">Search</span>
            <kbd className="search-trigger-kbd" aria-hidden>
              {mac ? "⌘K" : "Ctrl K"}
            </kbd>
          </>
        )}
      </button>
      <Dialog open={open} onClose={() => setOpen(false)} title="Search">
        {open && <Palette pages={pages} onDone={() => setOpen(false)} />}
      </Dialog>
    </>
  );
}

function Palette({ pages, onDone }: { pages: NavItem[]; onDone: () => void }) {
  const navigate = useNavigate();
  const { crewId, crews, mode } = useWorkspace();
  const [query, setQuery] = useState("");
  const [found, setFound] = useState<{ query: string; hits: Hit[] } | null>(null);
  const [failed, setFailed] = useState(false);
  const [active, setActive] = useState(0);
  const listId = useId();
  const crewName = crews.find((c) => c.id === crewId)?.name;
  const q = query.trim().toLowerCase();

  // A person's own conversations and the things they made, fetched once per
  // opening and matched here: SearchService does not cover them. If either
  // list fails, the rest of search still works.
  const own = useRpc(async (signal) => {
    const [sessions, apps] = await Promise.all([
      api.sessions.listSessions({ page: { limit: 50 } }, { signal }).then((r) => r.sessions, () => []),
      api.apps.listApps({}, { signal }).then((r) => r.apps, () => []),
    ]);
    return { sessions, apps };
  }, []);


  useEffect(() => {
    if (!q) {
      setFound(null);
      setFailed(false);
      return;
    }
    const ctl = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const res = await api.search.search({ query: q, crewId }, { signal: ctl.signal });
        const hits = res.results
          .filter((r) => mode === "engineer" || r.kind === SearchResultKind.GOAL)
          .map(hitFor);
        setFound({ query: q, hits });
        setFailed(false);
      } catch {
        if (!ctl.signal.aborted) setFailed(true);
      }
    }, DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctl.abort();
    };
  }, [q, crewId, mode]);

  const hits = useMemo(() => {
    const pageHits: Hit[] = pages
      .filter((p) => !q || p.label.toLowerCase().includes(q))
      .map((p) => ({ key: `page:${p.to}`, group: "Pages", title: p.label, to: p.to }));
    const ownHits: Hit[] = !q
      ? []
      : [
          ...(own.data?.sessions ?? [])
            .filter((s) => (s.name ?? "").toLowerCase().includes(q))
            .slice(0, 6)
            .map((s) => ({ key: `c:${s.id}`, group: "Conversations", title: s.name || "Untitled conversation", to: `/c/${encodeURIComponent(s.id)}` })),
          ...(own.data?.apps ?? [])
            .filter((a) => `${a.name} ${a.description}`.toLowerCase().includes(q))
            .slice(0, 6)
            .map((a) => ({ key: `a:${a.id}`, group: "Made", title: a.name, detail: a.description || undefined, to: `/made/${encodeURIComponent(a.id)}` })),
        ];
    return [...pageHits, ...ownHits, ...(found && found.query === q ? found.hits : [])];
  }, [pages, q, found, own.data]);
  const searching = !!q && !failed && (!found || found.query !== q);

  useEffect(() => setActive(0), [q]);
  const current = Math.min(active, Math.max(hits.length - 1, 0));

  const go = (hit: Hit | undefined) => {
    if (!hit) return;
    onDone();
    navigate(hit.to);
  };

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActive((current + 1) % Math.max(hits.length, 1));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActive((current - 1 + hits.length) % Math.max(hits.length, 1));
    } else if (e.key === "Escape") {
      e.preventDefault();
      onDone();
    } else if (e.key === "Enter") {
      e.preventDefault();
      go(hits[current]);
    }
  };

  const optionId = (i: number) => `${listId}-${i}`;
  let lastGroup = "";
  return (
    <div className="palette">
      <input
        data-autofocus
        className="input palette-input"
        type="search"
        role="combobox"
        aria-label={mode === "maker" ? "Search pages, conversations, things you made and goals" : "Search pages, conversations, apps, goals, bots and the Library"}
        aria-expanded={hits.length > 0}
        aria-controls={listId}
        aria-activedescendant={hits.length > 0 ? optionId(current) : undefined}
        aria-autocomplete="list"
        placeholder={mode === "maker" ? "Search conversations, things you made, goals" : "Search conversations, apps, goals, bots, the Library"}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        onKeyDown={onKeyDown}
      />
      <p className="palette-scope">
        {crewName ? (
          <>
            Searching <strong>{crewName}</strong>
            {mode === "maker" ? " in Maker mode" : ""}
          </>
        ) : (
          "Searching everything you can see"
        )}
      </p>
      {hits.length > 0 ? (
        <ul id={listId} role="listbox" className="palette-list" aria-label="Results">
          {hits.map((hit, i) => {
            const heading = hit.group !== lastGroup ? hit.group : "";
            lastGroup = hit.group;
            return (
              <li key={hit.key} role="presentation">
                {heading && (
                  <div className="palette-group" aria-hidden>
                    {heading}
                  </div>
                )}
                {/* Focus stays in the input, which names the active option (aria-activedescendant) and handles the keys. */}
                {/* eslint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/interactive-supports-focus */}
                <div
                  id={optionId(i)}
                  role="option"
                  aria-selected={i === current}
                  className="palette-option"
                  onMouseMove={() => setActive(i)}
                  onClick={() => go(hit)}
                >
                  <span className="palette-title">{hit.title}</span>
                  {hit.detail && <span className="palette-detail">{hit.detail}</span>}
                  <span className="sr-only">, {hit.group}</span>
                </div>
              </li>
            );
          })}
        </ul>
      ) : (
        !searching &&
        q && (
          <p className="palette-empty" role="status">
            {failed ? "Search isn't working right now. Pages still match as you type." : `Nothing matches “${query.trim()}”.`}
          </p>
        )
      )}
      {searching && (
        <p className="palette-status" role="status">
          Searching…
        </p>
      )}
    </div>
  );
}
