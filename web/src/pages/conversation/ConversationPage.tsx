import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { AlertTriangle, ArrowUp, ChevronRight, Clock, ListChecks, MonitorPlay, RotateCcw, Share2, Square } from "lucide-react";
import { config } from "@/config";
import { useAuth } from "@/auth/AuthContext";
import { PreviewPanel, previewEnvironment, ResizeHandle, usePreviewWidth } from "@/preview/PreviewPanel";
import { A2uiSurface } from "@/a2ui/Renderer";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { waitingOn } from "@/approvals/logic";
import type { ChatMessage, ChatPart } from "@/api/chat/types";
import { friendlyError } from "@/api/errors";
import { activeTurn, completedTurnEnds, endedBadly, type Entry, type ToolActivity } from "@/conversation/state";
import { useConversation } from "@/conversation/useConversation";
import { Markdown } from "@/a2ui/markdown";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { CATEGORY_LABEL, humanToolName, toolCategory } from "@/lib/tools";
import { Button, IconButton } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { ErrorBanner, Loading } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { ActivityPanel, StatusIcon } from "./ActivityPanel";
import { collapseRuns, newestRuns, targetOf } from "@/conversation/toolRuns";
import { takeFirstMessage } from "./firstMessage";
import { QuestionCard } from "./QuestionCard";
import { ShareDialog } from "./ShareDialog";
import { forkFromTurn } from "./tryAgain";
import { HandedOverCard, HandedToCard, useSessionHandoffs } from "./HandoffCard";
import { isHandoffTool } from "@/conversation/handoff";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { SurfaceStore } from "@/a2ui/store";
import { AppBoardCard } from "@/work/Board";
import { useBoard } from "@/work/useBoard";
import { useWorkspace } from "@/layout/Workspace";

function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (cb: () => void) => {
      const mq = window.matchMedia(query);
      mq.addEventListener("change", cb);
      return () => mq.removeEventListener("change", cb);
    },
    [query],
  );
  return useSyncExternalStore(subscribe, () => window.matchMedia(query).matches, () => false);
}

export function ConversationPage() {
  const { sessionId = "" } = useParams();
  const [search, setSearch] = useSearchParams();
  // A share link carries a token the A2A client sends as X-Share-Token.
  const shareToken = search.get("share");
  useEffect(() => {
    if (!shareToken) return;
    try {
      sessionStorage.setItem(`workbench.share.${sessionId}`, shareToken);
    } catch {
      /* storage unavailable */
    }
    search.delete("share");
    setSearch(search, { replace: true });
  }, [shareToken, sessionId, search, setSearch]);

  return <Conversation key={sessionId} sessionId={sessionId} />;
}

