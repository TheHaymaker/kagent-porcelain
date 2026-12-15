import { useState, type ReactNode } from "react";
import { Link, useParams } from "react-router";
import { CheckCircle2, Circle, CircleDot } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { isPlatform } from "@/auth/roles";
import { nameFromProject } from "@/apps/LinkProjectDialog";
import { AUTONOMY_TITLE, AUTONOMY_WHAT } from "@/bots/logic";
import { currentStep, FACTORY_PRESET, FACTORY_STEPS, factoryProjects, presetApplied, presetBots, type FactoryStep } from "@/crews/factory";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { type ImportOpenIssuesResponse, type Integration } from "@/gen/workbench/v1/integrations_pb";
import { ReadinessKind } from "@/gen/workbench/v1/readiness_pb";
import { parseLabels } from "@/pages/integrations/IntegrationDetailPage";
import { SESSIONS_AT_A_TIME } from "@/pages/workItemParts";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { Badge } from "@/ui/Badge";
import { Button, ButtonLink } from "@/ui/Button";
import { Field, Select, TextInput } from "@/ui/Field";
import { ErrorBanner, Loading } from "@/ui/States";
import { useToast } from "@/ui/Toast";
import { Breadcrumbs } from "@/ui/Breadcrumbs";
import { AddIntegrationDialog } from "../integrations/AddIntegrationDialog";

/**
 * "Set up a software factory" (P5.7, PR #9 step 13): a crew becomes a
 * factory in one sitting. Four steps, each done with calls that already
 * exist: link a GitLab project as an app, apply the Software factory
 * preset, check the project's readiness (its token and label filter), and
 * start, with or without importing the open issues.
 */
