import { createContext, useContext } from "react";

/**
 * Lets a card in the conversation put words in the page's message box for
 * the person to send, such as "Ask the builder what happened". Nothing is
 * sent: the conversation page fills its box and puts the cursor there.
 *
 * Only a conversation page provides it, and only while its box takes a
 * message, so a card shown anywhere else, or while the conversation waits on
 * an answer or an approval, offers no button that would do nothing.
 */
export type Ask = (text: string) => void;

export const ComposerContext = createContext<Ask | undefined>(undefined);

/** The page's way to put text in its message box, or undefined when there is none. */
export function useAsk(): Ask | undefined {
  return useContext(ComposerContext);
}

/** What the person is offered to ask when a part of a goal stopped. */
export function askWhatHappened(title: string): string {
  return `What happened with "${title}"? It stopped before it finished.`;
}