function Conversation({ sessionId }: { sessionId: string }) {
  const convo = useConversation(sessionId, config().defaultAgent);
  const { state, store } = convo;
  const navigate = useNavigate();
  const toast = useToast();
  const isNarrow = useMediaQuery("(max-width: 1023px)");
  // The step-by-step panel is detail a maker opens when curious and an
  // engineer wants beside the conversation from the start.
  const { mode } = useWorkspace();
  const [stepsChoice, setActivityOpen] = useState<boolean>();
  const activityOpen = stepsChoice ?? mode === "engineer";
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [shareOpen, setShareOpen] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewDrawer, setPreviewDrawer] = useState(false);
  const [previewWidth, setPreviewWidth] = usePreviewWidth();
  const { me } = useAuth();
  const [forking, setForking] = useState<string>();
  const [draft, setDraft] = useState("");
  const scrollRef = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const lastTop = useRef(0);
  useSyncExternalStore(store.subscribe, store.getVersion);

  // The first message, typed on Home, is sent once the conversation has loaded.
  const sentFirst = useRef(false);
  useEffect(() => {
    if (convo.loading || sentFirst.current) return;
    sentFirst.current = true;
    const first = takeFirstMessage(sessionId);
    if (first && state.entries.length === 0) void convo.send(first);
  }, [convo.loading, convo, sessionId, state.entries.length]);

  // Follow the conversation down while the reader is at the bottom — including
  // when a card grows after it loads, which is not a render of this component.
  useEffect(() => {
    const el = scrollRef.current;
    if (el && atBottom.current) el.scrollTop = el.scrollHeight;
  });
  useEffect(() => {
    const el = scrollRef.current;
    const content = el?.firstElementChild;
    if (!el || !content || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (atBottom.current) el.scrollTop = el.scrollHeight;
    });
    observer.observe(content);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const turn = activeTurn(state);
  const awaiting = state.awaiting;
  const turnEnds = useMemo(() => completedTurnEnds(state), [state]);
  const cardApprovals = store.approvalIds();
  const tools = useMemo(() => Object.values(state.tools), [state.tools]);
  const groups = useMemo(() => groupEntries(state.entries), [state.entries]);

  // A bot's session on a work item: where the item came from and went (P1.23).
  const handoffs = useSessionHandoffs(sessionId);
  const handoffGroup = useMemo(
    () => groups.findLastIndex((g) => g.type === "tools" && g.ids.some((id) => isHandoffTool(state.tools[id]?.name))),
    [groups, state.tools],
  );
  const handedTo = handoffs?.next ? <HandedToCard handoff={handoffs.next} workItemId={handoffs.workItemId} /> : undefined;

  // The app this conversation builds, and its work board: the board replaces
  // progress cards (ADR 0008). Until the app is registered, look again now and then.
  const [appFound, setAppFound] = useState(false);
  const app = useRpc(
    async (signal) => {
      const found = (await api.apps.listApps({}, { signal })).apps.find((a) => a.sessionId === sessionId) ?? null;
      setAppFound(!!found);
      return found;
    },
    [sessionId],
    { pollMs: appFound ? undefined : 5000 },
  );
  const appId = app.data?.id ?? "";
  // The same app's test version, for the preview panel.
  const previewApp = app.data ?? undefined;
  const hasPreview = !!previewEnvironment(previewApp);
  const appBoard = useBoard({ appId }, !!appId);
  const boardCard = appBoard.board?.goals.length ? <AppBoardCard appId={appId} appName={app.data?.name ?? ""} state={appBoard} /> : undefined;
  const boardSurface = boardCard ? firstProgressSurface(store, state.entries) : undefined;
  const pendingApproval =
    awaiting?.kind === "tool_approval"
      ? Object.values(convo.approvals).find((a) => a.taskId === awaiting.taskId && a.state === ApprovalState.PENDING)
      : undefined;

  const busy = convo.streaming || turn?.state === "working" || turn?.state === "submitted";
  // A turn that failed or was stopped says so, and offers the request again.
  const ended = !busy && !convo.loading ? endedBadly(state) : undefined;
  const announcement = useAnnouncement(state, busy, ended?.state);
  const blockedReason =
    awaiting?.kind === "ask_user"
      ? "Answer the question above to continue."
      : awaiting?.kind === "tool_approval"
        ? pendingApproval
          ? pendingApproval.callerMayDecide
            ? "Approve or refuse the step above to continue."
            : `Waiting on ${waitingOn(pendingApproval)} to approve the step above.`
          : "Waiting for an approval."
        : awaiting?.kind === "unknown"
          ? "The agent is waiting for something this app can't show. You can stop the turn and try again."
          : undefined;

  const submit = () => {
    if (!draft.trim() || busy || blockedReason) return;
    const text = draft;
    setDraft("");
    atBottom.current = true;
    void convo.send(text);
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      submit();
    }
  };

  const tryAgain = async (taskId: string) => {
    setForking(taskId);
    try {
      const id = await forkFromTurn(sessionId, taskId);
      toast("Started a new conversation from that point.", "success");
      navigate(`/c/${id}`);
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setForking(undefined);
    }
  };

  const title = convo.session?.name || "New conversation";
  const showPreview = !isNarrow && previewOpen && !!previewApp;
  const showPanel = !isNarrow && activityOpen && !showPreview;
  const runningCount = tools.filter((t) => t.status === "running").length;

  return (
    <div
      className={`convo ${showPanel ? "with-panel" : ""} ${showPreview ? "with-preview" : ""}`}
      style={showPreview ? ({ "--preview-w": `${previewWidth}px` } as CSSProperties) : undefined}
    >
      <div className="convo-main">
        <header className="convo-header">
          <nav aria-label="Breadcrumb" className="crumbs">
            <Link to="/">Home</Link>
            <ChevronRight size={14} aria-hidden />
          </nav>
          <h1 className="convo-title">{title}</h1>
          <div className="convo-actions">
            <Button size="sm" variant="ghost" icon={<Share2 size={16} />} onClick={() => setShareOpen(true)}>
              Share
            </Button>
            {previewApp && (hasPreview || previewOpen) && (
              <Button
                size="sm"
                variant={showPreview ? "secondary" : "ghost"}
                icon={<MonitorPlay size={16} />}
                aria-expanded={isNarrow ? previewDrawer : previewOpen}
                aria-controls="preview-panel"
                onClick={() => (isNarrow ? setPreviewDrawer(true) : setPreviewOpen((o) => !o))}
              >
                Preview
              </Button>
            )}
            <Button
              size="sm"
              variant={showPanel ? "secondary" : "ghost"}
              icon={<ListChecks size={16} />}
              aria-expanded={isNarrow ? drawerOpen : showPanel}
              aria-controls="activity-panel"
              onClick={() => {
                if (isNarrow) return setDrawerOpen(true);
                if (showPreview) {
                  setPreviewOpen(false);
                  setActivityOpen(true);
                } else setActivityOpen(!activityOpen);
              }}
            >
              Steps{runningCount > 0 ? ` (${runningCount})` : ""}
            </Button>
          </div>
        </header>

        <div
          className="timeline-scroll"
          ref={scrollRef}
          onScroll={(e) => {
            // Only the reader scrolling *up* unpins; content growing under a
            // programmatic scroll must not.
            const el = e.currentTarget;
            const near = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
            const movedUp = el.scrollTop < lastTop.current - 2;
            atBottom.current = near || (atBottom.current && !movedUp);
            lastTop.current = el.scrollTop;
          }}
        >
          {/* Screen readers hear one line per change, not every streamed word and step. */}
          <p className="sr-only" role="status">
            {announcement}
          </p>
          <div className="timeline" aria-busy={busy}>
            {convo.loading && <Loading label="Opening conversation" />}
            {convo.loadError && <ErrorBanner message={convo.loadError} />}
            {handoffs?.previous && (
              <div className="timeline-item">
                <HandedOverCard handoff={handoffs.previous} workItemId={handoffs.workItemId} />
              </div>
            )}
            {groups.map((group, index) => {
              const end = turnEnds.get(group.lastIndex);
              return (
                <div key={group.key} className="timeline-item">
                  {renderGroup(group, {
                    state,
                    store,
                    cardApprovals,
                    approvals: convo.approvals,
                    busy: busy || !!convo.streaming,
                    onAnswer: (request, answers) => {
                      atBottom.current = true;
                      return convo.answer(request, answers);
                    },
                    onApprovalSettled: (approval) => {
                      // The reader just acted: follow the agent as it carries on.
                      atBottom.current = true;
                      convo.onApprovalSettled(approval);
                    },
                    openActivity: () => (isNarrow ? setDrawerOpen(true) : setActivityOpen(true)),
                    boardCard,
                    boardSurface,
                  })}
                  {index === handoffGroup && handedTo}
                  {end && !busy && (
                    <div className="turn-end">
                      <Button size="sm" variant="ghost" icon={<RotateCcw size={14} />} busy={forking === end} onClick={() => void tryAgain(end)}>
                        Try again from here
                      </Button>
                    </div>
                  )}
                </div>
              );
            })}
            {handedTo && handoffGroup < 0 && !convo.loading && <div className="timeline-item">{handedTo}</div>}
            {boardCard && !boardSurface && <div className="timeline-item surface-wrap">{boardCard}</div>}
            {busy && !awaiting && (
              <div className="thinking" role="status">
                <span className="dots" aria-hidden>
                  <span />
                  <span />
                  <span />
                </span>
                <span>{runningCount > 0 ? `Working — ${humanToolName(tools.filter((t) => t.status === "running").at(-1)!.name).toLowerCase()}` : "Working…"}</span>
              </div>
            )}
            {ended && (
              <div className={`turn-stopped ${ended.state === "failed" ? "turn-failed" : ""}`} role={ended.state === "failed" ? "alert" : "status"}>
                {ended.state === "failed" ? <AlertTriangle size={18} aria-hidden /> : <Square size={16} aria-hidden />}
                <div className="turn-stopped-body">
                  <p className="turn-stopped-title">{ended.state === "failed" ? "The builder hit a problem and stopped." : "You stopped the builder."}</p>
                  <p className="muted">
                    {ended.state === "failed"
                      ? "Nothing you made was lost. You can ask for the same thing again, or tell the builder what to do differently."
                      : "Everything up to here is kept. Ask again, or tell the builder what to do instead."}
                  </p>
                </div>
                {ended.request && (
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={<RotateCcw size={14} />}
                    onClick={() => {
                      atBottom.current = true;
                      void convo.send(ended.request!);
                    }}
                  >
                    Try again
                  </Button>
                )}
              </div>
            )}
            {awaiting?.kind === "unknown" && (
              <div className="banner banner-info" role="status">
                <Clock size={18} aria-hidden />
                <span>{state.awaitingText || "The agent is waiting for input this app can't show."}</span>
              </div>
            )}
          </div>
        </div>

        <div className="composer-wrap">
          {convo.error && (
            <div className="composer-error">
              <ErrorBanner message={convo.error} onRetry={() => void convo.retry()} />
            </div>
          )}
          {blockedReason && (
            <p className="composer-note" role="status">
              <Clock size={14} aria-hidden /> {blockedReason}
            </p>
          )}
          <form
            className="composer"
            onSubmit={(e) => {
              e.preventDefault();
              submit();
            }}
          >
            <label htmlFor="composer-input" className="sr-only">
              Message the builder
            </label>
            <textarea
              id="composer-input"
              rows={1}
              className="composer-input"
              placeholder={blockedReason ? "Type now, send when the builder is ready" : "Ask for a change, or tell the builder more…"}
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={onKey}
            />
            {busy ? (
              <IconButton label="Stop" className="composer-btn stop" onClick={() => void convo.stop()}>
                <Square size={16} />
              </IconButton>
            ) : (
              <button type="submit" className="composer-btn" aria-label="Send" disabled={!draft.trim() || !!blockedReason}>
                <ArrowUp size={18} />
              </button>
            )}
          </form>
        </div>
      </div>

      {showPanel && (
        <aside id="activity-panel" className="activity-panel" aria-label="Steps">
          <div className="panel-head">
            <h2>Steps</h2>
          </div>
          <ActivityPanel tools={tools} />
        </aside>
      )}
      {showPreview && previewApp && (
        <aside id="preview-panel" className="preview-panel" aria-label="Preview">
          <ResizeHandle width={previewWidth} onResize={setPreviewWidth} />
          <PreviewPanel app={previewApp} onClose={() => setPreviewOpen(false)} />
        </aside>
      )}
      {isNarrow && (
        <Dialog open={drawerOpen} onClose={() => setDrawerOpen(false)} title="Steps" variant="drawer">
          <ActivityPanel tools={tools} />
        </Dialog>
      )}
      {isNarrow && previewApp && (
        <Dialog open={previewDrawer} onClose={() => setPreviewDrawer(false)} title={`Preview · ${previewApp.name}`} variant="drawer">
          <PreviewPanel app={previewApp} />
        </Dialog>
      )}
      <ShareDialog
        sessionId={sessionId}
        open={shareOpen}
        onClose={() => setShareOpen(false)}
        canShareWithCrew={!!convo.session && convo.session.creator === me?.person?.id}
      />
    </div>
  );
}

