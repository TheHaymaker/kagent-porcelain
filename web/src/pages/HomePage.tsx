/**
 * New goal (plan item P2.14, design `maker_home_concierge.html`): a greeting,
 * the Concierge chip and the person's maker budget, then "What do you want
 * to get done?". Sending opens a conversation with the Concierge, which
 * shapes the request into a goal card; nothing starts until Start is
 * pressed there. When the crew's maker budget is used up the prompt is
 * off and the page says who to ask.
 *
 * On a phone (P2.19, design `maker_concierge_mobile.html`) the question is
 * the page's heading, the budget pill moves into the top bar and Send is
 * an icon.
 */
import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { ArrowRight, ArrowUp, BarChart3, Bot, Headset, LayoutTemplate, MessageSquare, Plug, Share2, Wallet } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { chatClient } from "@/api/chat/a2aChatClient";
import { agentRef, config } from "@/config";
import type { Session } from "@/gen/kagent/api/v1/sessions_pb";
import { AppStatus } from "@/gen/workbench/v1/apps_pb";
import { setHowItWorks, useHowItWorks } from "@/lib/howItWorks";
import { APP_STATUS_LABEL, APP_STATUS_TONE, money, newRequestId, monthName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { TopbarSlot, usePhone } from "@/layout/TopbarSlot";
import { EmptyState, ErrorBanner, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { InfoHint, Tooltip } from "@/ui/Tooltip";
import { resetDay, useMakerBudget, whoToAsk, type MakerBudget } from "@/usage/makerBudget";
import { queueFirstMessage } from "./conversation/firstMessage";
import "./home.css";
import { RelativeTime } from "@/ui/RelativeTime";

/**
 * The kinds of thing the Concierge can start; each starts the sentence for
 * the person to finish. An agent and a bot are one thing here (the agent
 * builder makes it), so they share one chip. The integration chip names
 * GitLab because that is the one the Concierge can set up in chat.
 */
const STARTERS = [
  { label: "An app", icon: LayoutTemplate, text: "I want an app that ", hint: "A tool people use in the browser" },
  { label: "A report", icon: BarChart3, text: "I want a report of ", hint: "Figures from your data, once or every week" },
  { label: "A bot", icon: Bot, text: "I want a bot that ", hint: "An agent that does one job for your crew, the same way each time" },
  { label: "A connector", icon: Share2, text: "I want a connector to ", hint: "Lets bots read or update another system" },
  { label: "An integration", icon: Plug, text: "Connect the GitLab project ", hint: "Sends a GitLab project's issues and merge requests to your crew's bots" },
] as const;

/** How Workbench works, in four steps, under the starters. */
export const HOW_IT_WORKS = [
  "Say what you want.",
  "Check the plan, then press Start.",
  "Bots build it, and each part is checked before it counts as done.",
  "Try the test version, then ask to make it live.",
] as const;

/** How many recent conversations Home shows before See all. */
const RECENT = 6;

/**
 * A conversation's name. One with no name is called by its first message,
 * read from its history, so it isn't one of several "Untitled conversation"s.
 */
function ConversationName({ session }: { session: Session }) {
  const ref = session.agent?.ref;
  const first = useRpc(
    async (signal) => {
      if (session.name || !ref) return "";
      const history = await chatClient().history({ id: session.id, agent: `${ref.namespace}/${ref.name}` }, { signal });
      for (const m of history.messages) {
        if (m.role !== "user") continue;
        const text = m.parts.find((p) => p.kind === "text" && p.text.trim());
        if (text?.kind === "text") return text.text.trim();
      }
      return "";
    },
    [session.id, session.name],
  );
  if (session.name) return <>{session.name}</>;
  const text = first.data ?? "";
  return <>{text ? (text.length > 60 ? `${text.slice(0, 57)}…` : text) : "Untitled conversation"}</>;
}

export function greeting(now = new Date()): string {
  const h = now.getHours();
  return h < 12 ? "Good morning" : h < 18 ? "Good afternoon" : "Good evening";
}

export function HomePage() {
  const navigate = useNavigate();
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const input = useRef<HTMLTextAreaElement>(null);
  const budget = useMakerBudget();
  const spent = budget.state === "spent";
  const phone = usePhone();
  const Question = phone ? "h1" : "h2";
  // Only conversations the person started here: those with the agent Home
  // starts them with. A bot's runs, made in the person's name, stay out.
  const sessions = useRpc(async (signal) => {
    const agent = config().defaultAgent;
    return (await api.sessions.listSessions({ page: { limit: 50 }, agent: agent ? agentRef(agent) : undefined }, { signal })).sessions;
  }, []);
  const [allRecent, setAllRecent] = useState(false);
  const recent = allRecent ? sessions.data : sessions.data?.slice(0, RECENT);
  const apps = useRpc(async (signal) => (await api.apps.listApps({ mine: true }, { signal })).apps, []);
  // The four steps show until the person has an app that is live, their first finished goal this page can see.
  // Hide keeps them away after that; the rail's How Workbench works brings them back.
  const howChoice = useHowItWorks();
  const hasLive = apps.data?.some((a) => a.status === AppStatus.LIVE) ?? false;
  // Waits for the apps, so the steps don't show and then vanish for someone who has one live.
  const showHow = howChoice === "shown" || (howChoice === undefined && (apps.data !== undefined || !!apps.error) && !hasLive);

  const start = async (event?: FormEvent) => {
    event?.preventDefault();
    const text = prompt.trim();
    if (!text || busy || spent) return;
    setBusy(true);
    setError(undefined);
    try {
      const response = await api.sessions.createSession({
        agent: agentRef(config().defaultAgent),
        requestId: newRequestId(),
        name: text.length > 60 ? `${text.slice(0, 57)}…` : text,
      });
      const id = response.session?.id;
      if (!id) throw new Error("The conversation couldn't be started.");
      queueFirstMessage(id, text);
      navigate(`/c/${id}`);
    } catch (err) {
      setError(friendlyError(err));
      setBusy(false);
    }
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void start();
    }
  };

  // The rail's How Workbench works brings the person here to read the steps.
  const location = useLocation();
  const howRef = useRef<HTMLElement>(null);
  const toast = useToast();
  const askedForHow = (location.state as { howItWorks?: boolean } | null)?.howItWorks === true;
  useEffect(() => {
    if (askedForHow) howRef.current?.focus();
  }, [askedForHow, location.key]);
  const hideHow = () => {
    setHowItWorks("hidden");
    toast("Hidden. To see it again, use How Workbench works at the bottom of the menu.");
    input.current?.focus();
  };

  const startWith = (text: string) => {
    setPrompt(text);
    const el = input.current;
    if (!el) return;
    el.focus();
    // After React has put the text in: the caret goes to its end.
    requestAnimationFrame(() => el.setSelectionRange(text.length, text.length));
  };

  return (
    <div className="page home">
      {phone ? (
        <TopbarSlot>
          <BudgetPill budget={budget} short />
        </TopbarSlot>
      ) : (
        <header className="home-head">
          <div className="home-hello">
            <h1 data-tab-title="New goal">{greeting()}</h1>
            <span className="home-concierge">
              <Headset size={15} aria-hidden />
              Concierge
              <InfoHint below label="About the Concierge" text="The Concierge turns your request into a plan. Builders do the work after you press Start." />
            </span>
          </div>
          <BudgetPill budget={budget} />
        </header>
      )}

      <section className="hero" aria-labelledby="hero-title">
        <div className="hero-words">
          <Question id="hero-title">What do you want to get done?</Question>
          {/* A phone has room for less, but still says that the plan is checked first. */}
          <p className="muted">{phone ? "I'll turn it into a plan you can check first." : "Say it in your own words. I'll turn it into a goal you can check before anything starts."}</p>
        </div>
        <form className="prompt-form" onSubmit={start}>
          <label htmlFor="prompt" className="sr-only">
            {spent ? `Tell the Concierge what you want to get done (paused until ${budget.whose === "crew" ? "the crew budget" : "your limit"} resets)` : "Tell the Concierge what you want to get done"}
          </label>
          <div className={`prompt-box ${spent ? "is-off" : ""}`}>
            <textarea
              id="prompt"
              ref={input}
              className="prompt-input"
              rows={2}
              placeholder={
                spent
                  ? `New goals are paused until ${resetDay(budget.budget)}`
                  : phone
                    ? "Say it in your own words"
                    : "For example: a Monday report of no-shows by office, sent to Teams"
              }
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              onKeyDown={onKey}
              disabled={spent}
              aria-describedby={spent ? "budget-spent-note" : "prompt-hint"}
            />
            <Button
              type="submit"
              variant="primary"
              className={phone ? "prompt-send-icon" : undefined}
              aria-label={phone ? "Send to the Concierge" : undefined}
              icon={<ArrowUp size={18} />}
              busy={busy}
              disabled={spent || !prompt.trim()}
            >
              {phone ? undefined : "Send"}
            </Button>
          </div>
          {!spent && (
            <p id="prompt-hint" className="muted small prompt-hint">
              {!phone && "Press Enter to send, Shift and Enter for a new line. "}Nothing starts until you say so.
            </p>
          )}
        </form>
        {error && <ErrorBanner message={error} />}
        {spent ? (
          <BudgetSpent budget={budget} />
        ) : (
          <div className="starters" role="group" aria-label="Start from a kind of thing">
            {STARTERS.map((s) => (
              <Tooltip key={s.label} align="start" text={s.hint}>
                {(hint) => (
                  <button type="button" className="chip starter" aria-describedby={hint} onClick={() => startWith(s.text)}>
                    <s.icon size={16} aria-hidden />
                    {s.label}
                  </button>
                )}
              </Tooltip>
            ))}
          </div>
        )}
      </section>

      {showHow && (
        <section className="how-it-works" aria-labelledby="how-title" ref={howRef} tabIndex={-1}>
          <div className="how-head">
            <h2 id="how-title">How Workbench works</h2>
            <Button size="sm" variant="ghost" aria-label="Hide How Workbench works" onClick={hideHow}>
              Hide
            </Button>
          </div>
          <ol className="how-steps">
            {HOW_IT_WORKS.map((step, i) => (
              <li key={step}>
                <span className="how-num" aria-hidden>
                  {i + 1}
                </span>
                <span>{step}</span>
              </li>
            ))}
          </ol>
        </section>
      )}

      <div className="home-grid">
        <section aria-labelledby="recent-title" className="home-section">
          <div className="section-head">
            <h2 id="recent-title">Recent conversations</h2>
            {!allRecent && (sessions.data?.length ?? 0) > RECENT && (
              <Button variant="link" className="small" onClick={() => setAllRecent(true)}>
                See all
              </Button>
            )}
          </div>
          {sessions.error && <ErrorBanner message={sessions.error} onRetry={sessions.reload} />}
          {sessions.loading && !sessions.data && <Skeleton lines={4} />}
          {sessions.data && sessions.data.length === 0 && (
            <EmptyState icon={<MessageSquare size={22} />} title="No conversations yet">
              What you ask the Concierge will show up here.
            </EmptyState>
          )}
          <ul className="list">
            {recent?.map((s) => (
              <li key={s.id}>
                <Link to={`/c/${s.id}`} className="list-row">
                  <MessageSquare size={18} className="muted" aria-hidden />
                  <span className="list-main">
                    <span className="list-title">
                      <ConversationName session={s} />
                    </span>
                    <span className="list-sub"><RelativeTime at={s.updatedAt ?? s.createdAt} /></span>
                  </span>
                  <ArrowRight size={16} className="muted" aria-hidden />
                </Link>
              </li>
            ))}
          </ul>
        </section>

        <section aria-labelledby="apps-title" className="home-section">
          <div className="section-head">
            <h2 id="apps-title">Made by you</h2>
            <Link to="/made" className="small">
              See all
            </Link>
          </div>
          {apps.error && <ErrorBanner message={apps.error} onRetry={apps.reload} />}
          {apps.loading && !apps.data && <Skeleton lines={4} />}
          {apps.data && apps.data.length === 0 && <EmptyState title="Nothing made yet">Apps, reports and connectors you make appear here.</EmptyState>}
          <ul className="list">
            {apps.data?.slice(0, 5).map((a) => (
              <li key={a.id}>
                <Link to={`/made/${a.id}`} className="list-row">
                  <span className="app-icon" aria-hidden>
                    {a.name.slice(0, 1).toUpperCase()}
                  </span>
                  <span className="list-main">
                    <span className="list-title">{a.name}</span>
                    <span className="list-sub">{money(a.costCentsMtd)} this month</span>
                  </span>
                  <Badge tone={APP_STATUS_TONE[a.status]}>{APP_STATUS_LABEL[a.status]}</Badge>
                </Link>
              </li>
            ))}
          </ul>
        </section>
      </div>
    </div>
  );
}

/** The header's budget pill: what is left of the person's limit in the crew, or that it is used up. */
export function BudgetPill({ budget, short = false }: { budget: MakerBudget; short?: boolean }) {
  if (budget.state === "none") return null;
  if (budget.state === "spent") {
    return (
      <p className="budget-pill is-spent">
        <Wallet size={16} aria-hidden />
        <span>
          {short && <span className="sr-only">Budget: </span>}
          {short ? "Used up" : `${budget.whose === "crew" ? "Crew budget" : "Your limit"} used up until ${resetDay(budget.budget)}`}
        </span>
      </p>
    );
  }
  return (
    <p className="budget-pill">
      {/* Read out in full either way; a phone only has room for the amount. */}
      <span className={short ? "sr-only" : "muted"}>Your limit:</span>
      <strong>
        {money(budget.leftCents)} left{short ? <span className="sr-only"> this month</span> : " this month"}
      </strong>
    </p>
  );
}

function BudgetSpent({ budget }: { budget: Extract<MakerBudget, { state: "spent" }> }) {
  const b = budget.budget;
  const who = whoToAsk(b);
  const month = monthName();
  return (
    <div id="budget-spent-note" className="budget-spent" role="status">
      <Wallet size={20} aria-hidden />
      <div>
        <h3>{budget.whose === "crew" ? "This month's crew budget is used up" : "You've reached this month's limit"}</h3>
        <p>
          {budget.whose === "crew" ? (
            <>
              {b.crewName} has spent its {money(b.monthlyCents)} budget for {month},
            </>
          ) : (
            <>
              You have spent your {money(b.makerBudgetCents)} limit in {b.crewName} for {month},
            </>
          )}{" "}
          so I can't plan new goals right now. It resets on <strong>{resetDay(b)}</strong>.
        </p>
        <p className="small">
          {budget.whose !== "crew" ? (
            // The per-person limit isn't on any screen: only a platform engineer sets it, so no crew maintainer can raise it here.
            <>A platform engineer sets this limit, so ask one if you need more before {resetDay(b)}. Asking doesn't charge anything.</>
          ) : b.canChange ? (
            <>
              You are a maintainer of {b.crewName}: <Link to="/usage">raise the budget on Usage</Link>.
            </>
          ) : (
            <>
              Who to ask for more: a maintainer of <Link to={`/crews/${b.crewId}`}>{b.crewName}</Link>
              {who ? ` (${who})` : ""}. A maintainer decides; nothing is charged by asking.
            </>
          )}
        </p>
      </div>
    </div>
  );
}
