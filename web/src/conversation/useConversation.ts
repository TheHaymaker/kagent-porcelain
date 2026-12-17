/**
 * Drives one conversation: loads its history, surfaces and approvals, streams
 * turns, answers questions, and re-attaches to a turn once an approval resumes it.
 *
 * Approvals are never answered here. A tool-approval pause makes this hook
 * fetch ApprovalService.ListSessionApprovals; the approval cards decide through
 * ApprovalService.Decide and poll; when one settles, this hook follows the task
 * (A2A SubscribeToTask) to watch the agent carry on.
 */
import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";
import { api } from "@/api/clients";
import { chatClient } from "@/api/chat/a2aChatClient";
import {
  answerText,
  askUserAnswer,
  type PendingRequest,
} from "@/api/chat/hitl";
import type { ChatConversationRef, ChatEvent } from "@/api/chat/types";
import { friendlyError, isAbort } from "@/api/errors";
import { a2uiFromPart, a2uiFromSurface, isWorkbenchShow } from "@/a2ui/extract";
import { SurfaceStore } from "@/a2ui/store";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { ApprovalState, type Approval } from "@/gen/workbench/v1/approvals_pb";
import type { Session } from "@/gen/kagent/api/v1/sessions_pb";
import { newRequestId } from "@/lib/format";
import { activeTurn, conversationReducer, initialConversation } from "./state";
import { decidedPauseTask } from "./follow";

