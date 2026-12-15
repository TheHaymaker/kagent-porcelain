import { afterEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { chatClient } from "@/api/chat/a2aChatClient";
import type { ChatEvent } from "@/api/chat/types";
import { ListSurfacesResponseSchema, SurfaceSchema } from "@/gen/workbench/v1/components_pb";
import { act, renderHook, waitFor } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld } from "@/mock/world";
import { useConversation } from "./useConversation";

afterEach(() => {
  setApiTransport(undefined);
  vi.restoreAllMocks();
});

describe("useConversation", () => {
  it("follows a paused task when its approval is decided elsewhere", async () => {
    setApiTransport(createMockTransport(resetMockWorld(0)));
    const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "builder" }, requestId: "r1" });
    const { result } = renderHook(() => useConversation(session!.id, "workbench/builder"));
    await waitFor(() => expect(result.current.loading).toBe(false));

    await act(() => result.current.send("An expense tracker"));
    await waitFor(() => expect(result.current.state.awaiting?.kind).toBe("ask_user"));
    const ask = result.current.state.awaiting as Extract<typeof result.current.state.awaiting, { kind: "ask_user" }>;
    await act(() => result.current.answer(ask!, [["Just my team"]]));
    await waitFor(() => expect(result.current.state.awaiting?.kind).toBe("tool_approval"));

    // Decided without this page (as a remembered answer or another tab
    // would): no card calls onApprovalSettled.
    const pending = (await api.approvals.listSessionApprovals({ sessionId: session!.id })).approvals.find(
      (a) => a.state === ApprovalState.PENDING,
    )!;
    await api.approvals.decide({ approvalId: pending.id, approved: true });

    // The conversation picks the task back up: the decided call stops
    // "waiting" and finishes, and the turn moves on to its next pause.
    const callId = pending.calls[0]!.callId;
    expect(result.current.state.tools[callId]?.status).toBe("waiting");
    await waitFor(() => expect(result.current.state.tools[callId]?.status).toBe("done"), { timeout: 12000, interval: 250 });
  }, 20000);

  it("shows a card the agent stored when the stream left it out", async () => {
    setApiTransport(createMockTransport(resetMockWorld(0)));
    const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "concierge" }, requestId: "r2" });
    const { result } = renderHook(() => useConversation(session!.id, "workbench/concierge"));
    await waitFor(() => expect(result.current.loading).toBe(false));

    // The server stored the GoalCard; the stream's workbench_show result
    // carries only its text, as the walkthrough saw live.
    const goalCard = create(SurfaceSchema, {
      surfaceId: "goal-surface",
      taskId: "t-goal",
      messages: [
        { version: "v0.9", createSurface: { surfaceId: "goal-surface", catalogId: "workbench" } },
        { version: "v0.9", updateComponents: { surfaceId: "goal-surface", components: [{ id: "root", component: "GoalCard", goalId: "g_live", title: "Office hours app" }] } },
      ],
    });
    const list = vi.spyOn(api.components, "listSurfaces").mockResolvedValue(create(ListSurfacesResponseSchema, { surfaces: [goalCard] }));
    vi.spyOn(chatClient(), "send").mockImplementation(async function* (): AsyncGenerator<ChatEvent> {
      yield {
        type: "message",
        message: {
          id: "m-show",
          role: "agent",
          taskId: "t-goal",
          createdAt: new Date().toISOString(),
          parts: [{ kind: "data", dataKind: "tool_result", data: { name: "workbench_show", response: { content: [{ type: "text", text: "Shown to the requester as surface goal-surface." }] } } }],
        },
      };
      yield { type: "status", state: "completed", taskId: "t-goal" };
    });

    await act(() => result.current.send("An app for office hours"));
    await waitFor(() => expect(result.current.state.entries.some((e) => e.kind === "surface" && e.surfaceId === "goal-surface")).toBe(true));
    expect(result.current.store.get("goal-surface")?.components.root?.goalId).toBe("g_live");
    expect(list).toHaveBeenCalled();
  });
});
