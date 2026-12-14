/**
 * EstimateService in mock mode (P2.14): a fixed range per kind of
 * deliverable for the goals of the mock work ledger, and none for
 * connectors, which nothing has finished yet in the mock world.
 */
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { DeliverableEstimateSchema, EstimateService, GetGoalEstimateResponseSchema } from "@/gen/workbench/v1/estimates_pb";
import { DeliverableKind } from "@/gen/workbench/v1/work_pb";
import type { World } from "./world";

const PAST: Partial<Record<DeliverableKind, { name: string; low: bigint; high: bigint; runs: number }>> = {
  [DeliverableKind.APP]: { name: "app", low: 60n, high: 140n, runs: 6 },
  [DeliverableKind.REPORT]: { name: "report", low: 20n, high: 45n, runs: 4 },
  [DeliverableKind.CHANGE]: { name: "change", low: 30n, high: 80n, runs: 9 },
  [DeliverableKind.CONNECTOR]: { name: "connector", low: 0n, high: 0n, runs: 0 },
};

export function serveEstimates(router: ConnectRouter, world: World): void {
  router.service(EstimateService, {
    async getGoalEstimate(request) {
      if (!world.ops.goals.some((g) => g.id === request.goalId)) throw new ConnectError("not found", Code.NotFound);
      const deliverables = world.ops.tasks
        .filter((t) => t.goalId === request.goalId && t.deliverable !== DeliverableKind.UNSPECIFIED)
        .sort((a, b) => a.position - b.position)
        .map((t) => {
          const past = PAST[t.deliverable]!;
          return create(DeliverableEstimateSchema, {
            taskId: t.id,
            title: t.title,
            deliverable: past.name,
            lowCents: past.low,
            highCents: past.high,
            pastRuns: past.runs,
            models: past.runs > 0 ? ["gemini-builder"] : [],
            sameAssignee: past.runs > 0,
          });
        });
      return create(GetGoalEstimateResponseSchema, {
        deliverables,
        lowCents: deliverables.reduce((n, d) => n + d.lowCents, 0n),
        highCents: deliverables.reduce((n, d) => n + d.highCents, 0n),
        complete: deliverables.length > 0 && deliverables.every((d) => d.pastRuns > 0),
      });
    },
  });
}
