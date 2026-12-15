import { expect, test } from "@playwright/test";
import { expectAccessible, expectNoSidewaysScroll, nav, open, settled } from "./helpers";

/** Every page in the rail: it draws, is named in the tab, passes axe, and fits the screen. */
const MAKER = ["Approvals", "Made", "Board", "Activity", "Settings"];
const ENGINEER = [
  "Approvals",
  "Made",
  "Board",
  "Inbox",
  "Bots",
  "Integrations",
  "Crews",
  "Library",
  "Lessons",
  "Schedules",
  "Activity",
  "Usage",
  "Editor and terminal",
  "Settings",
];
/** Wide tables scroll inside their own container on small screens, not the page. */
const WIDE = new Set(["Board"]);

for (const [mode, persona, pages] of [
  ["maker", "requester", MAKER],
  ["engineer", "platform", ENGINEER],
] as const) {
  test(`${mode} pages draw, are titled and are accessible`, async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    await open(page, mode, persona);
    await settled(page);
    await expectAccessible(page, `Home (${mode})`);
    await expectNoSidewaysScroll(page);
    for (const label of pages) {
      await nav(page, label);
      // The tab is named after the new page's heading.
      await expect
        .poll(async () => {
          const name = ((await page.getByRole("heading", { level: 1 }).first().textContent()) ?? "").trim();
          return name !== "" && (await page.title()) === `${name} · Workbench`;
        })
        .toBe(true);
      await settled(page);
      await expectAccessible(page, `${label} (${mode})`);
      if (!WIDE.has(label)) await expectNoSidewaysScroll(page);
    }
    expect(errors, "page errors").toEqual([]);
  });
}

test("moving between pages puts focus at the top of the new page", async ({ page }) => {
  await open(page, "maker");
  await nav(page, "Made");
  await expect(page.getByRole("heading", { level: 1, name: "Made" })).toBeVisible();
  await expect(page.locator("#main")).toBeFocused();
});

test("an address that does not exist says so and offers a way home", async ({ page }) => {
  await open(page, "maker", "requester", "/nowhere");
  await expect(page.getByText("We couldn't find that page")).toBeVisible();
  await page.getByRole("link", { name: "Go home" }).click();
  await expect(page.getByRole("heading", { name: "What do you want to get done?" })).toBeVisible();
});

test("old addresses still open their pages", async ({ page }) => {
  await open(page, "maker", "requester", "/apps");
  await expect(page).toHaveURL(/\/made(\?|$)/);
  await expect(page.getByRole("heading", { level: 1, name: "Made" })).toBeVisible();
});
