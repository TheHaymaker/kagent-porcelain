import { afterEach, describe, expect, it } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { LessonSchema, LessonScope, LessonStatus } from "@/gen/workbench/v1/lessons_pb";
import { LessonsPage } from "@/pages/LessonsPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { applyPersona } from "@/mock/persona";
import { lessonActions, normaliseRepository, whyNotEditable, type LessonViewer } from "./logic";

afterEach(() => setApiTransport(undefined));

const AVA: LessonViewer = { personId: "u-ava", platform: false, crewIds: ["crew_a"], appIds: ["app_1"], repositories: ["github.com/acme/app"] };

function lesson(init: Omit<MessageInitShape<typeof LessonSchema>, "$typeName">) {
  return create(LessonSchema, { id: "l1", text: "Do the thing", status: LessonStatus.ACTIVE, ...init });
}

describe("who may change a lesson", () => {
  it("mirrors the server: own person lessons, owned apps and repositories, own crews; organisation lessons are the platform team's", () => {
    expect(whyNotEditable(lesson({ scope: LessonScope.PERSON, scopeId: "u-ava" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.PERSON, scopeId: "u-dana" }), AVA)).toMatch(/someone else's/);
    expect(whyNotEditable(lesson({ scope: LessonScope.APP, scopeId: "app_1" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.APP, scopeId: "app_2" }), AVA)).toMatch(/owner/);
    expect(whyNotEditable(lesson({ scope: LessonScope.REPOSITORY, scopeId: "github.com/acme/app" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.REPOSITORY, scopeId: "github.com/acme/other", correctedBy: "u-ava" }), AVA)).toBeUndefined();
    expect(whyNotEditable(lesson({ scope: LessonScope.CREW, scopeId: "crew_b" }), AVA)).toMatch(/crew's members/);
    expect(whyNotEditable(lesson({ scope: LessonScope.ORGANISATION }), AVA)).toMatch(/platform team/);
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
    expect(within(org).getByText(/reviewed by the platform team/)).toBeInTheDocument();
    expect(within(org).getByRole("link", { name: "see the Library draft" })).toHaveAttribute("href", "/library/lib_firestore_eu");
  });

  it("lets a platform engineer put an organisation lesson into use", async () => {
    const world = useMockWorld();
    applyPersona(world, "platform");
    renderMockPage(<LessonsPage />, "/lessons");
    const card = await screen.findByRole("article", { name: /Lesson: Start forms and trackers/ });
    fireEvent.click(within(card).getByRole("button", { name: "Put into use" }));
    await waitFor(async () => expect((await api.lessons.getLesson({ id: "les_template" })).lesson!.status).toBe(LessonStatus.ACTIVE));
  });
});
