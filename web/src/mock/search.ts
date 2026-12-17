/**
 * SearchService in mock mode (P2.21). Like the server, it asks the other
 * services, so a result is never something the caller could not open on
 * that service's own screen.
 */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient, type ConnectRouter, type Transport } from "@connectrpc/connect";
import { BotService } from "@/gen/workbench/v1/bots_pb";
import { LibraryService } from "@/gen/workbench/v1/library_pb";
import { SearchResultKind, SearchResultSchema, SearchService, type SearchResult } from "@/gen/workbench/v1/search_pb";
import { WorkService } from "@/gen/workbench/v1/work_pb";

/** A source the caller may not see adds nothing; anything else fails the search. */
async function orNothing<T>(p: Promise<T>): Promise<T | undefined> {
  try {
    return await p;
  } catch (err) {
    const code = ConnectError.from(err).code;
    if (code === Code.PermissionDenied || code === Code.Unimplemented) return undefined;
    throw err;
  }
}

export function serveSearch(router: ConnectRouter, transport: () => Transport): void {
  router.service(SearchService, {
    async search(request) {
      const q = request.query.trim().toLowerCase();
      const crewId = request.crewId;
      if (!q) return { results: [], crewId };
      const limit = request.limitPerKind > 0 && request.limitPerKind <= 50 ? request.limitPerKind : 8;
      const has = (...fields: string[]) => fields.some((f) => f.toLowerCase().includes(q));
      const t = transport();
      const [goals, bots, library] = await Promise.all([
        orNothing(createClient(WorkService, t).listGoals({ crewId })),
        orNothing(createClient(BotService, t).listBots({ crewId })),
        orNothing(createClient(LibraryService, t).listLibraryEntries({ query: request.query.trim() })),
      ]);
      const results: SearchResult[] = [];
      const push = (r: MessageInitShape<typeof SearchResultSchema>) => results.push(create(SearchResultSchema, r));
      (goals?.goals ?? [])
        .filter((g) => has(g.title, g.description))
        .slice(0, limit)
        .forEach((g) => push({ kind: SearchResultKind.GOAL, id: g.id, title: g.title, detail: g.description }));
      (bots?.bots ?? [])
        .map((b) => ({ b, title: b.spec?.displayName || b.name }))
        .filter(({ b, title }) => has(title, b.name, b.spec?.goal ?? ""))
        .slice(0, limit)
        .forEach(({ b, title }) => push({ kind: SearchResultKind.BOT, id: b.id, title, detail: b.spec?.goal ?? "" }));
      (library?.entries ?? [])
        .slice(0, limit)
        .forEach((e) => push({ kind: SearchResultKind.LIBRARY_ENTRY, id: e.id, title: e.name, detail: e.description, libraryKind: e.kind }));
      return { results, crewId };
    },
  });
}
