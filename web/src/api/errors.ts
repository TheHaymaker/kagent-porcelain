import { Code, ConnectError } from "@connectrpc/connect";
import { isStartingError } from "./starting";

/** A sentence a non-engineer can act on, for any failed call. */
export function friendlyError(error: unknown): string {
  if (isStartingError(error))
    return "Workbench is starting up after a quiet spell. This takes about 3 to 5 minutes; the page will continue on its own.";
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
        return "This isn't turned on in this Workbench yet. The platform team can enable it.";
      case Code.Unavailable:
        // The server answered, so the connection is fine: something behind it is off or busy.
        if (/not (enabled|configured|running)|is off\b|turned off/i.test(error.rawMessage)) return "This isn't turned on in this Workbench yet. The platform team can enable it.";
        return "We couldn't reach Workbench. Check your connection and try again.";
      case Code.Unknown:
        return "We couldn't reach Workbench. Check your connection and try again.";
      case Code.Canceled:
        return "Stopped.";
      default:
        return plain(error.rawMessage) || "Something went wrong.";
    }
  }
  if (error instanceof Error) return error.message;
  return "Something went wrong.";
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
