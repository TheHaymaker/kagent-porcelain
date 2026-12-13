/*
 * Drives the built app in mock mode and saves screenshots.
 *   npm run build && npx vite preview --port 4173 &
 *   node scripts/screenshots.cjs [baseUrl] [outDir] [--desktop-only|--phone-only] [--ops-only|--crew-work]
 * --ops-only shoots only the work board, bots, work items and audit verify;
 * --crew-work only Crews, Lessons, the Library and the preview panel;
 * --integrations only Integrations (ADR 0017).
 * Uses the Playwright already on the machine (require('playwright')).
 */
const path = require("node:path");
const fs = require("node:fs");
let playwright;
try {
  playwright = require("playwright");
} catch {
  playwright = require(path.join(require("node:child_process").execSync("npm root -g").toString().trim(), "playwright"));
}

const base = process.argv[2] || "http://localhost:4173";
const out = process.argv[3] || path.join(__dirname, "..", "docs", "screenshots");
fs.mkdirSync(out, { recursive: true });

const VIEWPORTS = {
  desktop: { width: 1440, height: 900 },
  phone: { width: 390, height: 844 },
};

async function shoot(page, name, full = false) {
  await page.waitForTimeout(400);
  await page.screenshot({ path: path.join(out, `${name}.png`), fullPage: full });
  console.log("saved", name);
}

/** In-app navigation: mock state lives in memory, so a full page load would reset it. */
async function nav(page, kind, label) {
  const exact = page.locator("span", { hasText: new RegExp(`^${label}$`) });
  if (kind === "phone") {
    await page.getByRole("button", { name: "Open menu" }).click();
    await page.locator(".mobile-nav .nav-link").filter({ has: exact }).click();
  } else {
    await page.locator(".sidebar .nav-link").filter({ has: exact }).click();
  }
}

async function run(kind) {
  const browser = await playwright.chromium.launch();
  const context = await browser.newContext({ viewport: VIEWPORTS[kind], deviceScaleFactor: 1 });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));

  await page.goto(base + "/");
  await page.getByRole("heading", { name: "What do you want to build?" }).waitFor();
  await page.getByText("Recent conversations").waitFor();
  await page.waitForSelector(".list-row");
  await shoot(page, `${kind}-home`);

  // The scripted build: a question, tools, surfaces, two approvals.
  await page.getByLabel("Describe the app you want").fill("An expense tracker where my team can upload receipts and see totals per month");
  await page.getByRole("button", { name: "Start building" }).click();
  await page.getByText("Who should be able to use it?").waitFor({ timeout: 20000 });
  await page.getByLabel("The whole finance department").check();
  await page.getByRole("button", { name: "Send answer" }).click();
  await page.getByRole("button", { name: "Approve" }).waitFor({ timeout: 30000 });
  await shoot(page, `${kind}-conversation-ordinary-approval`);
  await page.getByRole("button", { name: "Approve" }).click();
  await page.getByText("Waiting on Platform approvers", { exact: false }).first().waitFor({ timeout: 30000 });
  await page.waitForTimeout(800);
  await shoot(page, `${kind}-conversation`);
  if (kind === "desktop") {
    await page.locator(".timeline-scroll").evaluate((el) => (el.scrollTop = el.scrollHeight * 0.35));
    await shoot(page, `${kind}-conversation-surfaces`);
  } else {
    await page.locator(".timeline-scroll").evaluate((el) => (el.scrollTop = el.scrollHeight * 0.45));
    await shoot(page, `${kind}-conversation-surfaces`);
    await page.locator(".convo-actions button", { hasText: "Steps" }).click();
    await shoot(page, `${kind}-steps-drawer`);
    await page.keyboard.press("Escape");
  }

  await nav(page, kind, "Approvals");
  await page.waitForSelector(".inbox-row");
  if (kind === "desktop") await page.locator(".inbox-row").first().click();
  await shoot(page, `${kind}-approvals`);
  if (kind === "phone") {
    await page.locator(".inbox-row").first().click();
    await shoot(page, `${kind}-approval-detail`);
  }

  await nav(page, kind, "Made");
  await page.waitForSelector(".app-tile");
  await shoot(page, `${kind}-apps`);
  await page.getByRole("link", { name: "invoice-reminders" }).click();
  await page.getByRole("button", { name: "Request production" }).click();
  await page.getByRole("button", { name: "Send request" }).click();
  await page.getByText("Waiting on Platform approvers", { exact: false }).first().waitFor();
  await page.locator(".toast").waitFor({ state: "detached", timeout: 8000 });
  await shoot(page, `${kind}-app-detail`);

  if (kind === "desktop") {
    for (const [label, route] of [["Usage", "usage"], ["Activity", "audit"], ["Schedules", "schedules"], ["Settings", "settings"]]) {
      await nav(page, kind, label);
      await page.waitForTimeout(700);
      await shoot(page, `${kind}-${route}`);
    }
  }
  if (errors.length) console.log("page errors:", errors);
  await browser.close();
}