export function useConversation(sessionId: string, fallbackAgent: string) {
  const [state, dispatch] = useReducer(
    conversationReducer,
    initialConversation,
  );
  const store = useMemo(() => new SurfaceStore(), []);
  const [session, setSession] = useState<Session>();
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string>();
  const [streaming, setStreaming] = useState(false);
  const [error, setError] = useState<string>();
  // The last send got no reply: its stream failed before the turn ended.
  const [replyFailed, setReplyFailed] = useState(false);
  const [approvals, setApprovals] = useState<Record<string, Approval>>({});
  const streamRef = useRef<AbortController | undefined>(undefined);
  const followingRef = useRef(new Set<string>());
  // refreshApprovals runs before follow exists (follow -> run -> refreshApprovals),
  // so it reaches follow and the latest state through refs.
  const followRef = useRef<(taskId: string) => void>(() => {});
  const stateRef = useRef(state);
  useEffect(() => {
    stateRef.current = state;
  }, [state]);
  const mounted = useRef(true);
  // Which step put up the composer's error, so Try again can redo it.
  const failedStep = useRef<"approvals" | "stop" | undefined>(undefined);

  const agent = session?.agent?.ref
    ? `${session.agent.ref.namespace}/${session.agent.ref.name}`
    : fallbackAgent;
  const conversation: ChatConversationRef = useMemo(
    () => ({ id: sessionId, agent }),
    [sessionId, agent],
  );
  const conversationRef = useRef(conversation);
  conversationRef.current = conversation;

  const applySurfaces = useCallback(
    (event: ChatEvent) => {
      if (event.type !== "message") return;
      for (const part of event.message.parts) {
        const messages = a2uiFromPart(part);
        if (messages.length) store.apply(messages);
      }
    },
    [store],
  );

  // Cards an agent showed this turn, as the server stored them. The stream
  // does not always carry a workbench_show result's cards (runtimes differ
  // in how much of the MCP result they keep), so a card can be stored but
  // missing from the page until a reload (walkthrough, 15 Dec 2026: the
  // Concierge's GoalCard). New ones are added where the page would put them
  // on a reload.
  const refreshSurfaces = useCallback(async () => {
    try {
      const response = await api.components.listSurfaces({ sessionId });
      if (!mounted.current) return;
      const fresh = response.surfaces.filter((s) => !store.get(s.surfaceId));
      if (fresh.length === 0) return;
      for (const surface of fresh) store.apply(a2uiFromSurface(surface));
      dispatch({
        type: "surfaces",
        surfaces: fresh.map((s) => ({ surfaceId: s.surfaceId, taskId: s.taskId || undefined })),
      });
    } catch {
      /* the next turn, or a reload, tries again */
    }
  }, [sessionId, store]);

  const refreshApprovals = useCallback(async () => {
    try {
      const response = await api.approvals.listSessionApprovals({ sessionId });
      if (!mounted.current) return;
      // A failed look for approvals is over once one works, the poll's included.
      if (failedStep.current === "approvals") {
        failedStep.current = undefined;
        setError(undefined);
      }
      setApprovals((prev) => {
        const next = { ...prev };
        for (const a of response.approvals) next[a.id] = a;
        return next;
      });
      dispatch({
        type: "approvals",
        approvals: response.approvals.map((a) => ({
          id: a.id,
          taskId: a.taskId,
          createdAt: a.createdAt
            ? timestampDate(a.createdAt).toISOString()
            : undefined,
        })),
      });
      // A tool approval can be decided without this page: a remembered
      // answer, an approver elsewhere, the Approvals page. When the decided
      // approval is for the very calls the turn is paused on, follow the
      // task so the conversation sees it resume (if the decision has not
      // reached it yet, the next poll tries again). Only then: a turn paused
      // on a question, or on calls whose approval is still open, is left
      // alone, or the page would re-follow it every poll.
      const taskId = decidedPauseTask(stateRef.current, response.approvals);
      if (taskId) followRef.current(taskId);
    } catch (err) {
      if (!isAbort(err)) {
        failedStep.current = "approvals";
        setError(friendlyError(err));
      }
    }
  }, [sessionId]);

  const run = useCallback(
    async (events: AsyncIterable<ChatEvent>, controller: AbortController) => {
      streamRef.current = controller;
      setStreaming(true);
      setError(undefined);
      failedStep.current = undefined;
      setReplyFailed(false);
      try {
        for await (const event of events) {
          if (controller.signal.aborted) break;
          applySurfaces(event);
          dispatch({ type: "event", event });
          if (showsCards(event)) void refreshSurfaces();
          // Any pause may be a tool approval; the stream does not always say so.
          if (event.type === "status" && event.state === "input_required")
            void refreshApprovals();
        }
      } catch (err) {
        if (!isAbort(err) && !controller.signal.aborted) {
          setError(friendlyError(err));
          setReplyFailed(true);
        }
      } finally {
        if (streamRef.current === controller) {
          streamRef.current = undefined;
          if (mounted.current) setStreaming(false);
        }
        if (!controller.signal.aborted) void refreshSurfaces();
      }
    },
    [applySurfaces, refreshApprovals, refreshSurfaces],
  );

  /** Watches a task that is running (or was just resumed) to its next stop. */
  const follow = useCallback(
    async (taskId: string) => {
      if (followingRef.current.has(taskId) || streamRef.current) return;
      followingRef.current.add(taskId);
      const controller = new AbortController();
      try {
        await run(
          chatClient().follow(
            conversationRef.current,
            taskId,
            controller.signal,
          ),
          controller,
        );
      } finally {
        followingRef.current.delete(taskId);
      }
    },
    [run],
  );

  useEffect(() => {
    followRef.current = (taskId) => void follow(taskId);
  }, [follow]);

  // Load everything the server already knows about this conversation.
  useEffect(() => {
    mounted.current = true;
    let cancelled = false;
    const controller = new AbortController();
    (async () => {
      setLoading(true);
      setLoadError(undefined);
      try {
        const sessionResponse = await api.sessions
          .getSession({ sessionId }, { signal: controller.signal })
          .catch(() => undefined);
        if (cancelled) return;
        if (sessionResponse?.session) setSession(sessionResponse.session);
        const ref = sessionResponse?.session?.agent?.ref;
        const conv = {
          id: sessionId,
          agent: ref ? `${ref.namespace}/${ref.name}` : fallbackAgent,
        };
        const [history, surfaces] = await Promise.all([
          chatClient().history(conv, { signal: controller.signal }),
          api.components
            .listSurfaces({ sessionId }, { signal: controller.signal })
            .catch(() => undefined),
        ]);
        if (cancelled) return;
        for (const message of history.messages) {
          for (const part of message.parts) {
            const messages = a2uiFromPart(part);
            if (messages.length) store.apply(messages);
          }
        }
        dispatch({ type: "history", history });
        if (surfaces) {
          for (const surface of surfaces.surfaces)
            store.apply(a2uiFromSurface(surface));
          dispatch({
            type: "surfaces",
            surfaces: surfaces.surfaces.map((s) => ({
              surfaceId: s.surfaceId,
              taskId: s.taskId || undefined,
            })),
          });
        }
        await refreshApprovals();
        // A turn still running when the page opened is followed live.
        const last = history.turns.at(-1);
        if (last && (last.state === "working" || last.state === "submitted"))
          void follow(last.taskId);
      } catch (err) {
        if (!cancelled && !isAbort(err)) setLoadError(friendlyError(err));
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
      mounted.current = false;
      controller.abort();
      streamRef.current?.abort();
      streamRef.current = undefined;
    };
  }, [sessionId, fallbackAgent, store, refreshApprovals, follow]);

  /**
   * Sends a message. `again` sends one the conversation already shows (a
   * reply that never came, tried again), so it is not drawn a second time.
   */
  const send = useCallback(
    async (text: string, options: { again?: boolean } = {}) => {
      const trimmed = text.trim();
      if (!trimmed || streamRef.current) return;
      const messageId = newRequestId();
      if (!options.again)
        dispatch({
          type: "local-user",
          message: {
            id: messageId,
            role: "user",
            parts: [{ kind: "text", text: trimmed }],
            createdAt: new Date().toISOString(),
          },
        });
      const controller = new AbortController();
      await run(
        chatClient().send({
          conversation: conversationRef.current,
          text: trimmed,
          messageId,
          signal: controller.signal,
        }),
        controller,
      );
    },
    [run],
  );

  /** ask_user questions are answered by the requester directly, in the same task. */
  const answer = useCallback(
    async (
      request: Extract<PendingRequest, { kind: "ask_user" }>,
      answers: string[][],
    ) => {
      if (streamRef.current) return;
      const text = answerText(answers);
      const messageId = newRequestId();
      dispatch({
        type: "answered",
        requestId: request.requestId,
        answers,
        messageId,
      });
      const controller = new AbortController();
      await run(
        chatClient().send({
          conversation: conversationRef.current,
          text,
          messageId,
          taskId: request.taskId,
          hitl: askUserAnswer(request.requestId, answers),
          signal: controller.signal,
        }),
        controller,
      );
    },
    [run],
  );

  const stop = useCallback(async () => {
    const turn = activeTurn(state);
    streamRef.current?.abort();
    if (turn) {
      try {
        await chatClient().cancel(conversationRef.current, turn.taskId);
        dispatch({ type: "turn", taskId: turn.taskId, state: "canceled" });
      } catch (err) {
        failedStep.current = "stop";
        setError(friendlyError(err));
      }
    }
  }, [state]);

  /**
   * Try again on the composer's error: redoes the step that failed (a Stop
   * the server didn't take, or the look for approvals), not only hides it.
   */
  const retryError = useCallback(async () => {
    const step = failedStep.current;
    failedStep.current = undefined;
    setError(undefined);
    if (step === "stop") await stop();
    else await refreshApprovals();
  }, [stop, refreshApprovals]);

  // While a turn is running or parked, look for new approvals every few
  // seconds. A resumed task's stream does not always report its next pause,
  // and without this the conversation would sit on "working" while the
  // approval waited only in the Approvals queue.
  const turnActive = activeTurn(state) !== undefined;
  useEffect(() => {
    if (!turnActive || loading) return;
    const timer = window.setInterval(() => void refreshApprovals(), 4000);
    return () => window.clearInterval(timer);
  }, [turnActive, loading, refreshApprovals]);

  /** An approval card saw its approval decided: the agent resumes, so follow the task. */
  const onApprovalSettled = useCallback(
    (approval: Approval | string) => {
      const record =
        typeof approval === "string" ? approvals[approval] : approval;
      if (typeof approval !== "string")
        setApprovals((prev) => ({ ...prev, [approval.id]: approval }));
      const taskId = record?.taskId || state.awaiting?.taskId;
      if (!taskId) return;
      if (record && record.state === ApprovalState.SUPERSEDED) return;
      void follow(taskId);
    },
    [approvals, follow, state.awaiting],
  );

  return {
    state,
    store,
    session,
    agent,
    loading,
    loadError,
    streaming,
    error,
    replyFailed,
    approvals,
    send,
    answer,
    stop,
    onApprovalSettled,
    retryError,
    dismissError: () => {
      setError(undefined);
      setReplyFailed(false);
    },
  };
}

/** Whether an event carries the result of an agent's workbench_show call. */
function showsCards(event: ChatEvent): boolean {
  return (
    event.type === "message" &&
    event.message.parts.some((p) => p.kind === "data" && p.dataKind === "tool_result" && isWorkbenchShow(p.data.name))
  );
}
