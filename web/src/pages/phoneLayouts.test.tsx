import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { AuthProvider } from "@/auth/AuthContext";
import { ActionKind, ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { WorkspaceProvider } from "@/layout/Workspace";
import type { World } from "@/mock/world";
import { useMockWorld } from "@/test/render";
import { ToastProvider } from "@/ui/Toast";
import { ApprovalsPage } from "./ApprovalsPage";
import { HomePage } from "./HomePage";

// Not a React hook, whatever its name says.
const mockWorld = useMockWorld;
const CREW = "crew_finance";

/** The page inside a stand-in for the shell's phone top bar, which is where a page's slot lands. */
function phonePage(path: string) {
  return render(
    <AuthProvider>
      <ToastProvider>
        <WorkspaceProvider>
          <MemoryRouter initialEntries={[path]}>
            <header className="topbar" data-testid="topbar">
              <div className="topbar-right" />
            </header>
            <Routes>
              <Route path="/" element={<HomePage />} />
              <Route path="/approvals" element={<ApprovalsPage />} />
              <Route path="/approvals/:approvalId" element={<ApprovalsPage />} />
            </Routes>
          </MemoryRouter>
        </WorkspaceProvider>
      </ToastProvider>
    </AuthProvider>,
  );
}

function width(phone: boolean) {
  window.matchMedia = ((query: string) => ({
    matches: phone && query.includes("max-width: 760px"),
    media: query,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia;
}

function makerBudget(world: World, monthlyCents: bigint, spentCents: bigint) {
  world.limits.push({ $typeName: "workbench.v1.Limit", subject: LimitSubject.MAKER, subjectId: CREW, monthlyCents, spentCentsMtd: 0n, subjectName: "Finance Systems" });
  world.limits.find((l) => l.subject === LimitSubject.PERSON)!.spentCentsMtd = spentCents;
}

/** Leaves exactly these approvals waiting on the signed-in person. */
function waitingOnMe(world: World, kinds: ActionKind[]) {
  const like = [...world.approvals.values()].find((a) => a.state === ApprovalState.PENDING && a.callerMayDecide)!;
  world.approvals.clear();
  kinds.forEach((kind, i) => world.approvals.set(`apr_${i}`, { ...like, id: `apr_${i}`, kind, hint: `Request ${i + 1}` }));
}

beforeEach(() => {
  window.localStorage.setItem("workbench.workspace", JSON.stringify({ crewId: CREW, mode: "maker" }));
  width(true);
});
afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

describe("New goal on a phone", () => {
  it("makes the question the page's heading and puts the budget pill in the top bar", async () => {
    makerBudget(mockWorld(), 2000n, 160n);
    phonePage("/");
    expect(screen.getByRole("heading", { level: 1, name: "What do you want to get done?" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /Good (morning|afternoon|evening)/ })).toBeNull();
    const bar = screen.getByTestId("topbar");
    expect(await within(bar).findByText("$18.40 left")).toBeInTheDocument();
    // Said in full to a screen reader, though only the amount is drawn.
    expect(within(bar).getByText("Personal budget:")).toHaveClass("sr-only");
  });

  it("has a short placeholder, an icon Send with a name, and only the promise under the box", () => {
    mockWorld();
    phonePage("/");
    const box = screen.getByRole("textbox", { name: "Tell the Concierge what you want to get done" });
    expect(box).toHaveAttribute("placeholder", "Say it in your own words");
    expect(box).toHaveAccessibleDescription("Nothing starts until you say so.");
    // The one line that teaches is kept on a phone, shorter.
    expect(screen.getByText("I'll turn it into a plan you can check first.")).toBeInTheDocument();
    const send = screen.getByRole("button", { name: "Send to the Concierge" });
    expect(send).toBeDisabled();
    fireEvent.change(box, { target: { value: "a report of no-shows" } });
    expect(send).toBeEnabled();
    expect(screen.getByRole("group", { name: "Start from a kind of thing" })).toBeInTheDocument();
  });

  it("says in the top bar when the budget is used up", async () => {
    makerBudget(mockWorld(), 2000n, 2000n);
    phonePage("/");
    expect(await within(screen.getByTestId("topbar")).findByText("Used up")).toBeInTheDocument();
    expect(await screen.findByRole("heading", { name: "This month's maker budget is used up" })).toBeInTheDocument();
  });

  it("is unchanged at desktop width", async () => {
    width(false);
    makerBudget(mockWorld(), 2000n, 160n);
    phonePage("/");
    expect(screen.getByRole("heading", { level: 1, name: /Good (morning|afternoon|evening)/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "What do you want to get done?" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send" })).toBeInTheDocument();
    expect(await screen.findByText("$18.40 left this month")).toBeInTheDocument();
    expect(within(screen.getByTestId("topbar")).queryByText(/left/)).toBeNull();
  });
});

describe("Approvals on a phone", () => {
  it("stacks a card per approval with its two answers, and counts what is waiting in the top bar", async () => {
    waitingOnMe(mockWorld(), [ActionKind.PRODUCTION_DEPLOY, ActionKind.DATA_SHARING, ActionKind.NEW_SPEND]);
    phonePage("/approvals");
    const cards = await screen.findAllByRole("article");
    expect(cards).toHaveLength(3);
    expect(await within(screen.getByTestId("topbar")).findByText("3 waiting")).toBeInTheDocument();
    expect(within(cards[0]!).getByText("Goes live")).toBeInTheDocument();
    expect(within(cards[0]!).getByRole("link", { name: "Request 1" })).toHaveAttribute("href", "/approvals/apr_0?tab=decide");
    expect(within(cards[0]!).getByText(/^Requested by /)).toBeInTheDocument();
    const names = (card: HTMLElement) => within(card).getAllByRole("button").map((b) => b.textContent);
    expect(names(cards[0]!)).toEqual(["Refuse", "Approve"]);
    expect(names(cards[1]!)).toEqual(["Refuse", "Approve sharing"]);
    expect(names(cards[2]!)).toEqual(["Refuse", "Approve"]);
  });

  it("approves from the card, and says nothing is waiting once nothing is left", async () => {
    const world = mockWorld();
    waitingOnMe(world, [ActionKind.DATA_SHARING]);
    phonePage("/approvals");
    fireEvent.click(await screen.findByRole("button", { name: "Approve sharing" }));
    expect(await screen.findByText("Nothing waiting for you")).toBeInTheDocument();
    expect(world.approvals.get("apr_0")!.state).toBe(ApprovalState.APPROVED);
    await waitFor(() => expect(within(screen.getByTestId("topbar")).queryByText(/waiting/)).toBeNull());
  });

  it("refuses from the card, first asking what should change", async () => {
    const world = mockWorld();
    waitingOnMe(world, [ActionKind.PRODUCTION_DEPLOY]);
    phonePage("/approvals");
    fireEvent.click(await screen.findByRole("button", { name: "Refuse" }));
    expect(world.approvals.get("apr_0")!.state).toBe(ApprovalState.PENDING);
    const box = screen.getByRole("textbox", { name: "What should change?" });
    expect(screen.getByText("The person who asked will see this.")).toBeInTheDocument();
    fireEvent.change(box, { target: { value: "Totals are wrong on the test version" } });
    fireEvent.click(screen.getByRole("button", { name: "Refuse" }));
    await waitFor(() => expect(world.approvals.get("apr_0")!.state).toBe(ApprovalState.REJECTED));
    expect(world.approvals.get("apr_0")!.reason).toBe("Totals are wrong on the test version");
  });

  it("shows no answers on an approval this person may not decide", async () => {
    const world = mockWorld();
    waitingOnMe(world, [ActionKind.PRODUCTION_DEPLOY]);
    world.approvals.get("apr_0")!.callerMayDecide = false;
    phonePage("/approvals?tab=mine");
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading approvals" })).toBeNull());
    for (const card of screen.queryAllByRole("article")) expect(within(card).queryByRole("button")).toBeNull();
  });

  it("keeps the list beside the detail at desktop width", async () => {
    width(false);
    waitingOnMe(mockWorld(), [ActionKind.NEW_SPEND]);
    phonePage("/approvals");
    expect(await screen.findByRole("link", { name: /Request 1/ })).toHaveClass("inbox-row");
    expect(screen.queryByRole("article")).toBeNull();
    expect(screen.getByText("Pick an approval")).toBeInTheDocument();
  });
});
