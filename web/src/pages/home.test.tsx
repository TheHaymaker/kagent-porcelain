import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useParams } from "react-router";
import { AuthProvider } from "@/auth/AuthContext";
import { AppStatus } from "@/gen/workbench/v1/apps_pb";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import { setHowItWorks } from "@/lib/howItWorks";
import { crewState } from "@/mock/crews";
import type { World } from "@/mock/world";
import { useMockWorld } from "@/test/render";
import { DOWN, useMockWorldWhere } from "@/test/states";
import { ToastProvider } from "@/ui/Toast";
import { takeFirstMessage } from "./conversation/firstMessage";
import { greeting, HomePage, HOW_IT_WORKS } from "./HomePage";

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
  it("greets the person, names the Concierge and shows what is left of their limit, with no New goal button", async () => {
    makerBudget(useMockWorld(), 2000n, 160n);
    home();
    expect(screen.getByRole("heading", { level: 1, name: greeting() })).toBeInTheDocument();
    expect(screen.getByText("Concierge")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "About the Concierge" })).toHaveAccessibleDescription(
      "The Concierge turns your request into a plan. Builders do the work after you press Start.",
    );
    expect(screen.getByRole("heading", { level: 2, name: "What do you want to get done?" })).toBeInTheDocument();
    expect(screen.getByText("Say it in your own words. I'll turn it into a goal you can check before anything starts.")).toBeInTheDocument();
    expect(await screen.findByText(/\$18\.40 left/)).toBeInTheDocument();
    expect(screen.getByText("Your limit:")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /New goal/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /New goal/ })).toBeNull();
    expect(screen.getByText(/Nothing starts until you say so\./)).toBeInTheDocument();
  });

  it("shows no budget pill when the crew sets no limit for each person", async () => {
    useMockWorld();
    home();
    await screen.findByText("Recent conversations");
    await waitFor(() => expect(screen.queryByText("Your limit:")).toBeNull());
    expect(screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" })).toBeEnabled();
  });

  it("starts the sentence from an app, report, bot, connector or integration chip", async () => {
    useMockWorld();
    home();
    const chips = screen.getByRole("group", { name: "Start from a kind of thing" });
    expect(within(chips).getAllByRole("button").map((b) => b.textContent)).toEqual(["An app", "A report", "A bot", "A connector", "An integration"]);
    // Each chip says what that kind of thing is.
    expect(within(chips).getByRole("button", { name: "An app" })).toHaveAccessibleDescription("A tool people use in the browser");
    expect(within(chips).getByRole("button", { name: "A report" })).toHaveAccessibleDescription("Figures from your data, once or every week");
    expect(within(chips).getByRole("button", { name: "A connector" })).toHaveAccessibleDescription("Lets bots read or update another system");
    expect(within(chips).getByRole("button", { name: "A bot" })).toHaveAccessibleDescription("An agent that does one job for your crew, the same way each time");
    expect(within(chips).getByRole("button", { name: "An integration" })).toHaveAccessibleDescription(
      "Sends a GitLab project's issues and merge requests to your crew's bots",
    );
    fireEvent.click(within(chips).getByRole("button", { name: "A report" }));
    const box = screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" });
    expect(box).toHaveValue("I want a report of ");
    expect(box).toHaveFocus();
    // The bot and integration chips start the words the Concierge sends to the agent builder and the GitLab setup.
    fireEvent.click(within(chips).getByRole("button", { name: "A bot" }));
    expect(box).toHaveValue("I want a bot that ");
    fireEvent.click(within(chips).getByRole("button", { name: "An integration" }));
    expect(box).toHaveValue("Connect the GitLab project ");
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

describe("New goal with the person's limit used up", () => {
  it("turns the prompt off and tells a maker who to ask", async () => {
    const world = useMockWorld();
    makerBudget(world, 2000n, 2000n);
    crewState(world).members.get(CREW)!.find((m) => m.subject === world.me.id)!.role = CrewRole.MEMBER;
    home();
    const note = await spentNote("You've reached this month's limit");
    expect(note).toHaveAttribute("role", "status");
    expect(note).toHaveTextContent("You have spent your $20.00 limit in Finance Systems");
    expect(note).toHaveTextContent("A platform engineer sets this limit, so ask one if you need more before");
    expect(within(note).queryByRole("link")).toBeNull();
    expect(screen.getByText(/Your limit used up until/)).toBeInTheDocument();
    const box = screen.getByRole("textbox", { name: /paused until your limit resets/ });
    expect(box).toBeDisabled();
    expect(box).toHaveAccessibleDescription(/reached this month's limit/);
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
    expect(screen.queryByRole("group", { name: "Start from a kind of thing" })).toBeNull();
  });

  it("doesn't send a crew maintainer to Usage for a person's limit, which Usage can't change", async () => {
    makerBudget(useMockWorld(), 2000n, 2500n);
    home();
    const note = await spentNote("You've reached this month's limit");
    expect(note).toHaveTextContent("A platform engineer sets this limit");
    expect(within(note).queryByRole("link", { name: "raise the budget on Usage" })).toBeNull();
  });

  it("sends a crew maintainer to Usage when the crew's budget is what's used up", async () => {
    const world = useMockWorld();
    const crew = crewState(world).crews.get(CREW)!;
    crew.spentCentsMtd = crew.monthlyBudgetCents;
    home();
    const note = await spentNote("This month's crew budget is used up");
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
    expect(screen.getByRole("textbox", { name: /paused until the crew budget resets/ })).toBeDisabled();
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

describe("How Workbench works", () => {
  /** The mock person has an app live; most of these are about someone who doesn't yet. */
  const nothingLive = (world: World) =>
    world.apps.forEach((a) => {
      if (a.status === AppStatus.LIVE) a.status = AppStatus.PREVIEW;
    });

  it("shows the four steps under the starters until the person has an app live", async () => {
    nothingLive(useMockWorld());
    home();
    const steps = await screen.findByRole("region", { name: "How Workbench works" });
    const items = within(steps).getAllByRole("listitem");
    expect(items).toHaveLength(4);
    HOW_IT_WORKS.forEach((step, i) => expect(items[i]).toHaveTextContent(`${i + 1}${step}`));
    expect(items[1]).toHaveTextContent("Check the plan, then press Start.");
  });

  it("leaves them out for someone who already has an app live", async () => {
    useMockWorld();
    home();
    expect(await screen.findByText("lunch-poll")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "How Workbench works" })).toBeNull();
  });

  it("stays hidden once hidden, and comes back when the rail's link asks for it", async () => {
    nothingLive(useMockWorld());
    home();
    fireEvent.click(await screen.findByRole("button", { name: "Hide How Workbench works" }));
    expect(screen.queryByRole("region", { name: "How Workbench works" })).toBeNull();
    expect(window.localStorage.getItem("workbench.howItWorks")).toBe("hidden");
    expect(screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" })).toHaveFocus();
    expect(await screen.findByText(/To see it again, use How Workbench works/)).toBeInTheDocument();
    act(() => setHowItWorks("shown"));
    expect(screen.getByRole("region", { name: "How Workbench works" })).toBeInTheDocument();
  });

  it("shows them to someone with an app live who opened them from the rail", async () => {
    window.localStorage.setItem("workbench.howItWorks", "shown");
    useMockWorld();
    home();
    expect(await screen.findByRole("region", { name: "How Workbench works" })).toBeInTheDocument();
  });
});
