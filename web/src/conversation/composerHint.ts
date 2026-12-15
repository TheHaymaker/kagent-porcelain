import { useSyncExternalStore } from "react";

/** The conversation's message box. */
export const COMPOSER_ID = "composer-input";

let hint: string | undefined;
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((l) => l());

/**
 * Takes the person to the message box and shows, as its placeholder, what to
 * type there: for a card's button that asks them to say something, such as
 * Adjust on the plan card or Ask for a change on the try-it card. The hint
 * stays until they send or leave the conversation. Says whether the box was
 * there to focus.
 */
export function askInComposer(placeholder: string): boolean {
  hint = placeholder;
  emit();
  const box = document.getElementById(COMPOSER_ID);
  box?.focus();
  return box !== null;
}

export function clearComposerHint(): void {
  if (hint === undefined) return;
  hint = undefined;
  emit();
}

export function useComposerHint(): string | undefined {
  return useSyncExternalStore(
    (onChange) => {
      listeners.add(onChange);
      return () => {
        listeners.delete(onChange);
      };
    },
    () => hint,
    () => undefined,
  );
}
