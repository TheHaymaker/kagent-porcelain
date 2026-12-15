/**
 * The preview card (P2.20): a small live thumbnail of an app's preview or
 * production site, with a link to open it. The address, version and when it
 * changed come from the AppService by appId; the agent only names the app, so
 * it cannot point the thumbnail at another site.
 *
 * A test version sits behind a sign-in that refuses to be framed, so where
 * this Workbench has a preview proxy the thumbnail is drawn through it, like
 * the preview panel. Without one (and for production) the site's own address
 * is framed, which works for sites that allow it.
 */
import { Link as RouterLink } from "react-router";
import { ExternalLink } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { useWorkspace } from "@/layout/Workspace";
import { APP_STATUS_LABEL, APP_STATUS_TONE, relativeTime, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { usePreviewLink } from "@/preview/usePreviewLink";
import { ErrorBanner, Skeleton } from "@/ui/States";
import "./preview.css";

export type PreviewEnvironment = "preview" | "production";

export function PreviewCardView({ appId, environment, title }: { appId: string; environment: PreviewEnvironment; title: string }) {
  const rpc = useRpc(async (signal) => (await api.apps.getApp({ id: appId }, { signal })).app, [appId], { pollMs: 15000 });
  const app = rpc.data;
  const want = environment === "production" ? EnvironmentName.PRODUCTION : EnvironmentName.PREVIEW;
  const env = app?.environments.find((e) => e.name === want);
  const url = safeHttpsUrl(env?.url);
  const link = usePreviewLink(environment === "preview" ? app : undefined);
  const proxied = environment === "preview" && link.target.kind === "framed";
  const frameUrl = proxied ? link.url : url;
  const name = app?.name || title || appId;
  const where = environment === "production" ? "Live version" : "Test version";
  // Maker mode leaves the version hash off the card.
  const maker = useWorkspace().mode === "maker";
  const revision = maker ? "" : env?.revision;

  if (!app) {
    if (rpc.error) return <ErrorBanner message={`Couldn't load the ${where.toLowerCase()} of ${title || "this app"}. ${rpc.error}`} onRetry={rpc.reload} />;
    return (
      <div className="a2-preview" aria-busy>
        <Skeleton lines={3} />
      </div>
    );
  }

  return (
    <div className="a2-preview">
      <div className="a2-preview-frame">
        {url && frameUrl ? (
          <iframe
            key={frameUrl}
            src={frameUrl}
            title={`${where} of ${name}`}
            sandbox="allow-scripts allow-same-origin"
            referrerPolicy="no-referrer"
            loading="lazy"
            tabIndex={-1}
            aria-hidden
          />
        ) : url && proxied ? (
          <p className="a2-preview-empty muted small" role={link.error ? undefined : "status"}>
            {link.error ? "The test version can't be drawn here. Open it instead." : "Opening the test version…"}
          </p>
        ) : (
          <p className="a2-preview-empty muted small">
            {environment === "production" ? "Not live yet." : "No test version yet. It shows here once the builder puts one up."}
          </p>
        )}
      </div>
      <div className="a2-preview-body">
        <div className="a2-preview-head">
          <RouterLink to={`/apps/${encodeURIComponent(appId)}`} className="a2-preview-name">
            {name}
          </RouterLink>
          <Badge tone={environment === "production" ? "warning" : "info"}>{where}</Badge>
          <Badge tone={APP_STATUS_TONE[app.status]}>{APP_STATUS_LABEL[app.status]}</Badge>
        </div>
        {env && (revision || env.updatedAt) && (
          <p className="muted small">
            {revision && <>Version {revision}</>}
            {revision && env.updatedAt && " · "}
            {env.updatedAt && <>updated {relativeTime(env.updatedAt)}</>}
          </p>
        )}
        {url && (
          <a className="btn btn-primary btn-sm" href={url} target="_blank" rel="noopener noreferrer">
            <span>{environment === "production" ? "Open the live version" : "Open the test version"}</span>
            <ExternalLink size={14} aria-hidden />
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        )}
      </div>
    </div>
  );
}
