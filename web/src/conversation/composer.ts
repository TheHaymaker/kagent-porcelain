/**
 * Lets a card in the conversation put words in the page's message box for
 * the person to send, such as "Ask the builder what happened". Nothing is
 * sent: the conversation page fills its box and puts the cursor there.
 */
const COMPOSE_EVENT = "workbench:compose";

/** Puts `text` in the conversation's message box, ready to send or edit. */
export function fillComposer(text: string): void {
  window.dispatchEvent(new CustomEvent<string>(COMPOSE_EVENT, { detail: text }));
}

/** Calls `listener` with the text a card asked to put in the message box. */
export function onFillComposer(listener: (text: string) => void): () => void {
  const handle = (e: Event) => listener((e as CustomEvent<string>).detail);
  window.addEventListener(COMPOSE_EVENT, handle);
  return () => window.removeEventListener(COMPOSE_EVENT, handle);
}

/** What the person is offered to ask when a part of a goal stopped. */
export function askWhatHappened(title: string): string {
  return `What happened with "${title}"? It stopped before it finished.`;
}
