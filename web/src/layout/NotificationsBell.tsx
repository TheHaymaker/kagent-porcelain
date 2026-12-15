import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { useNavigate } from "react-router";
import { Bell, CheckCheck } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { Notification } from "@/gen/workbench/v1/notifications_pb";
import { Button } from "@/ui/Button";
import { EmptyState } from "@/ui/States";
import { RelativeTime } from "@/ui/RelativeTime";

const WIDTH = 380;
const EDGE = 12;
const GAP = 8;

/**
 * Where the panel goes, in viewport coordinates. It is drawn over the page,
 * not inside whatever holds the bell: the rail scrolls, and a panel inside it
 * was cut to the rail's width. Beside the rail it opens to the rail's right,
 * growing up from the bell; under the phone's top bar it hangs below the bell.
 */
export function panelPlace(bell: DOMRect, rail: DOMRect | undefined, viewport: { width: number; height: number }): CSSProperties {
  const width = Math.min(WIDTH, viewport.width - 2 * EDGE);
  const clampLeft = (left: number) => Math.max(EDGE, Math.min(left, viewport.width - width - EDGE));
  if (rail) {
    const bottom = Math.max(EDGE, viewport.height - bell.bottom);
    return { left: clampLeft(rail.right + GAP), bottom, width, maxHeight: Math.round(Math.min(viewport.height * 0.7, viewport.height - bottom - EDGE)) };
  }
  const top = bell.bottom + GAP;
  return { left: clampLeft(bell.right - width), top, width, maxHeight: Math.round(Math.min(viewport.height * 0.7, viewport.height - top - EDGE)) };
}

export function NotificationsBell() {
  const [open, setOpen] = useState(false);
  const [place, setPlace] = useState<CSSProperties>();
  const navigate = useNavigate();
  const ref = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const rpc = useRpc(async (signal) => api.notifications.listNotifications({ page: { pageSize: 20 } }, { signal }), [], { pollMs: 20000 });
  const unread = rpc.data?.unreadCount ?? 0;

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (!ref.current?.contains(t) && !panel.current?.contains(t)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      setOpen(false);
      ref.current?.querySelector("button")?.focus();
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  // Placed before paint, and again when the window changes size.
  useLayoutEffect(() => {
    if (!open) return;
    const at = () => {
      const bell = ref.current;
      if (!bell) return;
      setPlace(panelPlace(bell.getBoundingClientRect(), bell.closest(".sidebar")?.getBoundingClientRect(), { width: window.innerWidth, height: window.innerHeight }));
    };
    at();
    window.addEventListener("resize", at);
    return () => window.removeEventListener("resize", at);
  }, [open]);

  // The panel is outside the bell in the document, so the keyboard is taken to it.
  useEffect(() => {
    if (open) panel.current?.focus();
  }, [open]);

  const openItem = async (n: Notification) => {
    if (!n.read) {
      await api.notifications.markRead({ ids: [n.id] }).catch(() => undefined);
      rpc.reload();
    }
    setOpen(false);
    if (n.link.startsWith("/")) navigate(n.link);
  };

  return (
    <div className="bell" ref={ref}>
      <button
        type="button"
        className="icon-btn"
        aria-label={unread ? `Notifications, ${unread} unread` : "Notifications"}
        aria-expanded={open}
        aria-haspopup="true"
        onClick={() => setOpen((o) => !o)}
      >
        <Bell size={20} aria-hidden />
        {unread > 0 && <span className="bell-dot">{unread > 9 ? "9+" : unread}</span>}
      </button>
      {open &&
        createPortal(
          <div className="popover" role="region" aria-label="Notifications" ref={panel} tabIndex={-1} style={place}>
            <div className="popover-head">
              <strong>Notifications</strong>
              {unread > 0 && (
                <Button
                  size="sm"
                  variant="ghost"
                  icon={<CheckCheck size={16} />}
                  onClick={async () => {
                    await api.notifications.markRead({ all: true });
                    rpc.reload();
                  }}
                >
                  Mark all read
                </Button>
              )}
            </div>
            {rpc.data && rpc.data.notifications.length === 0 && <EmptyState title="You're all caught up" />}
            <ul className="notif-list">
              {rpc.data?.notifications.map((n) => (
                <li key={n.id}>
                  <button type="button" className={`notif ${n.read ? "" : "is-unread"}`} onClick={() => void openItem(n)}>
                    {!n.read && <span className="notif-dot" aria-label="Unread" />}
                    <span className="notif-title">{n.title}</span>
                    <span className="notif-body">{n.body}</span>
                    <span className="notif-time"><RelativeTime at={n.createdAt} /></span>
                  </button>
                </li>
              ))}
            </ul>
          </div>,
          document.body,
        )}
    </div>
  );
}
