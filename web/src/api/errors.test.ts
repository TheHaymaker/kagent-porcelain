import { describe, expect, it } from "vitest";
import { Code, ConnectError } from "@connectrpc/connect";
import { BUILDER_NOT_SET_UP, friendlyError, isBuilderNotSetUp, NETWORK_ERROR, plain, SERVER_ERROR } from "./errors";

describe("friendlyError", () => {
  it("keeps the server's own sentence about who may do something", () => {
    expect(friendlyError(new ConnectError("only a maintainer of Finance Systems can pause this bot", Code.PermissionDenied))).toBe(
      "only a maintainer of Finance Systems can pause this bot",
    );
    expect(friendlyError(new ConnectError("", Code.PermissionDenied))).toBe("You don't have permission to do that.");
  });

  it("does not call a switched-off feature a connection problem", () => {
    for (const message of ["bots are not enabled on this server", "lessons are not configured", "the work ledger is not running on this server"])
      expect(friendlyError(new ConnectError(message, Code.Unavailable))).toMatch(/isn't turned on/);
    expect(friendlyError(new ConnectError("HTTP 503", Code.Unavailable))).toBe(SERVER_ERROR);
  });

  it("keeps the connection sentence for real network failures only", () => {
    for (const raw of ["Failed to fetch", "NetworkError when attempting to fetch resource.", "Load failed"]) {
      expect(friendlyError(new ConnectError(raw, Code.Unknown))).toBe(NETWORK_ERROR);
      expect(friendlyError(new TypeError(raw))).toBe(NETWORK_ERROR);
    }
    expect(friendlyError(new ConnectError("runtime error: invalid memory address", Code.Unknown))).toBe(SERVER_ERROR);
    expect(friendlyError(new ConnectError("", Code.Internal))).toBe(SERVER_ERROR);
    expect(friendlyError(new TypeError("Cannot read properties of undefined (reading 'id')"))).toBe(SERVER_ERROR);
    expect(friendlyError("boom")).toBe(SERVER_ERROR);
  });

  it("never shows the builder's configuration key", () => {
    const raw = "invalid: the builder phase template needs work.phaseAgents.planner and builder in the server configuration";
    expect(isBuilderNotSetUp(new ConnectError(raw, Code.InvalidArgument))).toBe(true);
    expect(friendlyError(new ConnectError(raw, Code.InvalidArgument))).toBe(BUILDER_NOT_SET_UP);
    expect(friendlyError(new ConnectError("invalid: the builder phase template needs work.phaseAgents.builder", Code.InvalidArgument))).not.toMatch(/phaseAgents/);
  });

  it("keeps a sentence the app wrote for a person", () => {
    expect(friendlyError(new Error("Type an amount above $0, such as 200 or 250.50."))).toBe("Type an amount above $0, such as 200 or 250.50.");
  });

  it("never shows database wording", () => {
    const raw = 'conflict: duplicate key value violates unique constraint "crews_name_key" (SQLSTATE 23505)';
    expect(plain(raw)).toBe("");
    expect(friendlyError(new ConnectError(raw, Code.FailedPrecondition))).toBe("That can't be done right now.");
    expect(friendlyError(new ConnectError("a crew with that name already exists", Code.FailedPrecondition))).toBe("a crew with that name already exists");
  });

  it("does not send a maker to a page they cannot see for a spending limit", () => {
    expect(friendlyError(new ConnectError("", Code.ResourceExhausted))).not.toMatch(/Usage page/);
  });
});
