import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { ActionKind, ApprovalSchema } from "@/gen/workbench/v1/approvals_pb";
import { approvalTitle, kindLabel, requestedBy } from "./logic";

describe("approvalTitle", () => {
  it("names known tools in plain words, with their target", () => {
    const a = create(ApprovalSchema, {
      calls: [
        { name: "cloudrun_deploy_preview", args: { service: "cat-todo" } },
      ],
    });
    expect(approvalTitle(a)).toBe("Deploy the test version: cat-todo?");
  });
  it("falls back to a readable tool name", () => {
    const a = create(ApprovalSchema, {
      calls: [{ name: "gitlab_create_branch" }],
    });
    expect(approvalTitle(a)).toBe("Create branch?");
  });
  it("prefers a real hint", () => {
    const a = create(ApprovalSchema, {
      hint: "Delete the old report table",
      calls: [{ name: "bigquery_delete_table" }],
    });
    expect(approvalTitle(a)).toBe("Delete the old report table");
  });
});

describe("who asked and what kind of step it is", () => {
  it("names the requester and the helper, with no raw agent id", () => {
    const a = create(ApprovalSchema, { requester: { displayName: "Dana" }, agent: "workbench/concierge" });
    expect(requestedBy(a)).toBe("Requested by Dana, from a conversation with the Concierge");
    expect(requestedBy(create(ApprovalSchema, { requester: { displayName: "Dana" } }))).toBe("Requested by Dana");
  });
  it("says what the step does in Maker mode, and keeps the engineer's label otherwise", () => {
    expect(kindLabel(ActionKind.PRODUCTION_DEPLOY, true)).toBe("Goes live");
    expect(kindLabel(ActionKind.IAM_CHANGE, true)).toBe("Changes who can get in");
    expect(kindLabel(ActionKind.PRODUCTION_DEPLOY, false)).toBe("Production deploy");
  });
});
