/** The handoff card in a bot's session (P1.23), its reverse, and the item's chain of sessions. */
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { setApiTransport } from "@/api/transport";
import { handoffLive, isHandoffTool } from "@/conversation/handoff";
import {
  GetSessionHandoffsResponseSchema,
  SessionHandoffSchema,
  WorkItemService,
  WorkItemSessionSchema,
  type SessionHandoff,
} from "@/gen/workbench/v1/ingest_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { SessionChain } from "../WorkItemDetailPage";
import { HANDOFF_POLL_MS, HandedOverCard, HandedToCard, useSessionHandoffs } from "./HandoffCard";

afterEach(() => {
  setApiTransport(undefined);
  vi.useRealTimers();
});

const at = timestampFromDate(new Date(Date.now() - 2 * 60_000));

function handoff(patch: Omit<Partial<SessionHandoff>, "$typeName" | "$unknown"> = {}): SessionHandoff {
  return create(SessionHandoffSchema, {
    fromBot: "triage",
    fromBotDisplayName: "Triage",
    fromSessionId: "sess-triage",
    toBot: "implementer",
    toBotDisplayName: "Implementer",
    toSessionId: "sess-impl",
    toState: "running",
    note: "The export job drops rows since 2.3.",
    at,
    workItemId: "wi_21",
    ...patch,
  });
}

function renderCard(h: SessionHandoff) {
  return renderWithRouter(<HandedToCard handoff={h} workItemId="wi_21" />);
}

describe("Handed to <Bot>", () => {
  it.each([
    ["running", "Running"],
    ["succeeded", "Succeeded"],
    ["failed", "Failed"],
  ])("a %s next session: its state and a link to it", (toState, label) => {
    renderCard(handoff({ toState }));
    expect(screen.getByRole("heading", { name: "Handed to Implementer" })).toBeInTheDocument();
    expect(screen.getByText("The export job drops rows since 2.3.")).toBeInTheDocument();
    expect(screen.getByText(label)).toBeInTheDocument();
    expect(screen.getByText("2 minutes ago")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open Implementer session/ })).toHaveAttribute("href", "/c/sess-impl");
    expect(screen.queryByRole("link", { name: /Inbox/ })).toBeNull();
  });

  it("a session still starting: says so and links to the item in the Inbox", () => {
    renderCard(handoff({ toState: "starting", toSessionId: "" }));
    expect(screen.getByText("Starting")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Implementer hasn't started a session yet.");
    expect(screen.getByRole("link", { name: /Open in the Inbox/ })).toHaveAttribute("href", "/work-items/wi_21");
    expect(screen.queryByRole("link", { name: /Open Implementer session/ })).toBeNull();
  });

  it("a session that could not start: says so and links to the item in the Inbox", () => {
    renderCard(handoff({ toState: "could_not_start", toSessionId: "", toError: "kagent unavailable" }));
    expect(screen.getByText("Could not start")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Implementer could not start, so a person takes it from here. (kagent unavailable)");
    expect(screen.getByRole("link", { name: /Open in the Inbox/ })).toHaveAttribute("href", "/work-items/wi_21");
  });

  it("left for a person: no bot, the note and the Inbox link", () => {
    renderCard(handoff({ leftForPerson: true, toBot: "", toBotDisplayName: "", toSessionId: "", toState: "", note: "Bug or feature?" }));
    expect(screen.getByRole("heading", { name: "Left for a person" })).toBeInTheDocument();
    expect(screen.getByText("Bug or feature?")).toBeInTheDocument();
    expect(screen.queryByText(/Handed to/)).toBeNull();
    expect(screen.getByRole("link", { name: /Open in the Inbox/ })).toHaveAttribute("href", "/work-items/wi_21");
  });

  it("keeps looking only while the next session may change", () => {
    expect(handoffLive(handoff({ toState: "starting" }))).toBe(true);
    expect(handoffLive(handoff({ toState: "running" }))).toBe(true);
    for (const toState of ["succeeded", "failed", "could_not_start"]) expect(handoffLive(handoff({ toState }))).toBe(false);
    expect(handoffLive(handoff({ leftForPerson: true, toState: "" }))).toBe(false);
    expect(handoffLive(undefined)).toBe(false);
  });

  it("knows the handoff step, however its server prefixes it", () => {
    expect(isHandoffTool("work_item_handoff")).toBe(true);
    expect(isHandoffTool("workbench__work_item_handoff")).toBe(true);
    expect(isHandoffTool("work_item_ignore")).toBe(false);
    expect(isHandoffTool("not_work_item_handoff_x")).toBe(false);
  });
});

