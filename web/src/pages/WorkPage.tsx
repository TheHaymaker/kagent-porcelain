import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { useWorkspace } from "@/layout/Workspace";
import { AppOrigin } from "@/gen/workbench/v1/apps_pb";
import { GoalStatus, type Goal } from "@/gen/workbench/v1/work_pb";
import { Button, ButtonLink } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { Expandable } from "@/ui/Expandable";
import { PageHeader } from "@/ui/PageHeader";
import { ErrorBanner, ErrorState, Skeleton } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { WorkBoard } from "@/work/Board";
import { boardApps, COLUMN_HINT, COLUMNS, GOAL_STATUS_LABEL, TASK_STATUS_LABEL } from "@/work/logic";
import { NewGoalDialog } from "@/work/NewGoal";
import type { BoardScope } from "@/work/useBoard";

type ScopeKind = "app" | "crew" | "goal";
const KINDS: { value: ScopeKind; label: string }[] = [
  { value: "app", label: "An app" },
  { value: "crew", label: "A crew" },
  { value: "goal", label: "One goal" },
];

/**
 * The Board, one per goal, app or crew, chosen in the address (?app=, ?crew=,
 * ?goal=). With one goal chosen it is headed by the goal's own title, under a
 * Board › goal trail (P2.25).
 */
export function WorkPage() {
  const [search, setSearch] = useSearchParams();
  const { me } = useAuth();
  const { mode } = useWorkspace();
  const kind: ScopeKind = search.get("crew") ? "crew" : search.get("goal") ? "goal" : "app";
  const id = search.get(kind) ?? "";
  const toast = useToast();
  const [creating, setCreating] = useState(false);

  const goals = useRpc(async (signal) => (await api.work.listGoals({ page: { pageSize: 200 } }, { signal })).goals, []);
  const apps = useRpc(async (signal) => (await api.apps.listApps({}, { signal })).apps, []);
  const crews = useRpc(async (signal) => (await api.crews.listCrews({}, { signal })).crews, []);

  // With nothing chosen, open the most recently changed open goal (the list
  // comes newest first), or the newest goal when none is open. Goals for one
  // person alone count too, so "No work here yet" shows only when there are none.
  const landing = !id ? (goals.data?.find((g) => g.status === GoalStatus.OPEN) ?? goals.data?.[0]) : undefined;
  useEffect(() => {
    if (landing) setSearch({ goal: landing.id }, { replace: true });
  }, [landing, setSearch]);

  const appChoices = boardApps(apps.data ?? [], goals.data ?? [], me?.person?.id);
  const choices =
    kind === "app"
      ? appChoices.map((a) => ({ value: a.id, label: a.name }))
      : kind === "crew"
        ? (crews.data ?? []).map((c) => ({ value: c.id, label: c.name }))
        : (goals.data ?? []).map((g) => ({ value: g.id, label: `${g.title} (${GOAL_STATUS_LABEL[g.status].toLowerCase()})` }));
  if (id && !choices.some((c) => c.value === id)) choices.unshift({ value: id, label: id });

  const goal = kind === "goal" && id ? goals.data?.find((g) => g.id === id) : undefined;

  const scope: BoardScope = kind === "app" ? { appId: id } : kind === "crew" ? { crewId: id } : { goalId: id };
  // A goal opened on its own board still belongs to an app or a crew.
  const formScope: BoardScope = goal ? { appId: goal.appId, crewId: goal.crewId } : scope;

  // The same crew's Inbox, or a linked project's own (P5.3). Maker mode has
  // no Inbox, and an app Workbench built has no Inbox tab.
  const boardApp = kind === "app" && id ? apps.data?.find((a) => a.id === id) : undefined;
  const inbox =
    mode === "maker"
      ? undefined
      : kind === "crew" && id
        ? `/inbox?crew=${id}`
        : kind === "app" && id
          ? boardApp?.origin === AppOrigin.LINKED
            ? `/made/${id}?tab=inbox`
            : undefined
          : "/inbox";

  // Show the board the new goal is on: its app's, its crew's, or its own.
  const created = (g: Goal) => {
    setCreating(false);
    toast(`Goal “${g.title}” created`, "success");
    goals.reload();
    setSearch(g.appId ? { app: g.appId } : g.crewId ? { crew: g.crewId } : { goal: g.id });
  };

  return (
    <div className="page page-wide">
      {goal && <Breadcrumbs items={[{ label: "Board", to: "/board" }, { label: goal.title }]} />}
      <PageHeader
        eyebrow={goal ? "Goal" : undefined}
        title={goal ? goal.title : "Board"}
        description={
          mode === "maker"
            ? "Each goal is split into tasks. A task is done when a check passes or you say it works."
            : "Each goal is split into tasks. An agent or bot does each task, and a separate check decides when it's done: tests, a reviewer, the Verifier or you. Press Start on a ready task to begin."
        }
        actions={
          <>
            {inbox && (
              <ButtonLink to={inbox} variant="secondary">
                Inbox
              </ButtonLink>
            )}
            {goal && (
              <ButtonLink to={`/board/goals/${goal.id}/dependencies`} variant="secondary">
                What this goal needs
              </ButtonLink>
            )}
            <Button variant="primary" onClick={() => setCreating(true)}>
              Add a goal
            </Button>
          </>
        }
      />
      <NewGoalDialog open={creating} onClose={() => setCreating(false)} onCreated={created} scope={formScope} apps={apps.data ?? []} crews={crews.data ?? []} />
      {/* The columns, each in one line (T1-5); the same lines sit under each column's heading. */}
      <Expandable summary="How the board works" className="board-how">
        <dl className="board-how-list">
          {COLUMNS.map((s) => (
            <div key={s}>
              <dt>{TASK_STATUS_LABEL[s]}</dt>
              <dd>{COLUMN_HINT[s]}</dd>
            </div>
          ))}
        </dl>
      </Expandable>
      <div className="filters" role="search" aria-label="Choose a board">
        <Field label="Board for">
          {(fid) => (
            <Select
              id={fid}
              value={kind}
              onChange={(e) => {
                const k = e.target.value as ScopeKind;
                const first = k === "app" ? appChoices[0]?.id : k === "crew" ? crews.data?.[0]?.id : goals.data?.[0]?.id;
                setSearch(first ? { [k]: first } : { [k]: "" });
              }}
            >
              {KINDS.map((k) => (
                <option key={k.value} value={k.value}>
                  {k.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label={kind === "app" ? "App" : kind === "crew" ? "Crew" : "Goal"}>
          {(fid) => (
            <Select id={fid} value={id} onChange={(e) => setSearch({ [kind]: e.target.value })}>
              {!id && <option value="">Choose…</option>}
              {choices.map((c) => (
                <option key={c.value} value={c.value}>
                  {c.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>
      {/* With a board chosen it loads on its own; the goals only fill the pickers. */}
      {goals.error && (id ? <ErrorBanner message={goals.error} onRetry={goals.reload} /> : <ErrorState title="Goals didn't load" message={goals.error} onRetry={goals.reload} />)}
      {!id && !goals.data && !goals.error && <Skeleton shape="cards" count={3} label="Loading the board" />}
      {id ? (
        <WorkBoard key={`${kind}:${id}`} scope={scope} />
      ) : (
        goals.data?.length === 0 && (
          <WorkBoard
            scope={{}}
            emptyHint="When you ask for an app, or a bot picks up a ticket, the plan's tasks show up here."
          />
        )
      )}
    </div>
  );
}
