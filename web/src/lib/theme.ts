// Light is the default. Dark is a setting a person turns on; it is not
// taken from the operating system's preference (design system v2.1).

export type Theme = "light" | "dark";

const KEY = "workbench.theme";

export function readTheme(storage: Pick<Storage, "getItem"> = window.localStorage): Theme {
  try {
    return storage.getItem(KEY) === "dark" ? "dark" : "light";
  } catch {
    return "light";
  }
}

export function applyTheme(theme: Theme, root: HTMLElement = document.documentElement): void {
  if (theme === "dark") root.dataset.theme = "dark";
  else delete root.dataset.theme;
  // The page's own scrollbars and form controls follow the theme too.
  root.ownerDocument.querySelector('meta[name="color-scheme"]')?.setAttribute("content", theme);
}

export function setTheme(theme: Theme, storage: Pick<Storage, "setItem"> = window.localStorage): void {
  try {
    storage.setItem(KEY, theme);
  } catch {
    // Storage can be blocked; the choice then lasts for this page only.
  }
  applyTheme(theme);
}
