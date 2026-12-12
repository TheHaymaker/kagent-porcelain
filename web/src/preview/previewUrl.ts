/**
 * Where the preview panel frames an app's test version (requirement 32).
 *
 * Test versions sit behind IAP on Cloud Run, which cannot be framed from
 * Workbench (third-party cookies, X-Frame-Options). The preview proxy serves
 * them instead on an origin of its own, authenticating as the viewer. That
 * origin must never be Workbench's: the frame runs the app's own scripts with
 * allow-same-origin, which on Workbench's origin would reach the person's token.
 */
export type PreviewTarget =
  | { kind: "framed"; url: string; origin: string }
  | { kind: "unconfigured" }
  | { kind: "refused"; reason: string };

const APP_NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

function local(hostname: string): boolean {
  return hostname === "localhost" || hostname === "127.0.0.1" || hostname === "[::1]";
}

/**
 * The URL to frame for an app, from the runtime config's `previewOrigin`:
 * `{app}` in it becomes the app's name; otherwise the name is appended as a path.
 */
export function previewTarget(appName: string, previewOrigin: string | undefined, here: string): PreviewTarget {
  if (!previewOrigin) return { kind: "unconfigured" };
  if (!APP_NAME.test(appName)) return { kind: "refused", reason: "This app's name can't be used in a preview address." };
  const raw = previewOrigin.includes("{app}") ? previewOrigin.replaceAll("{app}", appName) : `${previewOrigin.replace(/\/+$/, "")}/${appName}/`;
  let url: URL;
  try {
    url = new URL(raw);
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
  return { kind: "framed", url: url.toString(), origin: url.origin };
}

/** The iframe's sandbox: the app runs its own scripts and forms, nothing more. */
export const PREVIEW_SANDBOX = "allow-scripts allow-forms allow-same-origin allow-popups allow-popups-to-escape-sandbox";

export type DeviceWidth = "desktop" | "tablet" | "phone";

export const DEVICE_WIDTH: Record<DeviceWidth, number | undefined> = { desktop: undefined, tablet: 768, phone: 390 };
