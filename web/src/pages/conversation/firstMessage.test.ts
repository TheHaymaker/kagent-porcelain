import { beforeEach, describe, expect, it, vi } from "vitest";

describe("the first message", () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    vi.resetModules();
  });

  it("is handed over once", async () => {
    const { queueFirstMessage, takeFirstMessage } = await import("./firstMessage");
    queueFirstMessage("s1", "A lunch poll");
    expect(takeFirstMessage("s1")).toBe("A lunch poll");
    expect(takeFirstMessage("s1")).toBeUndefined();
  });

  it("survives a reload between Home and the conversation", async () => {
    const before = await import("./firstMessage");
    before.queueFirstMessage("s1", "A lunch poll");
    // A reload: the module starts again with nothing in memory.
    vi.resetModules();
    const afterReload = await import("./firstMessage");
    expect(afterReload.peekFirstMessage("s1")).toBe("A lunch poll");
    expect(afterReload.takeFirstMessage("s1")).toBe("A lunch poll");
    expect(afterReload.takeFirstMessage("s1")).toBeUndefined();
  });

  it("keeps conversations apart", async () => {
    const { queueFirstMessage, takeFirstMessage } = await import("./firstMessage");
    queueFirstMessage("s1", "one");
    expect(takeFirstMessage("s2")).toBeUndefined();
  });
});
