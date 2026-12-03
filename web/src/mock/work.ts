/**
 * The work ledger in mock mode, as far as the preview panel reads it: boards
 * for apps with builder-phase goals (planner, builder, tester, reviewer,
 * Verifier). invoice-reminders' Verifier is trying the test version "now":
 * each GetBoard reveals more of its steps, with a screenshot each, and its
 * last check fails, as a real run might.
 */
import { create, type JsonObject, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import {
  AssigneeKind,
  BoardSchema,
  GoalSchema,
  GoalStatus,
  TaskStatus,
  VerificationKind,
  VerificationOutcome,
  WorkService,
  WorkTaskSchema,
  type Goal,
  type WorkTask,
} from "@/gen/workbench/v1/work_pb";
import { ME, now, type World } from "./world";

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

interface WorkState {
  goals: Goal[];
  tasks: WorkTask[];
  /** When the invoice Verifier "started" (ms). */
  verifierStart: number;
}

const states = new WeakMap<World, WorkState>();

function workState(world: World): WorkState {
  let state = states.get(world);
  if (!state) {
    state = seed();
    states.set(world, state);
  }
  return state;
}

function task(init: Omit<MessageInitShape<typeof WorkTaskSchema>, "$typeName"> & { id: string; goalId: string; phase: string; title: string; status: TaskStatus }, minutesAgo: number): WorkTask {
  return create(WorkTaskSchema, {
    assigneeKind: AssigneeKind.AGENT,
    assignee: `workbench/${init.phase}`,
    attempts: 1,
    maxAttempts: 3,
    createdAt: ago(minutesAgo + 5),
    updatedAt: ago(minutesAgo),
    startedAt: ago(minutesAgo + 4),
    ...init,
  });
}

function seed(): WorkState {
  const invoiceGoal = create(GoalSchema, {
    id: "goal_invoice_digest",
    title: "Send overdue invoice reminders",
    appId: "app_invoice",
    requester: ME,
    createdBy: ME.id,
    status: GoalStatus.OPEN,
    createdAt: ago(60 * 6),
    updatedAt: ago(2),
  });
  const lunchGoal = create(GoalSchema, { id: "goal_lunch_winner", title: "Show last week's winner", appId: "app_lunch", requester: ME, createdBy: ME.id, status: GoalStatus.DONE, createdAt: ago(60 * 30), updatedAt: ago(60 * 29) });
  const tasks = [
    task({ id: "t_inv_plan", goalId: invoiceGoal.id, phase: "planner", title: "Plan the phases", status: TaskStatus.DONE, verificationKind: VerificationKind.NONE }, 60 * 5),
    task({ id: "t_inv_build", goalId: invoiceGoal.id, phase: "builder", title: "Phase 2: send a reminder from the invoice page", status: TaskStatus.AWAITING_VERIFICATION, verificationKind: VerificationKind.VERIFIER }, 30),
    task({ id: "t_inv_test", goalId: invoiceGoal.id, phase: "tester", title: "Run the tests", status: TaskStatus.DONE, verifiesTaskId: "t_inv_build", verificationKind: VerificationKind.CHECKS }, 20),
    task(
      { id: "t_inv_verify", goalId: invoiceGoal.id, phase: "verifier", title: "Try phase 2 in the test version", status: TaskStatus.RUNNING, verifiesTaskId: "t_inv_build", verificationKind: VerificationKind.VERIFIER, assignee: "workbench/verifier", sessionId: "verifier-session" },
      1,
    ),
    task({ id: "t_lunch_build", goalId: lunchGoal.id, phase: "builder", title: "Show last week's winner", status: TaskStatus.DONE, verificationKind: VerificationKind.VERIFIER }, 60 * 29 + 20),
    task(
      {
        id: "t_lunch_verify",
        goalId: lunchGoal.id,
        phase: "verifier",
        title: "Try it in the test version",
        status: TaskStatus.DONE,
        verifiesTaskId: "t_lunch_build",
        verificationKind: VerificationKind.VERIFIER,
        report: {
          verdict: "pass",
          url: "https://wb-preview-lunch-poll-p3q9.europe-west1.run.app",
          summary: "Last week's winner shows at the top of the poll, and voting still works.",
          steps: [
            { step: "Open the poll", expected: "Last week's winner is at the top", result: "pass", observed: "“Last week: Thai Garden (7 votes)”.", evidence: ["sha256:lunch1"] },
            { step: "Vote for Pizza Place", expected: "The vote is counted", result: "pass", observed: "Pizza Place shows 4 votes.", evidence: ["sha256:lunch2"] },
          ],
          evidence: [
            { ref: "sha256:lunch1", kind: "screenshot", caption: "Poll with last week's winner", image: mockScreenshot("https://wb-preview-lunch-poll-p3q9.europe-west1.run.app/", "Friday lunch", ["Last week: Thai Garden (7 votes)", "Pizza Place · 3", "Thai Garden · 2"], undefined, 0) },
            { ref: "sha256:lunch2", kind: "screenshot", caption: "Vote counted", image: mockScreenshot("https://wb-preview-lunch-poll-p3q9.europe-west1.run.app/", "Friday lunch", ["Last week: Thai Garden (7 votes)", "Pizza Place · 4", "Thai Garden · 2"], { text: "Thanks — your vote is in.", ok: true }, 1) },
          ],
        },
        verification: { attempt: 1, outcome: VerificationOutcome.PASSED, checks: [] },
        finishedAt: ago(60 * 29),
      },
      60 * 29,
    ),
  ];
  return { goals: [invoiceGoal, lunchGoal], tasks, verifierStart: Date.now() };
}

/** Moves the scripted Verifier along: one more step every couple of seconds. */
function advance(world: World, state: WorkState): void {
  const t = state.tasks.find((x) => x.id === "t_inv_verify");
  if (!t || t.status !== TaskStatus.RUNNING) return;
  const every = 2500 * world.pace;
  const shown = every === 0 ? INVOICE_STEPS.length : Math.min(INVOICE_STEPS.length, 1 + Math.floor((Date.now() - state.verifierStart) / every));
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
    t.status = TaskStatus.DONE;
    t.finishedAt = now();
    t.verification = { $typeName: "workbench.v1.Verification", attempt: 1, outcome: VerificationOutcome.FAILED, checks: [] };
    const built = state.tasks.find((x) => x.id === "t_inv_build");
    if (built) {
      built.status = TaskStatus.FAILED;
      built.lastError = "The Verifier found the reminder's date in the wrong format.";
    }
  }
}

