import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

/**
 * jsdom has no layout, so this holds the phone drawer's CSS to the rules
 * that keep its foot reachable: it fits the visible viewport and scrolls.
 * (Checked in Chromium at 393x560: Sign out sat at 824px before, 544px after.)
 */
const css = readFileSync(resolve(process.cwd(), "src/styles/app.css"), "utf8");

function rule(selector: string): string {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const m = css.match(new RegExp(`(^|\\n)${escaped}\\s*\\{([^}]*)\\}`));
  if (!m) throw new Error(`no rule for ${selector}`);
  return (m[2] ?? "").replace(/\s+/g, " ");
}

describe("the phone drawer", () => {
  it("fits the visible viewport, not the one behind the browser's toolbars", () => {
    expect(rule(".mobile-nav")).toMatch(/height: 100dvh/);
    expect(rule(".mobile-nav")).not.toMatch(/inset: 0/);
  });

  it("scrolls, so Settings, the theme switch and Sign out stay reachable", () => {
    const panel = rule(".mobile-nav-panel");
    expect(panel).toMatch(/overflow-y: auto/);
    expect(panel).toMatch(/overscroll-behavior: contain/);
    expect(panel).toMatch(/env\(safe-area-inset-bottom\)/);
    expect(rule(".mobile-nav-panel > *")).toMatch(/flex-shrink: 0/);
  });
});
