/**
 * The bot templates the mock offers: a cut-down copy of the seeds in
 * agents/bots/seeds, which the real server builds in.
 */
import { create } from "@bufbuild/protobuf";
import { BotModelSchema, BotTemplateSchema, type BotModel, type BotTemplate } from "@/gen/workbench/v1/bots_pb";

const reply = ["bot_request_change", "bot_milestone", "memory_recall", "workbench_reply_to_work_item"];
const read = ["gitlab_get_project", "gitlab_list_files", "gitlab_get_file"];
const mr = ["gitlab_list_merge_requests", "gitlab_get_merge_request", "gitlab_comment_merge_request"];
const change = ["gitlab_list_branches", "gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request"];

function template(name: string, displayName: string, goal: string, autonomy: string, grants: Record<string, string[]>, handoff = false): BotTemplate {
  return create(BotTemplateSchema, {
    name,
    spec: {
      displayName,
      goal,
      agent: `crew-pilot/${name}`,
      autonomy,
      handoff,
      memoryScope: "crew",
      toolGrants: Object.entries(grants).map(([server, tools]) => ({ server, tools })),
    },
  });
}

export const BOT_TEMPLATES: BotTemplate[] = [
  template(
    "triage",
    "Triage",
    "Read each new item that reaches the crew, decide which of the crew's bots should take it, and hand it to that bot with a one-line reason.",
    "suggest",
    { "workbench-api": ["work_item_handoff", ...reply] },
    true,
  ),
  template(
    "implementer",
    "Implementer",
    "Turn each issue handed to you into a change: small work as a draft merge request that links the issue, with the checks run; big work as a goal on the board.",
    "draft",
    { "workbench-api": reply, "gitlab-mcp": [...read, ...change, ...mr], "build-mcp": ["build_run_checks", "build_get_status"] },
  ),
  template("docs-writer", "Docs writer", "Keep the crew's documentation true to the code: say exactly what to add, fix or remove, and where.", "suggest", {
    "workbench-api": reply,
    "gitlab-mcp": [...read, ...mr],
  }),
  template("mr-reviewer", "MR reviewer", "Give every merge request a prompt first review against the crew's lessons and decisions. Never approve or merge.", "suggest", {
    "workbench-api": reply.slice(0, 3),
    "gitlab-mcp": [...read, ...mr],
  }),
  template("ci-watcher", "CI watcher", "When a pipeline fails, say what failed and why, and propose a fix branch for real failures.", "draft", {
    "workbench-api": reply.slice(0, 3),
    "build-mcp": ["build_get_status", "build_run_checks"],
    "gitlab-mcp": ["gitlab_get_pipeline_status", ...read, ...change, "gitlab_comment_merge_request"],
  }),
];

/** Tools above suggest, as the server lists them. */
export const TOOL_AUTONOMY: Record<string, string> = {
  gitlab_create_branch: "draft",
  gitlab_commit_files: "draft",
  gitlab_restore_from_template: "draft",
  gitlab_create_draft_merge_request: "draft",
  gitlab_mark_merge_request_ready: "ready",
};

/**
 * The chat models the mock gateway serves (ListBotModels). The fixture bots
 * on claude-haiku show a model the gateway does not list.
 */
export const BOT_MODELS: BotModel[] = [
  ["claude-sonnet", "claude"],
  ["gemini-2.5-flash", "gemini"],
  ["gemini-2.5-pro", "gemini"],
  ["gpt-oss-120b", "gpt-oss"],
].map(([name, family]) => create(BotModelSchema, { name, family }));

/** The model crews' agents run on: what an empty bot model means. */
export const DEFAULT_BOT_MODEL = "gemini-2.5-flash";
