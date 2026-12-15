import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { BOTS_NEVER, NONE, WORDS } from "./words";

const SRC = resolve(process.cwd(), "src");
/** Generated code, demo data that imitates what agents write, and tests aren't Workbench's own copy. */
const SKIP = [/^gen\//, /^mock\//, /\.test\.tsx?$/, /^test\//];

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return sources(path);
    return /\.tsx?$/.test(name) ? [path] : [];
  });
}

/** Source with comments blanked out (line numbers kept), and decorative aria-hidden arrows dropped. */
function copyOf(text: string): string {
  return text
    .replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, " "))
    .replace(/(^|[^:"'`])\/\/.*$/gm, "$1")
    .replace(/<span aria-hidden>→<\/span>/g, "");
}

describe("Workbench's own words", () => {
  it("has no em dashes or arrows in what people read", () => {
    const found: string[] = [];
    for (const path of sources(SRC)) {
      const rel = relative(SRC, path).replaceAll("\\", "/");
      if (SKIP.some((re) => re.test(rel))) continue;
      copyOf(readFileSync(path, "utf8"))
        .split("\n")
        .forEach((line, i) => {
          if (/[—–→]/.test(line)) found.push(`${rel}:${i + 1}: ${line.trim()}`);
        });
    }
    expect(found).toEqual([]);
  });

  it("keeps its own list free of the words it avoids", () => {
    for (const { use, avoid } of Object.values(WORDS)) {
      for (const word of avoid) expect(use.toLowerCase()).not.toBe(word.toLowerCase());
    }
    for (const text of [NONE, BOTS_NEVER]) expect(text).not.toMatch(/[—–→]/);
  });
});