/**
 * One sentence for screen readers when the conversation changes hands: the
 * builder replied, needs an answer or an approval, or stopped.
 */
function useAnnouncement(state: ReturnType<typeof useConversation>["state"], busy: boolean, ended: "failed" | "canceled" | undefined): string {
  return useMemo(() => {
    if (ended === "failed") return "The builder hit a problem and stopped.";
    if (ended === "canceled") return "The builder was stopped.";
    if (state.awaiting?.kind === "ask_user") return "The builder has a question for you.";
    if (state.awaiting?.kind === "tool_approval") return "The builder is waiting for an approval.";
    if (busy) return "The builder is working.";
    for (let i = state.entries.length - 1; i >= 0; i -= 1) {
      const entry = state.entries[i]!;
      if (entry.kind !== "message") continue;
      const message = state.messages[entry.id];
      if (message?.role !== "agent") return "";
      const text = message.parts
        .map((p) => (p.kind === "text" && !p.thought ? p.text : ""))
        .join(" ")
        .trim();
      return text ? `The builder replied: ${text.length > 280 ? `${text.slice(0, 280)}…` : text}` : "The builder replied.";
    }
    return "";
  }, [state.awaiting, state.entries, state.messages, busy, ended]);
}

type Group =
  | { type: "tools"; key: string; ids: string[]; lastIndex: number }
  | { type: "entry"; key: string; entry: Entry; lastIndex: number };