/** Crews, Lessons, the Library and the preview panel (requirements 24, 29, 32, 37). */
async function runCrewWork(kind) {
  const browser = await playwright.chromium.launch();
  const context = await browser.newContext({ viewport: VIEWPORTS[kind], deviceScaleFactor: 1 });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  const phone = kind === "phone";

  await page.goto(base + "/");
  await page.waitForSelector(".list-row");

  // The conversation's preview panel, with the Verifier's run over it.
  await page.getByRole("link", { name: /Invoice reminder emails/ }).first().click();
  await page.locator(".convo-actions button", { hasText: "Preview" }).click();
  await page.getByText("Press “Send reminder now”").waitFor({ timeout: 20000 });
  await page.waitForTimeout(1500);
  await shoot(page, `${kind}-conversation-preview`);
  if (!phone) {
    await page.getByText("Open INV-1042", { exact: false }).last().click();
    await page.getByRole("button", { name: "Back to your view" }).click();
    await page.getByRole("button", { name: "Phone" }).click();
    await shoot(page, `${kind}-conversation-preview-phone-width`);
  } else {
    await page.keyboard.press("Escape");
  }

  // Sharing the conversation with a crew.
  await page.locator(".convo-actions button", { hasText: "Share" }).click();
  const share = page.getByRole("dialog", { name: "Share this conversation" });
  await share.getByRole("button", { name: "Share", exact: true }).first().click();
  await share.getByText("Shared with the crew").first().waitFor();
  await shoot(page, `${kind}-share-with-crew`);
  await page.keyboard.press("Escape");

  await nav(page, kind, "Crews");
  await page.waitForSelector(".app-tile");
  await shoot(page, `${kind}-crews`);
  await page.getByRole("link", { name: "Finance Systems" }).click();
  await page.getByRole("heading", { name: "Policy ceiling" }).waitFor();
  await page.waitForTimeout(600);
  await shoot(page, `${kind}-crew-detail`, true);
  if (!phone) {
    await page.getByRole("button", { name: "Edit ceiling" }).click();
    await page.getByRole("dialog", { name: "Edit policy ceiling" }).waitFor();
    await shoot(page, `${kind}-crew-ceiling-editor`);
    await page.keyboard.press("Escape");
  }

  await nav(page, kind, "Lessons");
  await page.waitForSelector(".lesson");
  await shoot(page, `${kind}-lessons`);
  await page.getByRole("tab", { name: "Becoming skills" }).click();
  await page.waitForTimeout(600);
  await shoot(page, `${kind}-lessons-skills`);

  await nav(page, kind, "Library");
  await page.waitForSelector(".app-tile");
  await shoot(page, `${kind}-library`);
  await page.getByRole("link", { name: "fx-reconciliation-bot" }).click();
  await page.getByRole("button", { name: "Submit for review" }).first().click();
  await page.getByRole("dialog", { name: "Submit for review" }).getByRole("button", { name: "Submit for review" }).click();
  await page.getByRole("heading", { name: "Sent for review" }).waitFor();
  await page.getByRole("button", { name: "Install into a crew" }).first().click();
  await page.getByRole("button", { name: "Open merge request" }).click();
  await page.getByText("Merge request opened into", { exact: false }).waitFor();
  await page.locator(".toast").first().waitFor({ state: "detached", timeout: 8000 }).catch(() => undefined);
  await page.getByRole("heading", { level: 1 }).scrollIntoViewIfNeeded();
  await shoot(page, `${kind}-library-entry`, true);
  if (!phone) {
    await page.getByRole("button", { name: "New version" }).click();
    const editor = page.getByRole("dialog", { name: /New version of/ });
    await editor.getByLabel("Manifest (JSON)").fill('{\n  "description": "Fixes FX rounding failures",\n  "bot": "FX Bot"\n}');
    await editor.getByRole("button", { name: "Save draft" }).click();
    await editor.getByRole("alert").waitFor();
    await shoot(page, `${kind}-library-version-error`);
  }

  // A platform engineer creates crews.
  await page.goto(base + "/crews?as=platform");
  await page.waitForSelector(".app-tile");
  await page.getByRole("button", { name: "New crew" }).click();
  await page.getByLabel("Name", { exact: true }).fill("Data Platform");
  await page.getByLabel("Directory groups to add as members (optional)").fill("data-platform-eng");
  await shoot(page, `${kind}-crew-create`);

  if (errors.length) console.log("page errors:", errors);
  await browser.close();
}

