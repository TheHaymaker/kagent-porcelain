/**
 * Where an app's test version is framed (requirement 32).
 *
 * Test versions sit behind IAP on Cloud Run, which cannot be framed from
 * Workbench (third-party cookies, X-Frame-Options). The preview proxy serves
 * them instead on an origin of its own. That origin must never be
 * Workbench's: the frame runs the app's own scripts with allow-same-origin,
 * which on Workbench's origin would reach the person's token.
 *
 * The address to frame comes from the API (AppService.GetPreviewLink), which
 * checks the person may use the app and signs a one-use ticket into it; this
 * module decides whether that address may be framed.
 */
export type PreviewTarget =
  | { kind: "framed"; origin: string }
  | { kind: "unconfigured" }
  | { kind: "refused"; reason: string };

const APP_NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

/** The path on the preview origin that trades a ticket for a session. */
export const PREVIEW_OPEN_PATH = "/_workbench/preview/open";

function local(hostname: string): boolean {
  return hostname === "localhost" || hostname === "127.0.0.1" || hostname === "[::1]";
}

/**
 * The origin an app's preview is framed from, from the runtime config's
 * `previewOrigin`: `{app}` in it becomes the app's name (one host per app);
 * without it every app shares the one host.
 */
export function previewTarget(appName: string, previewOrigin: string | undefined, here: string): PreviewTarget {
  if (!previewOrigin) return { kind: "unconfigured" };
  const perApp = previewOrigin.includes("{app}");
  if (perApp && !APP_NAME.test(appName)) return { kind: "refused", reason: "This app's name can't be used in a preview address." };
  let url: URL;
  try {
    url = new URL(previewOrigin.replaceAll("{app}", appName));
  } catch {
    return { kind: "refused", reason: "The preview address in this Workbench's settings is not a valid URL." };
  }
  if (url.protocol !== "https:" && !(url.protocol === "http:" && local(url.hostname))) {
    return { kind: "refused", reason: "Previews are only framed over HTTPS." };
  }
  if (url.username || url.password) return { kind: "refused", reason: "The preview address must not carry credentials." };
  let hereOrigin = "";
  try {
    hereOrigin = new URL(here).origin;
  } catch {
    /* no origin to compare */
  }
  if (url.origin === hereOrigin) {
    return { kind: "refused", reason: "The preview proxy must have an origin of its own; this one is Workbench's, so the test version is not framed." };
  }
  return { kind: "framed", origin: url.origin };
}

/**
 * The link the API returned, if it may be framed: on the preview origin the
 * runtime config names, at the proxy's open path. Anything else is refused,
 * so a wrong answer cannot put another site (or Workbench itself) in the frame.
 */
export function framableLink(link: string | undefined, origin: string): string | undefined {
  if (!link) return undefined;
  try {
    const url = new URL(link);
    return url.origin === origin && url.pathname === PREVIEW_OPEN_PATH && !url.username && !url.password ? url.toString() : undefined;
  } catch {
    return undefined;
  }
}

/** The iframe's sandbox: the app runs its own scripts and forms, nothing more. */
export const PREVIEW_SANDBOX = "allow-scripts allow-forms allow-same-origin allow-popups allow-popups-to-escape-sandbox";

export type DeviceWidth = "desktop" | "tablet" | "phone";

export const DEVICE_WIDTH: Record<DeviceWidth, number | undefined> = { desktop: undefined, tablet: 768, phone: 390 };