export function FactorySetupPage() {
  const { crewId = "" } = useParams();
  const { me } = useAuth();
  const toast = useToast();
  const platform = isPlatform(me);
  const data = useRpc(
    async (signal) => {
      const [crew, integrations, templates, botTemplates, bots] = await Promise.all([
        api.crews.getCrew({ id: crewId }, { signal }),
        api.integrations.listIntegrations({ crewId }, { signal }),
        api.crews.listCrewTemplates({}, { signal }),
        api.bots.listBotTemplates({}, { signal }),
        api.bots.listBots({ crewId }, { signal }),
      ]);
      return { crew: crew.crew, integrations: integrations.integrations, templates: templates.templates, botTemplates: botTemplates.templates, bots: bots.bots };
    },
    [crewId],
  );
  const [chosen, setChosen] = useState("");
  const [appName, setAppName] = useState("");
  const [busy, setBusy] = useState<string>();
  const [error, setError] = useState<string>();
  const [applied, setApplied] = useState(false);
  const [imported, setImported] = useState<ImportOpenIssuesResponse>();
  const [started, setStarted] = useState(false);
  const [checked, setChecked] = useState(0);
  const [addOpen, setAddOpen] = useState(false);

  const projects = data.data ? factoryProjects(data.data.integrations, crewId) : [];
  const project = projects.find((p) => p.id === chosen) ?? projects[0];
  const readiness = useRpc(
    async (signal) => (await api.readiness.getReadiness({ kind: ReadinessKind.INTEGRATION, id: project?.id ?? "" }, { signal })).ready,
    [project?.id, checked, applied],
    { enabled: !!project },
  );

  if (data.error && !data.data) return <div className="page"><ErrorBanner message={data.error} onRetry={data.reload} /></div>;
  if (!data.data?.crew) return <div className="page"><Loading label="Loading the crew" /></div>;
  const { crew, templates, botTemplates, bots } = data.data;
  const maintainer = crew.callerRole === CrewRole.MAINTAINER || platform;
  const preset = templates.find((t) => t.name === FACTORY_PRESET);
  const presetList = presetBots(preset, botTemplates, bots);
  const done = { link: !!project?.appId, preset: applied || presetApplied(presetList), ready: readiness.data === true };
  const current = started ? undefined : currentStep(done);

  const act = async (key: string, fn: () => Promise<void>) => {
    setBusy(key);
    setError(undefined);
    try {
      await fn();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(undefined);
    }
  };
  const link = (i: Integration) =>
    act("link", async () => {
      const { app } = await api.apps.linkApp({ integrationId: i.id, name: appName.trim() });
      toast(`${app?.name ?? i.name} is linked.`, "success");
      data.reload();
    });
  const apply = () =>
    act("preset", async () => {
      const res = await api.crews.applyCrewTemplate({ crewId, template: FACTORY_PRESET });
      setApplied(true);
      toast(res.bots.length ? `Added ${res.bots.join(", ")}.` : "The crew already had every bot of the crew template.", "success");
      data.reload();
    });
  const start = (withImport: boolean) =>
    act(withImport ? "import" : "start", async () => {
      if (withImport && project) setImported(await api.integrations.importOpenIssues({ id: project.id }));
      setStarted(true);
    });

  const state = (id: FactoryStep): "done" | "current" | "todo" => {
    if (started || (id !== "start" && done[id])) return "done";
    return id === current ? "current" : "todo";
  };

  return (
    <div className="page factory-setup">
      <Breadcrumbs items={[{ label: "Crews", to: "/crews" }, { label: crew.name, to: `/crews/${crewId}` }, { label: "Software factory" }]} />
      <header className="page-header">
        <div>
          <h1>Set up a software factory</h1>
          <p className="page-desc">
            A software factory is a crew whose bots turn a GitLab project's issues into draft merge requests for people to review. Nothing merges or deploys
            without a person.
          </p>
        </div>
      </header>

      <ol className="factory-stepper" aria-label="Steps">
        {FACTORY_STEPS.map((s, i) => {
          const st = state(s.id);
          const Icon = st === "done" ? CheckCircle2 : st === "current" ? CircleDot : Circle;
          return (
            <li key={s.id} className={`factory-stepper-item is-${st}`} aria-current={st === "current" ? "step" : undefined}>
              <Icon size={18} aria-hidden />
              <span>
                {i + 1}. {s.title}
              </span>
              <span className="sr-only">{st === "done" ? " (done)" : st === "current" ? " (now)" : " (to do)"}</span>
            </li>
          );
        })}
      </ol>

      {!maintainer && (
        <div className="banner banner-info" role="status">
          Only a crew maintainer or a platform engineer sets up its factory. You can read where it stands.
        </div>
      )}
      {error && <ErrorBanner message={error} />}

      <Step n={1} id="link" title="Link a project" state={state("link")}>
        {projects.length === 0 ? (
          <>
            <p>{crew.name} has no GitLab project connected yet. Add it as an integration of this crew, and it shows up here.</p>
            {maintainer && !crew.archived && (
              <Button variant="primary" onClick={() => setAddOpen(true)}>
                Add integration
              </Button>
            )}
            <AddIntegrationDialog open={addOpen} onClose={() => setAddOpen(false)} platform={platform} crewId={crewId} onAdded={data.reload} />
          </>
        ) : (
          <>
            {projects.length > 1 && (
              <Field label="Project">
                {(id) => (
                  <Select id={id} value={project?.id} onChange={(e) => setChosen(e.target.value)}>
                    {projects.map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.target || p.name}
                      </option>
                    ))}
                  </Select>
                )}
              </Field>
            )}
            {project?.appId ? (
              <p>
                <strong>{project.target || project.name}</strong> is linked as an app of this crew. <Link to={`/made/${project.appId}`}>Open the app</Link>
              </p>
            ) : (
              project && (
                <>
                  <p>
                    <strong>{project.target || project.name}</strong> is connected but not linked. Linking makes it an app of this crew, with an Inbox of its
                    issues and a board. Workbench doesn't deploy linked projects.
                  </p>
                  <Field label="App name (optional)" hint="3 to 40 lowercase letters, digits and dashes. Left empty, it is taken from the project.">
                    {(id, hintId) => (
                      <TextInput id={id} aria-describedby={hintId} value={appName} disabled={!maintainer} onChange={(e) => setAppName(e.target.value)} placeholder={nameFromProject(project.target)} />
                    )}
                  </Field>
                  <Button variant="primary" busy={busy === "link"} disabled={!maintainer} onClick={() => void link(project)}>
                    Link {project.target || project.name}
                  </Button>
                </>
              )
            )}
          </>
        )}
      </Step>

      <Step n={2} id="preset" title="Add the bots" state={state("preset")}>
        {!preset ? (
          <p className="muted">This Workbench has no Software factory crew template.</p>
        ) : (
          <>
            <p>
              <strong>{preset.title}.</strong> {preset.description}
            </p>
            <ul className="factory-bots" aria-label={`Bots in the ${preset.title} crew template`}>
              {presetList.map((b) => (
                <li key={b.name} className="factory-bot">
                  <div className="factory-bot-head">
                    <strong>{b.displayName}</strong>
                    <span className="type-chip" title={AUTONOMY_WHAT[b.autonomy]}>
                      {AUTONOMY_TITLE[b.autonomy]}
                    </span>
                    {b.exists ? <Badge tone="success">In the crew</Badge> : b.ifAlertSource ? <Badge>Only with an alert source</Badge> : <Badge tone="info">Will be added</Badge>}
                  </div>
                  {b.goal && <p className="small">{b.goal}</p>}
                  <p className="small muted">{b.takesWorkFrom}</p>
                </li>
              ))}
            </ul>
            <p className="small muted">
              The chip is each bot's dial: suggest comments only, draft works on its own branch and opens draft merge requests. No bot goes above the crew's
              ceiling, and the crew can turn any dial down later.
            </p>
            {done.preset ? (
              <p>The crew has every bot of the crew template.</p>
            ) : platform ? (
              <Button variant="primary" busy={busy === "preset"} disabled={crew.archived} onClick={() => void apply()}>
                Add the bots
              </Button>
            ) : (
              <p>Adding the bots also gives them tools, and a platform engineer adds tools on the crew's page. Ask one to open this page and add the bots.</p>
            )}
          </>
        )}
      </Step>

      <Step n={3} id="ready" title="Check readiness" state={state("ready")}>
        {!project ? (
          <p className="muted">Link a project first.</p>
        ) : (
          <>
            <ReadinessPanel key={`${project.id}:${checked}:${String(applied)}`} kind={ReadinessKind.INTEGRATION} id={project.id} here={`/crews/${crewId}/factory`} />
            <dl className="kv">
              <div>
                <dt>Access token</dt>
                <dd>
                  {project.hasCredential ? (
                    <>Stored{project.credentialHint ? ` (${project.credentialHint})` : ""}. Bots comment and open merge requests with it.</>
                  ) : (
                    <>
                      None stored, so bots can't comment or open merge requests on the project. <Link to={`/integrations/${project.id}`}>Add an access token</Link>
                    </>
                  )}
                </dd>
              </div>
            </dl>
            <LabelFilter
              key={project.id}
              integration={project}
              disabled={!maintainer}
              onSaved={() => {
                data.reload();
                setChecked((n) => n + 1);
              }}
            />
            <p className="factory-ready">
              {readiness.data === true ? (
                <Badge tone="success">Ready</Badge>
              ) : (
                <>
                  <Badge tone="warning">Something still needs you</Badge>{" "}
                  <Button size="sm" variant="ghost" onClick={() => setChecked((n) => n + 1)}>
                    Check again
                  </Button>
                </>
              )}
            </p>
          </>
        )}
      </Step>

      <Step n={4} id="start" title="Start" state={state("start")}>
        {started ? (
          <div role="status">
            <p>
              <strong>The factory is running.</strong>{" "}
              {imported
                ? `${imported.queued} open ${imported.queued === 1 ? "issue was" : "issues were"} brought in${imported.alreadyPresent ? `, ${imported.alreadyPresent} were already here` : ""}${imported.remaining ? `, and ${imported.remaining} wait for the next import` : ""}.`
                : "New issues and merge requests arrive from now on; the open ones were not imported."}
            </p>
            {imported?.warning && <p className="muted">{imported.warning}</p>}
            {project?.appId && (
              <ButtonLink to={`/made/${project.appId}?tab=inbox`} variant="secondary">
                Open the project's Inbox
              </ButtonLink>
            )}
          </div>
        ) : (
          <>
            <p>
              Starting imports the project's open issues{project?.labelFilter.length ? ` labelled ${project.labelFilter.join(", ")}` : ""} and gives them to
              the crew's default bot.
            </p>
            <p className="small muted">
              Bots take them {SESSIONS_AT_A_TIME} at a time; the rest wait for a free slot. One import brings in at most 500 issues, and each session spends
              from the crew's budget.
            </p>
            <div className="row-actions">
              <Button variant="primary" busy={busy === "import"} disabled={!maintainer || current !== "start"} onClick={() => void start(true)}>
                Start the factory
              </Button>
              <Button busy={busy === "start"} disabled={!maintainer || current !== "start"} onClick={() => void start(false)}>
                Start without importing
              </Button>
            </div>
            {current !== "start" && <p className="small muted">Finish the steps above first.</p>}
          </>
        )}
      </Step>
    </div>
  );
}

