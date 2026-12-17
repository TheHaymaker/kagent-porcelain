import { useState } from "react";
import { Link } from "react-router";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { History } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { useAuth } from "@/auth/AuthContext";
import { abilities } from "@/auth/roles";
import { useWorkspace } from "@/layout/Workspace";
import { VerifyChain } from "./VerifyChain";
import { fullTime, personName } from "@/lib/format";
import { surfaceChoices, surfaceHint, surfaceLabel, type SurfaceId } from "@/audit/surfaces";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";
import { Field, Select } from "@/ui/Field";
import { FilterPills } from "@/ui/FilterPills";
import { PageHeader } from "@/ui/PageHeader";
import { EmptyState, Skeleton, States } from "@/ui/States";
import { JsonView } from "@/ui/JsonView";

const TYPES = [
  { value: "", label: "Everything" },
  { value: "approval.", label: "Approvals" },
  { value: "app.", label: "Apps and deploys" },
  { value: "conversation.", label: "Conversations" },
  { value: "schedule.", label: "Schedules" },
  { value: "work.", label: "Board" },
  { value: "bot.", label: "Bots" },
];
const RANGES = [
  { value: "1", label: "Last 24 hours" },
  { value: "7", label: "Last 7 days" },
  { value: "30", label: "Last 30 days" },
  { value: "", label: "Any time" },
];
/** Where an act started, as filter pills; Maker mode leaves out the technical ones. */
const surfacePills = (maker: boolean): { id: SurfaceId | "all"; label: string }[] => [
  { id: "all", label: "All" },
  ...surfaceChoices(maker).map((s) => ({ id: s.id, label: s.label })),
];

export function AuditPage() {
  const { me } = useAuth();
  const { auditor } = abilities(me);
  // The event code under each line is for engineers and auditors; a maker reads the sentence.
  const { mode } = useWorkspace();
  const showCodes = auditor || mode === "engineer";
  const [type, setType] = useState("");
  const [range, setRange] = useState("7");
  const [app, setApp] = useState("");
  const [surface, setSurface] = useState<SurfaceId | "all">("all");
  const apps = useRpc(async (signal) => (await api.apps.listApps({ mine: true }, { signal })).apps, []);
  const events = useRpc(
    async (signal) =>
      (
        await api.audit.listAuditEvents(
          {
            typePrefix: type,
            appId: app,
            surfaces: surface === "all" ? [] : [surface],
            since: range ? timestampFromDate(new Date(Date.now() - Number(range) * 86400_000)) : undefined,
            page: { pageSize: 100 },
          },
          { signal },
        )
      ).events,
    [type, range, app, surface],
  );
  // Only the filters that narrow the list, named as their pickers show them.
  const narrowing = [
    range && RANGES.find((r) => r.value === range)?.label,
    type && TYPES.find((t) => t.value === type)?.label,
    app && (apps.data?.find((a) => a.id === app)?.name ?? app),
    surface !== "all" && surfaceLabel(surface),
  ].filter((f): f is string => !!f);
  const clearFilters = () => {
    setType("");
    setRange("");
    setApp("");
    setSurface("all");
  };
  return (
    <div className="page">
      <PageHeader
        title="Activity"
        description="A permanent record of what was asked, approved, refused and done in your conversations."
        actions={auditor && <VerifyChain />}
      />
      <div className="filters" role="search" aria-label="Filter activity">
        <Field label="What">
          {(id) => (
            <Select id={id} value={type} onChange={(e) => setType(e.target.value)}>
              {TYPES.map((t) => (
                <option key={t.value} value={t.value}>
                  {t.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label="When">
          {(id) => (
            <Select id={id} value={range} onChange={(e) => setRange(e.target.value)}>
              {RANGES.map((t) => (
                <option key={t.value} value={t.value}>
                  {t.label}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label="App">
          {(id) => (
            <Select id={id} value={app} onChange={(e) => setApp(e.target.value)}>
              <option value="">All apps</option>
              {apps.data?.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>
      <FilterPills label="Started from" options={surfacePills(mode === "maker")} value={surface} onChange={setSurface} />
      <States
        rpc={events}
        loading={<Skeleton shape="rows" count={6} label="Loading activity" />}
        errorTitle="Activity didn't load"
        isEmpty={(items) => items.length === 0}
        empty={
          narrowing.length > 0 ? (
            <EmptyState
              icon={<History size={22} />}
              title="No activity matches"
              action={
                <Button variant="secondary" onClick={clearFilters}>
                  Clear filters
                </Button>
              }
            >
              {`Filtered by ${narrowing.join(", ")}.`}
            </EmptyState>
          ) : (
            <EmptyState icon={<History size={22} />} title="No activity yet">
              What's asked, approved, refused and done in your conversations shows up here.
            </EmptyState>
          )
        }
      >
        {(items) => (
          <ol className="audit-list">
            {items.map((e) => (
              <li key={e.id} className="audit-item">
                <span className="audit-dot" aria-hidden />
                <div className="audit-body">
                  <p className="audit-summary">{e.summary}</p>
                  <p className="muted small">
                    {personName(e.actor)}
                    {e.onBehalfOf && ` for ${personName(e.onBehalfOf)}`} · {fullTime(e.time)}
                  </p>
                  <p className="audit-links small">
                    {showCodes && <code className="audit-type">{e.type}</code>}
                    {e.sessionId && <Link to={`/c/${e.sessionId}`}>Conversation</Link>}
                    {e.approvalId && <Link to={`/approvals/${e.approvalId}`}>Approval</Link>}
                    {e.appId && <Link to={`/made/${e.appId}`}>App</Link>}
                  </p>
                  {e.detail && Object.keys(e.detail).length > 0 && (
                    <details>
                      <summary className="small">Details</summary>
                      <JsonView value={e.detail} />
                    </details>
                  )}
                </div>
                <div className="audit-surface" title={surfaceHint(e.surface) || undefined}>
                  {e.surface && (
                    <>
                      <span className="sr-only">Started from: </span>
                      <Badge>{surfaceLabel(e.surface)}</Badge>
                    </>
                  )}
                </div>
              </li>
            ))}
          </ol>
        )}
      </States>
    </div>
  );
}
