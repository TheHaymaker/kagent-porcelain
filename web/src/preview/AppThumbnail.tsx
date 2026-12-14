/**
 * A small live picture of an app's test version, drawn through the preview
 * proxy like the preview panel.
 *
 * The proxy keeps one session per host. Where every app shares the one
 * preview host (the runtime config's `previewOrigin` has no `{app}`), a
 * browser can show one app at a time, so a list shows one thumbnail at a
 * time: `live` says which, and the others offer a button (`onShow`). Where
 * each app has its own host, every thumbnail can be live at once.
 */
import { Eye } from "lucide-react";
import { config } from "@/config";
import { EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { safeHttpsUrl } from "@/lib/format";
import { usePreviewLink } from "./usePreviewLink";

/** How this Workbench frames test versions: not at all, one host for every app, or a host per app. */
export function previewHosts(): "none" | "shared" | "per-app" {
  let origin: string | undefined;
  try {
    origin = config().previewOrigin;
  } catch {
    origin = undefined;
  }
  if (!origin) return "none";
  return origin.includes("{app}") ? "per-app" : "shared";
}

export function AppThumbnail({ app, live, onShow, size = "sm" }: { app: App; live: boolean; onShow?: () => void; size?: "sm" | "lg" }) {
  const hasPreview = !!safeHttpsUrl(app.environments.find((e) => e.name === EnvironmentName.PREVIEW)?.url);
  if (previewHosts() === "none" || !hasPreview) return null;
  return (
    <div className={`app-thumb app-thumb-${size}`}>
      {live ? (
        <LiveThumbnail app={app} />
      ) : (
        <button type="button" className="app-thumb-show" onClick={onShow} aria-label={`Show a preview of ${app.name}`}>
          <Eye size={16} aria-hidden />
          <span>Show preview</span>
        </button>
      )}
    </div>
  );
}

function LiveThumbnail({ app }: { app: App }) {
  const link = usePreviewLink(app);
  if (link.target.kind !== "framed" || link.error) {
    return <p className="app-thumb-note muted small">The preview can't be drawn here.</p>;
  }
  if (!link.url) {
    return (
      <p className="app-thumb-note muted small" role="status">
        Opening the preview…
      </p>
    );
  }
  return (
    <iframe
      key={link.url}
      src={link.url}
      title={`Preview of ${app.name}`}
      sandbox="allow-scripts allow-same-origin"
      referrerPolicy="no-referrer"
      loading="lazy"
      tabIndex={-1}
      aria-hidden
    />
  );
}
