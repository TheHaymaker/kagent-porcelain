import { describe, expect, it } from "vitest";
import { Code, ConnectError } from "@connectrpc/connect";
import { friendlyError, plain } from "./errors";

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
    expect(friendlyError(new ConnectError("HTTP 503", Code.Unavailable))).toMatch(/couldn't reach/);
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
