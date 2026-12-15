/**
 * The prompt typed on Home, handed to the conversation page that sends it.
 * It is kept in session storage as well as in memory, so a reload between
 * Home and the conversation's first load does not lose what the person typed.
 */
const queued = new Map<string, string>();
const key = (sessionId: string) => `workbench.first.${sessionId}`;

export function queueFirstMessage(sessionId: string, text: string): void {
  queued.set(sessionId, text);
  try {
    window.sessionStorage.setItem(key(sessionId), text);
  } catch {
    /* storage unavailable: the in-memory copy still serves this page */
  }
}

/** Reads the queued prompt without removing it. */
export function peekFirstMessage(sessionId: string): string | undefined {
  const text = queued.get(sessionId);
  if (text !== undefined) return text;
  try {
    return window.sessionStorage.getItem(key(sessionId)) ?? undefined;
  } catch {
    return undefined;
  }
}

/** Removes the queued prompt: call once it has been handed to the conversation. */
export function takeFirstMessage(sessionId: string): string | undefined {
  const text = peekFirstMessage(sessionId);
  queued.delete(sessionId);
  try {
    window.sessionStorage.removeItem(key(sessionId));
  } catch {
    /* storage unavailable */
  }
  return text;
}
