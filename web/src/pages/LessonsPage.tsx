import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { AlertTriangle, BookOpen, GitMerge, Lightbulb, Lock, Pencil, Plus, Power, Send, Sparkles, Archive } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { useMyCrews } from "@/crews/labels";
import { LessonScope, LessonStatus, type Lesson } from "@/gen/workbench/v1/lessons_pb";
import { CrewConventions } from "@/lessons/Conventions";
import { lessonActions, normaliseRepository, SCOPE_LABEL, scopeName, STATUS_LABEL, STATUS_TONE, type LessonViewer } from "@/lessons/logic";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Dialog } from "@/ui/Dialog";
import { Field, Select, TextArea } from "@/ui/Field";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, ErrorBanner, Skeleton, States } from "@/ui/States";
import { Tabs } from "@/ui/Tabs";
import { useToast } from "@/ui/Toast";
import { RelativeTime } from "@/ui/RelativeTime";

type View = "lessons" | "conventions" | "skills";
const SCOPES = [LessonScope.PERSON, LessonScope.APP, LessonScope.REPOSITORY, LessonScope.CREW, LessonScope.ORGANISATION];
const STATUSES = [LessonStatus.PROPOSED, LessonStatus.ACTIVE, LessonStatus.RETIRED];

interface Names {
  me: string;
  apps: Map<string, string>;
  crews: Map<string, string>;
}

/** The viewer, and names for apps and crews, for every lesson card. */
function useLessonContext() {
  const { me } = useAuth();
  const crews = useMyCrews();
  const apps = useRpc(async (signal) => (await api.apps.listApps({ mine: true }, { signal })).apps, []);
  return useMemo(() => {
    const personId = me?.person?.id ?? "";
    const viewer: LessonViewer = {
      personId,
      platform: isPlatform(me),
      crewIds: (crews.data ?? []).map((c) => c.id),
      appIds: (apps.data ?? []).map((a) => a.id),
      repositories: (apps.data ?? []).map((a) => normaliseRepository(a.repositoryUrl)).filter(Boolean),
    };
    const names: Names = {
      me: personId,
      apps: new Map((apps.data ?? []).map((a) => [a.id, a.name])),
      crews: new Map((crews.data ?? []).map((c) => [c.id, c.name])),
    };
    return { viewer, names, crews: crews.data ?? [], apps: apps.data ?? [], crewsLoading: crews.loading && !crews.data };
  }, [me, crews.data, crews.loading, apps.data]);
}

export function LessonsPage() {
  const [search, setSearch] = useSearchParams();
  const asked = search.get("view");
  const view: View = asked === "skills" || asked === "conventions" ? asked : "lessons";
  const focus = search.get("lesson") ?? undefined;
  const ctx = useLessonContext();
  const [addOpen, setAddOpen] = useState(false);
  const [tick, setTick] = useState(0);

  return (
    <div className="page lessons-page">
      <PageHeader
        title="Lessons & conventions"
        description="Rules your agents and bots learned from corrections, reviews and failed tasks. They follow the ones in use."
        actions={
          <Button variant="primary" icon={<Plus size={16} />} onClick={() => setAddOpen(true)}>
            Add a lesson
          </Button>
        }
      />
      <Tabs
        label="Lesson lists"
        idPrefix="lessons"
        value={view}
        onChange={(key) => setSearch(key === "lessons" ? {} : { view: key })}
        items={[
          { key: "lessons", label: "Lessons" },
          { key: "conventions", label: "Crew conventions" },
          { key: "skills", label: "Becoming skills" },
        ]}
      />
      <div id="lessons-panel" role="tabpanel" aria-labelledby={`lessons-tab-${view}`} className="section">
        {view === "lessons" ? (
          <LessonList ctx={ctx} focus={focus} tick={tick} />
        ) : view === "conventions" ? (
          <CrewConventions crews={ctx.crews} me={ctx.viewer.personId} crewsLoading={ctx.crewsLoading} />
        ) : (
          <SkillCandidates ctx={ctx} />
        )}
      </div>
      <AddLessonDialog ctx={ctx} open={addOpen} onClose={() => setAddOpen(false)} onAdded={() => setTick((t) => t + 1)} />
    </div>
  );
}

type Ctx = ReturnType<typeof useLessonContext>;

