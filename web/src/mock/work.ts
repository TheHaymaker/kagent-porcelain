/**
 * The preview panel's Verifier in mock mode. The work ledger itself is
 * mock/ops.ts; this adds Verifier runs with screenshots to it: on
 * invoice-reminders' goal a Verifier is trying the test version "now" (each
 * board read reveals more of its steps, with a screenshot each, and its last
 * step fails, as a real run might), and lunch-poll's goal has a finished,
 * passing run.
 */
import { create, type JsonObject, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { AssigneeKind, TaskStatus, VerificationKind, VerificationOutcome, WorkTaskSchema, type WorkTask } from "@/gen/workbench/v1/work_pb";
import { now, type World } from "./world";

const ago = (minutes: number): Timestamp => timestampFromDate(new Date(Date.now() - minutes * 60_000));

function esc(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

/** A wireframe "screenshot" of the test version, as an SVG data URL. */
export function mockScreenshot(url: string, heading: string, rows: string[], note?: { text: string; ok: boolean }, highlight = -1): string {
  const rowSvg = rows
    .map(
      (r, i) =>
        `<rect x="32" y="${132 + i * 40}" width="576" height="32" rx="6" fill="${i === highlight ? "#dbeafe" : "#f3f4f6"}" stroke="${i === highlight ? "#2563eb" : "none"}" stroke-width="2"/>` +
        `<text x="46" y="${153 + i * 40}" font-size="14" fill="#111827">${esc(r)}</text>`,
    )
    .join("");
  const noteSvg = note
    ? `<rect x="32" y="${140 + rows.length * 40}" width="576" height="38" rx="8" fill="${note.ok ? "#dcfce7" : "#fee2e2"}"/><text x="48" y="${164 + rows.length * 40}" font-size="14" fill="${note.ok ? "#166534" : "#991b1b"}">${esc(note.text)}</text>`
    : "";
  const svg =
    `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="400" viewBox="0 0 640 400" font-family="Helvetica, Arial, sans-serif">` +
    `<rect width="640" height="400" fill="#ffffff"/><rect width="640" height="36" fill="#e5e7eb"/>` +
    `<circle cx="18" cy="18" r="5" fill="#f87171"/><circle cx="34" cy="18" r="5" fill="#fbbf24"/><circle cx="50" cy="18" r="5" fill="#34d399"/>` +
    `<rect x="72" y="8" width="480" height="20" rx="10" fill="#ffffff"/><text x="84" y="22" font-size="11" fill="#6b7280">${esc(url)}</text>` +
    `<rect x="0" y="36" width="640" height="48" fill="#1e3a8a"/><text x="32" y="66" font-size="16" font-weight="bold" fill="#ffffff">invoice-reminders</text>` +
    `<text x="32" y="116" font-size="20" font-weight="bold" fill="#111827">${esc(heading)}</text>${rowSvg}${noteSvg}</svg>`;
  // UTF-8 first: btoa only takes Latin-1, and the text has curly quotes.
  let binary = "";
  for (const byte of new TextEncoder().encode(svg)) binary += String.fromCharCode(byte);
  return `data:image/svg+xml;base64,${btoa(binary)}`;
}

const INVOICE_URL = "https://wb-preview-invoice-reminders-x7k2.europe-west1.run.app";
const OVERDUE = ["INV-1042 · Northwind Traders · £1,204.50 · 12 days", "INV-1047 · Contoso Ltd · £380.00 · 9 days", "INV-1051 · Fabrikam · £2,960.00 · 8 days"];

interface ScriptedStep {
  step: string;
  expected: string;
  observed: string;
  result: "pass" | "fail";
  caption: string;
  image: string;
}

const INVOICE_STEPS: ScriptedStep[] = [
  {
    step: "Open the test version",
    expected: "The overdue invoices page loads",
    observed: "“Overdue invoices” loaded with 5 rows.",
    result: "pass",
    caption: "Overdue invoices page",
    image: mockScreenshot(INVOICE_URL + "/", "Overdue invoices", [...OVERDUE, "INV-1055 · Tailspin · £90.00 · 3 days", "INV-1056 · Litware · £45.00 · 1 day"]),
  },
  {
    step: "Show only invoices 7 or more days overdue",
    expected: "Only invoices 7+ days overdue are listed",
    observed: "Three invoices listed, the oldest 12 days overdue.",
    result: "pass",
    caption: "Filtered to 7+ days",
    image: mockScreenshot(INVOICE_URL + "/?min_days=7", "Overdue 7+ days", OVERDUE),
  },
  {
    step: "Open INV-1042",
    expected: "Customer, amount and due date are shown",
    observed: "Northwind Traders, £1,204.50, due 3 November 2026.",
    result: "pass",
    caption: "INV-1042 detail",
    image: mockScreenshot(INVOICE_URL + "/invoices/INV-1042", "INV-1042 · Northwind Traders", ["Amount: £1,204.50", "Due: 3 November 2026", "Contact: accounts@northwind.example"], undefined, 1),
  },
  {
    step: "Press “Send reminder now”",
    expected: "A confirmation that the reminder is queued",
    observed: "“Reminder queued for accounts@northwind.example.”",
    result: "pass",
    caption: "Reminder queued",
    image: mockScreenshot(INVOICE_URL + "/invoices/INV-1042", "INV-1042 · Northwind Traders", ["Amount: £1,204.50", "Due: 3 November 2026"], { text: "Reminder queued for accounts@northwind.example", ok: true }),
  },
  {
    step: "Read the reminder's preview",
    expected: "It gives the due date as “3 November 2026”, as PLAN.md says",
    observed: "It says “due 11/03/2026”, a US date.",
    result: "fail",
    caption: "Reminder text uses a US date",
    image: mockScreenshot(INVOICE_URL + "/invoices/INV-1042/reminder", "Reminder preview", ["Dear Northwind Traders,", "Invoice INV-1042 for £1,204.50 was due 11/03/2026.", "Kind regards, the Finance team"], { text: "Expected “3 November 2026”", ok: false }, 1),
  },
];


const LIVE_ID = "wt_inv_preview_verify";
const LUNCH_URL = "https://wb-preview-lunch-poll-p3q9.europe-west1.run.app";

function task(init: Omit<MessageInitShape<typeof WorkTaskSchema>, "$typeName"> & { id: string; goalId: string; title: string; status: TaskStatus }, minutesAgo: number): WorkTask {
  return create(WorkTaskSchema, {
    phase: "verifier",
    assigneeKind: AssigneeKind.AGENT,
    assignee: "workbench/verifier",
    verificationKind: VerificationKind.VERIFIER,
    attempts: 1,
    maxAttempts: 2,
    createdAt: ago(minutesAgo + 5),
    updatedAt: ago(minutesAgo),
    startedAt: ago(minutesAgo + 4),
    ...init,
  });
}

const attached = new WeakSet<World>();

/** Adds the Verifier runs to the ledger's goals, once per world, and moves the live one along on every board read. */
export function attachPreviewVerifier(world: World): void {
  if (attached.has(world)) return;
  attached.add(world);
  const ops = world.ops;
  const position = (goalId: string) => Math.max(0, ...ops.tasks.filter((t) => t.goalId === goalId).map((t) => t.position)) + 1;

  if (ops.goals.some((g) => g.id === "goal_invoice_summary")) {
    const live = task({ id: LIVE_ID, goalId: "goal_invoice_summary", position: position("goal_invoice_summary"), title: "Try sending a reminder in the test version", status: TaskStatus.RUNNING }, 1);
    live.sessionId = ops.startSession(live, "Opening the test version to send a reminder for the oldest overdue invoice.");
    ops.tasks.push(live);
  }
  if (ops.goals.some((g) => g.id === "goal_lunch_winner")) {
    ops.tasks.push(
      task(
        {
          id: "wt_lunch_verify",
          goalId: "goal_lunch_winner",
          position: position("goal_lunch_winner"),
          title: "Try it in the test version",
          status: TaskStatus.DONE,
          verifiesTaskId: "wt_lunch_build",
          report: {
            verdict: "pass",
            url: LUNCH_URL,
            summary: "Last week's winner shows at the top of the poll, and voting still works.",
            steps: [
              { step: "Open the poll", expected: "Last week's winner is at the top", result: "pass", observed: "“Last week: Thai Garden (7 votes)”.", evidence: ["sha256:lunch1"] },
              { step: "Vote for Pizza Place", expected: "The vote is counted", result: "pass", observed: "Pizza Place shows 4 votes.", evidence: ["sha256:lunch2"] },
            ],
            evidence: [
              { ref: "sha256:lunch1", kind: "screenshot", caption: "Poll with last week's winner", image: mockScreenshot(LUNCH_URL + "/", "Friday lunch", ["Last week: Thai Garden (7 votes)", "Pizza Place · 3", "Thai Garden · 2"], undefined, 0) },
              { ref: "sha256:lunch2", kind: "screenshot", caption: "Vote counted", image: mockScreenshot(LUNCH_URL + "/", "Friday lunch", ["Last week: Thai Garden (7 votes)", "Pizza Place · 4", "Thai Garden · 2"], { text: "Thanks — your vote is in.", ok: true }, 1) },
            ],
          },
          verification: { attempt: 1, outcome: VerificationOutcome.PASSED, checks: [] },
          finishedAt: ago(60 * 46),
        },
        60 * 46,
      ),
    );
  }

  const started = Date.now();
  const previous = ops.beforeRead;
  ops.beforeRead = () => {
    previous?.();
    advance(world, started);
  };
}

/** Moves the scripted Verifier along: one more step every couple of seconds. */
function advance(world: World, started: number): void {
  const t = world.ops.tasks.find((x) => x.id === LIVE_ID);
  if (!t || t.status !== TaskStatus.RUNNING) return;
  const every = 2500 * world.pace;
  const shown = every === 0 ? INVOICE_STEPS.length : Math.min(INVOICE_STEPS.length, 1 + Math.floor((Date.now() - started) / every));
  const done = INVOICE_STEPS.slice(0, shown);
  const finished = shown === INVOICE_STEPS.length;
  const report: JsonObject = {
    task_id: t.id,
    phase: "phase-2",
    url: INVOICE_URL,
    verdict: finished ? "fail" : "",
    summary: finished ? "Sending a reminder works, but the reminder gives the due date as 11/03/2026 instead of 3 November 2026." : "",
    steps: [
      ...done.map((s, i) => ({ step: s.step, expected: s.expected, observed: s.observed, result: s.result, evidence: [`sha256:inv${i + 1}`] })),
      ...(finished ? [] : [{ step: INVOICE_STEPS[shown]!.step, expected: INVOICE_STEPS[shown]!.expected, observed: "", result: "running", evidence: [] }]),
    ],
    evidence: done.map((s, i) => ({ ref: `sha256:inv${i + 1}`, kind: "screenshot", caption: s.caption, url: INVOICE_URL, image: s.image })),
  };
  t.report = report;
  t.updatedAt = now();
  if (finished) {
    t.status = TaskStatus.FAILED;
    t.finishedAt = now();
    t.lastError = "The reminder gives the due date as 11/03/2026 instead of 3 November 2026.";
    t.verification = { $typeName: "workbench.v1.Verification", attempt: 1, outcome: VerificationOutcome.FAILED, checks: [] };
  }
}