/** The crew-era screens, as a platform engineer (mock persona ?as=platform). */
async function runOps(kind) {
  const browser = await playwright.chromium.launch();
  const context = await browser.newContext({ viewport: VIEWPORTS[kind], deviceScaleFactor: 1 });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));

  await page.goto(base + "/?as=platform");
  await page.getByRole("heading", { name: "What do you want to build?" }).waitFor();

  // The work board for invoice-reminders: tasks in every column.
  await nav(page, kind, "Board");
  await page.waitForSelector(".task-card");
  await shoot(page, `${kind}-work-board`);
  // A failed Verifier check with its screenshots and steps.
  const failed = page.locator(".task-card.task-failed").first();
  await page.locator(".board-columns").evaluate((el) => (el.scrollLeft = el.scrollWidth));
  await failed.locator("summary").click();
  await failed.scrollIntoViewIfNeeded();
  await shoot(page, `${kind}-work-board-evidence`);
  // Sign-off / record-check dialog on the task awaiting the Verifier.
  await page.locator(".board-columns").evaluate((el) => (el.scrollLeft = 0));
  const awaiting = page.locator(".task-card.task-awaiting_verification").first();
  await awaiting.scrollIntoViewIfNeeded();
  await awaiting.getByRole("button", { name: "Record check" }).click();
  await page.getByRole("dialog").waitFor();
  await shoot(page, `${kind}-record-check`);
  await page.keyboard.press("Escape");

  await nav(page, kind, "Bots");
  await page.waitForSelector(".bots-table tbody tr");
  await shoot(page, `${kind}-bots`);
  await page.getByRole("link", { name: "Dependency maintainer" }).click();
  await page.getByText("Changes it asked for").waitFor();
  await page.waitForSelector("#runs-title");
  await page.waitForTimeout(500);
  await shoot(page, `${kind}-bot-detail`);
  await page.locator("#runs-title").scrollIntoViewIfNeeded();
  await shoot(page, `${kind}-bot-runs`);
  await page.locator(".main").evaluate((el) => (el.scrollTop = 0));
  await page.getByRole("button", { name: "Edit" }).click();
  await page.getByRole("dialog").waitFor();
  await shoot(page, `${kind}-bot-edit`);
  await page.keyboard.press("Escape");

  await nav(page, kind, "Inbox");
  await page.waitForSelector(".inbox-list li");
  await shoot(page, `${kind}-work-items`);
  await page.getByRole("link", { name: "payments-api p95 latency above 800 ms" }).click();
  await page.getByText("Routing decisions").waitFor();
  await page.waitForTimeout(400);
  await shoot(page, `${kind}-work-item-detail`);

  await nav(page, kind, "Activity");
  await page.getByRole("button", { name: "Verify integrity" }).click();
  await page.getByText("Intact:", { exact: false }).waitFor();
  await shoot(page, `${kind}-audit-verify`);

  // The board where progress cards were: in the app and in its conversation.
  await nav(page, kind, "Made");
  await page.getByRole("link", { name: "invoice-reminders" }).click();
  await page.locator("#work-title").waitFor();
  await page.waitForSelector(".task-row");
  await page.locator("#work-title").evaluate((el) => el.scrollIntoView({ block: "start" }));
  await shoot(page, `${kind}-app-board`);
  await page.getByRole("link", { name: "Open the conversation" }).click();
  await page.waitForSelector(".board-card .task-row", { timeout: 15000 });
  await page.waitForTimeout(600);
  await page.locator(".timeline-scroll").evaluate((el) => (el.scrollTop = el.scrollHeight));
  await shoot(page, `${kind}-conversation-board`);

  if (errors.length) console.log("page errors:", errors);
  await browser.close();
}

