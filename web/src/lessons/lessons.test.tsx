import { afterEach, describe, expect, it } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { LessonSchema, LessonScope, LessonStatus } from "@/gen/workbench/v1/lessons_pb";
import { LessonsPage } from "@/pages/LessonsPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { applyPersona } from "@/mock/persona";
import { appliedText } from "./Conventions";
import { lessonActions, normaliseRepository, whyNotEditable, type LessonViewer } from "./logic";

afterEach(() => setApiTransport(undefined));

const AVA: LessonViewer = { personId: "u-ava", platform: false, crewIds: ["crew_a"], appIds: ["app_1"], repositories: ["github.com/acme/app"] };

function lesson(init: Omit<MessageInitShape<typeof LessonSchema>, "$typeName">) {
  return create(LessonSchema, { id: "l1", text: "Do the thing", status: LessonStatus.ACTIVE, ...init });
}

describe("who may change a lesson", () => {
  it("mirrors the server: own person lessons, owned apps and repositories, own crews; organisation lessons are a platform engineer's", () => {
    expect(whyNotEditable(lesson({ scope: LessonScope.PERSON, scopeId: "u-ava" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.PERSON, scopeId: "u-dana" }), AVA)).toMatch(/someone else's/);
    expect(whyNotEditable(lesson({ scope: LessonScope.APP, scopeId: "app_1" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.APP, scopeId: "app_2" }), AVA)).toMatch(/owner/);
    expect(whyNotEditable(lesson({ scope: LessonScope.REPOSITORY, scopeId: "github.com/acme/app" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.REPOSITORY, scopeId: "github.com/acme/other", correctedBy: "u-ava" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.CREW, scopeId: "crew_b" }), AVA)).toMatch(/crew's members/);
    expect(whyNotEditable(lesson({ scope: LessonScope.ORGANISATION }), AVA)).toMatch(/platform engineer/);
    expect(whyNotEditable(lesson({ scope: LessonScope.ORGANISATION }), { ...AVA, platform: true })).toBeUndefined();
  });

  it("offers activate, retire and export only where they can work", () => {
    const active = lessonActions(lesson({ scope: LessonScope.PERSON, scopeId: "u-ava" }), AVA);
    expect(active).toMatchObject({ edit: true, activate: false, retire: true, export: true });
    const retired = lessonActions(lesson({ scope: LessonScope.PERSON, scopeId: "u-ava", status: LessonStatus.RETIRED }), AVA);
    expect(retired).toMatchObject({ edit: false, activate: true, retire: false, export: false });
    const merged = lessonActions(lesson({ scope: LessonScope.APP, scopeId: "app_1", status: LessonStatus.RETIRED, mergedIntoId: "l2" }), AVA);
    expect(merged.activate).toBe(false);
    // Crew lessons are already shared; nobody exports them again.
    expect(lessonActions(lesson({ scope: LessonScope.CREW, scopeId: "crew_a" }), AVA).export).toBe(false);
    expect(lessonActions(lesson({ scope: LessonScope.PERSON, scopeId: "u-ava" }), { ...AVA, crewIds: [] }).export).toBe(false);
  });

  it("normalises repository URLs the way the server does", () => {
    expect(normaliseRepository("https://GitHub.com/Acme/App.git")).toBe("github.com/acme/app");
    expect(normaliseRepository("git@github.com:acme/app.git")).toBe("github.com/acme/app");
  });
});

describe("mock lesson service", () => {
  it("refuses changes the server would refuse, and exports a personal lesson to a crew as proposed", async () => {
    useMockWorld();
    await expect(api.lessons.updateLesson({ id: "les_firestore", text: "Anything" })).rejects.toThrow();
    await expect(api.lessons.updateLesson({ id: "les_dana", text: "Anything" })).rejects.toThrow();
    const { lesson: exported } = await api.lessons.exportLessonToCrew({ id: "les_money", crewId: "crew_finance" });
    expect(exported).toMatchObject({ scope: LessonScope.CREW, scopeId: "crew_finance", status: LessonStatus.PROPOSED, exportedFromId: "les_money" });
    const { lessons } = await api.lessons.listPromotionCandidates({});
    expect(lessons.length).toBeGreaterThan(0);
  });
});

describe("LessonsPage", () => {
  it("edits a lesson through UpdateLesson", async () => {
    useMockWorld();
    renderMockPage(<LessonsPage />, "/lessons");
    const card = await screen.findByRole("article", { name: /Lesson: Send reminders from billing@example.com/ });
    fireEvent.click(within(card).getByRole("button", { name: "Edit" }));
    fireEvent.change(within(card).getByLabelText("Lesson text"), { target: { value: "Send reminders from accounts@example.com." } });
    fireEvent.click(within(card).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Lesson updated.")).toBeInTheDocument();
    const { lesson: saved } = await api.lessons.getLesson({ id: "les_sender" });
    expect(saved!.text).toBe("Send reminders from accounts@example.com.");
  });

  it("filters by scope and says why organisation lessons are locked", async () => {
    useMockWorld();
    renderMockPage(<LessonsPage />, "/lessons");
    await screen.findByRole("article", { name: /Lesson: Send reminders/ });
    fireEvent.change(screen.getByLabelText("Applies to"), { target: { value: String(LessonScope.ORGANISATION) } });
    const org = await screen.findByRole("article", { name: /Lesson: Apps that store personal data/ });
    await waitFor(() => expect(screen.queryByRole("article", { name: /Lesson: Send reminders/ })).toBeNull());
    expect(within(org).queryByRole("button", { name: "Edit" })).toBeNull();
    expect(within(org).getByText(/reviewed by a platform engineer/)).toBeInTheDocument();
    expect(within(org).getByRole("link", { name: "see the Library draft" })).toHaveAttribute("href", "/library/lib_firestore_eu");
  });

  it("lets a platform engineer put an organisation lesson into use", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderMockPage(<LessonsPage />, "/lessons");
    const card = await screen.findByRole("article", { name: /Lesson: Start forms and trackers/ });
    fireEvent.click(within(card).getByRole("button", { name: "Use it" }));
    await waitFor(async () => expect((await api.lessons.getLesson({ id: "les_template" })).lesson!.status).toBe(LessonStatus.ACTIVE));
  });
});

/** The conventions tab, on the crew that has lessons (the first crew listed has none). */
async function openFinanceConventions() {
  renderMockPage(<LessonsPage />, "/lessons?view=conventions", "/lessons");
  expect(await screen.findByText("No conventions yet")).toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("Crew"), { target: { value: "crew_finance" } });
}

describe("crew conventions", () => {
  it("promotes a suggested lesson once, and a second promotion changes nothing", async () => {
    useMockWorld();
    await openFinanceConventions();
    const suggestion = await screen.findByRole("article", { name: /Suggested: Keep sort order case-insensitive/ });
    expect(within(suggestion).getByRole("link", { name: /finance\/ledger!20/ })).toHaveAttribute("href", expect.stringContaining("/merge_requests/20"));
    expect(within(suggestion).getByText(/Spotted by mr-reviewer/)).toBeInTheDocument();
    fireEvent.click(within(suggestion).getByRole("button", { name: "Promote to crew conventions" }));
    expect(await screen.findByText(/Promoted to .* conventions\./)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("article", { name: /Suggested: Keep sort order/ })).toBeNull());
    expect(screen.getByRole("button", { name: /Keep sort order case-insensitive/ })).toBeInTheDocument();
    const first = (await api.lessons.getLesson({ id: "les_sort" })).lesson!;
    expect(first.status).toBe(LessonStatus.ACTIVE);
    const again = await api.lessons.promoteLessonToConventions({ id: "les_sort" });
    expect(again.promoted).toBe(false);
    expect(again.lesson!.conventionAt).toEqual(first.conventionAt);
  });

  it("shows how many merge requests a rule was applied in, searches, and removes it after a confirm", async () => {
    useMockWorld();
    await openFinanceConventions();
    const rule = await screen.findByRole("button", { name: /Run build_run_checks before marking/ });
    expect(rule).toHaveTextContent("Applied in 11 MRs");
    expect(screen.getByRole("heading", { name: "Active rules" })).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Search conventions"), { target: { value: "zebra" } });
    expect(await screen.findByText("No conventions match")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Clear search" }));

    fireEvent.click(await screen.findByRole("button", { name: /Run build_run_checks before marking/ }));
    fireEvent.click(screen.getByRole("button", { name: "Remove from conventions" }));
    const dialog = await screen.findByRole("dialog", { name: "Remove this rule from the conventions?" });
    // Deleting a rule needs no reason (design v2.1).
    expect(within(dialog).queryByRole("textbox")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove from conventions" }));
    await waitFor(async () => expect((await api.lessons.getLesson({ id: "les_checks" })).lesson!.status).toBe(LessonStatus.RETIRED));
    await waitFor(() => expect(screen.queryByRole("button", { name: /Run build_run_checks before marking/ })).toBeNull());
  });

  it("dismisses a suggestion and says so when nothing is suggested", async () => {
    useMockWorld();
    await openFinanceConventions();
    for (const name of [/Suggested: Keep sort order/, /Suggested: Reconciliation compares/, /Suggested: Never change the billing/]) {
      const card = await screen.findByRole("article", { name });
      fireEvent.click(within(card).getByRole("button", { name: "Dismiss" }));
      await waitFor(() => expect(screen.queryByRole("article", { name })).toBeNull());
    }
    expect(await screen.findByText(/No suggested lessons right now/)).toBeInTheDocument();
  });

  it("words the applied count", () => {
    expect(appliedText(0)).toBe("Not applied in a merge request yet");
    expect(appliedText(1)).toBe("Applied in 1 MR");
    expect(appliedText(6)).toBe("Applied in 6 MRs");
  });
});
