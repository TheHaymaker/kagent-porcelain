import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useParams } from "react-router";
import { AuthProvider } from "@/auth/AuthContext";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import { crewState } from "@/mock/crews";
import type { World } from "@/mock/world";
import { useMockWorld } from "@/test/render";
import { DOWN, useMockWorldWhere } from "@/test/states";
import { ToastProvider } from "@/ui/Toast";
import { takeFirstMessage } from "./conversation/firstMessage";
import { greeting, HomePage } from "./HomePage";

const CREW = "crew_finance";

function Opened() {
  const { sessionId = "" } = useParams();
  return <p data-testid="opened">{takeFirstMessage(sessionId)}</p>;
}

function home() {
  return render(
    <AuthProvider>
      <ToastProvider>
        <WorkspaceProvider>
          <MemoryRouter initialEntries={["/"]}>
            <Routes>
              <Route path="/" element={<HomePage />} />
              <Route path="/c/:sessionId" element={<Opened />} />
            </Routes>
          </MemoryRouter>
        </WorkspaceProvider>
      </ToastProvider>
    </AuthProvider>,
  );
}

/** Gives the crew a per-maker monthly amount, and the person what they have spent of it. */
/** The used-up note, once it is shown. */
async function spentNote(title: string): Promise<HTMLElement> {
  const heading = await screen.findByRole("heading", { name: title });
  return heading.closest<HTMLElement>("#budget-spent-note")!;
}

function makerBudget(world: World, monthlyCents: bigint, spentCents: bigint) {
  world.limits.push({ $typeName: "workbench.v1.Limit", subject: LimitSubject.MAKER, subjectId: CREW, monthlyCents, spentCentsMtd: 0n, subjectName: "Finance Systems" });
  world.limits.find((l) => l.subject === LimitSubject.PERSON)!.spentCentsMtd = spentCents;
}

beforeEach(() => window.localStorage.setItem("workbench.workspace", JSON.stringify({ crewId: CREW, mode: "maker" })));
afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

describe("New goal", () => {
  it("greets the person, names the Concierge and shows the maker budget left, with no New goal button", async () => {
    makerBudget(useMockWorld(), 2000n, 160n);
    home();
    expect(screen.getByRole("heading", { level: 1, name: greeting() })).toBeInTheDocument();
    expect(screen.getByText("Concierge")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "What do you want to get done?" })).toBeInTheDocument();
    expect(await screen.findByText(/\$18\.40 left/)).toBeInTheDocument();
    expect(screen.getByText("Personal budget:")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /New goal/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /New goal/ })).toBeNull();
    expect(screen.getByText(/Nothing starts until you say so\./)).toBeInTheDocument();
  });

  it("shows no budget pill when the crew sets no maker budget", async () => {
    useMockWorld();
    home();
    await screen.findByText("Recent conversations");
    await waitFor(() => expect(screen.queryByText("Personal budget:")).toBeNull());
    expect(screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" })).toBeEnabled();
  });

  it("starts the sentence from an app, report or connector chip", async () => {
    useMockWorld();
    home();
    const chips = screen.getByRole("group", { name: "Start from a kind of thing" });
    expect(within(chips).getAllByRole("button").map((b) => b.textContent)).toEqual(["An app", "A report", "A connector"]);
    fireEvent.click(within(chips).getByRole("button", { name: "A report" }));
    const box = screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" });
    expect(box).toHaveValue("I want a report of ");
    expect(box).toHaveFocus();
  });

  it("opens a conversation with the Concierge and hands it the request", async () => {
    useMockWorld();
    home();
    const box = screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" });
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
    fireEvent.change(box, { target: { value: "A Monday report of no-shows by office" } });
    fireEvent.keyDown(box, { key: "Enter", shiftKey: true });
    expect(screen.queryByTestId("opened")).toBeNull();
    fireEvent.keyDown(box, { key: "Enter" });
    expect(await screen.findByTestId("opened")).toHaveTextContent("A Monday report of no-shows by office");
  });

  it("says so when the conversation can't be started, and keeps what was typed", async () => {
    useMockWorldWhere({ CreateSession: "fail" });
    home();
    const box = screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" });
    fireEvent.change(box, { target: { value: "A sign-up sheet" } });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(await screen.findByText(DOWN)).toBeInTheDocument();
    expect(box).toHaveValue("A sign-up sheet");
  });
});

describe("New goal with the maker budget used up", () => {
  it("turns the prompt off and tells a maker who to ask", async () => {
    const world = useMockWorld();
    makerBudget(world, 2000n, 2000n);
    crewState(world).members.get(CREW)!.find((m) => m.subject === world.me.id)!.role = CrewRole.MEMBER;
    home();
    const note = await spentNote("This month's maker budget is used up");
    expect(note).toHaveAttribute("role", "status");
    expect(note).toHaveTextContent("You have spent your $20.00 maker budget in Finance Systems");
    expect(note).toHaveTextContent(/Who to ask for more: a maintainer of Finance Systems \(.+\)\. A maintainer decides/);
    expect(within(note).getByRole("link", { name: "Finance Systems" })).toHaveAttribute("href", `/crews/${CREW}`);
    expect(screen.getByText(/Maker budget used up until/)).toBeInTheDocument();
    const box = screen.getByRole("textbox", { name: /paused until the budget resets/ });
    expect(box).toBeDisabled();
    expect(box).toHaveAccessibleDescription(/maker budget is used up/);
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
    expect(screen.queryByRole("group", { name: "Start from a kind of thing" })).toBeNull();
  });

  it("sends a maintainer to Usage to raise it", async () => {
    makerBudget(useMockWorld(), 2000n, 2500n);
    home();
    const note = await spentNote("This month's maker budget is used up");
    expect(within(note).getByRole("link", { name: "raise the budget on Usage" })).toHaveAttribute("href", "/usage");
  });

  it("says the crew's whole budget is used up when that is what stops it", async () => {
    const world = useMockWorld();
    const crew = crewState(world).crews.get(CREW)!;
    crew.spentCentsMtd = crew.monthlyBudgetCents;
    home();
    const note = await spentNote("This month's crew budget is used up");
    expect(note).toHaveTextContent(/Finance Systems has spent its \$[\d,.]+ budget/);
    expect(screen.getByText(/Crew budget used up until/)).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /paused until the budget resets/ })).toBeDisabled();
  });
});

describe("Recent conversations", () => {
  it("shows six, and the rest after See all", async () => {
    const world = useMockWorld();
    for (let i = 0; i < 8; i += 1) world.addSession(`Conversation ${i + 1}`, i);
    home();
    const section = (await screen.findByText("Recent conversations")).closest("section")!;
    await waitFor(() => expect(within(section).getAllByRole("link")).toHaveLength(6));
    fireEvent.click(within(section).getByRole("button", { name: "See all" }));
    expect(within(section).getAllByRole("link").length).toBeGreaterThan(6);
    expect(within(section).queryByRole("button", { name: "See all" })).toBeNull();
  });
});