describe("Handed over by <Bot>", () => {
  it("links back to the earlier session and to the item", () => {
    renderWithRouter(<HandedOverCard handoff={handoff()} workItemId="wi_21" />);
    expect(screen.getByRole("heading", { name: "Handed over by Triage" })).toBeInTheDocument();
    expect(screen.getByText("The export job drops rows since 2.3.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open Triage session/ })).toHaveAttribute("href", "/c/sess-triage");
    expect(screen.getByRole("link", { name: "the work item" })).toHaveAttribute("href", "/work-items/wi_21");
  });
});

function Probe({ sessionId }: { sessionId: string }) {
  const got = useSessionHandoffs(sessionId);
  return <p>{got?.next ? `next ${got.next.toState}` : got ? "no handoff" : "loading"}</p>;
}

describe("useSessionHandoffs", () => {
  it("refreshes the next session's state while it runs, and stops when it ends", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const states = ["running", "running", "succeeded"];
    let calls = 0;
    useServices((router) =>
      router.service(WorkItemService, {
        getSessionHandoffs(req) {
          expect(req.sessionId).toBe("sess-triage");
          const toState = states[Math.min(calls, states.length - 1)]!;
          calls += 1;
          return create(GetSessionHandoffsResponseSchema, { workItemId: "wi_21", next: handoff({ toState }) });
        },
      }),
    );
    render(
      <MemoryRouter>
        <Probe sessionId="sess-triage" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("next running")).toBeInTheDocument();
    for (let i = 0; i < 3; i += 1) await act(() => vi.advanceTimersByTimeAsync(HANDOFF_POLL_MS));
    expect(await screen.findByText("next succeeded")).toBeInTheDocument();
    const settled = calls;
    await act(() => vi.advanceTimersByTimeAsync(HANDOFF_POLL_MS * 3));
    expect(calls).toBe(settled);
  });

  it("shows nothing for a conversation that is not a bot's", async () => {
    useServices((router) =>
      router.service(WorkItemService, {
        getSessionHandoffs() {
          return create(GetSessionHandoffsResponseSchema, {});
        },
      }),
    );
    renderWithRouter(<Probe sessionId="sess-person" />);
    expect(await screen.findByText("no handoff")).toBeInTheDocument();
  });
});

describe("the work item's sessions", () => {
  it("lists them oldest first, with the handoff between them", () => {
    const h = handoff({ toState: "succeeded" });
    renderWithRouter(
      <SessionChain
        sessions={[
          create(WorkItemSessionSchema, { bot: "triage", botDisplayName: "Triage", sessionId: "sess-triage", state: "succeeded", startedAt: at, next: h }),
          create(WorkItemSessionSchema, { bot: "implementer", botDisplayName: "Implementer", sessionId: "sess-impl", state: "succeeded", startedAt: at, handedOver: h }),
        ]}
      />,
    );
    const links = screen.getAllByRole("link");
    expect(links.map((l) => l.getAttribute("href"))).toEqual(["/c/sess-triage", "/c/sess-impl"]);
    expect(screen.getByText(/Handed over by Triage/)).toHaveTextContent("The export job drops rows since 2.3.");
  });
});
