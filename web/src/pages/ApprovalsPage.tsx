/**
 * Approvals. At desktop width a list beside the chosen approval's detail.
 * On a phone (plan item P2.19, design `approvals_mobile.html`) a stack of
 * cards, each with its two answers, and the waiting count in the top bar.
 */
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { ArrowLeft, CheckCircle2, CheckSquare, ChevronRight } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { friendlyError } from "@/api/errors";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { approvalTitle, canDecide } from "@/approvals/logic";
import { ActionKind, InboxView, RememberScope, type Approval } from "@/gen/workbench/v1/approvals_pb";
import { TopbarSlot, usePhone } from "@/layout/TopbarSlot";
import { APPROVAL_STATE_LABEL, APPROVAL_STATE_TONE, KIND_LABEL, KIND_TONE, personName } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Field, TextArea } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { RelativeTime } from "@/ui/RelativeTime";

type TabKey = "decide" | "mine" | "decided";
const VIEW: Record<TabKey, InboxView> = {
  decide: InboxView.TO_DECIDE,
  mine: InboxView.MY_REQUESTS,
  decided: InboxView.DECIDED_BY_ME,
};
/** The phone's words once nothing is left to decide. */
const CAUGHT_UP = { title: "All caught up", body: "No launches, data sharing requests or other steps are waiting on you." };
const EMPTY: Record<TabKey, { title: string; body: string }> = {
  decide: { title: "Nothing waiting for you", body: "When someone needs your approval, it shows up here and in your notifications." },
  mine: { title: "No requests yet", body: "Steps your conversations needed approval for will appear here." },
  decided: { title: "You haven't decided anything yet", body: "Approvals you approve or refuse are kept here." },
};

