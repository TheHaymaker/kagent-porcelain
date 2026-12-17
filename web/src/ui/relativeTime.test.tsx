import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { monthName, shortDate, weekdayTime } from "@/lib/format";
import { RelativeTime } from "./RelativeTime";

describe("RelativeTime", () => {
  it("says how long ago, and keeps the exact moment on hover and in the markup", () => {
    const at = new Date(Date.now() - 2 * 3600 * 1000);
    render(<RelativeTime at={at} />);
    const time = screen.getByText("2 hours ago");
    expect(time.tagName).toBe("TIME");
    expect(time).toHaveAttribute("datetime", at.toISOString());
    expect(time.getAttribute("title")).toBeTruthy();
  });

  it("draws nothing without a time", () => {
    const { container } = render(<RelativeTime at={undefined} />);
    expect(container).toBeEmptyDOMElement();
  });
});

describe("date helpers", () => {
  const d = new Date(2026, 2, 3, 6, 17);
  it("formats a day, a weekday with a time, and a month in the reader's locale", () => {
    expect(shortDate(d)).toBe(d.toLocaleDateString(undefined, { day: "numeric", month: "short" }));
    expect(weekdayTime(d)).toBe(d.toLocaleString(undefined, { weekday: "short", hour: "2-digit", minute: "2-digit" }));
    expect(monthName(d)).toBe(d.toLocaleDateString(undefined, { month: "long" }));
    expect(shortDate(undefined)).toBe("");
  });
});