/** Consecutive tool calls collapse into one compact row. */
function groupEntries(entries: Entry[]): Group[] {
  const groups: Group[] = [];
  entries.forEach((entry, index) => {
    const last = groups.at(-1);
    if (entry.kind === "tool") {
      if (last?.type === "tools") {
        last.ids.push(entry.id);
        last.lastIndex = index;
      } else groups.push({ type: "tools", key: `tools-${entry.id}`, ids: [entry.id], lastIndex: index });
      return;
    }
    const key =
      entry.kind === "message" ? `m-${entry.id}` : entry.kind === "surface" ? `s-${entry.surfaceId}` : entry.kind === "approval" ? `a-${entry.approvalId}` : `q-${entry.requestId}`;
    groups.push({ type: "entry", key, entry, lastIndex: index });
  });
  return groups;
}

interface RenderCtx {
  state: ReturnType<typeof useConversation>["state"];
  store: ReturnType<typeof useConversation>["store"];
  cardApprovals: Set<string>;
  approvals: ReturnType<typeof useConversation>["approvals"];
  busy: boolean;
  onAnswer: ReturnType<typeof useConversation>["answer"];
  onApprovalSettled: ReturnType<typeof useConversation>["onApprovalSettled"];
  openActivity: () => void;
  /** The app's work board, when it has one. */
  boardCard?: ReactNode;
  /** The surface whose progress card the board takes the place of. */
  boardSurface?: string;
}

