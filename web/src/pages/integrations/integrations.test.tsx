/**
 * Integrations (ADR 0017) over the mock world: the URL step's live reading,
 * the result in both webhook modes, what managers and members are offered,
 * and the page when the deployment has no integrations configured.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { api } from "@/api/clients";
import { setApiTransport } from "@/api/transport";
import { StaticAuthProvider } from "@/auth/AuthContext";
import { GetMeResponseSchema } from "@/gen/workbench/v1/identity_pb";
import { IntegrationCheckSchema, IntegrationCheckState, IntegrationKind, IntegrationService } from "@/gen/workbench/v1/integrations_pb";
import { createMockTransport } from "@/mock/transport";
import { parseIntegrationUrl } from "@/mock/integrations";
import { resetMockWorld } from "@/mock/world";
import { applyPersona } from "@/mock/persona";
import { useServices } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { describeImport, describeParse, summarizeTest } from "@/integrations/logic";
import { IntegrationsPage } from "./IntegrationsPage";
import { IntegrationDetailPage, parseLabels } from "./IntegrationDetailPage";
import { ConfirmProvider } from "@/ui/useConfirm";
import { answerConfirm } from "@/test/confirm";

afterEach(() => {
  setApiTransport(undefined);
  vi.restoreAllMocks();
});

function renderPage(path: string, persona: "requester" | "platform" = "requester", mock = true) {
  const world = resetMockWorld(0);
  applyPersona(world, persona);
  if (mock) setApiTransport(createMockTransport(world));
  const me = create(GetMeResponseSchema, { person: world.me, roles: world.roles });
  return render(
    <StaticAuthProvider me={me}>
      <ToastProvider>
        <ConfirmProvider>
          <MemoryRouter initialEntries={[path]}>
            <Routes>
              <Route path="/integrations" element={<IntegrationsPage />} />
              <Route path="/integrations/:integrationId" element={<IntegrationDetailPage />} />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </ToastProvider>
    </StaticAuthProvider>,
  );
}

async function openAdd() {
  fireEvent.click(await screen.findByRole("button", { name: "Add integration" }));
  return screen.getByRole("dialog", { hidden: true });
}

function typeUrl(dialog: HTMLElement, url: string) {
  fireEvent.change(within(dialog).getByLabelText("Project address"), { target: { value: url } });
}

describe("reading a pasted URL", () => {
  const found = (url: string, kind?: IntegrationKind) => {
    const r = parseIntegrationUrl(url, kind);
    return r.problem || describeParse(r);
  };

  it("finds Jira projects in issue, board, project and filter addresses", () => {
    expect(found("https://acme.atlassian.net/browse/OPS-12")).toBe("Jira Cloud site acme.atlassian.net, project OPS");
    expect(found("https://acme.atlassian.net/jira/software/projects/OPS/boards/3")).toBe("Jira Cloud site acme.atlassian.net, project OPS");
    expect(found("https://acme.atlassian.net/issues/?jql=project%20%3D%20OPS%20ORDER%20BY%20created")).toBe("Jira Cloud site acme.atlassian.net, project OPS");
    expect(found("https://jira.acme.dev/browse/FIN-7")).toBe("Jira site jira.acme.dev, project FIN");
  });

  it("finds GitLab projects in web, sub-page, HTTPS and SSH clone addresses", () => {
    expect(found("https://gitlab.com/platform/api")).toBe("GitLab project platform/api on gitlab.com");
    expect(found("https://gitlab.com/platform/sub/api/-/merge_requests/4")).toBe("GitLab project platform/sub/api on gitlab.com");
    expect(found("https://gitlab.com/platform/api.git")).toBe("GitLab project platform/api on gitlab.com");
    expect(found("git@gitlab.acme.dev:platform/api.git")).toBe("GitLab project platform/api on gitlab.acme.dev");
  });

  it("says what's wrong, and asks the kind when the address doesn't say", () => {
    expect(found("https://acme.atlassian.net/jira/your-work")).toMatch(/no project in this address/);
    expect(found("https://gitlab.com/explore")).toMatch(/not a project/);
    expect(found("not a url")).toMatch(/isn't a web address/);
    expect(found("https://code.acme.dev/platform/api")).toMatch(/Choose whether it's GitLab or Jira/);
    expect(found("https://code.acme.dev/platform/api", IntegrationKind.GITLAB)).toBe("GitLab project platform/api on code.acme.dev");
  });
});

describe("integrations list", () => {
  it("shows the person's crews' integrations with status, crew and webhook mode, and the Teams card", async () => {
    renderPage("/integrations");
    const row = (await screen.findByRole("link", { name: "finance/invoice-reminders" })).closest("tr")!;
    expect(within(row).getByText("Connected")).toBeInTheDocument();
    expect(within(row).getByText("Finance Systems")).toBeInTheDocument();
    expect(within(row).getByText("Added automatically")).toBeInTheDocument();
    const jira = screen.getByRole("link", { name: "FIN board" }).closest("tr")!;
    expect(within(jira).getByText("Needs attention")).toBeInTheDocument();
    expect(within(jira).getByText(/Jira answered 401/)).toBeInTheDocument();
    expect(screen.getByText("Waiting for first delivery")).toBeInTheDocument();
    // Payments' alerts belong to a crew she's not in.
    expect(screen.queryByRole("link", { name: "Payments alerts" })).toBeNull();
    expect(screen.getByRole("link", { name: "Teams setup steps" })).toHaveAttribute("href", expect.stringContaining("setup-checklist.md"));
  });

  it("says integrations aren't set up when the service is unimplemented", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        listIntegrations: async () => {
          throw new ConnectError("integrations are not configured", Code.Unimplemented);
        },
      }),
    );
    renderPage("/integrations", "platform", false);
    expect(await screen.findByText("Integrations aren't turned on here yet")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add integration" })).toBeNull();
  });
});

describe("adding an integration", () => {
  it("reads the URL as it's typed and says what it found or what's wrong", async () => {
    renderPage("/integrations");
    const dialog = await openAdd();
    typeUrl(dialog, "https://acme.atlassian.net/browse/OPS-12");
    expect(await within(dialog).findByText("Jira Cloud site acme.atlassian.net, project OPS")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Next" })).toBeEnabled();

    typeUrl(dialog, "https://gitlab.com/explore");
    expect(await within(dialog).findByText(/not a project/)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Next" })).toBeDisabled();

    typeUrl(dialog, "https://code.acme.dev/platform/api");
    fireEvent.click(await within(dialog).findByLabelText("GitLab (self-managed)"));
    expect(await within(dialog).findByText("GitLab project platform/api on code.acme.dev")).toBeInTheDocument();
  });

  it("opens Add integration on the address a Setup card links with", async () => {
    renderPage("/integrations?add=" + encodeURIComponent("https://gitlab.com/platform/api"), "platform");
    const dialog = await screen.findByRole("dialog", { hidden: true });
    expect(within(dialog).getByLabelText("Project address")).toHaveValue("https://gitlab.com/platform/api");
    expect(await within(dialog).findByText(/GitLab project platform\/api/)).toBeInTheDocument();
  });

  it("adds the webhook with a token and offers a test", async () => {
    renderPage("/integrations");
    const dialog = await openAdd();
    typeUrl(dialog, "https://gitlab.com/acme/finance/ledger");
    await within(dialog).findByText("GitLab project acme/finance/ledger on gitlab.com");
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    // Step 2: her maintained crew is chosen; pick a default bot.
    await waitFor(() => expect(within(dialog).getByLabelText("Crew")).toHaveValue("crew_finance"));
    fireEvent.change(await within(dialog).findByLabelText("Default bot (optional)"), { target: { value: "dependency-maintainer" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    // Step 3: the token turns "Add the webhook for me" on. It says once that a token is optional.
    expect(within(dialog).getByText(/api scope and the Maintainer role/)).toBeInTheDocument();
    expect(within(dialog).getAllByText(/Optional\./)).toHaveLength(1);
    fireEvent.change(within(dialog).getByLabelText("Access token"), { target: { value: "glpat-abcd1234" } });
    expect(within(dialog).getByLabelText("Add the webhook for me")).toBeChecked();
    fireEvent.click(within(dialog).getByRole("button", { name: "Add integration" }));

    expect(await within(dialog).findByText("Webhook added in GitLab")).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Send a test" }));
    expect(await within(dialog).findByText("GitLab sent a test pipeline event")).toBeInTheDocument();
  });

  it("shows what to paste where without a token", async () => {
    renderPage("/integrations");
    const dialog = await openAdd();
    typeUrl(dialog, "https://gitlab.com/acme/finance/ledger");
    await within(dialog).findByText("GitLab project acme/finance/ledger on gitlab.com");
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(within(dialog).getByLabelText("Crew")).toHaveValue("crew_finance"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    expect(within(dialog).getByLabelText("Add the webhook for me")).toBeDisabled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Add integration" }));

    expect(await within(dialog).findByRole("heading", { name: "Add the webhook in GitLab" })).toBeInTheDocument();
    expect(within(dialog).getByText(/\/hooks\/ingest\/gitlab\/int_/)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Copy address" })).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Copy secret" })).toBeInTheDocument();
    expect(within(dialog).queryByText(/^[0-9a-f]{64}$/)).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Show" }));
    expect(within(dialog).getByText(/^[0-9a-f]{64}$/)).toBeInTheDocument();
    expect(within(dialog).getByRole("link", { name: /Open the webhook settings in GitLab/ })).toHaveAttribute("href", "https://gitlab.com/acme/finance/ledger/-/hooks");
    expect(within(dialog).getByText(/Settings > Webhooks/)).toBeInTheDocument();
  });

  it("falls back to the manual setup when Jira refuses to add the webhook", async () => {
    renderPage("/integrations");
    const dialog = await openAdd();
    typeUrl(dialog, "https://acme.atlassian.net/browse/OPS-12");
    await within(dialog).findByText("Jira Cloud site acme.atlassian.net, project OPS");
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(within(dialog).getByLabelText("Crew")).toHaveValue("crew_finance"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Next" }));
    fireEvent.change(within(dialog).getByLabelText("Account email"), { target: { value: "ava.chen@example.com" } });
    fireEvent.change(within(dialog).getByLabelText("API token"), { target: { value: "ATATT-token-9876" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add integration" }));
    expect(await within(dialog).findByText(/only Jira administrators can/)).toBeInTheDocument();
    expect(within(dialog).getByRole("heading", { name: "Add the webhook in Jira" })).toBeInTheDocument();
  });
});

describe("test results", () => {
  const check = (state: IntegrationCheckState, message: string) => create(IntegrationCheckSchema, { state, message });
  it("treats skipped checks as not failed", () => {
    expect(
      summarizeTest({ ok: true, results: [], outcome: IntegrationCheckState.SKIPPED, checks: [check(IntegrationCheckState.SKIPPED, "Token checks skipped (no token: manual setup).")] }),
    ).toMatchObject({ tone: "info", title: "Nothing to check: checks skipped" });
    expect(
      summarizeTest({
        ok: true,
        results: [],
        outcome: IntegrationCheckState.PASSED,
        checks: [check(IntegrationCheckState.PASSED, "Project a/b is visible"), check(IntegrationCheckState.SKIPPED, "Test delivery skipped")],
      }),
    ).toMatchObject({ tone: "success", title: "Every check that applies passed" });
    expect(
      summarizeTest({ ok: false, results: [], outcome: IntegrationCheckState.FAILED, checks: [check(IntegrationCheckState.FAILED, "401")] }),
    ).toMatchObject({ tone: "danger", title: "A check failed" });
  });
  it("reads a server that sends only ok and results", () => {
    const s = summarizeTest({ ok: false, results: ["Project a/b is not visible"], outcome: IntegrationCheckState.UNSPECIFIED, checks: [] });
    expect(s).toMatchObject({ tone: "danger", title: "A check failed" });
    expect(s.checks).toEqual([{ state: IntegrationCheckState.FAILED, message: "Project a/b is not visible" }]);
  });
});

describe("describing an import", () => {
  const r = { found: 20, queued: 19, alreadyPresent: 1, skipped: 0, remaining: 0, capped: false, anonymous: false };
  it("says how many came in and what was left alone", () => {
    expect(describeImport(r)).toEqual({
      title: "Imported 19 open issues as new work items",
      details: ["1 was already in Workbench (from the webhook or an earlier import) and left alone."],
    });
  });
  it("says when there was nothing new, or nothing at all", () => {
    expect(describeImport({ ...r, queued: 0, alreadyPresent: 20 }).title).toMatch(/^Nothing new to import/);
    expect(describeImport({ ...r, found: 0, queued: 0, alreadyPresent: 0 }).title).toBe("GitLab lists no open issues in this project");
  });
  it("says what one import left for the next, and how it read the project", () => {
    const d = describeImport({ ...r, found: 650, queued: 500, alreadyPresent: 0, skipped: 1, remaining: 149, capped: true, anonymous: true }).details;
    expect(d).toEqual([
      "1 confidential issue was skipped: the webhook doesn't send them either.",
      "149 more were not imported yet: one import brings in at most 500. Import again for the next.",
      "No token is stored, so Workbench read the project as a public one.",
    ]);
    expect(describeImport({ ...r, found: 5000, queued: 0, alreadyPresent: 5000, capped: true }).details).toEqual([
      "The project has more than 5000 open issues; only the oldest 5000 were looked at.",
    ]);
  });
});

describe("integration detail", () => {
  it("offers a crew maintainer every action", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    for (const name of ["Edit", "Turn off", "Delete", "Show webhook setup", "Rotate webhook secret", "Test", "Send a sample event", "Replace access token", "Forget access token"])
      expect(screen.getByRole("button", { name })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("Project acme/finance/invoice-reminders is visible")).toBeInTheDocument();
    expect(screen.getByText("Every check passed")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Send a sample event" }));
    expect(await screen.findByText(/Sample sent:/)).toBeInTheDocument();
    expect(screen.getByText("[Sample] Test issue in acme/finance/invoice-reminders from Workbench")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Inbox" })).toHaveAttribute("href", "/inbox?source=gitlab");

    fireEvent.click(screen.getByRole("button", { name: "Rotate webhook secret" }));
    await answerConfirm("Rotate the webhook secret of finance/invoice-reminders?", "Rotate webhook secret");
    expect(await screen.findByText(/\/hooks\/ingest\/gitlab\/int_fin_gitlab\.2/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
    expect(await screen.findByRole("button", { name: "Turn on" })).toBeInTheDocument();
    expect(screen.getByText("Off")).toBeInTheDocument();
  });

  it("shows a crew member a read-only view", async () => {
    renderPage("/integrations/int_data_gitlab");
    expect(await screen.findByRole("heading", { name: "data/pipelines" })).toBeInTheDocument();
    expect(screen.getByText(/A crew maintainer or a platform engineer can change it/)).toBeInTheDocument();
    for (const name of ["Edit", "Turn off", "Delete", "Show webhook setup", "Rotate webhook secret", "Test", "Send a sample event", "Import open issues", "Add access token"])
      expect(screen.queryByRole("button", { name })).toBeNull();
  });

  it("skips, rather than fails, the token checks of an integration set up by hand without a token", async () => {
    renderPage("/integrations/int_data_gitlab", "platform");
    expect(await screen.findByRole("heading", { name: "data/pipelines" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("Nothing to check: checks skipped")).toBeInTheDocument();
    expect(screen.getByText(/skipped \(no token: manual setup\)/)).toBeInTheDocument();
    expect(screen.queryByText("A check failed")).toBeNull();
  });

  it("imports a GitLab project's open issues once, and says what it left alone", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Import open issues" }));
    expect(await answerConfirm(/^Import the open issues of/, "Import issues")).toContain("goes to dependency-maintainer");
    expect(await screen.findByText("Imported 4 open issues as new work items")).toBeInTheDocument();
    expect(screen.getByText(/1 confidential issue was skipped/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Inbox" })).toHaveAttribute("href", "/inbox?integration=int_fin_gitlab");

    // Importing again adds nothing.
    fireEvent.click(screen.getByRole("button", { name: "Import open issues" }));
    await answerConfirm(/^Import the open issues of/, "Import issues");
    expect(await screen.findByText(/Nothing new to import/)).toBeInTheDocument();
  });

  it("says a token is needed to import from a private project without one", async () => {
    renderPage("/integrations/int_data_gitlab", "platform");
    expect(await screen.findByRole("heading", { name: "data/pipelines" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Import open issues" }));
    expect(await screen.findByText(/add a token with the read_api scope/)).toBeInTheDocument();
  });

  it("doesn't send a sample through an integration that's off", async () => {
    renderPage("/integrations/int_grafana", "platform");
    expect(await screen.findByRole("heading", { name: "Shared Grafana" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send a sample event" })).toBeDisabled();
  });

  it("lets a platform engineer manage an integration with no crew", async () => {
    renderPage("/integrations/int_grafana", "platform");
    expect(await screen.findByRole("heading", { name: "Shared Grafana" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Turn on" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Show webhook setup" }));
    expect(await screen.findByText(/HMAC signature secret/)).toBeInTheDocument();
  });

  it("says integrations aren't set up when the service is unimplemented", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegration: async () => {
          throw new ConnectError("integrations are not configured", Code.Unimplemented);
        },
      }),
    );
    renderPage("/integrations/int_x", "requester", false);
    expect(await screen.findByText("Integrations aren't turned on here yet")).toBeInTheDocument();
  });
});

describe("default bot (ADR 0020 build step 2)", () => {
  it("shows each bot's status, keeps inactive ones out of reach, and activates one inline", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog", { name: "Edit finance/invoice-reminders", hidden: true });
    const paused = await within(dialog).findByRole("option", { name: "Ticket triager (paused: turn it on first)", hidden: true });
    expect(paused).toBeDisabled();
    expect(within(dialog).getByRole("option", { name: "Dependency maintainer (active)", hidden: true })).not.toBeDisabled();
    // Ava owns ticket-triager, so she may activate it from here.
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on ticket-triager", hidden: true }));
    await waitFor(() => expect(within(dialog).getByLabelText("Default bot (optional)")).toHaveValue("ticket-triager"));
    expect(await within(dialog).findByRole("option", { name: "Ticket triager (active)", hidden: true })).not.toBeDisabled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save", hidden: true }));
    expect(await screen.findByText("ticket-triager")).toBeInTheDocument();
  });

  it("is refused by the server when the bot is not active", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    await expect(api.integrations.updateIntegration({ id: "int_fin_gitlab", updateMask: ["default_bot"], defaultBot: "ticket-triager" })).rejects.toThrow(
      /turn it on first/,
    );
  });

  it("warns on import when the items will wait for a person", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    await api.integrations.updateIntegration({ id: "int_fin_gitlab", updateMask: ["default_bot"], defaultBot: "" });
    fireEvent.click(screen.getByRole("button", { name: "Import open issues" }));
    // The page still shows the bot it loaded with, so it asks first.
    await answerConfirm(/^Import the open issues of/, "Import issues");
    expect(await screen.findByRole("alert")).toHaveTextContent("These 4 issues will wait on Work items until you choose a default bot or start them by hand.");
    expect(screen.getByRole("link", { name: "See the waiting items" })).toHaveAttribute("href", "/inbox?integration=int_fin_gitlab");
    // The issues the import brought in, not the ones the mock's Triage already handled.
    const waiting = (await api.workItems.listWorkItems({ integrationId: "int_fin_gitlab" })).items.filter((w) => !w.id.startsWith("wi_fin_"));
    expect(waiting).toHaveLength(4);
    expect(waiting.every((w) => w.status === "unrouted")).toBe(true);
    const { decisions } = await api.workItems.getWorkItem({ id: waiting[0]!.id });
    expect(decisions[0]?.code).toBe("integration.no_default_bot");
  });
});

describe("label filter and handoff comments (ADR 0021 decisions 15 and 17)", () => {
  it("reads a comma-separated label list", () => {
    expect(parseLabels(" workbench, ,Bug, bug ,docs")).toEqual(["workbench", "Bug", "docs"]);
    expect(parseLabels("")).toEqual([]);
  });

  it("lets a maintainer filter issues by label and turn handoff comments off", async () => {
    renderPage("/integrations/int_fin_gitlab");
    expect(await screen.findByRole("heading", { name: "finance/invoice-reminders" })).toBeInTheDocument();
    expect(screen.getByText("Every issue")).toBeInTheDocument();
    expect(screen.getByText("Triage comments on each issue it hands off")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog", { name: "Edit finance/invoice-reminders", hidden: true });
    fireEvent.change(within(dialog).getByLabelText("Only issues with these labels (optional)"), { target: { value: "workbench, bug" } });
    const comments = within(dialog).getByRole("checkbox", { name: "Triage comments on the issue when it hands it to a bot", hidden: true });
    expect(comments).toBeChecked();
    fireEvent.click(comments);
    const update = vi.spyOn(api.integrations, "updateIntegration");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save", hidden: true }));
    expect(await screen.findByText("Only those labelled workbench, bug")).toBeInTheDocument();
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({ updateMask: ["label_filter", "handoff_comments"], labelFilter: ["workbench", "bug"], handoffComments: false }),
    );
    const { integration } = await api.integrations.getIntegration({ id: "int_fin_gitlab" });
    expect(integration?.labelFilter).toEqual(["workbench", "bug"]);
    expect(integration?.handoffComments).toBe(false);
  });

  it("offers neither for an alert source", async () => {
    renderPage("/integrations/int_pay_alerts", "platform");
    expect(await screen.findByRole("heading", { name: "Payments alerts" })).toBeInTheDocument();
    expect(screen.queryByText("Handoff comments")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog", { hidden: true });
    expect(within(dialog).queryByLabelText("Only issues with these labels (optional)")).not.toBeInTheDocument();
  });
});