/** Integrations (ADR 0017): the list, the add flow in both webhook modes, and the detail page. */
async function runIntegrations(kind) {
  const browser = await playwright.chromium.launch();
  const context = await browser.newContext({ viewport: VIEWPORTS[kind], deviceScaleFactor: 1 });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));

  await page.goto(base + "/?as=requester");
  await page.getByRole("heading", { name: "What do you want to build?" }).waitFor();
  await nav(page, kind, "Integrations");
  await page.getByText("data/pipelines").first().waitFor();
  await shoot(page, `${kind}-integrations`, true);

  const dialog = page.getByRole("dialog", { name: "Add integration" });
  const add = async (url, found) => {
    await page.getByRole("button", { name: "Add integration" }).first().click();
    await dialog.getByLabel("Project address").fill(url);
    await dialog.getByText(found).waitFor();
  };
  await add("https://acme.atlassian.net/browse/OPS-12", "Jira Cloud site acme.atlassian.net, project OPS");
  await shoot(page, `${kind}-integration-add-url`);
  await dialog.getByLabel("Project address").fill("https://code.acme.dev/platform/api");
  await dialog.getByText("Which is it?").waitFor();
  await shoot(page, `${kind}-integration-add-kind`);
  await page.keyboard.press("Escape");

  await add("https://gitlab.com/acme/finance/ledger", "GitLab project acme/finance/ledger on gitlab.com");
  await dialog.getByRole("button", { name: "Next" }).click();
  await dialog.getByLabel("Default bot (optional)").selectOption("dependency-maintainer");
  await shoot(page, `${kind}-integration-add-crew`);
  await dialog.getByRole("button", { name: "Next" }).click();
  await dialog.getByLabel("Access token").fill("glpat-abcd1234");
  await shoot(page, `${kind}-integration-add-access`);
  await dialog.getByRole("button", { name: "Add integration" }).click();
  await dialog.getByText("Webhook added in GitLab").waitFor();
  await dialog.getByRole("button", { name: "Send a test" }).click();
  await dialog.getByText("GitLab sent a test pipeline event").waitFor();
  await shoot(page, `${kind}-integration-added-automatic`);
  await dialog.getByRole("button", { name: "Done" }).click();

  await add("https://gitlab.com/acme/finance/payroll-export", "GitLab project acme/finance/payroll-export on gitlab.com");
  await dialog.getByRole("button", { name: "Next" }).click();
  await dialog.getByRole("button", { name: "Next" }).click();
  await dialog.getByRole("button", { name: "Add integration" }).click();
  await dialog.getByRole("heading", { name: "Add the webhook in GitLab" }).waitFor();
  await shoot(page, `${kind}-integration-added-manual`);
  await dialog.getByRole("button", { name: "Done" }).click();

  await page.getByRole("link", { name: "FIN board" }).click();
  await page.getByRole("heading", { name: "FIN board" }).waitFor();
  await page.getByRole("button", { name: "Show webhook setup" }).click();
  await page.getByRole("button", { name: "Copy secret" }).waitFor();
  await page.locator(".toast").first().waitFor({ state: "detached", timeout: 8000 }).catch(() => undefined);
  await shoot(page, `${kind}-integration-detail`, true);

  await nav(page, kind, "Integrations");
  await page.getByRole("link", { name: "data/pipelines" }).click();
  await page.getByRole("heading", { name: "data/pipelines" }).waitFor();
  await shoot(page, `${kind}-integration-detail-member`);

  if (errors.length) console.log("page errors:", errors);
  await browser.close();
}

(async () => {
  const kinds = process.argv.includes("--phone-only") ? ["phone"] : process.argv.includes("--desktop-only") ? ["desktop"] : ["desktop", "phone"];
  const opsOnly = process.argv.includes("--ops-only");
  const crewWorkOnly = process.argv.includes("--crew-work");
  const integrationsOnly = process.argv.includes("--integrations");
  for (const kind of kinds) {
    if (integrationsOnly) {
      await runIntegrations(kind);
      continue;
    }
    if (!crewWorkOnly) await runOps(kind);
    if (opsOnly) continue;
    if (!crewWorkOnly) await run(kind);
    await runCrewWork(kind);
    if (!crewWorkOnly) await runIntegrations(kind);
  }
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
