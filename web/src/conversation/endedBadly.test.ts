import { describe, expect, it } from "vitest";
import { conversationReducer, endedBadly, initialConversation, type ConversationState } from "./state";

function after(...turns: ["failed" | "canceled" | "completed" | "working", string][]): ConversationState {
  let state = conversationReducer(initialConversation, {
    type: "local-user",
    message: { id: "m1", role: "user", parts: [{ kind: "text", text: "An expense tracker" }], createdAt: "2026-12-13T10:00:00Z" },
  });
  for (const [turn, taskId] of turns) state = conversationReducer(state, { type: "turn", taskId, state: turn });
  return state;
}

describe("endedBadly", () => {
  it("is nothing while a turn runs or after it completes", () => {
    expect(endedBadly(initialConversation)).toBeUndefined();
    expect(endedBadly(after(["working", "t1"]))).toBeUndefined();
    expect(endedBadly(after(["completed", "t1"]))).toBeUndefined();
  });

  it("names a failed turn and the request to offer again", () => {
    expect(endedBadly(after(["failed", "t1"]))).toEqual({ taskId: "t1", state: "failed", request: "An expense tracker" });
  });

  it("names a stopped turn", () => {
    expect(endedBadly(after(["canceled", "t1"]))?.state).toBe("canceled");
  });

  it("looks only at the newest turn", () => {
    expect(endedBadly(after(["failed", "t1"], ["completed", "t2"]))).toBeUndefined();
  });
});
