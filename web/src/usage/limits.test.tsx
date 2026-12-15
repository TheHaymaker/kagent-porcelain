/** The Usage screen's "Your limits" cards name crews and bots, not their IDs. */
import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { screen } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { LimitSchema, LimitSubject } from "@/gen/workbench/v1/usage_pb";
import { UsagePage } from "@/pages/UsagePage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { limitLabel } from "./logic";

afterEach(() => setApiTransport(undefined));

const limit = (subject: LimitSubject, subjectId: string, subjectName = "") => create(LimitSchema, { subject, subjectId, subjectName, monthlyCents: 100n });

describe("limit labels", () => {
  it("uses the subject's name, and never shows an ID when the name is missing", () => {
    expect(limitLabel(limit(LimitSubject.CREW, "afpjmbqlmaxt7l72gv3a", "Finance Systems"), "u-me")).toBe("Finance Systems budget");
    expect(limitLabel(limit(LimitSubject.CREW, "afpjmbqlmaxt7l72gv3a"), "u-me")).toBe("Crew budget");
    expect(limitLabel(limit(LimitSubject.BOT, "bot_deps", "dependency-maintainer"), "u-me")).toBe("dependency-maintainer cap");
    expect(limitLabel(limit(LimitSubject.BOT, "bot_deps"), "u-me")).toBe("Bot cap");
    expect(limitLabel(limit(LimitSubject.MAKER, "crew_finance", "Finance Systems"), "u-me")).toBe("Your limit in Finance Systems");
    expect(limitLabel(limit(LimitSubject.TEAM, "finance-team", "finance-team"), "u-me")).toBe("Finance team limit");
    expect(limitLabel(limit(LimitSubject.PERSON, "u-me", "Me"), "u-me")).toBe("Your monthly limit");
    expect(limitLabel(limit(LimitSubject.PERSON, "u-sam", "Sam Okafor"), "u-me")).toBe("Sam Okafor's limit");
  });

  it("shows crews and bots by name on the Usage screen", async () => {
    const world = useMockWorld();
    world.limits.push(limit(LimitSubject.CREW, "crew_finance"), limit(LimitSubject.BOT, "bot_deps"));
    renderMockPage(<UsagePage />, "/usage");
    expect(await screen.findByText("Finance Systems budget")).toBeInTheDocument();
    expect(screen.getByText("dependency-maintainer cap")).toBeInTheDocument();
    expect(screen.queryByText(/crew_finance|bot_deps/)).not.toBeInTheDocument();
  });
});