export function ApprovalsPage() {
  const { approvalId } = useParams();
  const [search, setSearch] = useSearchParams();
  const navigate = useNavigate();
  const tab = (["decide", "mine", "decided"].includes(search.get("tab") ?? "") ? search.get("tab") : "decide") as TabKey;
  const [counts, setCounts] = useState<Partial<Record<TabKey, number>>>({});

  const list = useRpc(async (signal) => (await api.approvals.listInbox({ view: VIEW[tab] }, { signal })).approvals, [tab], { pollMs: 15000 });
  useEffect(() => {
    if (list.data) setCounts((c) => ({ ...c, [tab]: list.data!.length }));
  }, [list.data, tab]);
  useEffect(() => {
    if (tab === "decide") return;
    let cancelled = false;
    api.approvals
      .listInbox({ view: InboxView.TO_DECIDE })
      .then((r) => !cancelled && setCounts((c) => ({ ...c, decide: r.approvals.length })))
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [tab]);

  const selected = approvalId ?? undefined;
  const phone = usePhone();
  const waiting = counts.decide ?? 0;
  const caughtUp = phone && tab === "decide";
  const empty = caughtUp ? CAUGHT_UP : EMPTY[tab];

  return (
    <div className={`page approvals-page ${selected ? "has-detail" : ""}`}>
      {phone && waiting > 0 && (
        <TopbarSlot>
          <span className="waiting-badge">{waiting} waiting</span>
        </TopbarSlot>
      )}
      <PageHeader title="Approvals" description="Steps that wait for a person's OK. If you refuse, the builder stops that step and tells the person who asked." />
      <Tabs
        label="Approval lists"
        idPrefix="inbox"
        value={tab}
        onChange={(key) => {
          setSearch({ tab: key });
          if (approvalId) navigate(`/approvals?tab=${key}`);
        }}
        items={[
          { key: "decide", label: "To decide", count: counts.decide },
          { key: "mine", label: "My requests" },
          { key: "decided", label: "Decided by me" },
        ]}
      />
      <div className="split" id="inbox-panel" role="tabpanel" aria-labelledby={`inbox-tab-${tab}`}>
        <div className="split-list">
          <States
            rpc={list}
            loading={<Skeleton shape="rows" count={5} label="Loading approvals" />}
            errorTitle="Approvals didn't load"
            isEmpty={(items) => items.length === 0}
            empty={
              <EmptyState icon={caughtUp ? <CheckCircle2 size={22} /> : <CheckSquare size={22} />} title={empty.title}>
                {empty.body}
              </EmptyState>
            }
          >
            {(items) =>
              phone ? (
                <ul className="approval-stack">
                  {items.map((a) => (
                    <li key={a.id}>
                      <ApprovalCard approval={a} tab={tab} onDecided={() => list.reload()} />
                    </li>
                  ))}
                </ul>
              ) : (
                <ul className="list">
                  {items.map((a) => (
                    <li key={a.id}>
                      <InboxRow approval={a} selected={a.id === selected} tab={tab} />
                    </li>
                  ))}
                </ul>
              )
            }
          </States>
        </div>
        <div className="split-detail">
          {selected ? (
            <>
              <Link to={`/approvals?tab=${tab}`} className="back-link">
                <ArrowLeft size={16} aria-hidden /> All approvals
              </Link>
              <ApprovalPanel
                key={selected}
                approvalId={selected}
                initial={list.data?.find((a) => a.id === selected)}
                variant="detail"
                showConversationLink
                onSettled={() => list.reload()}
              />
            </>
          ) : (
            <div className="detail-placeholder">
              <EmptyState title="Pick an approval">Select one from the list to see exactly what the agent wants to do.</EmptyState>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function InboxRow({ approval, selected, tab }: { approval: Approval; selected: boolean; tab: TabKey }) {
  return (
    <Link to={`/approvals/${approval.id}?tab=${tab}`} className={`list-row inbox-row ${selected ? "is-selected" : ""}`} aria-current={selected ? "true" : undefined}>
      <span className="list-main">
        <span className="inbox-badges">
          <Badge tone={KIND_TONE[approval.kind]}>{KIND_LABEL[approval.kind]}</Badge>
          <Badge tone={APPROVAL_STATE_TONE[approval.state]}>{APPROVAL_STATE_LABEL[approval.state]}</Badge>
        </span>
        <span className="list-title">{approvalTitle(approval)}</span>
        <span className="list-sub">
          {personName(approval.requester)} · <RelativeTime at={approval.createdAt} />
        </span>
      </span>
      <ChevronRight size={16} className="muted" aria-hidden />
    </Link>
  );
}

/** What approving is called for each kind of approval. Saying no is always Refuse, as on a desktop. */
function approveLabel(kind: ActionKind): string {
  return kind === ActionKind.DATA_SHARING ? "Approve sharing" : "Approve";
}

/**
 * One approval on a phone: what it is, who asked, and the two answers.
 * Refuse first asks what should change, which the person who asked sees.
 * The title opens the full detail, where the exact steps can be read.
 * Buttons show only when the server says this person may decide.
 */
function ApprovalCard({ approval, tab, onDecided }: { approval: Approval; tab: TabKey; onDecided: () => void }) {
  const [busy, setBusy] = useState<"yes" | "no">();
  const [error, setError] = useState<string>();
  const [refusing, setRefusing] = useState(false);
  const [reason, setReason] = useState("");
  const titleId = `approval-card-${approval.id}`;

  const decide = async (approved: boolean) => {
    setBusy(approved ? "yes" : "no");
    setError(undefined);
    try {
      await api.approvals.decide({ approvalId: approval.id, approved, reason: approved ? "" : reason.trim(), remember: RememberScope.ONCE });
      onDecided();
    } catch (err) {
      setError(friendlyError(err));
      setBusy(undefined);
    }
  };

  return (
    <article className="approval-card" aria-labelledby={titleId}>
      <p className="approval-card-meta">
        <span>{KIND_LABEL[approval.kind]}</span>
        {tab !== "decide" && <Badge tone={APPROVAL_STATE_TONE[approval.state]}>{APPROVAL_STATE_LABEL[approval.state]}</Badge>}
        <span className="muted approval-card-when"><RelativeTime at={approval.createdAt} /></span>
      </p>
      <div className="approval-card-words">
        <h2 id={titleId}>
          <Link to={`/approvals/${approval.id}?tab=${tab}`}>{approvalTitle(approval)}</Link>
        </h2>
        <p className="muted small">
          Requested by {personName(approval.requester)}
          {approval.agent ? ` through ${approval.agent.split("/").pop()}` : ""}
        </p>
      </div>
      {error && <ErrorBanner message={error} />}
      {canDecide(approval) && refusing && (
        <>
          <Field label="What should change?" hint="The person who asked will see this.">
            {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={3} value={reason} onChange={(e) => setReason(e.target.value)} autoFocus />}
          </Field>
          <div className="approval-card-actions">
            <Button variant="secondary" disabled={!!busy} onClick={() => setRefusing(false)}>
              Cancel
            </Button>
            <Button variant="danger" busy={busy === "no"} disabled={!!busy} onClick={() => void decide(false)}>
              Refuse
            </Button>
          </div>
        </>
      )}
      {canDecide(approval) && !refusing && (
        <div className="approval-card-actions">
          <Button variant="secondary" disabled={!!busy} onClick={() => setRefusing(true)}>
            Refuse
          </Button>
          <Button variant="primary" busy={busy === "yes"} disabled={!!busy} onClick={() => void decide(true)}>
            {approveLabel(approval.kind)}
          </Button>
        </div>
      )}
    </article>
  );
}
