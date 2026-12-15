import { useSyncExternalStore } from "react";

/**
 * Whether New goal shows the four steps of how Workbench works. Unset, the
 * page decides: it shows them until the person has an app that is live.
 * "hidden" is the person's Hide; "shown" is the rail's How Workbench works
 * link, which opens them again after that. Kept in this browser.
 */
export type HowItWorksChoice = "hidden" | "shown";

const KEY = "workbench.howItWorks";
const listeners = new Set<() => void>();
// Used only where storage is blocked; the choice then lasts until the page reloads.
let unsaved: HowItWorksChoice | undefined;

export function readHowItWorks(storage: Pick<Storage, "getItem"> = window.localStorage): HowItWorksChoice | undefined {
  try {
    const v = storage.getItem(KEY);
    return v === "hidden" || v === "shown" ? v : undefined;
  } catch {
    return unsaved;
  }
}

export function setHowItWorks(choice: HowItWorksChoice, storage: Pick<Storage, "setItem"> = window.localStorage): void {
  try {
    storage.setItem(KEY, choice);
  } catch {
    unsaved = choice;
  }
  listeners.forEach((l) => l());
}

function subscribe(onChange: () => void) {
  listeners.add(onChange);
  // A choice made in another tab counts here too.
  const onStorage = (e: StorageEvent) => {
    if (e.key === KEY) onChange();
  };
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(onChange);
    window.removeEventListener("storage", onStorage);
  };
}

export function useHowItWorks(): HowItWorksChoice | undefined {
  return useSyncExternalStore(subscribe, () => readHowItWorks(), () => undefined);
}
