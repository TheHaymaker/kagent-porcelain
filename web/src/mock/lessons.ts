/**
 * Lessons in mock mode (requirement 37): personal, app, repository, crew and
 * organisation lessons in every status, a merged one, a conflict, promotion
 * candidates and lessons already drafted into Library skills. Who may change
 * what follows server/internal/lesson, through the same rules the screen uses.
 */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromDate, type Timestamp } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { ConventionSchema, LessonSchema, LessonScope, LessonService, LessonStatus, type Lesson } from "@/gen/workbench/v1/lessons_pb";
import { Role as WbRole } from "@/gen/workbench/v1/identity_pb";
import { normaliseRepository, whyNotEditable, type LessonViewer } from "@/lessons/logic";
import { crewState, isPlatform, myCrewIds, PRIYA } from "./crews";
import { DANA, ME, now, SAM, type World } from "./world";

/** Sample "applied in N merge requests" counts and source merge requests for crew conventions. */
const APPLIED: Record<string, number> = { les_checks: 11 };
const SOURCE_MR: Record<string, string> = { les_checks: "finance/ledger!17", les_sort: "finance/ledger!20" };

/** Sessions a lesson must recur in to be a promotion candidate. */
export const PROMOTE_THRESHOLD = 3;

const ago = (minutes: number): Timestamp => timestampFromDate(new Date(Date.now() - minutes * 60_000));
const states = new WeakMap<World, Map<string, Lesson>>();

export function lessonState(world: World): Map<string, Lesson> {
  let state = states.get(world);
  if (!state) {
    state = new Map();
    states.set(world, state);
    seed(world, state);
  }
  return state;
}

export function viewer(world: World): LessonViewer {
  const mine = [...world.apps.values()].filter((a) => a.owner?.id === world.me.id);
  return {
    personId: world.me.id,
    platform: isPlatform(world),
    crewIds: myCrewIds(world),
    appIds: mine.map((a) => a.id),
    repositories: mine.map((a) => normaliseRepository(a.repositoryUrl)).filter(Boolean),
  };
}

function canRead(world: World, l: Lesson): boolean {
  if (isPlatform(world) || world.roles.includes(WbRole.AUDITOR) || l.scope === LessonScope.ORGANISATION) return true;
  return whyNotEditable(l, viewer(world)) === undefined;
}

