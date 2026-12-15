import { expect, test } from "@playwright/test";
import { isPhone, open, settled } from "./helpers";

test.describe("on a phone", () => {
  test.beforeEach(({ page }) => {
    test.skip(!isPhone(page), "phone layout only");
  });

  test("the menu keeps focus inside it, closes on Escape and gives focus back", async ({ page }) => {
    await open(page, "engineer", "platform");
    const opener = page.getByRole("button", { name: "Open menu" });
    await opener.click();
    const menu = page.getByRole("dialog", { name: "Menu" });
    await expect(menu).toBeVisible();
    await expect(menu.getByRole("button", { name: "Close menu" })).toBeFocused();

    // Tab all the way round: focus never leaves the menu.
    const count = await menu.locator("a[href], button:not([disabled]), input, select, textarea").count();
    for (let i = 0; i < count + 2; i++) {
      await page.keyboard.press("Tab");
      const inside = await menu.evaluate((el) => el.contains(document.activeElement));
      expect(inside, `focus is still in the menu after ${i + 1} Tab presses`).toBe(true);
    }

    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(opener).toBeFocused();
  });

  test("text fields are at least 16px, so the phone doesn't zoom in on them", async ({ page }) => {
    await open(page, "maker");
    await settled(page);
    const size = await page
      .getByLabel("Tell the Concierge what you want to get done")
      .evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
    expect(size).toBeGreaterThanOrEqual(16);
  });

  test("buttons in the top bar are big enough to tap", async ({ page }) => {
    await open(page, "maker");
    const box = await page.getByRole("button", { name: "Open menu" }).boundingBox();
    expect(box?.width ?? 0).toBeGreaterThanOrEqual(44);
    expect(box?.height ?? 0).toBeGreaterThanOrEqual(44);
  });
});
