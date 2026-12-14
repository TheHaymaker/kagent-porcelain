import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { config } from "@/config";
import { EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { framableLink, previewTarget, type PreviewTarget } from "./previewUrl";

export interface PreviewLink {
  /** Whether this Workbench frames test versions at all, and from where. */
  target: PreviewTarget;
  /** The address to frame, once the API has answered. Each one works once: remount the frame only with a new one. */
  url: string | undefined;
  /** Why there is nothing to frame, in words for the person. */
  error: string | undefined;
  loading: boolean;
  /** Ask for a new link, which reloads the frame. */
  reload: () => void;
}

/**
 * The framable address of an app's test version, through the preview proxy.
 * A new one is asked for when the test version changes (a new deploy shows
 * up without pressing Reload) and on `reload`.
 */
export function usePreviewLink(app: App | undefined): PreviewLink {
  const target = previewTarget(app?.name ?? "", previewOrigin(), window.location.origin);
  const env = app?.environments.find((e) => e.name === EnvironmentName.PREVIEW);
  const enabled = !!app && !!env?.url && target.kind === "framed";
  const rpc = useRpc(async (signal) => (await api.apps.getPreviewLink({ appId: app!.id }, { signal })).url, [app?.id, env?.revision, env?.url], { enabled });
  if (!enabled || target.kind !== "framed") return { target, url: undefined, error: undefined, loading: false, reload: rpc.reload };
  const url = framableLink(rpc.data, target.origin);
  const error = rpc.error ?? (rpc.data && !url ? "The preview address Workbench returned is not on its preview origin." : undefined);
  return { target, url: error ? undefined : url, error, loading: rpc.loading, reload: rpc.reload };
}

/** A card can be drawn before the runtime config is there (in tests); that is the same as no preview proxy. */
function previewOrigin(): string | undefined {
  try {
    return config().previewOrigin;
  } catch {
    return undefined;
  }
}
