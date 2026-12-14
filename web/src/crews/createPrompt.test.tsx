/**
 * The Create prompt (P1.24): Workbench asks before it makes a crew or bot a
 * routing rule names but does not have, on the waiting work item and on the
 * readiness checklist, and only those the server allows may press it.
 */
import { afterEach, describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import type { ReactElement } from "react";
import { setApiTransport } from "@/api/transport";
import { CreateOfferSchema } from "@/gen/workbench/v1/common_pb";
import { CrewSchema, CrewService, type CreateMissingRequest } from "@/gen/workbench/v1/crews_pb";
import { RoutingDecisionSchema, WorkItemSchema } from "@/gen/workbench/v1/ingest_pb";
import { ReadinessCheckSchema, ReadinessKind, ReadinessService, ReadinessStatus } from "@/gen/workbench/v1/readiness_pb";
import { WhyWaiting } from "@/pages/workItemParts";
import { ReadinessPanel } from "@/readiness/ReadinessPanel";
import { ToastProvider } from "@/ui/Toast";
import { createdMessage, createQuestion } from "./createOffer";

afterEach(() => setApiTransport(undefined));

const platformOffer = create(CreateOfferSchema, {
  crew: "platform",
  bot: "ci-watcher",
  rule: "rule failed-pipelines",
  newCrew: true,
  bots: ["triage", "implementer", "mr-reviewer", "ci-watcher"],
  canCreate: true,
});

function serve(calls: CreateMissingRequest[]) {
  setApiTransport(
    createRouterTransport((router) => {
      router.service(CrewService, {
        async createMissing(req) {
          calls.push(req);
          return {
            crew: create(CrewSchema, { id: "crew_platform", slug: "platform" }),
            newCrew: true,
            bots: ["triage", "ci-watcher"],
            skipped: [],
            item: create(WorkItemSchema, { id: "wi_1", status: "started" }),
          };
        },
      });
      router.service(ReadinessService, {
        async getReadiness() {
          return {
            ready: false,
            checks: [
              create(ReadinessCheckSchema, {
                code: "crew.missing",
                status: ReadinessStatus.NEEDS_YOU,
                subjectKind: ReadinessKind.ROUTING_RULES,
                subjectName: "Routing rules",
                message: "Rule failed-pipelines names crew platform, which does not exist: its work waits, unrouted, until someone creates the crew (with bot ci-watcher).",
                fix: { label: "Create" },
                create: platformOffer,
              }),
            ],
          };
        },
      });
    }),
  );
}

function renderIn(el: ReactElement) {
  return render(
    <ToastProvider>
      <MemoryRouter>{el}</MemoryRouter>
    </ToastProvider>,
  );
}

const waiting = create(WorkItemSchema, { id: "wi_1", status: "unrouted", source: "gitlab", kind: "pipeline" });
const decision = (offer = platformOffer) =>
  create(RoutingDecisionSchema, {
    code: "crew.missing",
    missingCrew: "platform",
    missingBot: "ci-watcher",
    reason: "rule failed-pipelines names crew platform, which does not exist",
    create: offer,
  });

describe("Create prompt", () => {
  it("asks in words what it will make", () => {
    expect(createQuestion(platformOffer)).toBe("Crew platform does not exist. Create it? It gets ci-watcher and 3 more bots from the standard templates.");
    const bot = create(CreateOfferSchema, { crew: "crew_apps", bot: "mr-reviewer", bots: ["mr-reviewer"], canCreate: true });
    expect(createQuestion(bot, "Apps")).toBe("Crew Apps has no bot mr-reviewer. Add it from its template?");
    expect(createdMessage({ newCrew: false, bots: ["mr-reviewer"], skipped: [], crewSlug: "apps", started: true })).toBe(
      "Added mr-reviewer to crew apps. The item was routed again and started.",
    );
  });

  it("on a stuck item, creates only when pressed, then restarts the item", async () => {
    const calls: CreateMissingRequest[] = [];
    serve(calls);
    let created = 0;
    renderIn(<WhyWaiting item={waiting} decision={decision()} bots={[]} onCreated={() => created++} />);
    const prompt = screen.getByTestId("create-prompt");
    expect(prompt).toHaveTextContent("Crew platform does not exist. Create it?");
    expect(calls).toHaveLength(0);
    await userEvent.click(within(prompt).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(created).toBe(1));
    expect(calls).toHaveLength(1);
    expect(calls[0]?.workItemId).toBe("wi_1");
    expect(await screen.findByText(/Created crew platform with triage, ci-watcher. The item was routed again and started./)).toBeInTheDocument();
  });

  it("is disabled, with the reason, for someone who may not press it", () => {
    serve([]);
    const offer = create(CreateOfferSchema, { ...platformOffer, canCreate: false, whyNot: "Only platform engineers create crews." });
    renderIn(<WhyWaiting item={waiting} decision={decision(offer)} bots={[]} />);
    const prompt = screen.getByTestId("create-prompt");
    expect(within(prompt).getByRole("button", { name: "Create" })).toBeDisabled();
    expect(prompt).toHaveTextContent("Only platform engineers create crews.");
  });

  it("offers no Create when nothing can be made", () => {
    serve([]);
    const none = create(RoutingDecisionSchema, { code: "bot.no_template", reason: "rule odd names bot no-such-bot, which crew apps does not have and no template makes" });
    renderIn(<WhyWaiting item={waiting} decision={none} bots={[]} />);
    expect(screen.queryByTestId("create-prompt")).toBeNull();
    expect(screen.getByText(/no template makes/)).toBeInTheDocument();
  });

  it("on the routing rules' readiness check, creates from the rule", async () => {
    const calls: CreateMissingRequest[] = [];
    serve(calls);
    renderIn(<ReadinessPanel kind={ReadinessKind.ROUTING_RULES} id="" here="/integrations" />);
    const line = await screen.findByText(/Rule failed-pipelines names crew platform, which does not exist/);
    const li = line.closest("li") as HTMLElement;
    await userEvent.click(within(li).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]).toMatchObject({ crew: "platform", bot: "ci-watcher", rule: "rule failed-pipelines", workItemId: "" });
  });
});
