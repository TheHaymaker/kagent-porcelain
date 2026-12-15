import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from "react";
import { CheckCircle2, CircleDashed, ExternalLink, Eye, Laptop, Loader2, Monitor, RotateCw, ScanEye, Smartphone, Tablet, X, XCircle } from "lucide-react";
import { api } from "@/api/clients";
import { useRpc } from "@/api/useRpc";
import { config } from "@/config";
import { EnvironmentName, type App } from "@/gen/workbench/v1/apps_pb";
import { useWorkspace } from "@/layout/Workspace";
import { relativeTime, safeHttpsUrl } from "@/lib/format";
import { Badge } from "@/ui/Badge";
import { IconButton } from "@/ui/Button";
import { EmptyState } from "@/ui/States";
import { Tooltip } from "@/ui/Tooltip";
import { DEVICE_WIDTH, PREVIEW_SANDBOX, type DeviceWidth } from "./previewUrl";
import { usePreviewLink } from "./usePreviewLink";
import { latestVerifierRun, type VerifierRun, type VerifierStep } from "./verifier";

/** The conversation's app: the one whose session this is. Polled, because the builder registers it mid-conversation. */
export function useConversationApp(sessionId: string) {
  return useRpc(async (signal) => (await api.apps.listApps({}, { signal })).apps.find((a) => a.sessionId === sessionId), [sessionId], { pollMs: 10000 });
}

export function previewEnvironment(app: App | undefined) {
  return app?.environments.find((e) => e.name === EnvironmentName.PREVIEW);
}

const WIDTH_KEY = "workbench.preview.width";
export const PREVIEW_MIN = 360;
const PREVIEW_DEFAULT = 600;

export function usePreviewWidth(): [number, (w: number) => void] {
  const [width, setWidth] = useState(() => {
    try {
      const saved = Number(localStorage.getItem(WIDTH_KEY));
      return saved >= PREVIEW_MIN ? saved : PREVIEW_DEFAULT;
    } catch {
      return PREVIEW_DEFAULT;
    }
  });
  const set = (w: number) => {
    const max = typeof window !== "undefined" ? Math.max(PREVIEW_MIN, window.innerWidth - 560) : 1200;
    const next = Math.round(Math.min(max, Math.max(PREVIEW_MIN, w)));
    setWidth(next);
    try {
      localStorage.setItem(WIDTH_KEY, String(next));
    } catch {
      /* storage unavailable */
    }
  };
  return [width, set];
}

/** The drag handle on the panel's left edge; arrow keys resize too. */
export function ResizeHandle({ width, onResize }: { width: number; onResize: (w: number) => void }) {
  const drag = useRef<{ x: number; w: number } | undefined>(undefined);
  const onPointerDown = (e: PointerEvent<HTMLDivElement>) => {
    drag.current = { x: e.clientX, w: width };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  };
  const onPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    if (drag.current) onResize(drag.current.w + (drag.current.x - e.clientX));
  };
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "ArrowLeft") onResize(width + 40);
    else if (e.key === "ArrowRight") onResize(width - 40);
    else return;
    e.preventDefault();
  };
  return (
    <div
      className="resize-handle"
      role="separator"
      aria-orientation="vertical"
      aria-label="Resize the test version"
      aria-valuenow={width}
      aria-valuemin={PREVIEW_MIN}
      tabIndex={0}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={() => (drag.current = undefined)}
      onPointerCancel={() => (drag.current = undefined)}
      onKeyDown={onKey}
    />
  );
}

/** Who the Verifier is, beside the button that shows its run. */
export const VERIFIER_HINT = "The Verifier is an agent that tries the app like a person would and records what it saw.";

const DEVICES: { key: DeviceWidth; label: string; icon: typeof Monitor }[] = [
  { key: "desktop", label: "Full width", icon: Monitor },
  { key: "tablet", label: "Tablet width", icon: Tablet },
  { key: "phone", label: "Phone width", icon: Smartphone },
];

/**
 * The live preview of the conversation's app: its test version framed from the
 * preview proxy's own origin (through a link the API signs for this person),
 * with the Verifier's run from the work ledger over it — its steps as a timeline, and its screenshots on top of the frame.
 */
