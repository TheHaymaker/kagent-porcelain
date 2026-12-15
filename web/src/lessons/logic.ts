/**
 * What the lessons screen may offer for a lesson. The server decides
 * (server/internal/lesson: canEdit, Activate, ExportToCrew); this mirrors its
 * rules so the screen only shows buttons that can work, and says why when it
 * can't. Every lesson is visible to the people it applies to.
 */
import { LessonScope, LessonStatus, type Lesson } from "@/gen/workbench/v1/lessons_pb";
import type { Tone } from "@/lib/format";

export interface LessonViewer {
  personId: string;
  platform: boolean;
  /** Crews the viewer belongs to, any role. */
  crewIds: string[];
  /** Apps the viewer owns. */
  appIds: string[];
  /** Repositories of the viewer's apps, normalised (see normaliseRepository). */
  repositories: string[];
}

export const SCOPE_LABEL: Record<LessonScope, string> = {
  [LessonScope.UNSPECIFIED]: "Any scope",
  [LessonScope.PERSON]: "Just me",
  [LessonScope.APP]: "App",
  [LessonScope.REPOSITORY]: "Repository",
  [LessonScope.CREW]: "Crew",
  [LessonScope.ORGANISATION]: "Organisation",
};

export const STATUS_LABEL: Record<LessonStatus, string> = {
  [LessonStatus.UNSPECIFIED]: "Any status",
  [LessonStatus.PROPOSED]: "Proposed",
  [LessonStatus.ACTIVE]: "In use",
  [LessonStatus.RETIRED]: "Retired",
};

export const STATUS_TONE: Record<LessonStatus, Tone> = {
  [LessonStatus.UNSPECIFIED]: "neutral",
  [LessonStatus.PROPOSED]: "info",
  [LessonStatus.ACTIVE]: "success",
  [LessonStatus.RETIRED]: "neutral",
};

/** The same normalisation as lesson.NormaliseRepository: host/path, no scheme or .git. */
export function normaliseRepository(url: string): string {
  return url
    .trim()
    .toLowerCase()
    .replace(/^[a-z+]+:\/\//, "")
    .replace(/^git@([^:]+):/, "$1/")
    .replace(/\.git$/, "")
    .replace(/\/+$/, "");
}

/** Why the viewer may not edit or retire the lesson; undefined when they may. */
export function whyNotEditable(lesson: Lesson, v: LessonViewer): string | undefined {
  if (v.platform) return undefined;
  switch (lesson.scope) {
    case LessonScope.PERSON:
      return lesson.scopeId === v.personId ? undefined : "This is someone else's personal lesson.";
    case LessonScope.APP:
      return v.appIds.includes(lesson.scopeId) ? undefined : "Only the app's owner changes its lessons.";
    case LessonScope.REPOSITORY:
      return lesson.correctedBy === v.personId || v.repositories.includes(lesson.scopeId) ? undefined : "Only the repository's app owners change its lessons.";
    case LessonScope.CREW:
      return v.crewIds.includes(lesson.scopeId) ? undefined : "Only the crew's members change its lessons.";
    case LessonScope.ORGANISATION:
      return "Organisation-wide lessons are reviewed by a platform engineer.";
    default:
      return "This lesson can't be changed here.";
  }
}

export interface LessonActions {
  edit: boolean;
  activate: boolean;
  retire: boolean;
  export: boolean;
  /** Shown when edit/activate/retire are withheld. */
  reason?: string;
}

export function lessonActions(lesson: Lesson, v: LessonViewer): LessonActions {
  const reason = whyNotEditable(lesson, v);
  const may = reason === undefined;
  const ownLesson =
    (lesson.scope === LessonScope.PERSON && lesson.scopeId === v.personId) ||
    ((lesson.scope === LessonScope.APP || lesson.scope === LessonScope.REPOSITORY) && may);
  return {
    edit: may && lesson.status !== LessonStatus.RETIRED,
    activate: may && lesson.status !== LessonStatus.ACTIVE && !lesson.mergedIntoId,
    retire: may && lesson.status !== LessonStatus.RETIRED,
    export: ownLesson && lesson.status !== LessonStatus.RETIRED && v.crewIds.length > 0,
    reason,
  };
}

/** Plain words for where a lesson applies. */
export function scopeName(lesson: Lesson, names: { me: string; apps: Map<string, string>; crews: Map<string, string> }): string {
  switch (lesson.scope) {
    case LessonScope.PERSON:
      return lesson.scopeId === names.me ? "You" : lesson.scopeId;
    case LessonScope.APP:
      return names.apps.get(lesson.scopeId) ?? lesson.scopeId;
    case LessonScope.REPOSITORY:
      return lesson.scopeId.split("/").slice(-1)[0] || lesson.scopeId;
    case LessonScope.CREW:
      return names.crews.get(lesson.scopeId) ?? lesson.scopeId;
    case LessonScope.ORGANISATION:
      return "Everyone";
    default:
      return "";
  }
}
