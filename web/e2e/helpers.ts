import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

export const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1440) <= 760;

/** Opens the app as a mock persona (kept for the tab) and chooses Maker or Engineer mode. */
export async function open(page: Page, mode: "maker" | "engineer", persona: "requester" | "platform" | "auditor" = "requester", path = "/") {
  await page.goto(`${path}${path.includes("?") ? "&" : "?"}as=${persona}`);
  await setMode(page, mode);
}

/** The server's copy of the mode wins once it loads, so choose it in the app too. */
async function setMode(page: Page, mode: "maker" | "engineer") {
  if (isPhone(page)) await page.getByRole("button", { name: "Open menu" }).click();
  await page.getByRole("group", { name: "Mode" }).getByRole("button", { name: mode === "maker" ? "Maker" : "Engineer" }).click();
  if (isPhone(page)) await page.getByRole("button", { name: "Close menu" }).click();
}

/** In-app navigation: mock state lives in memory, so a full page load would reset it. */
export async function nav(page: Page, label: string) {
  if (isPhone(page)) await page.getByRole("button", { name: "Open menu" }).click();
  await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: new RegExp(`^${label}\\b`) }).click();
}

/** WCAG 2.2 AA with axe; fails on anything serious or critical. */
export async function expectAccessible(page: Page, what: string) {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${what}: ${v.id} ×${v.nodes.length} (${v.nodes[0]?.target.join(" ")})`), `accessibility of ${what}`).toEqual([]);
}

/** Nothing on the page is wider than the screen. */
export async function expectNoSidewaysScroll(page: Page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow, "the page scrolls sideways").toBeLessThanOrEqual(1);
}

export async function startBuild(page: Page, prompt: string) {
  await page.getByLabel("Describe the app you want").fill(prompt);
  await page.getByRole("button", { name: "Start building" }).click();
}