/** The first surface in the timeline that draws a Progress card. */
function firstProgressSurface(store: SurfaceStore, entries: Entry[]): string | undefined {
  for (const e of entries) {
    if (e.kind !== "surface") continue;
    const surface = store.get(e.surfaceId);
    if (surface && !surface.deleted && Object.values(surface.components).some((c) => c.component === "Progress")) return e.surfaceId;
  }
  return undefined;
}

function renderGroup(group: Group, ctx: RenderCtx) {
  if (group.type === "tools") {
    const tools = group.ids.map((id) => ctx.state.tools[id]).filter((t): t is ToolActivity => !!t && toolCategory(t.name) !== "showed");
    if (tools.length === 0) return null;
    return <ToolSummary tools={tools} onOpen={ctx.openActivity} />;
  }
  const entry = group.entry;
  switch (entry.kind) {
    case "message": {
      const message = ctx.state.messages[entry.id];
      return message ? <MessageBubble message={message} /> : null;
    }
    case "surface":
      return (
        <div className="surface-wrap">
          <A2uiSurface
            store={ctx.store}
            surfaceId={entry.surfaceId}
            onApprovalSettled={ctx.onApprovalSettled}
            {...(ctx.boardCard ? { progress: entry.surfaceId === ctx.boardSurface ? ctx.boardCard : null } : {})}
          />
        </div>
      );
    case "approval": {
      // An ApprovalCard surface already draws this approval.
      if (ctx.cardApprovals.has(entry.approvalId)) return null;
      return <ApprovalPanel approvalId={entry.approvalId} initial={ctx.approvals[entry.approvalId]} onSettled={ctx.onApprovalSettled} />;
    }
    case "question": {
      const question = ctx.state.questions[entry.requestId];
      if (!question) return null;
      return <QuestionCard question={question} disabled={ctx.busy} onAnswer={(answers) => void ctx.onAnswer(question.request, answers)} />;
    }
  }
}

