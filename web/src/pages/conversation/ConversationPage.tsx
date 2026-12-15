import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { ArrowUp, ChevronRight, Clock, ListChecks, MonitorPlay, RotateCcw, Share2 } from "lucide-react";
import { config } from "@/config";
import { useAuth } from "@/auth/AuthContext";
import { PreviewPanel, previewEnvironment, ResizeHandle, usePreviewWidth } from "@/preview/PreviewPanel";
import { A2uiSurface } from "@/a2ui/Renderer";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { waitingOn } from "@/approvals/logic";
import type { ChatMessage, ChatPart } from "@/api/chat/types";
import { friendlyError } from "@/api/errors";
import { activeTurn, completedTurnEnds, type Entry, type ToolActivity } from "@/conversation/state";
import { useConversation } from "@/conversation/useConversation";
import { ComposerContext } from "@/conversation/composer";
import { Markdown } from "@/a2ui/markdown";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { CATEGORY_LABEL, humanToolName, plainStep, toolCategory } from "@/lib/tools";
import { useWorkspace } from "@/layout/Workspace";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { ErrorBanner, Loading } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { ActivityPanel, StatusIcon } from "./ActivityPanel";
import { collapseRuns, newestRuns, targetOf } from "@/conversation/toolRuns";
import { clearComposerHint, useComposerHint } from "@/conversation/composerHint";
import { peekFirstMessage, takeFirstMessage } from "./firstMessage";
import { QuestionCard } from "./QuestionCard";
import { agentLabel, lastUserText, ReplyFailed, ReplyStopped, ReplyWorking, useReplyAnnouncement, type AgentLabel, type ReplyOutcome } from "./Reply";
import { ShareDialog } from "./ShareDialog";
import { forkFromTurn } from "./tryAgain";
import { HandedOverCard, HandedToCard, useSessionHandoffs } from "./HandoffCard";
import { isHandoffTool } from "@/conversation/handoff";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import type { SurfaceStore } from "@/a2ui/store";
import { AppBoardCard } from "@/work/Board";
import { useBoard } from "@/work/useBoard";
import { conversationGoalId } from "@/conversation/goal";
import { GoalBoard, GoalCrumbs, GoalHeaderStatus, useChatGoal } from "./GoalInChat";
import { designerImageOf, inlineImageSrc } from "@/conversation/images";
import { ChatImage, DesignerImage } from "./ChatImage";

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
  // Maker mode keeps the Steps panel closed until it is asked for; Engineer mode opens it.
  const { mode } = useWorkspace();
  const maker = mode === "maker";
  const [activityChoice, setActivityOpen] = useState<boolean>();
  const activityOpen = activityChoice ?? !maker;
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [shareOpen, setShareOpen] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewDrawer, setPreviewDrawer] = useState(false);
  const [previewWidth, setPreviewWidth] = usePreviewWidth();
  const { me } = useAuth();
  const [forking, setForking] = useState<string>();
  const [draft, setDraft] = useState("");
  // The person pressed Stop on the reply now ending.
  const [stopped, setStopped] = useState(false);
  const scrollRef = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const lastTop = useRef(0);
  useSyncExternalStore(store.subscribe, store.getVersion);

  // The first message, typed on Home, is sent once the conversation has
  // loaded. It is kept until then, so a reload before that does not lose it;
  // a conversation that already has messages got it, and it is dropped.
  const sentFirst = useRef(false);
  useEffect(() => {
    if (convo.loading || sentFirst.current) return;
    sentFirst.current = true;
    const first = peekFirstMessage(sessionId);
    if (first && state.entries.length === 0) void convo.send(first);
    takeFirstMessage(sessionId);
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
  const cardApprovals = store.approvalIds(state.entries.flatMap((e) => (e.kind === "surface" ? [e.surfaceId] : [])));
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
  // The goal this conversation follows (P2.15): the one its latest Goal or
  // Board card names. Its board sits above the chat, so the app's own board
  // card is not drawn a second time below.
  const goalId = conversationGoalId(store, state.entries) ?? "";
  const chatGoal = useChatGoal(goalId);
  const appBoard = useBoard({ appId }, !!appId && !goalId);
  const boardCard =
    !goalId && appBoard.board?.goals.length ? <AppBoardCard appId={appId} appName={app.data?.name ?? ""} state={appBoard} /> : undefined;
  const boardSurface = boardCard ? firstProgressSurface(store, state.entries) : undefined;
  const pendingApproval =
    awaiting?.kind === "tool_approval"
      ? Object.values(convo.approvals).find((a) => a.taskId === awaiting.taskId && a.state === ApprovalState.PENDING)
      : undefined;

  // Who the conversation is with.
  const who = useMemo(() => agentLabel(convo.agent), [convo.agent]);
  const busy = convo.streaming || turn?.state === "working" || turn?.state === "submitted";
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
          ? `The ${who.concierge ? "Concierge" : "builder"} needs something this page can't show. Stop it and ask again.`
          : undefined;

  // A card's "Ask the builder what happened" puts its question in the box,
  // for the person to send. Offered only while the box takes a message.
  const ask = useCallback((text: string) => {
    setDraft(text);
    document.getElementById("composer-input")?.focus();
  }, []);
  const askWhileOpen = blockedReason ? undefined : ask;

  // How its latest reply ended: said once to screen readers when the agent
  // stops (P2.14), never per token.
  const lastTurn = state.turns[state.turnOrder.at(-1) ?? ""];
  const failed = !busy && !awaiting && (convo.replyFailed || lastTurn === "failed");
  // Stopped here, in another tab or by the server: said either way, with the request offered again.
  const canceled = !busy && !awaiting && !failed && !convo.loading && lastTurn === "canceled";
  const outcome: ReplyOutcome = failed
    ? "failed"
    : stopped || canceled
      ? "stopped"
      : awaiting?.kind === "ask_user"
        ? "question"
        : awaiting?.kind === "tool_approval"
          ? "approval"
          : "replied";
  const announcement = useReplyAnnouncement(busy, who.name, outcome);
  const retryText = failed || canceled ? lastUserText(state) : undefined;
  const workingOn = tools.filter((t) => t.status === "running").at(-1);

  // What a card's button asked the person to say here (Adjust, Ask for a change), until they send or leave.
  const composerHint = useComposerHint();
  useEffect(() => clearComposerHint, []);
  const submit = () => {
    if (!draft.trim() || busy || blockedReason) return;
    const text = draft;
    setDraft("");
    clearComposerHint();
    setStopped(false);
    atBottom.current = true;
    void convo.send(text);
  };
  const retry = () => {
    if (!retryText || busy) return;
    setStopped(false);
    atBottom.current = true;
    void convo.send(retryText, { again: true });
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

  const title = chatGoal?.goal?.title || convo.session?.name || "New conversation";
  const showPreview = !isNarrow && previewOpen && !!previewApp;
  const showPanel = !isNarrow && activityOpen && !showPreview;
  const runningCount = tools.filter((t) => t.status === "running").length;

  return (
    <ComposerContext.Provider value={askWhileOpen}>
      <div
        className={`convo ${showPanel ? "with-panel" : ""} ${showPreview ? "with-preview" : ""}`}
        style={showPreview ? ({ "--preview-w": `${previewWidth}px` } as CSSProperties) : undefined}
      >
        <div className="convo-main">
          <header className={`convo-header ${chatGoal ? "has-goal" : ""}`}>
            {chatGoal ? (
              <GoalCrumbs goal={chatGoal} />
            ) : (
              <nav aria-label="Breadcrumb" className="crumbs">
                <Link to="/">Home</Link>
                <ChevronRight size={14} aria-hidden />
              </nav>
            )}
            <h1 className="convo-title">{title}</h1>
            {chatGoal && <GoalHeaderStatus goal={chatGoal} />}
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
            {/* Not a live region: a reply arrives token by token. The status below speaks once, when it ends. */}
            <div className="timeline" aria-busy={busy}>
              {convo.loading && <Loading label="Opening conversation" />}
              {convo.loadError && <ErrorBanner message={convo.loadError} />}
              {chatGoal && <GoalBoard goal={chatGoal} />}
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
                      who,
                      onAnswer: (request, answers) => {
                        setStopped(false);
                        atBottom.current = true;
                        return convo.answer(request, answers);
                      },
                      onApprovalSettled: (approval) => {
                        // The reader just acted: follow the agent as it carries on.
                        atBottom.current = true;
                        convo.onApprovalSettled(approval);
                      },
                      openActivity: () => (isNarrow ? setDrawerOpen(true) : setActivityOpen(true)),
                      plain: maker,
                      boardCard,
                      boardSurface,
                    })}
                    {index === handoffGroup && handedTo}
                    {end && !busy && (
                      <div className="turn-end">
                        <Button
                          size="sm"
                          variant="ghost"
                          icon={<RotateCcw size={14} />}
                          busy={forking === end}
                          title="Opens a new conversation that continues from this point. This one stays as it is."
                          onClick={() => void tryAgain(end)}
                        >
                          Start over from here
                        </Button>
                      </div>
                    )}
                  </div>
                );
              })}
              {handedTo && handoffGroup < 0 && !convo.loading && <div className="timeline-item">{handedTo}</div>}
              {boardCard && !boardSurface && <div className="timeline-item surface-wrap">{boardCard}</div>}
              {busy && !awaiting && (
                <ReplyWorking
                  who={who}
                  detail={workingOn ? (maker ? plainStep(workingOn.name, workingOn.args).doing : humanToolName(workingOn.name).toLowerCase()) : undefined}
                  onStop={() => {
                    setStopped(true);
                    void convo.stop();
                  }}
                />
              )}
              {failed && <ReplyFailed who={who} detail={convo.replyFailed ? convo.error : undefined} onRetry={retryText ? retry : undefined} />}
              {canceled && <ReplyStopped who={who} byYou={stopped} onRetry={retryText ? retry : undefined} />}
              {/* The one place that says so, with the way out beside it; the composer stays quiet. */}
              {awaiting?.kind === "unknown" && (
                <div className="banner banner-info" role="status">
                  <Clock size={18} aria-hidden />
                  <span>
                    {blockedReason}
                    {!maker && state.awaitingText && <span className="muted small"> It said: {state.awaitingText}</span>}
                  </span>
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      setStopped(true);
                      void convo.stop();
                    }}
                  >
                    Stop
                  </Button>
                </div>
              )}
            </div>
            <div className="sr-only" role="status" aria-live="polite" data-testid="reply-announcement">
              {announcement}
            </div>
          </div>

          <div className="composer-wrap">
            {convo.error && !convo.replyFailed && (
              <div className="composer-error">
                <ErrorBanner message={convo.error} onRetry={() => void convo.retryError()} />
              </div>
            )}
            {blockedReason && awaiting?.kind !== "unknown" && (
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
                {who.concierge ? "Message the Concierge" : "Message the builder"}
              </label>
              <textarea
                id="composer-input"
                rows={1}
                className="composer-input"
                placeholder={
                  blockedReason
                    ? `Type now, send when the ${who.concierge ? "Concierge" : "builder"} is ready`
                    : (composerHint ?? (who.concierge ? "Ask to adjust the goal or answer in your own words…" : "Ask for a change, or tell the builder more…"))
                }
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
                onKeyDown={onKey}
              />
              <button type="submit" className="composer-btn" aria-label="Send" disabled={busy || !draft.trim() || !!blockedReason}>
                <ArrowUp size={18} />
              </button>
            </form>
          </div>
        </div>

        {showPanel && (
          <aside id="activity-panel" className="activity-panel" aria-label="Steps">
            <div className="panel-head">
              <h2>Steps</h2>
            </div>
            <ActivityPanel tools={tools} plain={maker} />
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
            <ActivityPanel tools={tools} plain={maker} />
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
    </ComposerContext.Provider>
  );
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
  /** Who the conversation is with. */
  who: AgentLabel;
  onAnswer: ReturnType<typeof useConversation>["answer"];
  onApprovalSettled: ReturnType<typeof useConversation>["onApprovalSettled"];
  openActivity: () => void;
  /** Maker mode: steps in plain words, without tool names or paths. */
  plain: boolean;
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
    // What the Designer's image tool made is drawn under its steps (P0.14).
    const images = tools.flatMap((t) => {
      const image = designerImageOf(t);
      return image ? [{ id: t.id, image }] : [];
    });
    return (
      <>
        <ToolSummary tools={tools} onOpen={ctx.openActivity} plain={ctx.plain} />
        {images.map(({ id, image }) => (
          <div key={id} className="chat-image-wrap">
            <DesignerImage image={image} />
          </div>
        ))}
      </>
    );
  }
  const entry = group.entry;
  switch (entry.kind) {
    case "message": {
      const message = ctx.state.messages[entry.id];
      return message ? <MessageBubble message={message} who={ctx.who} /> : null;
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

function ToolSummary({ tools, onOpen, plain }: { tools: ToolActivity[]; onOpen: () => void; plain: boolean }) {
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
            {plain ? (
              <span>{t.status === "waiting" ? `Waiting for approval: ${plainStep(t.name, t.args).doing}` : plainStep(t.name, t.args).done}</span>
            ) : (
              <span>
                <span className="muted">{t.status === "waiting" ? "Waiting for approval to" : CATEGORY_LABEL[toolCategory(t.name)]}</span>{" "}
                {humanToolName(t.name).toLowerCase()}
                {targetOf(t.args) && <code>{targetOf(t.args)}</code>}
              </span>
            )}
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

function MessageBubble({ message, who }: { message: ChatMessage; who: AgentLabel }) {
  return (
    <div className={`msg msg-${message.role}`}>
      {message.role === "agent" && (
        <span className="msg-avatar" aria-hidden>
          {who.initial}
        </span>
      )}
      <div className="msg-body">
        <span className="sr-only">{message.role === "user" ? "You said:" : `${who.name}:`}</span>
        {message.parts.map((part, i) => (
          <PartView key={i} part={part} />
        ))}
      </div>
    </div>
  );
}

export function PartView({ part }: { part: ChatPart }) {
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
    case "file": {
      // An image in the message or on this origin is drawn; anything else stays a link.
      const src = inlineImageSrc(part);
      if (src) return <ChatImage src={src} alt={part.name} />;
      return part.url ? (
        <a href={part.url} target="_blank" rel="noopener noreferrer" className="file-chip">
          {part.name}
        </a>
      ) : (
        <span className="file-chip">{part.name}</span>
      );
    }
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
