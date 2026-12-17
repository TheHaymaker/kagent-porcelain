import { describe, expect, it } from "vitest";
import { applyTheme, readTheme, setTheme } from "./theme";

function memory(): Storage {
  const m = new Map<string, string>();
  return {
    get length() { return m.size; },
    clear: () => m.clear(),
    getItem: (k) => m.get(k) ?? null,
    key: (i) => [...m.keys()][i] ?? null,
    removeItem: (k) => void m.delete(k),
    setItem: (k, v) => void m.set(k, v),
  };
}

describe("theme", () => {
  it("is light unless dark was chosen", () => {
    const s = memory();
    expect(readTheme(s)).toBe("light");
    s.setItem("workbench.theme", "something else");
    expect(readTheme(s)).toBe("light");
    s.setItem("workbench.theme", "dark");
    expect(readTheme(s)).toBe("dark");
  });

  it("sets data-theme only for dark", () => {
    const el = document.createElement("html");
    applyTheme("dark", el);
    expect(el.dataset.theme).toBe("dark");
    applyTheme("light", el);
    expect(el.dataset.theme).toBeUndefined();
  });

  it("remembers the choice", () => {
    const s = memory();
    setTheme("dark", s);
    expect(readTheme(s)).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    setTheme("light", s);
    expect(document.documentElement.dataset.theme).toBeUndefined();
  });

  it("tells the browser which scheme to draw its own controls in", () => {
    const meta = document.createElement("meta");
    meta.name = "color-scheme";
    meta.content = "light";
    document.head.append(meta);
    applyTheme("dark");
    expect(meta.content).toBe("dark");
    applyTheme("light");
    expect(meta.content).toBe("light");
    meta.remove();
  });
});