/** Rows shown in a step summary; earlier ones are counted and live in Steps. */
const SUMMARY_ROWS = 4;

function ToolSummary({ tools, onOpen }: { tools: ToolActivity[]; onOpen: () => void }) {
  const { shown, hidden } = newestRuns(collapseRuns(tools), SUMMARY_ROWS);
  return (
    <button type="button" className="tool-summary" onClick={onOpen}>
      <span className="sr-only">{tools.length === 1 ? "1 step" : `${tools.length} steps`}, show details in Steps: </span>
      {hidden > 0 && (
        <span className="tool-summary-more">
          {hidden === 1 ? "1 earlier step" : `${hidden} earlier steps`}
        </span>
      )}
      <ul>
        {shown.map(({ latest: t, count, earlierFailures }) => (
          <li key={t.id}>
            <StatusIcon status={t.status} />
            <span>
              <span className="muted">{t.status === "waiting" ? "Waiting for approval to" : CATEGORY_LABEL[toolCategory(t.name)]}</span>{" "}
              {humanToolName(t.name).toLowerCase()}
              {targetOf(t.args) && <code>{targetOf(t.args)}</code>}
            </span>
            {count > 1 && (
              <span className="tool-count" title={earlierFailures ? `${earlierFailures} of the earlier tries failed` : undefined}>
                ×{count}
              </span>
            )}
          </li>
        ))}
      </ul>
    </button>
  );
}

function MessageBubble({ message }: { message: ChatMessage }) {
  return (
    <div className={`msg msg-${message.role}`}>
      {message.role === "agent" && (
        <span className="msg-avatar" aria-hidden>
          W
        </span>
      )}
      <div className="msg-body">
        <span className="sr-only">{message.role === "user" ? "You said:" : "Builder:"}</span>
        {message.parts.map((part, i) => (
          <PartView key={i} part={part} />
        ))}
      </div>
    </div>
  );
}

function PartView({ part }: { part: ChatPart }) {
  switch (part.kind) {
    case "text":
      return part.thought ? (
        <details className="thought">
          <summary>Thinking</summary>
          <Markdown text={part.text} />
        </details>
      ) : (
        <Markdown text={part.text} />
      );
    case "file":
      return part.url ? (
        <a href={part.url} target="_blank" rel="noopener noreferrer" className="file-chip">
          {part.name}
        </a>
      ) : (
        <span className="file-chip">{part.name}</span>
      );
    case "ask_user":
      return (
        <div className="answer-record">
          {part.interaction.answers.map((a, i) => (
            <p key={i}>
              {part.interaction.questions[i]?.question && <span className="answer-q">{part.interaction.questions[i]!.question}</span>}
              {a.join(", ")}
            </p>
          ))}
        </div>
      );
    default:
      return null;
  }
}