function Step({ n, id, title, state, children }: { n: number; id: FactoryStep; title: string; state: "done" | "current" | "todo"; children: ReactNode }) {
  return (
    <section className={`card factory-step is-${state}`} aria-labelledby={`factory-${id}`}>
      <div className="section-head">
        <h2 id={`factory-${id}`}>
          {n}. {title}
        </h2>
        {state === "done" && <Badge tone="success">Done</Badge>}
      </div>
      {children}
    </section>
  );
}

/** Which issues are routed to bots: only those with one of these labels, or every issue. */
function LabelFilter({ integration, disabled, onSaved }: { integration: Integration; disabled: boolean; onSaved: () => void }) {
  const [text, setText] = useState(integration.labelFilter.join(", "));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const labels = parseLabels(text);
  const changed = labels.join("\n") !== integration.labelFilter.join("\n");
  const save = async () => {
    setBusy(true);
    setError(undefined);
    try {
      await api.integrations.updateIntegration({ id: integration.id, updateMask: ["label_filter"], labelFilter: labels });
      onSaved();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="factory-labels">
      <Field label="Label filter" hint="Only issues with one of these labels go to bots. Separate labels with commas; leave it empty for every issue.">
        {(id, hintId) => <TextInput id={id} aria-describedby={hintId} value={text} disabled={disabled} onChange={(e) => setText(e.target.value)} placeholder="workbench, bug" />}
      </Field>
      {error && <ErrorBanner message={error} />}
      <Button size="sm" busy={busy} disabled={disabled || !changed} onClick={() => void save()}>
        Save the filter
      </Button>
    </div>
  );
}
