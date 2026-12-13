/**
 * FleetGraphService in mock mode (P5.10). Like search, it asks the other
 * services, so it draws only what the caller could open on their screens:
 * one crew's integrations, bots, tool grants and write-back, with counts
 * from the Inbox. Routing rules live in Git, so the mock has none.
 */
import { create } from "@bufbuild/protobuf";
import { createClient, type ConnectRouter, type Transport } from "@connectrpc/connect";
import { BotService, BotStatus } from "@/gen/workbench/v1/bots_pb";
import { CrewService } from "@/gen/workbench/v1/crews_pb";
import {
  FleetCountsSchema,
  FleetEdgeKind,
  FleetEdgeSchema,
  FleetGraphService,
  FleetNodeKind,
  FleetNodeSchema,
  type FleetEdge,
  type FleetNode,
} from "@/gen/workbench/v1/graph_pb";
import { WorkItemService } from "@/gen/workbench/v1/ingest_pb";
import { IntegrationKind, IntegrationService, IntegrationStatus } from "@/gen/workbench/v1/integrations_pb";

const DAY_MS = 24 * 60 * 60 * 1000;

export function serveFleetGraph(router: ConnectRouter, transport: () => Transport): void {
  router.service(FleetGraphService, {
    async getFleetGraph(request) {
      const windowDays = request.windowDays > 0 ? Math.min(request.windowDays, 90) : 7;
      const t = transport();
      const crews = request.crewId
        ? [(await createClient(CrewService, t).getCrew({ id: request.crewId }))]
        : await Promise.all(
            (await createClient(CrewService, t).listCrews({})).crews.map((c) => createClient(CrewService, t).getCrew({ id: c.id })),
          );
      const nodes: FleetNode[] = [];
      const edges: FleetEdge[] = [];
      const have = new Set<string>();
      const node = (n: Parameters<typeof create<typeof FleetNodeSchema>>[1]) => {
        if (!n?.id || have.has(n.id)) return;
        have.add(n.id);
        nodes.push(create(FleetNodeSchema, n));
      };
      const edge = (kind: FleetEdgeKind, from: string, to: string, label = "", counts = create(FleetCountsSchema)) => {
        if (!have.has(from) || !have.has(to)) return;
        const id = `${FleetEdgeKind[kind].toLowerCase()}:${from}->${to}`;
        if (!edges.some((e) => e.id === id)) edges.push(create(FleetEdgeSchema, { id, kind, from, to, label, counts }));
      };
      const since = Date.now() - windowDays * DAY_MS;

      for (const { crew, grants } of crews) {
        if (!crew) continue;
        const crewNode = `crew:${crew.id}`;
        node({ id: crewNode, kind: FleetNodeKind.CREW, label: crew.name, crewId: crew.id, refId: crew.id, detail: crew.description });
        for (const g of grants) {
          node({ id: `tool:${g.server}`, kind: FleetNodeKind.TOOL_SERVER, label: g.server, refId: g.server });
          edge(FleetEdgeKind.TOOL_GRANT, crewNode, `tool:${g.server}`, g.tool === "*" ? "all tools" : g.tool);
        }
        const bots = (await createClient(BotService, t).listBots({ crewId: crew.id })).bots.filter((b) => b.status !== BotStatus.RETIRED);
        for (const b of bots) {
          const id = `bot:${crew.id}/${b.name}`;
          const autonomy = b.spec?.autonomy || "suggest";
          node({
            id,
            kind: FleetNodeKind.BOT,
            label: b.spec?.displayName || b.name,
            crewId: crew.id,
            refId: b.id,
            detail: b.spec?.goal ?? "",
            autonomy,
            model: b.spec?.model ?? "",
            status: BotStatus[b.status].toLowerCase(),
          });
          for (const g of b.spec?.toolGrants ?? []) {
            node({ id: `tool:${g.server}`, kind: FleetNodeKind.TOOL_SERVER, label: g.server, refId: g.server });
            edge(FleetEdgeKind.TOOL_GRANT, id, `tool:${g.server}`, g.tools.join(", ") || "all tools");
          }
          for (const [kind, label] of autonomy === "suggest" ? [["comments", "Comments"]] : [["comments", "Comments"], ["merge_requests", "Draft merge requests"]]) {
            node({ id: `output:${crew.id}/${kind}`, kind: FleetNodeKind.OUTPUT, label, crewId: crew.id, refId: kind });
            edge(FleetEdgeKind.WRITE_BACK, id, `output:${crew.id}/${kind}`);
          }
        }
        const integrations = (await createClient(IntegrationService, t).listIntegrations({ crewId: crew.id })).integrations;
        for (const ig of integrations) {
          const id = `source:${ig.id}`;
          const items = (await createClient(WorkItemService, t).listWorkItems({ integrationId: ig.id, page: { pageSize: 200 } })).items.filter(
            (w) => w.status !== "ignored" && (!w.receivedAt || Number(w.receivedAt.seconds) * 1000 >= since),
          );
          const counts = (bot?: string) => {
            const mine = items.filter((w) => bot === undefined || w.bot === bot);
            return create(FleetCountsSchema, {
              routed: mine.filter((w) => (w.status === "routed" || w.status === "started") && !w.startQueued).length,
              waiting: mine.filter((w) => w.status === "received" || w.status === "unrouted" || w.startQueued).length,
              failed: mine.filter((w) => w.status === "failed").length,
            });
          };
          node({
            id,
            kind: FleetNodeKind.SOURCE,
            label: ig.name,
            crewId: crew.id,
            refId: ig.id,
            detail: `${IntegrationKind[ig.kind].toLowerCase()} ${ig.target}`.trim(),
            status: IntegrationStatus[ig.status].toLowerCase(),
            counts: counts(),
          });
          if (ig.defaultBot) edge(FleetEdgeKind.ROUTE, id, `bot:${crew.id}/${ig.defaultBot}`, "default bot", counts(ig.defaultBot));
        }
      }
      return { nodes, edges, windowDays };
    },
  });
}
