import { expect, test } from "@playwright/test";
import { expectAccessible, expectNoSidewaysScroll, isPhone, nav, open, startBuild } from "./helpers";

const PROMPT = "An expense tracker where my team can upload receipts and see totals per month";

test.describe("a maker asks for an app", () => {
  test("from the request to waiting on production approval", async ({ page }) => {
    await open(page, "maker");
    await expect(page.getByRole("heading", { name: "What do you want to build?" })).toBeVisible();
    await expectAccessible(page, "Home");

    await startBuild(page, PROMPT);
    await expect(page.getByText("Who should be able to use it?")).toBeVisible({ timeout: 30_000 });
    // The step-by-step panel is detail a maker opens, not something in the way.
    if (!isPhone(page)) await expect(page.getByRole("complementary", { name: "Steps" })).toBeHidden();
    await expect(page).toHaveTitle(/expense tracker.* · Workbench/i);

    await page.getByLabel("The whole finance department").check();
    await page.getByRole("button", { name: "Send answer" }).click();

    // A routine approval says what it means before any technical detail.
    await expect(page.getByRole("button", { name: "Approve" })).toBeVisible({ timeout: 45_000 });
    await expect(page.getByText("A routine step the builder needs before it can carry on.")).toBeVisible();
    await expect(page.getByText("Technical details, exactly as the builder sent them")).toBeHidden();
    await expectAccessible(page, "conversation with an approval");
    await expectNoSidewaysScroll(page);
    await page.getByRole("button", { name: "Approve" }).click();

    // Production needs someone else: the wait says who, and why.
    await expect(page.getByText("Waiting on Platform approvers", { exact: false }).first()).toBeVisible({ timeout: 45_000 });
    await expect(page.getByText("This puts the app where the people it's for will use it.")).toBeVisible();
    await expectAccessible(page, "conversation waiting on production");

    // What was made is under Made, by that name.
    await nav(page, "Made");
    await expect(page.getByRole("heading", { level: 1, name: "Made" })).toBeVisible();
    await expect(page).toHaveTitle("Made · Workbench");
    await expect(page.getByRole("link", { name: "expense-tracker" })).toBeVisible();
  });

  test("a build that fails says so and offers the request again", async ({ page }) => {
    await open(page, "maker");
    await startBuild(page, "A lunch poll (mock: fail this turn)");
    const notice = page.getByRole("alert").filter({ hasText: "The builder hit a problem and stopped." });
    await expect(notice).toBeVisible({ timeout: 30_000 });
    await expect(notice).toContainText("Nothing you made was lost");
    await expectAccessible(page, "conversation after a failed build");
    await notice.getByRole("button", { name: "Try again" }).click();
    // The same request goes again (and, in the mock, fails again).
    await expect(page.locator(".msg-user")).toHaveCount(2, { timeout: 30_000 });
  });

  test("stopping the builder says it was stopped", async ({ page }) => {
    await open(page, "maker");
    await startBuild(page, PROMPT);
    await expect(page.getByText("Who should be able to use it?")).toBeVisible({ timeout: 30_000 });
    await page.getByLabel("Just my team").check();
    await page.getByRole("button", { name: "Send answer" }).click();
    await page.getByRole("button", { name: "Stop" }).click();
    await expect(page.getByText("You stopped the builder.")).toBeVisible({ timeout: 15_000 });
  });

  test("search finds the person's own conversations and apps", async ({ page }) => {
    await open(page, "maker");
    await page.getByRole("button", { name: "Search" }).click();
    await page.getByRole("combobox", { name: /^Search/ }).fill("invoice");
    const results = page.getByRole("listbox", { name: "Results" });
    await expect(results.getByRole("option", { name: /Invoice reminder emails/ })).toBeVisible();
    await expect(results.getByRole("option", { name: /invoice-reminders/ })).toBeVisible();
    await results.getByRole("option", { name: /invoice-reminders/ }).click();
    await expect(page.getByRole("heading", { level: 1, name: "invoice-reminders" })).toBeVisible();
  });

  test("Settings in Maker mode is about the person, not bot policy", async ({ page }) => {
    await open(page, "maker");
    await nav(page, "Settings");
    await expect(page.getByRole("heading", { name: "You", exact: true })).toBeVisible();
    await expect(page.getByText("How far bots may go on their own")).toBeHidden();
  });
});

test.describe("on a phone", () => {
  test.skip(({ viewport }) => (viewport?.width ?? 1440) > 760, "phone layout only");

  test("the menu is a modal: Escape closes it and focus returns", async ({ page }) => {
    await open(page, "maker");
    const opener = page.getByRole("button", { name: "Open menu" });
    await opener.click();
    const menu = page.getByRole("dialog", { name: "Menu" });
    await expect(menu).toBeVisible();
    await expectAccessible(page, "phone menu");
    // Tab stays inside the menu.
    for (let i = 0; i < 25; i += 1) await page.keyboard.press("Tab");
    expect(await menu.evaluate((el) => el.contains(document.activeElement))).toBe(true);
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(opener).toBeFocused();
  });

  test("fields are large enough that the phone does not zoom in", async ({ page }) => {
    await open(page, "maker");
    await page.getByRole("link", { name: /Invoice reminder emails/ }).first().click();
    const size = await page.getByLabel("Message the builder").evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
    expect(size).toBeGreaterThanOrEqual(16);
  });
});
