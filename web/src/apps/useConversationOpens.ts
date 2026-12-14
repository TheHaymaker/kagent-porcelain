import { Code, ConnectError } from "@connectrpc/connect";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";

/**
 * Whether the conversation that built an app still opens for this person:
 * it may have been removed, and someone else's is private to them.
 * `undefined` until known (and when there is no conversation to ask about).
 */
export function useConversationOpens(sessionId: string): boolean | undefined {
  const rpc = useRpc(
    async (signal) => {
      try {
        await api.sessions.getSession({ sessionId }, { signal });
        return true;
      } catch (err) {
        if (err instanceof ConnectError && (err.code === Code.NotFound || err.code === Code.PermissionDenied)) return false;
        throw err;
      }
    },
    [sessionId],
    { enabled: !!sessionId },
  );
  return sessionId ? rpc.data : undefined;
}
