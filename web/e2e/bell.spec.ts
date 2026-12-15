import { expect, test } from "@playwright/test";
import { open, settled } from "./helpers";

/**
 * Where the count's ink sits inside the bell's dot, measured from a picture of the dot:
 * the box around every pixel that is closer to the text color than to the dot's color.
 * Returns how far that box's middle is from the dot's middle, in CSS pixels.
 */
async function inkOffset(page: import("@playwright/test").Page, png: Buffer, css: { width: number; height: number }, colors: { bg: number[]; fg: number[] }) {
  return page.evaluate(
    async ({ b64, css, colors }) => {
      const img = new Image();
      img.src = `data:image/png;base64,${b64}`;
      await img.decode();
      const canvas = document.createElement("canvas");
      canvas.width = img.naturalWidth;
      canvas.height = img.naturalHeight;
      const ctx = canvas.getContext("2d")!;
      ctx.drawImage(img, 0, 0);
      const { data } = ctx.getImageData(0, 0, canvas.width, canvas.height);
      const scale = canvas.width / css.width;
      const dist = (a: number[], b: number[]) => Math.hypot(a[0] - b[0], a[1] - b[1], a[2] - b[2]);
      const full = dist(colors.fg, colors.bg);
      // Stay 3px in from the edges, which keeps every looked-at pixel inside the rounded dot.
      const inset = Math.round(3 * scale);
      let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
      for (let y = inset; y < canvas.height - inset; y++) {
        for (let x = inset; x < canvas.width - inset; x++) {
          const i = (y * canvas.width + x) * 4;
          if (dist([data[i], data[i + 1], data[i + 2]], colors.bg) > full / 2) {
            minX = Math.min(minX, x); maxX = Math.max(maxX, x);
            minY = Math.min(minY, y); maxY = Math.max(maxY, y);
          }
        }
      }
      if (minX === Infinity) return undefined;
      return {
        x: ((minX + maxX + 1) / 2 - canvas.width / 2) / scale,
        y: ((minY + maxY + 1) / 2 - canvas.height / 2) / scale,
      };
    },
    { b64: png.toString("base64"), css, colors },
  );
}

const rgb = (s: string) => (s.match(/\d+(\.\d+)?/g) ?? []).slice(0, 3).map(Number);

for (const scheme of ["light", "dark"] as const) {
  test(`the count sits in the middle of the bell's dot (${scheme})`, async ({ page }) => {
    // Dark is a setting kept in the browser, not the system's preference (src/lib/theme.ts).
    await page.addInitScript((theme) => window.localStorage.setItem("workbench.theme", theme), scheme);
    await open(page, "engineer", "platform");
    await settled(page);
    const dot = page.locator(".bell-dot:visible").first();
    await expect(dot).toBeVisible();

    for (const count of ["1", "2", "7", "9+"]) {
      // The mock's unread count is fixed, so the label is swapped in place for each case.
      await dot.evaluate((el, text) => {
        (el.firstChild as Text).data = text;
      }, count);
      const box = await dot.evaluate((el) => {
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        return { width: r.width, height: r.height, bg: cs.backgroundColor, fg: cs.color, scrollW: el.scrollWidth, clientW: el.clientWidth, scrollH: el.scrollHeight, clientH: el.clientHeight };
      });
      expect(box.scrollW, `"${count}" fits across the dot`).toBeLessThanOrEqual(box.clientW);
      expect(box.scrollH, `"${count}" fits top to bottom`).toBeLessThanOrEqual(box.clientH);
      if (count.length === 1) expect(box.width, `"${count}" makes a round dot`).toBe(box.height);

      const off = await inkOffset(page, await dot.screenshot({ animations: "disabled" }), box, { bg: rgb(box.bg), fg: rgb(box.fg) });
      expect(off, `"${count}" draws something`).toBeDefined();
      expect(Math.abs(off!.x), `"${count}" is centered across (off by ${off!.x.toFixed(2)}px)`).toBeLessThanOrEqual(1);
      expect(Math.abs(off!.y), `"${count}" is centered top to bottom (off by ${off!.y.toFixed(2)}px)`).toBeLessThanOrEqual(1);
    }
  });
}