export function serveWork(router: ConnectRouter, world: World): void {
  router.service(WorkService, {
    async getBoard(request) {
      const state = workState(world);
      advance(world, state);
      const goals = state.goals.filter((g) => (request.goalId ? g.id === request.goalId : request.appId ? g.appId === request.appId : request.crewId ? g.crewId === request.crewId : false));
      const ids = new Set(goals.map((g) => g.id));
      const tasks = state.tasks.filter((t) => ids.has(t.goalId));
      const statuses = [TaskStatus.PENDING, TaskStatus.READY, TaskStatus.RUNNING, TaskStatus.AWAITING_VERIFICATION, TaskStatus.DONE, TaskStatus.FAILED, TaskStatus.CANCELLED];
      return {
        board: create(BoardSchema, {
          goals,
          columns: statuses.map((status) => ({ status, tasks: tasks.filter((t) => t.status === status) })),
          version: now(),
        }),
      };
    },
    async listGoals(request) {
      const goals = workState(world).goals.filter((g) => (!request.appId || g.appId === request.appId) && (!request.crewId || g.crewId === request.crewId));
      return { goals };
    },
    async getGoal(request) {
      const state = workState(world);
      advance(world, state);
      const goal = state.goals.find((g) => g.id === request.id);
      if (!goal) throw new ConnectError("goal not found", Code.NotFound);
      return { goal, tasks: state.tasks.filter((t) => t.goalId === goal.id) };
    },
  });
}