function LessonList({ ctx, focus, tick }: { ctx: Ctx; focus?: string; tick: number }) {
  const [scope, setScope] = useState<LessonScope>(LessonScope.UNSPECIFIED);
  const [status, setStatus] = useState<LessonStatus>(LessonStatus.UNSPECIFIED);
  const lessons = useRpc(
    async (signal) => (await api.lessons.listLessons({ scope, statuses: status ? [status] : [] }, { signal })).lessons,
    [scope, status, tick],
  );
  const byId = useMemo(() => new Map((lessons.data ?? []).map((l) => [l.id, l])), [lessons.data]);

  return (
    <>
      <div className="filters">
        <Field label="Applies to">
          {(id) => (
            <Select id={id} value={scope} onChange={(e) => setScope(Number(e.target.value) as LessonScope)}>
              <option value={LessonScope.UNSPECIFIED}>Everything I can see</option>
              {SCOPES.map((s) => (
                <option key={s} value={s}>
                  {SCOPE_LABEL[s]}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label="Status">
          {(id) => (
            <Select id={id} value={status} onChange={(e) => setStatus(Number(e.target.value) as LessonStatus)}>
              <option value={LessonStatus.UNSPECIFIED}>Any status</option>
              {STATUSES.map((s) => (
                <option key={s} value={s}>
                  {STATUS_LABEL[s]}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>
      <States
        rpc={lessons}
        loading={<Skeleton shape="cards" count={3} label="Loading lessons" />}
        errorTitle="Lessons didn't load"
        isEmpty={(items) => items.length === 0}
        empty={
          <EmptyState icon={<Lightbulb size={22} />} title="No lessons here">
            When you correct an agent, or a task fails, the agent writes down what to do next time. Those lessons appear here.
          </EmptyState>
        }
      >
        {(items) => (
          <ul className="stack">
            {items.map((l) => (
              <li key={l.id}>
                <LessonCard lesson={l} ctx={ctx} related={byId} focused={l.id === focus} onChanged={lessons.reload} />
              </li>
            ))}
          </ul>
        )}
      </States>
    </>
  );
}

export function LessonCard({
  lesson,
  ctx,
  related,
  focused,
  onChanged,
}: {
  lesson: Lesson;
  ctx: Ctx;
  related: Map<string, Lesson>;
  focused?: boolean;
  onChanged: () => void;
}) {
  const toast = useToast();
  const ref = useRef<HTMLElement>(null);
  const [editing, setEditing] = useState(false);
  const [text, setText] = useState(lesson.text);
  const [busy, setBusy] = useState<string>();
  const [error, setError] = useState<string>();
  const [retireOpen, setRetireOpen] = useState(false);
  const [retireReason, setRetireReason] = useState("");
  const [exportOpen, setExportOpen] = useState(false);
  const actions = lessonActions(lesson, ctx.viewer);

  useEffect(() => {
    if (focused) ref.current?.scrollIntoView?.({ block: "center" });
  }, [focused]);

  const run = async (what: string, call: () => Promise<unknown>, done: string) => {
    setBusy(what);
    setError(undefined);
    try {
      await call();
      toast(done, "success");
      setEditing(false);
      onChanged();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };

  // "Just me" already says whose it is, so "You" isn't repeated beside it.
  const named = scopeName(lesson, ctx.names);
  const where = lesson.scope === LessonScope.PERSON && named === "You" ? "" : named;
  return (
    <article
      ref={ref}
      className={`card lesson ${focused ? "is-focused" : ""} lesson-${String(LessonStatus[lesson.status]).toLowerCase()}`}
      aria-label={`Lesson: ${lesson.text}`}
    >
      <div className="lesson-badges">
        <Badge tone={STATUS_TONE[lesson.status]}>{STATUS_LABEL[lesson.status]}</Badge>
        <Badge>
          {SCOPE_LABEL[lesson.scope]}
          {where ? ` · ${where}` : ""}
        </Badge>
        {lesson.recurrenceCount > 1 && <span className="muted small">Seen in {lesson.recurrenceCount} conversations</span>}
      </div>
      {editing ? (
        <div className="lesson-edit">
          <label htmlFor={`lesson-text-${lesson.id}`} className="sr-only">
            Lesson text
          </label>
          <TextArea id={`lesson-text-${lesson.id}`} rows={3} value={text} onChange={(e) => setText(e.target.value)} autoFocus />
          <div className="decision-actions">
            <Button size="sm" variant="primary" busy={busy === "save"} disabled={!text.trim() || text === lesson.text} onClick={() => void run("save", () => api.lessons.updateLesson({ id: lesson.id, text }), "Lesson updated.")}>
              Save
            </Button>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => {
                setEditing(false);
                setText(lesson.text);
              }}
            >
              Cancel
            </Button>
          </div>
        </div>
      ) : (
        <p className="lesson-text">{lesson.text}</p>
      )}
      <p className="muted small lesson-meta">
        {lesson.sourceSessionId ? (
          <>
            Learned in <Link to={`/c/${lesson.sourceSessionId}`}>a conversation</Link>
          </>
        ) : (
          "Written by hand"
        )}
        {lesson.correctedBy && <> · corrected by {lesson.correctedBy === ctx.viewer.personId ? "you" : lesson.correctedBy.replace(/^u-/, "")}</>}
        {lesson.authorId.startsWith("agent:") && <> · noted by {lesson.authorId.slice(6)}</>} · updated <RelativeTime at={lesson.updatedAt} />
      </p>
      {lesson.exportedFromId && (
        <p className="small lesson-note">
          <Send size={14} aria-hidden /> Shared from someone's own lesson; the crew decides whether to use it.
        </p>
      )}
      {lesson.conflicts.map((c) => (
        <p key={c.lessonId} className="small lesson-note tone-warning" role="note">
          <AlertTriangle size={14} aria-hidden /> Conflicts with{" "}
          {related.get(c.lessonId) ? <>“{related.get(c.lessonId)!.text}”</> : "another lesson"}: {c.reason}
        </p>
      ))}
      {lesson.mergedIntoId && (
        <p className="small lesson-note">
          <GitMerge size={14} aria-hidden /> Merged into {related.get(lesson.mergedIntoId) ? <>“{related.get(lesson.mergedIntoId)!.text}”</> : "a newer lesson"}.
        </p>
      )}
      {lesson.status === LessonStatus.RETIRED && lesson.retiredReason && <p className="small lesson-note">Retired: {lesson.retiredReason}</p>}
      {lesson.promotionRef && (
        <p className="small lesson-note">
          <Sparkles size={14} aria-hidden /> Drafted into a skill: <Link to={`/library/${lesson.promotionRef}`}>see the Library draft</Link>
        </p>
      )}
      {error && <ErrorBanner message={error} />}
      {!editing && (
        <div className="lesson-actions">
          {actions.edit && (
            <Button size="sm" variant="ghost" icon={<Pencil size={14} />} onClick={() => setEditing(true)}>
              Edit
            </Button>
          )}
          {actions.activate && (
            <Button size="sm" icon={<Power size={14} />} busy={busy === "activate"} onClick={() => void run("activate", () => api.lessons.activateLesson({ id: lesson.id }), "The lesson is in use.")}>
              {lesson.status === LessonStatus.RETIRED ? "Use again" : "Use it"}
            </Button>
          )}
          {actions.retire && (
            <Button size="sm" variant="ghost" icon={<Archive size={14} />} onClick={() => setRetireOpen(true)}>
              Retire
            </Button>
          )}
          {actions.export && (
            <Button size="sm" variant="ghost" icon={<Send size={14} />} onClick={() => setExportOpen(true)}>
              Share with a crew
            </Button>
          )}
          {actions.reason && (
            <span className="muted small lesson-why">
              <Lock size={14} aria-hidden /> {actions.reason}
            </span>
          )}
        </div>
      )}
      <Dialog
        open={retireOpen}
        onClose={() => setRetireOpen(false)}
        title="Retire this lesson"
        footer={
          <>
            <Button variant="ghost" onClick={() => setRetireOpen(false)}>
              Cancel
            </Button>
            <Button
              variant="danger"
              busy={busy === "retire"}
              onClick={() => void run("retire", () => api.lessons.retireLesson({ id: lesson.id, reason: retireReason }), "Lesson retired.").then(() => setRetireOpen(false))}
            >
              Retire
            </Button>
          </>
        }
      >
        <p>Agents stop using it. It stays here, and you can put it back into use later.</p>
        <Field label="Why (optional)">{(id) => <TextArea id={id} rows={2} value={retireReason} onChange={(e) => setRetireReason(e.target.value)} />}</Field>
      </Dialog>
      <ExportDialog lesson={lesson} ctx={ctx} open={exportOpen} onClose={() => setExportOpen(false)} />
    </article>
  );
}

function ExportDialog({ lesson, ctx, open, onClose }: { lesson: Lesson; ctx: Ctx; open: boolean; onClose: () => void }) {
  const toast = useToast();
  const [crewId, setCrewId] = useState(ctx.crews[0]?.id ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const send = async () => {
    setBusy(true);
    setError(undefined);
    try {
      await api.lessons.exportLessonToCrew({ id: lesson.id, crewId: crewId || ctx.crews[0]?.id || "" });
      toast("Shared. The crew reviews it before its bots use it.", "success");
      onClose();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="Share with a crew"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} onClick={() => void send()}>
            Share
          </Button>
        </>
      }
    >
      <p>
        The crew gets a copy as a <strong>proposed</strong> lesson; a member puts it into use if it fits. Your own lesson stays as it is.
      </p>
      <blockquote className="lesson-quote">{lesson.text}</blockquote>
      {error && <ErrorBanner message={error} />}
      <Field label="Crew">
        {(id) => (
          <Select id={id} value={crewId || ctx.crews[0]?.id || ""} onChange={(e) => setCrewId(e.target.value)}>
            {ctx.crews.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </Select>
        )}
      </Field>
    </Dialog>
  );
}

function SkillCandidates({ ctx }: { ctx: Ctx }) {
  const candidates = useRpc(async (signal) => api.lessons.listPromotionCandidates({}, { signal }), []);
  const drafted = useRpc(async (signal) => (await api.lessons.listLessons({}, { signal })).lessons.filter((l) => !!l.promotionRef), []);
  const none = new Map<string, Lesson>();
  return (
    <>
      <p className="muted">
        When the same lesson comes up in enough conversations, Workbench drafts it into a skill and sends the draft to the Library for review. Skills
        travel with agents to every crew and app that installs them.
      </p>
      <section className="section" aria-labelledby="drafted-title">
        <h2 id="drafted-title">Drafted into skills</h2>
        <States
          rpc={drafted}
          loading={<Skeleton lines={2} label="Loading drafted skills" />}
          errorTitle="Drafted skills didn't load"
          isEmpty={(items) => items.length === 0}
          empty={<p className="muted small">None yet.</p>}
        >
          {(items) => (
            <ul className="stack">
              {items.map((l) => (
                <li key={l.id}>
                  <article className="card lesson promotion">
                    <div className="lesson-badges">
                      <Badge tone="info" icon={<Sparkles size={12} />}>
                        Skill draft
                      </Badge>
                      <Badge>
                        {SCOPE_LABEL[l.scope]}
                        {scopeName(l, ctx.names) ? ` · ${scopeName(l, ctx.names)}` : ""}
                      </Badge>
                      <span className="muted small">Seen in {l.recurrenceCount} conversations</span>
                    </div>
                    <p className="lesson-text">{l.text}</p>
                    <Link to={`/library/${l.promotionRef}`} className="lift">
                      <BookOpen size={16} aria-hidden /> Open the Library draft
                    </Link>
                  </article>
                </li>
              ))}
            </ul>
          )}
        </States>
      </section>
      <section className="section" aria-labelledby="candidates-title">
        <h2 id="candidates-title">Ready to become skills</h2>
        <States
          rpc={candidates}
          loading={<Skeleton lines={3} label="Loading lessons ready to become skills" />}
          errorTitle="Lessons ready to become skills didn't load"
        >
          {(c) => (
            <>
              <p className="muted small">Lessons in use that came up in at least {c.threshold} conversations and aren't drafted yet. Workbench drafts them into skills soon, and sends each draft to the Library for review.</p>
              {c.lessons.length === 0 ? (
                <p className="muted small">None right now.</p>
              ) : (
                <ul className="stack">
                  {c.lessons.map((l) => (
                    <li key={l.id}>
                      <LessonCard lesson={l} ctx={ctx} related={none} onChanged={candidates.reload} />
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
        </States>
      </section>
    </>
  );
}

function AddLessonDialog({ ctx, open, onClose, onAdded }: { ctx: Ctx; open: boolean; onClose: () => void; onAdded: () => void }) {
  const toast = useToast();
  const [text, setText] = useState("");
  const [target, setTarget] = useState("person:");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [kind, scopeId] = target.split(":", 2) as [string, string];
  const scope = { person: LessonScope.PERSON, app: LessonScope.APP, crew: LessonScope.CREW, org: LessonScope.ORGANISATION }[kind] ?? LessonScope.PERSON;
  const reviewed = scope === LessonScope.CREW || scope === LessonScope.ORGANISATION;

  const add = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const response = await api.lessons.proposeLesson({ text: text.trim(), scope, scopeId });
      toast(!response.created ? "That lesson already exists." : reviewed ? "Proposed. It's used once it's reviewed." : "Added. Agents use it from now on.", "success");
      setText("");
      onClose();
      onAdded();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="Add a lesson"
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={text.trim().length < 8} onClick={() => void add()}>
            {reviewed ? "Propose" : "Add"}
          </Button>
        </>
      }
    >
      {error && <ErrorBanner message={error} />}
      <Field label="The rule, in a sentence" hint="Say what to do, e.g. “Show money with the currency symbol and two decimals.”">
        {(id, hintId) => <TextArea id={id} aria-describedby={hintId} rows={3} value={text} onChange={(e) => setText(e.target.value)} />}
      </Field>
      <Field label="Applies to" hint={reviewed ? (scope === LessonScope.ORGANISATION ? "The platform team reviews organisation-wide lessons." : "A crew member reviews it first.") : "Applies straight away."}>
        {(id, hintId) => (
          <Select id={id} aria-describedby={hintId} value={target} onChange={(e) => setTarget(e.target.value)}>
            <option value="person:">Just me</option>
            {ctx.apps.map((a) => (
              <option key={a.id} value={`app:${a.id}`}>
                App: {a.name}
              </option>
            ))}
            {ctx.crews.map((c) => (
              <option key={c.id} value={`crew:${c.id}`}>
                Crew: {c.name}
              </option>
            ))}
            <option value="org:">Everyone (organisation)</option>
          </Select>
        )}
      </Field>
    </Dialog>
  );
}
