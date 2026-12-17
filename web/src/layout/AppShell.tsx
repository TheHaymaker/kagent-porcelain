import { Fragment, useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { Link, NavLink, useLocation } from "react-router";
import { HelpCircle, LogOut, Menu, Moon, Plus, Sun, X } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { InboxView } from "@/gen/workbench/v1/approvals_pb";
import { personName } from "@/lib/format";
import { setHowItWorks } from "@/lib/howItWorks";
import { readTheme, setTheme, type Theme } from "@/lib/theme";
import { IconButton } from "@/ui/Button";
import { CommandBar } from "./CommandBar";
import { NotificationsBell } from "./NotificationsBell";
import { MODE_HINT, useWorkspace, WorkspaceProvider, type Mode } from "./Workspace";
import { ErrorBoundary } from "@/ui/ErrorBoundary";
import { Tooltip } from "@/ui/Tooltip";

/**
 * Who sees an entry: everyone, or crew members, platform engineers and
 * auditors (crews, the Library, the Inbox). Everyone sees the lessons that
 * apply to them. Hiding is for clarity only: the server enforces access.
 */
type Audience = "all" | "crews";

export interface NavItem {
  to: string;
  label: string;
  badge?: boolean;
  audience?: Audience;
  /** Left out of the rail in Maker mode (the design's engineer pages). Still reachable by link. */
  engineer?: boolean;
}

/**
 * The rail, in the design set's three groups (P2.13). No nav icons, and no
 * Flows item: workflows live under Crews › crew › Routing.
 */
export const NAV_GROUPS: NavItem[][] = [
  [
    { to: "/approvals", label: "Approvals", badge: true },
    { to: "/made", label: "Made" },
    { to: "/board", label: "Board" },
    { to: "/inbox", label: "Inbox", audience: "crews", engineer: true },
  ],
  [
    { to: "/bots", label: "Bots", engineer: true },
    { to: "/integrations", label: "Integrations", audience: "crews", engineer: true },
    { to: "/crews", label: "Crews", audience: "crews", engineer: true },
    { to: "/library", label: "Library", audience: "crews", engineer: true },
    { to: "/lessons", label: "Lessons", engineer: true },
    { to: "/schedules", label: "Schedules", engineer: true },
  ],
  [
    { to: "/audit", label: "Activity" },
    { to: "/usage", label: "Usage", engineer: true },
    { to: "/access", label: "Editor and terminal", engineer: true },
    { to: "/settings", label: "Settings" },
  ],
];

const PHONE = "(max-width: 760px)";

function useMedia(query: string): boolean {
  return useSyncExternalStore(
    (onChange) => {
      if (typeof window.matchMedia !== "function") return () => {};
      const mq = window.matchMedia(query);
      mq.addEventListener("change", onChange);
      return () => mq.removeEventListener("change", onChange);
    },
    () => typeof window.matchMedia === "function" && window.matchMedia(query).matches,
    () => false,
  );
}

export function AppShell({ children }: { children: ReactNode }) {
  return (
    <WorkspaceProvider>
      <Shell>{children}</Shell>
    </WorkspaceProvider>
  );
}

/** The crew switcher and Maker/Engineer mode, under the wordmark (P2.22). */
function WorkspaceControls() {
  const { crewId, crews, mode, setCrew, setMode } = useWorkspace();
  return (
    <div className="rail-workspace">
      {crews.length > 0 && (
        <div className="rail-crew-field">
          <label className="rail-label" htmlFor="crew-switcher">
            Crew
          </label>
          {/* Tooltips here open above their control: the rail scrolls, and what is below gets clicked next. */}
          <Tooltip block text="The team whose bots, budget and approvers you're using.">
            {(hint) => (
              <select id="crew-switcher" className="input select rail-crew" aria-label="Crew you're working in" value={crewId} aria-describedby={hint} onChange={(e) => setCrew(e.target.value)}>
                {crews.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </select>
            )}
          </Tooltip>
        </div>
      )}
      <Tooltip block text={MODE_HINT}>
        {(hint) => (
          <div className="mode-toggle" role="group" aria-label="Mode">
            {(["maker", "engineer"] as Mode[]).map((m) => (
              <button key={m} type="button" className="mode-btn" aria-pressed={mode === m} aria-describedby={hint} onClick={() => setMode(m)}>
                {m === "maker" ? "Maker" : "Engineer"}
              </button>
            ))}
          </div>
        )}
      </Tooltip>
    </div>
  );
}

function Shell({ children }: { children: ReactNode }) {
  const [menuOpen, setMenuOpen] = useState(false);
  const location = useLocation();
  const phone = useMedia(PHONE);
  const { me, signOut } = useAuth();
  // Light by default; dark is a setting kept in this browser (design v2.1).
  const [theme, setThemeState] = useState<Theme>(() => readTheme());
  const toggleTheme = () => {
    const next: Theme = theme === "dark" ? "light" : "dark";
    setTheme(next);
    setThemeState(next);
  };
  const toDecide = useRpc(
    async (signal) => (await api.approvals.listInbox({ view: InboxView.TO_DECIDE }, { signal })).approvals.length,
    [location.pathname],
    { pollMs: 30000 },
  );
  const { auditor } = abilities(me);
  const { mode } = useWorkspace();
  // Crew members see their crews' Inbox; the server enforces it either way.
  const inCrew = useRpc(async (signal) => (await api.crews.listCrews({ mine: true }, { signal })).crews.length > 0, [], { enabled: !!me && !auditor });
  const groups = NAV_GROUPS.map((group) =>
    group.filter((item) => (item.audience !== "crews" || auditor || inCrew.data) && (mode === "engineer" || !item.engineer)),
  ).filter((g) => g.length > 0);
  const pages: NavItem[] = [{ to: "/", label: "New goal" }, ...groups.flat()];
  const waiting = toDecide.data ?? 0;
  const name = me?.person ? personName(me.person) : "";

  useEffect(() => setMenuOpen(false), [location.pathname]);

  // Each page names the tab after its heading, and moving between pages puts
  // the keyboard and screen reader at the top of the new one.
  const mainRef = useRef<HTMLElement>(null);
  const firstPage = useRef(true);
  useEffect(() => {
    const main = mainRef.current;
    if (!main) return;
    const name = () => {
      // A page whose heading is a greeting names its tab with data-tab-title instead.
      const h1 = main.querySelector("h1");
      const heading = (h1?.getAttribute("data-tab-title") ?? h1?.textContent)?.trim();
      document.title = heading ? `${heading} · Workbench` : "Workbench";
    };
    name();
    // Detail pages get their heading once their data arrives.
    const observer = typeof MutationObserver === "undefined" ? undefined : new MutationObserver(name);
    observer?.observe(main, { childList: true, subtree: true, characterData: true });
    if (firstPage.current) firstPage.current = false;
    else {
      // Leave focus alone when the control just used is still on the page
      // (a tab, a list row that opens a detail beside it).
      const active = document.activeElement;
      if (!active || active === document.body || !main.contains(active)) main.focus({ preventScroll: true });
    }
    return () => observer?.disconnect();
  }, [location.pathname]);

  // The phone menu is a modal: Escape closes it, Tab stays inside it, and
  // focus goes back to the button that opened it.
  const drawerRef = useRef<HTMLDivElement>(null);
  const drawerOpen = phone && menuOpen;
  useEffect(() => {
    if (!drawerOpen) return;
    const opener = document.querySelector<HTMLElement>(".menu-btn");
    const openedOn = window.location.pathname;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        setMenuOpen(false);
        return;
      }
      if (e.key !== "Tab" || !drawerRef.current) return;
      const stops = [...drawerRef.current.querySelectorAll<HTMLElement>("a[href], button:not([disabled]), select, input, [tabindex]:not([tabindex='-1'])")].filter(
        (el) => el.offsetParent !== null || el === document.activeElement,
      );
      const first = stops[0];
      const last = stops.at(-1);
      if (!first || !last) return;
      const inside = drawerRef.current.contains(document.activeElement);
      if (e.shiftKey && (document.activeElement === first || !inside)) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && (document.activeElement === last || !inside)) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      // Closed without going anywhere: back to the button. Went to another
      // page: to the top of that page.
      if (window.location.pathname === openedOn) opener?.focus();
      else document.getElementById("main")?.focus({ preventScroll: true });
    };
  }, [drawerOpen]);

  const brand = (
    <NavLink to="/" className="brand" aria-label="Workbench home">
      <span className="brand-mark" aria-hidden>
        W
      </span>
      <span className="brand-name">Workbench</span>
    </NavLink>
  );

  const nav = (
    <nav aria-label="Main" className="nav">
      <NavLink to="/" end className="nav-new">
        <Plus size={18} aria-hidden />
        <span>New goal</span>
      </NavLink>
      {groups.map((group, i) => (
        <Fragment key={i}>
          {i > 0 && <hr className="nav-divider" />}
          <ul>
            {group.map((item) => (
              <li key={item.to}>
                <NavLink to={item.to} className="nav-link">
                  <span>{item.label}</span>
                  {item.badge && waiting > 0 && (
                    <span className="nav-badge">
                      <span aria-hidden>{waiting}</span>
                      <span className="sr-only">, {waiting} waiting for you</span>
                    </span>
                  )}
                </NavLink>
              </li>
            ))}
          </ul>
        </Fragment>
      ))}
    </nav>
  );

  // Opens the four steps on New goal again, even after the person hid them there.
  const help = (
    <Link
      to="/"
      state={{ howItWorks: true }}
      className="rail-help"
      onClick={() => {
        setHowItWorks("shown");
        setMenuOpen(false);
      }}
    >
      <HelpCircle size={16} aria-hidden />
      How Workbench works
    </Link>
  );

  const account = (
    <div className="rail-account">
      <div className="me" title={me?.person?.email}>
        <span className="avatar" aria-hidden>
          {initials(name)}
        </span>
        <span className="me-name">{name}</span>
      </div>
      <span className="rail-account-actions">
        <IconButton label="Dark theme" aria-pressed={theme === "dark"} onClick={toggleTheme}>
          {theme === "dark" ? <Sun size={18} aria-hidden /> : <Moon size={18} aria-hidden />}
        </IconButton>
        <IconButton label="Sign out" onClick={() => void signOut()}>
          <LogOut size={18} aria-hidden />
        </IconButton>
      </span>
    </div>
  );

  return (
    <div className="shell">
      <a href="#main" className="skip-link">
        Skip to content
      </a>
      {phone ? (
        <header className="topbar">
          <IconButton label="Open menu" className="menu-btn" onClick={() => setMenuOpen(true)} aria-expanded={menuOpen}>
            <Menu size={20} />
          </IconButton>
          {brand}
          <div className="topbar-right">
            <CommandBar pages={pages} compact />
            <NotificationsBell />
          </div>
        </header>
      ) : (
        <aside className="sidebar">
          <div className="rail-brand">{brand}</div>
          <WorkspaceControls />
          <CommandBar pages={pages} />
          {nav}
          <div className="rail-foot">
            {help}
            <NotificationsBell />
            {account}
          </div>
        </aside>
      )}
      {phone && menuOpen && (
        <div className="mobile-nav" role="dialog" aria-modal="true" aria-label="Menu">
          {/* A pointer shortcut only: the keyboard closes the menu with Escape or the Close button. */}
          <div className="mobile-nav-backdrop" aria-hidden="true" onClick={() => setMenuOpen(false)} />
          <div className="mobile-nav-panel" ref={drawerRef}>
            <div className="mobile-nav-head">
              <span className="brand-name">Workbench</span>
              <IconButton label="Close menu" onClick={() => setMenuOpen(false)} autoFocus>
                <X size={20} />
              </IconButton>
            </div>
            <WorkspaceControls />
            {nav}
            <div className="rail-foot">
              {help}
              {account}
            </div>
          </div>
        </div>
      )}
      <main id="main" className="main" tabIndex={-1} ref={mainRef}>
        {/* A page that breaks leaves the rail in place, and resets when the person moves on. */}
        <ErrorBoundary resetKey={location.pathname}>{children}</ErrorBoundary>
      </main>
    </div>
  );
}

function initials(name: string): string {
  return name
    .split(/\s+/)
    .map((w) => w[0] ?? "")
    .join("")
    .slice(0, 2)
    .toUpperCase();
}
