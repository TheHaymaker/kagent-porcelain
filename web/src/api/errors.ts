import { Code, ConnectError } from "@connectrpc/connect";
import { isStartingError } from "./starting";

/** For a call that never reached Workbench: the browser is offline or the network dropped. */
export const NETWORK_ERROR = "We couldn't reach Workbench. Check your connection and try again.";
/** For a failure on Workbench's side, or one we can't name. */
export const SERVER_ERROR = "Something went wrong on our side. Try again in a moment.";
const NOT_ON = "This isn't turned on in this Workbench yet. The platform team can enable it.";
/** The server's planner and builder agents (work.phaseAgents) aren't named in its configuration. */
export const BUILDER_NOT_SET_UP = "Planning with the builder isn't set up in this Workbench yet. A platform engineer can set it up.";

/** Whether the server refused because its builder agents aren't set up, which it says by naming the config key. */
export function isBuilderNotSetUp(error: unknown): boolean {
  return error instanceof ConnectError && /work\.phaseAgents|builder phase template/i.test(error.rawMessage);
}

/**
 * Whether a failure means the request never got through: the browser's own
 * wording for a failed fetch ("Failed to fetch" in Chrome, "NetworkError when
 * attempting to fetch resource." in Firefox, "Load failed" in Safari) or a
 * browser that knows it is offline.
 */
export function isNetworkError(error: unknown): boolean {
  if (typeof navigator !== "undefined" && navigator.onLine === false) return true;
  const message = error instanceof ConnectError ? error.rawMessage : error instanceof Error ? error.message : "";
  return /failed to fetch|networkerror|network error|load failed|fetch failed|network connection was lost|ERR_NETWORK|ERR_INTERNET_DISCONNECTED/i.test(message);
}

/** A sentence a non-engineer can act on, for any failed call. */
export function friendlyError(error: unknown): string {
  if (isStartingError(error))
    return "Workbench is starting up after a quiet spell. This takes about 3 to 5 minutes; the page will continue on its own.";
  // A configuration key means nothing to the person who sees it.
  if (isBuilderNotSetUp(error)) return BUILDER_NOT_SET_UP;
  if (error instanceof ConnectError) {
    switch (error.code) {
      case Code.Unauthenticated:
        return "Your sign-in has expired. Please sign in again.";
      case Code.PermissionDenied:
        // The server says who may do it instead; keep that when it does.
        return plain(error.rawMessage) || "You don't have permission to do that.";
      case Code.NotFound:
        return "We couldn't find that. It may have been removed.";
      case Code.FailedPrecondition:
        return plain(error.rawMessage) || "That can't be done right now.";
      case Code.ResourceExhausted:
        return plain(error.rawMessage) || "You've reached a spending limit, so this is paused. Your crew's maintainers or the platform team can raise it.";
      case Code.Unimplemented:
        return NOT_ON;
      case Code.Unavailable:
        // The server, or the proxy in front of it, answered, so the connection is fine: something behind it is off or busy.
        if (/not (enabled|configured|running)|is off\b|turned off/i.test(error.rawMessage)) return NOT_ON;
        return isNetworkError(error) ? NETWORK_ERROR : SERVER_ERROR;
      case Code.Unknown:
        // A fetch that failed arrives as Unknown with the browser's wording; anything else is a fault we can't name.
        return isNetworkError(error) ? NETWORK_ERROR : SERVER_ERROR;
      case Code.Internal:
      case Code.DataLoss:
        return SERVER_ERROR;
      case Code.Canceled:
        return "Stopped.";
      default:
        return plain(error.rawMessage) || SERVER_ERROR;
    }
  }
  if (isNetworkError(error)) return NETWORK_ERROR;
  // A runtime fault in the page, such as "Cannot read properties of undefined", is ours too.
  if (error instanceof TypeError || error instanceof RangeError || error instanceof ReferenceError || error instanceof SyntaxError) return SERVER_ERROR;
  // Other errors carry a sentence the app wrote for a person.
  if (error instanceof Error) return plain(error.message) || SERVER_ERROR;
  return SERVER_ERROR;
}

/**
 * A server message as it may be shown: text written for a person passes;
 * database and runtime wording (constraint names, SQL states, stack frames)
 * does not, and the caller's own sentence is used instead.
 */
export function plain(message: string): string {
  const text = message.trim();
  if (!text) return "";
  if (/SQLSTATE|violates \w+ constraint|duplicate key|pq:|pgx|goroutine|panic:|\bat \S+\.go:\d+|rpc error:/i.test(text)) return "";
  return text;
}

export function isAbort(error: unknown): boolean {
  return (
    (error instanceof DOMException && error.name === "AbortError") ||
    (error instanceof ConnectError && error.code === Code.Canceled)
  );
}
