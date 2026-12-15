import { describe, expect, it } from "vitest";
import { phaseLabel } from "./logic";

describe("a task's role chip", () => {
  it("names the agent role, and turns phase numbers into stages", () => {
    expect(phaseLabel("builder")).toBe("Builder");
    expect(phaseLabel("tester")).toBe("Tester");
    expect(phaseLabel("phase-2")).toBe("Stage 2");
    expect(phaseLabel("Phase 1")).toBe("Stage 1");
    expect(phaseLabel("Design")).toBe("Design");
  });
});
