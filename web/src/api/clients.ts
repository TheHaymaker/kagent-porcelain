/** One typed client per service. Every screen calls the server through these. */
import { serviceClient } from "./transport";
import { A2AService } from "@/gen/a2a_pb";
import { SessionService } from "@/gen/kagent/api/v1/sessions_pb";
import { CheckpointService } from "@/gen/kagent/api/v1/checkpoints_pb";
import { ScheduledRunService } from "@/gen/kagent/api/v1/scheduled_runs_pb";
import { AgentService } from "@/gen/kagent/api/v1/agents_pb";
import { IdentityService } from "@/gen/workbench/v1/identity_pb";
import { ApprovalService } from "@/gen/workbench/v1/approvals_pb";
import { AppService } from "@/gen/workbench/v1/apps_pb";
import { AuditService } from "@/gen/workbench/v1/audit_pb";
import { NotificationService } from "@/gen/workbench/v1/notifications_pb";
import { UsageService } from "@/gen/workbench/v1/usage_pb";
import { ComponentService } from "@/gen/workbench/v1/components_pb";
import { CrewService } from "@/gen/workbench/v1/crews_pb";
import { LessonService } from "@/gen/workbench/v1/lessons_pb";
import { LibraryService } from "@/gen/workbench/v1/library_pb";
import { WorkService } from "@/gen/workbench/v1/work_pb";
import { WorkItemService } from "@/gen/workbench/v1/ingest_pb";
import { BotService } from "@/gen/workbench/v1/bots_pb";
import { IntegrationService } from "@/gen/workbench/v1/integrations_pb";
import { ScheduleService } from "@/gen/workbench/v1/schedules_pb";
import { ReadinessService } from "@/gen/workbench/v1/readiness_pb";
import { SearchService } from "@/gen/workbench/v1/search_pb";
import { PreferenceService } from "@/gen/workbench/v1/preferences_pb";
import { FleetGraphService } from "@/gen/workbench/v1/graph_pb";
import { EstimateService } from "@/gen/workbench/v1/estimates_pb";
import { SettingsService } from "@/gen/workbench/v1/settings_pb";
import { CrewSecretService } from "@/gen/workbench/v1/secrets_pb";
import { WorkflowService } from "@/gen/workbench/v1/workflows_pb";
import { AccessService } from "@/gen/workbench/v1/access_pb";
import { ImageService } from "@/gen/workbench/v1/images_pb";

export const api = {
  get a2a() { return serviceClient(A2AService); },
  get sessions() { return serviceClient(SessionService); },
  get checkpoints() { return serviceClient(CheckpointService); },
  /** kagent's scheduled runs: reads, executions and Run now. */
  get schedules() { return serviceClient(ScheduledRunService); },
  /** Workbench's: create, change, pause, resume and delete, each audited. */
  get scheduleChanges() { return serviceClient(ScheduleService); },
  get agents() { return serviceClient(AgentService); },
  get identity() { return serviceClient(IdentityService); },
  get approvals() { return serviceClient(ApprovalService); },
  get apps() { return serviceClient(AppService); },
  get audit() { return serviceClient(AuditService); },
  get notifications() { return serviceClient(NotificationService); },
  get usage() { return serviceClient(UsageService); },
  get components() { return serviceClient(ComponentService); },
  get crews() { return serviceClient(CrewService); },
  get lessons() { return serviceClient(LessonService); },
  get library() { return serviceClient(LibraryService); },
  get work() { return serviceClient(WorkService); },
  get workItems() { return serviceClient(WorkItemService); },
  get bots() { return serviceClient(BotService); },
  get integrations() { return serviceClient(IntegrationService); },
  /** What an integration, crew or bot still needs before its work can run. */
  get readiness() { return serviceClient(ReadinessService); },
  /** The person's crew and Maker/Engineer mode, kept across screens and devices. */
  get preferences() { return serviceClient(PreferenceService); },
  /** Goals, bots and Library entries the person may open, in one crew (P2.21). */
  get search() { return serviceClient(SearchService); },
  /** How work flows through the crews the person can see (P5.10). */
  get fleetGraph() { return serviceClient(FleetGraphService); },
  /** Roughly what a goal will cost, from what goals like it cost (P2.14). */
  get estimates() { return serviceClient(EstimateService); },
  /** A crew's autonomy ceiling, who may start its bots, and the rules nobody can change (P5.13). */
  get settings() { return serviceClient(SettingsService); },
  /** A crew's secrets: stored through a form, never shown again (P4.4). */
  get secrets() { return serviceClient(CrewSecretService); },
  /** A crew's workflow graphs: drafts, publishing and runs (P6.2). */
  get workflows() { return serviceClient(WorkflowService); },
  /** /mcp for a person: its tools, and personal tokens and CI keys (P5.14). */
  get access() { return serviceClient(AccessService); },
  /** The images the Designer made in a conversation, loaded behind sign-in (P0.14). */
  get images() { return serviceClient(ImageService); },
};
