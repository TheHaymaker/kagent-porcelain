import { describe, expect, it } from "vitest";
import { fromCron, toCron } from "./CronPicker";

describe("the plain schedule picker (T5-33)", () => {
  it("reads back what it writes", () => {
    const cases = [
      ["daily", "09:00", 1],
      ["weekdays", "07:30", 1],
      ["weekly", "18:05", 5],
      ["monthly", "00:00", 1],
    ] as const;
    for (const [frequency, time, weekday] of cases) expect(fromCron(toCron(frequency, time, weekday))).toEqual({ frequency, time, weekday });
    expect(fromCron("17 6 * * 1")).toEqual({ frequency: "weekly", time: "06:17", weekday: 1 });
  });

  it("leaves what it can't say in words to Custom (cron)", () => {
    expect(fromCron("*/5 * * * *")).toBeUndefined();
    expect(fromCron("0 9 * 1 *")).toBeUndefined();
    expect(fromCron("0 9 15 * *")).toBeUndefined();
    expect(fromCron("0 9 * *")).toBeUndefined();
  });
});