function seed(world: World, state: Map<string, Lesson>): void {
  // Crew conversations exist first, so lessons can point at them.
  crewState(world);
  const day = 60 * 24;
  const sessionNamed = (name: string) => [...world.sessions.values()].find((s) => s.name === name)?.id ?? "";
  const invoice = sessionNamed("Invoice reminder emails");
  const lunch = sessionNamed("Team lunch poll");
  const recon = sessionNamed("Nightly ledger reconciliation fails on FX rows");
  const add = (id: string, init: Omit<MessageInitShape<typeof LessonSchema>, "$typeName"> & { text: string; scope: LessonScope }, minutesAgo: number) =>
    state.set(
      id,
      create(LessonSchema, {
        id,
        status: LessonStatus.ACTIVE,
        authorId: "agent:workbench/builder",
        recurrenceCount: 1,
        createdAt: ago(minutesAgo),
        updatedAt: ago(Math.max(0, minutesAgo - 30)),
        ...init,
      }),
    );

  add("les_british", { text: "Write customer emails in British English and sign off with “Kind regards, the Finance team”.", scope: LessonScope.PERSON, scopeId: ME.id, sourceSessionId: invoice, correctedBy: ME.id, recurrenceCount: 2 }, day * 2);
  add("les_money", { text: "Show money with the currency symbol and two decimals, e.g. £1,204.50 — never a bare number.", scope: LessonScope.PERSON, scopeId: ME.id, sourceSessionId: lunch, correctedBy: ME.id, recurrenceCount: 4 }, day * 9);
  add("les_usdates", { text: "Use US dates (MM/DD/YYYY) in reports.", scope: LessonScope.PERSON, scopeId: ME.id, correctedBy: ME.id, status: LessonStatus.RETIRED, retiredReason: "We use ISO dates (2026-11-03) everywhere now.", authorId: ME.id }, day * 30);
  add("les_sender", { text: "Send reminders from billing@example.com, never from a person's own address.", scope: LessonScope.APP, scopeId: "app_invoice", sourceSessionId: invoice, correctedBy: ME.id }, 60 * 5);
  add(
    "les_pollclose",
    {
      text: "Close the lunch poll at 15:00 on Thursday, Europe/London time.",
      scope: LessonScope.APP,
      scopeId: "app_lunch",
      status: LessonStatus.PROPOSED,
      sourceSessionId: lunch,
      correctedBy: ME.id,
      conflicts: [{ lessonId: "les_pollnoon", reason: "Says the poll closes at noon on Friday." }],
    },
    day,
  );
  add("les_pollnoon", { text: "Close the lunch poll at noon on Friday.", scope: LessonScope.APP, scopeId: "app_lunch", status: LessonStatus.RETIRED, retiredReason: "Merged into a newer lesson.", mergedIntoId: "les_pollclose", correctedBy: ME.id }, day * 20);
  add("les_uv", { text: "Run `uv run pytest -q` before committing; the CI image has no pip.", scope: LessonScope.REPOSITORY, scopeId: "github.example.com/workbench-apps/invoice-reminders", sourceSessionId: invoice, correctedBy: ME.id, recurrenceCount: 3 }, day * 3);
  add(
    "les_halfeven",
    { text: "Reconciliation compares amounts rounded half-even to 2 decimals on both sides, after currency conversion.", scope: LessonScope.CREW, scopeId: "crew_finance", status: LessonStatus.PROPOSED, sourceSessionId: recon, correctedBy: SAM.id, authorId: SAM.id, exportedFromId: "les_sam_round" },
    60 * 18,
  );
  add(
    "les_schema",
    { text: "Never change the billing export's schema; open a Jira ticket for Data Platform instead.", scope: LessonScope.CREW, scopeId: "crew_finance", correctedBy: PRIYA.id, recurrenceCount: 5, promotionRef: "lib_billing_guard" },
    day * 14,
  );
  add(
    "les_checks",
    { text: "Run build_run_checks before marking any draft merge request ready.", scope: LessonScope.CREW, scopeId: "crew_finance", authorId: "agent:crew-finance/verifier", correctedBy: "", activatedBy: DANA.id, conventionAt: ago(day * 8), conventionBy: DANA.id },
    day * 10,
  );
  add(
    "les_sort",
    { text: "Keep sort order case-insensitive and preserve tie-breakers in tests.", scope: LessonScope.CREW, scopeId: "crew_finance", status: LessonStatus.PROPOSED, authorId: "agent:crew-finance/mr-reviewer", correctedBy: "" },
    60 * 3,
  );
  add("les_page", { text: "Page the payments on-call through incident.io for P1 alerts, not a Teams message.", scope: LessonScope.CREW, scopeId: "crew_payments", correctedBy: DANA.id, recurrenceCount: 2 }, day * 6);
  add(
    "les_firestore",
    { text: "Apps that store personal data keep it in Firestore in europe-west2, in collections prefixed with the app's name.", scope: LessonScope.ORGANISATION, correctedBy: PRIYA.id, recurrenceCount: 6, promotionRef: "lib_firestore_eu", activatedBy: "u-leo" },
    day * 21,
  );
  add("les_template", { text: "Start forms and trackers from the python-fastapi-cloudrun template, not node-react.", scope: LessonScope.ORGANISATION, status: LessonStatus.PROPOSED, correctedBy: SAM.id, recurrenceCount: 3 }, day * 4);
  add("les_iap", { text: "Test versions are behind IAP: share them with cloudrun_share_preview, never by making them public.", scope: LessonScope.ORGANISATION, correctedBy: "u-leo", recurrenceCount: 9, activatedBy: "u-leo" }, day * 50);
  add("les_dana", { text: "Dana prefers charts over tables in dashboards.", scope: LessonScope.PERSON, scopeId: DANA.id, correctedBy: DANA.id }, day * 2);
}

function get(world: World, id: string): Lesson {
  const l = lessonState(world).get(id);
  if (!l || !canRead(world, l)) throw new ConnectError("lesson not found", Code.NotFound);
  return l;
}

function denyUnlessEditable(world: World, l: Lesson): void {
  const reason = whyNotEditable(l, viewer(world));
  if (reason) throw new ConnectError(reason, Code.PermissionDenied);
}

