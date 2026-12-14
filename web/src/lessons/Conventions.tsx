/**
 * Crew conventions (P5.15, lessons_conventions.html): the crew lessons its
 * members promoted, kept together as the crew's conventions skill. Suggested
 * lessons (review comments and Verifier notes bots wrote down) are promoted
 * or dismissed here; a convention shows how many merge requests it was
 * applied in and where it came from.
 */
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { CheckCircle2, GraduationCap, Search } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import type { Crew } from "@/gen/workbench/v1/crews_pb";
import { LessonStatus, type Convention } from "@/gen/workbench/v1/lessons_pb";
import { safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { ConfirmDialog } from "@/ui/ConfirmDialog";
import { Expandable } from "@/ui/Expandable";
import { Field, Select } from "@/ui/Field";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { useToast } from "@/ui/Toast";

/** "Applied in 11 MRs"; nothing until a bot has recalled the rule on a merge request. */
export function appliedText(count: number): string {
  if (count <= 0) return "Not applied in a merge request yet";
  return `Applied in ${count} ${count === 1 ? "MR" : "MRs"}`;
}

const day = (seconds?: bigint) =>
  seconds === undefined ? "" : new Date(Number(seconds) * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short" });

function name(id: string, me: string): string {
  if (!id) return "";
  if (id === me) return "you";
  if (id.startsWith("agent:")) return id.slice(6).split("/").pop() ?? id;
  return id.replace(/^u-/, "");
}

/** Where a lesson came from, in a few words: its merge request, its work item, or who noted it. */
export function sourceText(c: Convention): string {
  if (c.sourceMergeRequest) return `From ${c.sourceMergeRequest}`;
  if (c.sourceTitle) return `From “${c.sourceTitle}”`;
  if (c.lesson?.exportedFromId) return "Shared from a member's own lesson";
  return "Written by hand";
}

function Source({ c, me }: { c: Convention; me: string }) {
  const url = safeHttpsUrl(c.sourceMergeRequestUrl);
  const l = c.lesson;
  const spotted = l?.authorId.startsWith("agent:") ? name(l.authorId, me) : "";
  const confirmed = name(l?.conventionBy || l?.activatedBy || "", me);
  return (
    <span className="muted small">
      {url ? (
        <>
          From{" "}
          <a href={url} target="_blank" rel="noopener noreferrer">
            {c.sourceMergeRequest}
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        </>
      ) : c.sourceWorkItemId ? (
        <Link to={`/inbox/${c.sourceWorkItemId}`}>{sourceText(c)}</Link>
      ) : (
        sourceText(c)
      )}
      {spotted && <> · Spotted by {spotted}</>}
      {confirmed && <> · Confirmed by {confirmed}</>}
    </span>
  );
}

export function CrewConventions({ crews, me, crewsLoading }: { crews: Crew[]; me: string; crewsLoading?: boolean }) {
  const [chosen, setChosen] = useState("");
  const crew = crews.find((c) => c.id === chosen) ?? crews[0];
  const crewId = crew?.id ?? "";
  const rpc = useRpc(async (signal) => (crewId ? await api.lessons.listCrewConventions({ crewId }, { signal }) : undefined), [crewId]);
  const [query, setQuery] = useState("");
  const [busy, setBusy] = useState<string>();
  const [deleting, setDeleting] = useState<Convention>();
  const toast = useToast();

  const run = async (id: string, call: () => Promise<unknown>, done: string) => {
    setBusy(id);
    try {
      await call();
      toast(done, "success");
      rpc.reload();
    } catch (err) {
      toast(friendlyError(err), "danger");
    } finally {
      setBusy(undefined);
    }
  };

  const active = useMemo(() => rpc.data?.active ?? [], [rpc.data]);
  const words = query.trim().toLowerCase();
  const shown = words ? active.filter((c) => c.lesson?.text.toLowerCase().includes(words)) : active;

  if (crewsLoading) return <Skeleton shape="cards" count={2} label="Loading conventions" />;
  if (!crew) {
    return (
      <EmptyState icon={<GraduationCap size={22} />} title="Conventions belong to a crew">
        You aren't in a crew yet. A crew's bots follow its conventions; your own lessons are under Lessons.
      </EmptyState>
    );
  }
  const skill = rpc.data?.skillName || `${crew.slug}-conventions`;

  return (
    <div className="conventions">
      {crews.length > 1 && (
        <div className="filters">
          <Field label="Crew">
            {(id) => (
              <Select id={id} value={crewId} onChange={(e) => setChosen(e.target.value)}>
                {crews.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        </div>
      )}
      <States rpc={rpc} loading={<Skeleton shape="cards" count={3} label="Loading conventions" />} errorTitle="Conventions didn't load">
        {(data) => {
          const suggested = data?.suggested ?? [];
          if (active.length === 0 && suggested.length === 0) {
            return (
              <EmptyState icon={<GraduationCap size={22} />} title="No lessons yet">
                When a reviewer comment or Verifier note comes up, the bot writes it down and it shows here as a suggestion. Promote it and every bot on the crew
                follows it through <code>{skill}</code>.
              </EmptyState>
            );
          }
          return (
            <>
              <section aria-labelledby="conv-suggested" className="section">
                <h2 id="conv-suggested" className="conv-title">
                  Suggested
                </h2>
                {suggested.length === 0 ? (
                  <p className="muted conv-none">
                    <CheckCircle2 size={16} aria-hidden /> No suggested lessons right now. New ones appear when a bot writes down a reviewer or Verifier note.
                  </p>
                ) : (
                  <ul className="stack">
                    {suggested.map((c) => (
                      <li key={c.lesson!.id}>
                        <article className="card conv-suggestion" aria-label={`Suggested: ${c.lesson!.text}`}>
                          <Source c={c} me={me} />
                          <p className="lesson-text">{c.lesson!.text}</p>
                          {c.lesson!.status === LessonStatus.PROPOSED && <p className="muted small">Not in use yet: promoting it puts it into use.</p>}
                          <div className="lesson-actions">
                            <Button
                              variant="primary"
                              size="sm"
                              busy={busy === c.lesson!.id}
                              onClick={() =>
                                void run(c.lesson!.id, () => api.lessons.promoteLessonToConventions({ id: c.lesson!.id }), `Promoted to ${crew.name}'s conventions.`)
                              }
                            >
                              Promote to crew conventions
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={busy === c.lesson!.id}
                              onClick={() => void run(c.lesson!.id, () => api.lessons.retireLesson({ id: c.lesson!.id, reason: "Dismissed as a convention" }), "Dismissed.")}
                            >
                              Dismiss
                            </Button>
                          </div>
                        </article>
                      </li>
                    ))}
                  </ul>
                )}
              </section>
              <section aria-labelledby="conv-active" className="section">
                <div className="conv-head">
                  <div>
                    <h2 id="conv-active" className="conv-title">
                      Active in {skill}
                    </h2>
                    <p className="muted small">
                      {active.length} active {active.length === 1 ? "rule" : "rules"} · every bot on {crew.name} recalls them
                      {data?.libraryEntryId && (
                        <>
                          {" · "}
                          <Link to={`/library/${data.libraryEntryId}`}>the skill in the Library</Link>
                        </>
                      )}
                    </p>
                  </div>
                  <div className="search">
                    <Search size={16} aria-hidden />
                    <label htmlFor="conv-search" className="sr-only">
                      Search conventions
                    </label>
                    <input id="conv-search" className="input" type="search" placeholder="Search conventions" value={query} onChange={(e) => setQuery(e.target.value)} />
                  </div>
                </div>
                {active.length === 0 ? (
                  <p className="muted">No conventions yet. Promote a suggestion above to make it the crew's first rule.</p>
                ) : shown.length === 0 ? (
                  <EmptyState title="No conventions match">
                    Try another word.{" "}
                    <Button variant="ghost" size="sm" onClick={() => setQuery("")}>
                      Clear search
                    </Button>
                  </EmptyState>
                ) : (
                  <div className="card conv-list">
                    {shown.map((c) => (
                      <Expandable
                        key={c.lesson!.id}
                        summary={
                          <span className="conv-rule">
                            <span className="conv-rule-text">{c.lesson!.text}</span>
                            <span className="muted small">
                              Promoted {day(c.lesson!.conventionAt?.seconds)} · {appliedText(c.appliedMergeRequestCount)}
                            </span>
                          </span>
                        }
                      >
                        <div className="conv-detail">
                          <Badge tone="success">Active</Badge>
                          <Source c={c} me={me} />
                          <Button size="sm" variant="ghost" onClick={() => setDeleting(c)}>
                            Delete rule
                          </Button>
                        </div>
                      </Expandable>
                    ))}
                  </div>
                )}
              </section>
            </>
          );
        }}
      </States>
      <ConfirmDialog
        open={!!deleting}
        title="Delete this rule?"
        confirmLabel="Delete rule"
        tone="danger"
        onCancel={() => setDeleting(undefined)}
        onConfirm={async () => {
          if (!deleting?.lesson) return;
          await api.lessons.retireLesson({ id: deleting.lesson.id, reason: "Deleted from the crew's conventions" });
          setDeleting(undefined);
          toast("Rule deleted. Bots stop following it.", "success");
          rpc.reload();
        }}
      >
        “{deleting?.lesson?.text}” leaves {crew.name}'s conventions and bots stop following it. It stays under Lessons as retired, where it can be put back into use.
      </ConfirmDialog>
    </div>
  );
}
