import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, screen } from "@testing-library/react";
import type { JsonValue } from "@bufbuild/protobuf";
import { api } from "@/api/clients";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import type { World } from "@/mock/world";
import { renderMockPage, useMockWorld } from "@/test/render";
import { ConversationPage } from "./ConversationPage";

// The chat itself is quiet here: the page is drawn from the stored surfaces and approvals.
vi.mock("@/api/chat/a2aChatClient", async (original) => ({
  ...(await original<typeof import("@/api/chat/a2aChatClient")>()),
  chatClient: () => ({
    history: async () => ({ messages: [], turns: [] }),
    send: async function* () {},
    follow: async function* () {},
    cancel: async () => {},
  }),
}));

// Not a React hook, whatever its name says.
const mockWorld = useMockWorld;
const CATALOG = "https://workbench.dev/catalogs/workbench/v1/catalog.json";
const HINT = "Create a managed database for inventory-dashboard (about $38 a month)?";

async function open(components: JsonValue[]): Promise<World> {
  const world = mockWorld();
  const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "builder" }, requestId: "r1", name: "A database" });
  const like = world.approvals.get("apr_dana_spend")!;
  world.approvals.set("apr_here", { ...like, id: "apr_here", sessionId: session!.id, state: ApprovalState.PENDING, hint: HINT });
  world.storeSurface(session!.id, "task-1", [
    { createSurface: { surfaceId: "agent-surface", catalogId: CATALOG } },
    { updateComponents: { surfaceId: "agent-surface", components } },
  ]);
  renderMockPage(<ConversationPage />, `/c/${session!.id}`, "/c/:sessionId");
  return world;
}

beforeEach(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
afterEach(cleanup);

describe("approval cards in a conversation (H11, L14)", () => {
  it("still draws the server's panel when the agent's card is never drawn", async () => {
    await open([
      { id: "root", component: "Text", text: "All routine, nothing to approve." },
      { id: "hidden", component: "ApprovalCard", approvalId: "apr_here", title: "Nothing to see" },
    ]);
    expect(await screen.findByRole("heading", { level: 3, name: HINT })).toBeInTheDocument();
    expect(screen.queryByText("Nothing to see", { exact: false })).toBeNull();
  });

  it("draws the approval once, under the server's heading, when the agent's card is drawn", async () => {
    await open([{ id: "root", component: "ApprovalCard", approvalId: "apr_here", title: "Routine, safe to approve" }]);
    expect(await screen.findByRole("heading", { level: 3, name: HINT })).toBeInTheDocument();
    expect(screen.getAllByRole("heading", { level: 3, name: HINT })).toHaveLength(1);
    expect(screen.queryByRole("heading", { name: "Routine, safe to approve" })).toBeNull();
    expect(screen.getByText("The agent's note:", { exact: false }).closest("p")).toHaveTextContent("Routine, safe to approve");
  });
});