export function PreviewPanel({ app, onClose }: { app: App; onClose?: () => void }) {
  const env = previewEnvironment(app);
  const cfg = config();
  const link = usePreviewLink(app);
  const target = link.target;
  const [device, setDevice] = useState<DeviceWidth>("desktop");
  const [reloads, setReloads] = useState(0);
  const [demo, setDemo] = useState<string>();
  const [showVerifier, setShowVerifier] = useState(true);
  const [selected, setSelected] = useState<number>();
  const [follow, setFollow] = useState(true);
  // Maker mode says the test version opens in a new tab, and keeps the reason under Technical details.
  const maker = useWorkspace().mode === "maker";

  // Mock mode without a preview origin frames a stand-in page, inline and
  // without scripts: there is no real test version to show.
  const mockDemo = cfg.mock && target.kind === "unconfigured";
  useEffect(() => {
    if (!mockDemo) return;
    let live = true;
    void import("@/mock/previewDemo").then((m) => live && setDemo(m.demoPreviewHtml(app.name)));
    return () => {
      live = false;
    };
  }, [mockDemo, app.name]);

  // Poll quickly only while the Verifier is working.
  const [livePoll, setLivePoll] = useState(true);
  const board = useRpc(async (signal) => (await api.work.getBoard({ appId: app.id }, { signal })).board, [app.id], { pollMs: livePoll ? 2500 : 20000 });
  const run = latestVerifierRun(board.data);
  const isLive = !!run?.live;
  useEffect(() => {
    if (board.data) setLivePoll(isLive);
  }, [board.data, isLive]);
  // A new tab opens the test version itself, signed in as the person.
  const newTab = safeHttpsUrl(env?.url);
  const width = DEVICE_WIDTH[device];

  // While the Verifier works, follow it: its newest screenshot is on top.
  const withShots = run?.steps.map((s, i) => ({ s, i })).filter(({ s }) => s.evidence.some((e) => e.image)) ?? [];
  const followIndex = run?.live && follow ? withShots.at(-1)?.i : undefined;
  const overlayIndex = selected ?? followIndex;
  const overlayStep = overlayIndex !== undefined ? run?.steps[overlayIndex] : undefined;

  return (
    <div className="preview">
      <div className="preview-toolbar" role="toolbar" aria-label="Preview controls">
        <div className="segmented" role="group" aria-label="Device width">
          {DEVICES.map((d) => (
            <button key={d.key} type="button" className="seg" aria-pressed={device === d.key} title={d.label} aria-label={d.label} onClick={() => setDevice(d.key)}>
              <d.icon size={16} aria-hidden />
            </button>
          ))}
        </div>
        <span className="preview-address" title={newTab}>
          <Laptop size={14} aria-hidden /> {newTab ? newTab.replace(/^https?:\/\//, "").replace(/\/$/, "") : "No test version yet"}
        </span>
        <IconButton label="Reload the test version" onClick={() => (target.kind === "framed" ? link.reload() : setReloads((n) => n + 1))} disabled={target.kind !== "framed" && !demo}>
          <RotateCw size={16} />
        </IconButton>
        {newTab && (
          <a className="icon-btn" href={newTab} target="_blank" rel="noopener noreferrer" aria-label="Open in a new tab" title="Open in a new tab">
            <ExternalLink size={16} aria-hidden />
          </a>
        )}
        {run && (
          // Says who the Verifier is; it sits at the panel's right, so the tooltip runs leftward.
          <Tooltip below align="end" text={VERIFIER_HINT}>
            {(hint) => (
              <IconButton
                label={showVerifier ? "Hide the Verifier" : "Show the Verifier"}
                title={undefined}
                aria-describedby={hint}
                aria-pressed={showVerifier}
                onClick={() => setShowVerifier((v) => !v)}
              >
                <ScanEye size={16} />
              </IconButton>
            )}
          </Tooltip>
        )}
        {onClose && (
          <IconButton label="Close the test version" onClick={onClose}>
            <X size={16} />
          </IconButton>
        )}
      </div>

      <div className="preview-stage">
        <div className={`preview-device device-${device}`} style={width ? { width } : undefined}>
          {!env ? (
            <EmptyState icon={<Eye size={22} />} title="No test version yet">
              The test version appears here once the builder puts one up.
            </EmptyState>
          ) : target.kind === "framed" && link.url ? (
            // Keyed by the link: each one opens once, and a new one (Reload, a new deploy) starts the frame again.
            <iframe key={link.url} className="preview-frame" title={`Test version of ${app.name}`} src={link.url} sandbox={PREVIEW_SANDBOX} referrerPolicy="no-referrer" allow="" />
          ) : target.kind === "framed" && link.error ? (
            <EmptyState icon={<Eye size={22} />} title="This test version can't be shown here">
              {link.error}
              {newTab && (
                <>
                  {" "}
                  <a href={newTab} target="_blank" rel="noopener noreferrer">
                    Open it in a new tab
                  </a>
                </>
              )}
            </EmptyState>
          ) : target.kind === "framed" ? (
            <div className="preview-loading muted small" role="status">
              <Loader2 size={16} className="spin" aria-hidden /> Opening the test version…
            </div>
          ) : mockDemo && demo ? (
            <iframe key={reloads} className="preview-frame" title={`Test version of ${app.name}`} srcDoc={demo} sandbox="" referrerPolicy="no-referrer" />
          ) : maker && (target.kind === "refused" || !mockDemo) ? (
            <CantOpenHere newTab={newTab} reason={target.kind === "refused" ? target.reason : "Showing test versions here isn't set up on this Workbench. Ask a platform engineer to set up the preview proxy."} />
          ) : target.kind === "refused" ? (
            <EmptyState icon={<Eye size={22} />} title="This test version can't be shown here">
              {target.reason}
            </EmptyState>
          ) : mockDemo ? null : (
            <EmptyState icon={<Eye size={22} />} title="Showing test versions here isn't set up on this Workbench">
              {newTab ? (
                <>
                  The test version opens in a new tab instead.{" "}
                  <a href={newTab} target="_blank" rel="noopener noreferrer">
                    Open it
                  </a>
                </>
              ) : (
                "Ask a platform engineer to set up the preview proxy."
              )}
            </EmptyState>
          )}
          {showVerifier && overlayStep && <ShotOverlay step={overlayStep} live={overlayIndex === followIndex && !!run?.live} onClose={() => (selected !== undefined ? setSelected(undefined) : setFollow(false))} />}
        </div>
      </div>

      {showVerifier && run && (
        <VerifierTimeline
          run={run}
          selected={overlayIndex}
          onSelect={(i) => {
            setSelected(i === selected ? undefined : i);
          }}
          following={follow}
          onFollow={() => {
            setSelected(undefined);
            setFollow(true);
          }}
        />
      )}
      {showVerifier && !run && board.data && env && <p className="preview-note muted small">The Verifier hasn't tried this version yet. It does once the build passes its tests.</p>}
    </div>
  );
}

/** Maker mode's one message when the test version can't be framed: open it in a new tab, with the reason underneath. */
function CantOpenHere({ newTab, reason }: { newTab?: string; reason: string }) {
  return (
    <EmptyState icon={<Eye size={22} />} title="The test version can't open inside Workbench.">
      {newTab && (
        <p>
          <a href={newTab} target="_blank" rel="noopener noreferrer">
            Open it in a new tab.
          </a>
        </p>
      )}
      <details>
        <summary>Technical details</summary>
        <p className="muted small">{reason}</p>
      </details>
    </EmptyState>
  );
}

function ShotOverlay({ step, live, onClose }: { step: VerifierStep; live: boolean; onClose: () => void }) {
  const shot = step.evidence.find((e) => e.image);
  if (!shot) return null;
  return (
    <figure className="shot-overlay" aria-label="The Verifier's screenshot">
      <div className="shot-head">
        {live ? (
          <Badge tone="danger" icon={<span className="live-dot" aria-hidden />}>
            Verifier · live
          </Badge>
        ) : (
          <Badge tone="info">Verifier's screenshot</Badge>
        )}
        <button type="button" className="btn btn-sm btn-secondary" onClick={onClose}>
          Back to your view
        </button>
      </div>
      <img src={shot.image} alt={shot.caption || step.step} />
      <figcaption>
        <strong>{step.step}</strong>
        {step.observed && <>: {step.observed}</>}
      </figcaption>
    </figure>
  );
}

const RESULT_LABEL = { pass: "Worked", fail: "Didn't work", blocked: "Couldn't try", running: "Trying now" } as const;

function ResultIcon({ result }: { result: VerifierStep["result"] }) {
  if (result === "pass") return <CheckCircle2 size={16} className="tone-success" aria-label={RESULT_LABEL.pass} />;
  if (result === "fail") return <XCircle size={16} className="tone-danger" aria-label={RESULT_LABEL.fail} />;
  if (result === "blocked") return <CircleDashed size={16} className="tone-warning" aria-label={RESULT_LABEL.blocked} />;
  return <Loader2 size={16} className="spin tone-info" aria-label={RESULT_LABEL.running} />;
}

function VerifierTimeline({ run, selected, onSelect, following, onFollow }: { run: VerifierRun; selected?: number; onSelect: (i: number) => void; following: boolean; onFollow: () => void }) {
  const done = run.steps.filter((s) => s.result !== "running").length;
  return (
    <section className="verifier" aria-label="The Verifier's run" aria-live="polite">
      <div className="verifier-head">
        <ScanEye size={16} aria-hidden />
        <strong>Verifier</strong>
        {run.live ? (
          <span className="muted small">
            Trying the app now · {done} {done === 1 ? "step" : "steps"} done
          </span>
        ) : run.verdict === "pass" ? (
          <Badge tone="success">It works</Badge>
        ) : run.verdict === "fail" ? (
          <Badge tone="danger">Found a problem</Badge>
        ) : (
          <Badge>Not sure</Badge>
        )}
        <span className="muted small verifier-when">{relativeTime(run.task.finishedAt ?? run.task.updatedAt)}</span>
        {run.live && !following && (
          <button type="button" className="btn btn-sm btn-ghost" onClick={onFollow}>
            Follow live
          </button>
        )}
      </div>
      {run.summary && <p className="small verifier-summary">{run.summary}</p>}
      <ol className="verifier-steps">
        {run.steps.map((s, i) => {
          const hasShot = s.evidence.some((e) => e.image);
          return (
            <li key={i}>
              <button
                type="button"
                className={`verifier-step result-${s.result}`}
                aria-current={selected === i ? "step" : undefined}
                disabled={!hasShot}
                onClick={() => onSelect(i)}
                title={hasShot ? "Show its screenshot over the preview" : undefined}
              >
                <ResultIcon result={s.result} />
                <span className="verifier-step-text">
                  <span>{s.step}</span>
                  {(s.observed || s.expected) && <span className="muted small">{s.result === "fail" && s.expected ? `Expected: ${s.expected}. ${s.observed}` : s.observed || s.expected}</span>}
                </span>
              </button>
            </li>
          );
        })}
      </ol>
    </section>
  );
}
