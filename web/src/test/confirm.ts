import { fireEvent, screen, within } from "@testing-library/react";

/**
 * Answers the app's own confirm dialog: finds it by its question and presses
 * a button in it. Returns what the dialog said, read before it closed.
 */
export async function answerConfirm(question: string | RegExp, button: string | RegExp): Promise<string> {
  const dialog = await screen.findByRole("dialog", {
    name: question,
    hidden: true,
  });
  const said = dialog.textContent ?? "";
  fireEvent.click(within(dialog).getByRole("button", { name: button, hidden: true }));
  return said;
}

/** Types a reason into the app's reason dialog and presses its button. */
export async function answerReason(question: string | RegExp, reason: string, button: string | RegExp): Promise<void> {
  const dialog = await screen.findByRole("dialog", {
    name: question,
    hidden: true,
  });
  fireEvent.change(within(dialog).getByRole("textbox", { hidden: true }), {
    target: { value: reason },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: button, hidden: true }));
}
