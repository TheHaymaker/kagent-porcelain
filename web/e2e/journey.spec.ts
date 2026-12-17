import { expect, test } from "@playwright/test";
import { expectAccessible, isPhone, open, settled } from "./helpers";

const GOAL = "A small app to log team expenses with receipts";

test("a goal typed on Home opens a conversation and the Concierge answers", async ({ page }) => {
  await open(page, "maker");
  const box = page.getByLabel("Tell the Concierge what you want to get done");
  await box.fill(GOAL);
  await box.press("Enter");

  await expect(page).toHaveURL(/\/c\/[^/]+$/);
  await expect(page.getByText("Happy to help. Before I start", { exact: false })).toBeVisible({ timeout: 30_000 });
  // The first message is sent once, and shows as the person's own words.
  await expect(page.getByText("You said:", { exact: true })).toHaveCount(1);
  await expect(page.locator("main").getByText(GOAL, { exact: true }).first()).toBeVisible();
  await expect(page.getByLabel(/^Message the (Concierge|builder)$/)).toBeVisible();
  await expectAccessible(page, "Conversation");
});

test("a starter chip puts its words in the box and the caret at their end", async ({ page }) => {
  await open(page, "maker");
  const chip = page.getByRole("group", { name: "Start from a kind of thing" }).getByRole("button").first();
  await chip.click();
  const box = page.getByLabel("Tell the Concierge what you want to get done");
  await expect(box).toBeFocused();
  await expect(box).not.toHaveValue("");
  const atEnd = await box.evaluate((el: HTMLTextAreaElement) => el.selectionStart === el.value.length);
  expect(atEnd, "the caret is at the end of the words").toBe(true);
});

test("search opens from the keyboard and goes to the chosen page", async ({ page }) => {
  test.skip(isPhone(page), "phones open search from the top bar's button");
  await open(page, "engineer", "platform");
  await settled(page);
  await page.keyboard.press("Control+k");
  const input = page.getByRole("dialog", { name: "Search" }).getByRole("combobox");
  await expect(input).toBeFocused();
  await input.fill("usage");
  const dialog = page.getByRole("dialog", { name: "Search" });
  await expect(dialog.getByRole("option").first()).toBeVisible();
  await input.press("Enter");
  await expect(page).toHaveURL(/\/usage$/);
  await expect(page.getByRole("dialog", { name: "Search" })).toBeHidden();
});

test("a page can be reached by keyboard alone, starting from the skip link", async ({ page }) => {
  test.skip(isPhone(page), "phones have no keyboard to tab with");
  // A fresh load, so focus starts at the top of the page.
  await page.goto("/?as=requester");
  // Wait for the app itself: a Tab pressed while sign-in is still loading lands on a screen that then goes away.
  await expect(page.getByRole("heading", { name: "What do you want to get done?" })).toBeVisible();
  await settled(page);
  await page.keyboard.press("Tab");
  const skip = page.getByRole("link", { name: /skip/i });
  await expect(skip).toBeFocused();
  await skip.press("Enter");
  await expect(page.locator("#main")).toBeFocused();
});