function validText(text: string): string {
  const t = text.trim().replace(/\s+/g, " ");
  if (t.length < 8) throw new ConnectError("A lesson needs a short rule, at least a few words.", Code.InvalidArgument);
  if (t.length > 500) throw new ConnectError("Keep a lesson under 500 characters.", Code.InvalidArgument);
  return t;
}

export function serveLessons(router: ConnectRouter, world: World): void {
  const state = () => lessonState(world);
  router.service(LessonService, {
    async listLessons(request) {
      const lessons = [...state().values()]
        .filter((l) => canRead(world, l))
        .filter((l) => !request.scope || l.scope === request.scope)
        .filter((l) => !request.scopeId || l.scopeId === request.scopeId)
        .filter((l) => request.statuses.length === 0 || request.statuses.includes(l.status))
        .sort((a, b) => Number(b.updatedAt?.seconds ?? 0n) - Number(a.updatedAt?.seconds ?? 0n));
      return { lessons };
    },
    async getLesson(request) {
      return { lesson: get(world, request.id) };
    },
    async proposeLesson(request) {
      const text = validText(request.text);
      const v = viewer(world);
      let scopeId = request.scopeId;
      if (request.scope === LessonScope.PERSON) scopeId = world.me.id;
      if (request.scope === LessonScope.ORGANISATION) scopeId = "";
      if (request.scope === LessonScope.CREW && !v.platform && !v.crewIds.includes(scopeId)) throw new ConnectError("Only the crew's members add its lessons.", Code.PermissionDenied);
      if (request.scope === LessonScope.APP && !v.platform && !v.appIds.includes(scopeId)) throw new ConnectError("Only the app's owner adds its lessons.", Code.PermissionDenied);
      const same = [...state().values()].find((l) => l.scope === request.scope && l.scopeId === scopeId && l.text.toLowerCase() === text.toLowerCase());
      if (same) return { lesson: same, created: false };
      const shared = request.scope === LessonScope.CREW || request.scope === LessonScope.ORGANISATION;
      const lesson = create(LessonSchema, {
        id: `les_${Math.random().toString(36).slice(2, 9)}`,
        text,
        scope: request.scope,
        scopeId,
        status: shared ? LessonStatus.PROPOSED : LessonStatus.ACTIVE,
        sourceSessionId: request.sessionId,
        correctedBy: world.me.id,
        authorId: world.me.id,
        activatedBy: shared ? "" : world.me.id,
        recurrenceCount: 1,
        createdAt: now(),
        updatedAt: now(),
      });
      state().set(lesson.id, lesson);
      world.recordAudit("lesson.proposed", `Lesson added: ${text.slice(0, 70)}`);
      return { lesson, created: true };
    },
    async updateLesson(request) {
      const l = get(world, request.id);
      denyUnlessEditable(world, l);
      if (l.status === LessonStatus.RETIRED) throw new ConnectError("This lesson is retired; put it back into use before editing it.", Code.FailedPrecondition);
      const before = l.text;
      l.text = validText(request.text);
      l.updatedAt = now();
      if (before !== l.text) world.recordAudit("lesson.updated", `Lesson edited: ${l.text.slice(0, 70)}`);
      return { lesson: l };
    },
    async activateLesson(request) {
      const l = get(world, request.id);
      denyUnlessEditable(world, l);
      if (l.mergedIntoId) throw new ConnectError(`This lesson was merged into another (${l.mergedIntoId}).`, Code.FailedPrecondition);
      if (l.status === LessonStatus.ACTIVE) throw new ConnectError("This lesson is already in use.", Code.FailedPrecondition);
      l.status = LessonStatus.ACTIVE;
      l.activatedBy = world.me.id;
      l.retiredReason = "";
      l.updatedAt = now();
      world.recordAudit("lesson.activated", `Lesson activated: ${l.text.slice(0, 70)}`);
      return { lesson: l };
    },
    async retireLesson(request) {
      const l = get(world, request.id);
      denyUnlessEditable(world, l);
      if (l.status === LessonStatus.RETIRED) throw new ConnectError("This lesson is already retired.", Code.FailedPrecondition);
      l.status = LessonStatus.RETIRED;
      l.retiredReason = request.reason.trim();
      l.updatedAt = now();
      world.recordAudit("lesson.retired", `Lesson retired: ${l.text.slice(0, 70)}`);
      return { lesson: l };
    },
    async exportLessonToCrew(request) {
      const src = get(world, request.id);
      const v = viewer(world);
      if (src.scope === LessonScope.CREW || src.scope === LessonScope.ORGANISATION) {
        throw new ConnectError("Only personal, app and repository lessons are exported to a crew.", Code.InvalidArgument);
      }
      if (src.scope === LessonScope.PERSON && src.scopeId !== world.me.id) throw new ConnectError("Only the person who owns a lesson shares it with a crew.", Code.PermissionDenied);
      if (src.scope !== LessonScope.PERSON && whyNotEditable(src, { ...v, platform: false })) throw new ConnectError("Only the app's owner shares its lessons.", Code.PermissionDenied);
      if (src.status === LessonStatus.RETIRED) throw new ConnectError("This lesson is retired.", Code.FailedPrecondition);
      if (!v.crewIds.includes(request.crewId)) throw new ConnectError("You can only share lessons with crews you belong to.", Code.PermissionDenied);
      const copy = create(LessonSchema, {
        ...src,
        id: `les_${Math.random().toString(36).slice(2, 9)}`,
        scope: LessonScope.CREW,
        scopeId: request.crewId,
        status: LessonStatus.PROPOSED,
        exportedFromId: src.id,
        authorId: world.me.id,
        activatedBy: "",
        promotionRef: "",
        conflicts: [],
        createdAt: now(),
        updatedAt: now(),
      });
      state().set(copy.id, copy);
      world.recordAudit("lesson.exported", `Shared a lesson with a crew: ${src.text.slice(0, 60)}`);
      return { lesson: copy };
    },
    async listCrewConventions(request) {
      if (!isPlatform(world) && !myCrewIds(world).includes(request.crewId)) throw new ConnectError("Only the crew's members see its conventions.", Code.PermissionDenied);
      const crew = crewState(world).crews.get(request.crewId);
      const live = [...state().values()].filter((l) => l.scope === LessonScope.CREW && l.scopeId === request.crewId && l.status !== LessonStatus.RETIRED);
      const convention = (l: Lesson) =>
        create(ConventionSchema, {
          lesson: l,
          appliedMergeRequestCount: APPLIED[l.id] ?? 0,
          sourceMergeRequest: SOURCE_MR[l.id] ?? "",
          sourceMergeRequestUrl: SOURCE_MR[l.id] ? `https://gitlab.example.com/${SOURCE_MR[l.id]!.replace("!", "/-/merge_requests/")}` : "",
        });
      const active = live.filter((l) => l.conventionAt && l.status === LessonStatus.ACTIVE);
      return {
        skillName: `${crew?.slug ?? "crew"}-conventions`,
        libraryEntryId: "",
        active: active.sort((a, b) => Number(b.conventionAt!.seconds - a.conventionAt!.seconds)).map(convention),
        suggested: live.filter((l) => !l.conventionAt && !l.mergedIntoId).map(convention),
      };
    },
    async promoteLessonToConventions(request) {
      const l = get(world, request.id);
      if (l.scope !== LessonScope.CREW) throw new ConnectError("Only a crew's lessons become its conventions; share this one with a crew first.", Code.InvalidArgument);
      denyUnlessEditable(world, l);
      if (l.status === LessonStatus.RETIRED) throw new ConnectError("This lesson is retired; put it back into use first.", Code.FailedPrecondition);
      if (l.conventionAt) return { lesson: l, promoted: false };
      l.status = LessonStatus.ACTIVE;
      l.activatedBy ||= world.me.id;
      l.conventionAt = now();
      l.conventionBy = world.me.id;
      l.updatedAt = now();
      world.recordAudit("lesson.convention_promoted", `Promoted to crew conventions: ${l.text.slice(0, 60)}`);
      return { lesson: l, promoted: true };
    },
    async listPromotionCandidates() {
      const lessons = [...state().values()].filter(
        (l) => canRead(world, l) && l.status === LessonStatus.ACTIVE && l.recurrenceCount >= PROMOTE_THRESHOLD && !l.promotionRef,
      );
      return { lessons, threshold: PROMOTE_THRESHOLD };
    },
  });
}
