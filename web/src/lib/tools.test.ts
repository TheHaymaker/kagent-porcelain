import { describe, expect, it } from "vitest";
import { plainStep, plainStepText, stepLabel } from "./tools";

describe("plainStep", () => {
  it("names files by their own name, not their path", () => {
    expect(plainStep("read_file", { path: "src/pages/Home.tsx" }).done).toBe("Looked at Home.tsx");
    expect(plainStep("write_file", { path: "src/pages/Home.tsx" })).toEqual({ done: "Changed Home.tsx", doing: "changing Home.tsx" });
    expect(plainStep("delete_file", { path: "old.css" }).done).toBe("Removed old.css");
  });

  it("uses no tool names or commands", () => {
    expect(plainStep("bash", { command: "kubectl get pods -n workbench" }).done).toBe("Worked on the app");
    expect(plainStep("github__create_pull_request", {}).done).toBe("Saved the work");
    expect(plainStep("git_commit", { message: "x" }).done).toBe("Saved the work");
    expect(plainStep("run_tests", {}).done).toBe("Checked the app");
    expect(plainStep("deploy_app", { name: "lunch-poll" }).done).toBe("Put the new version live");
    expect(plainStep("search_code", { query: "Button" }).done).toBe("Looked something up");
    expect(plainStep("list_files", {}).done).toBe("Looked something up");
  });

  it("has a present tense for the working line", () => {
    expect(plainStep("read_file", { path: "a/b.ts" }).doing).toBe("looking at b.ts");
    expect(plainStep("ask_user").doing).toBe("asking you a question");
  });
});

describe("steps as they stand", () => {
  it("labels only a done step by what it did", () => {
    expect(stepLabel("deploy_preview", "done")).toBe("Deployed");
    expect(stepLabel("deploy_preview", "waiting")).toBe("Waiting for approval");
    expect(stepLabel("write_file", "failed")).toBe("Failed");
    expect(plainStepText("deploy_preview", {}, "running")).toBe("Putting the new version live");
    expect(plainStepText("deploy_preview", {}, "not_run")).toBe("Stopped before putting the new version live");
  });
});
