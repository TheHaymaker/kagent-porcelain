import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ConfirmProvider, splitQuestion, useConfirm } from "./useConfirm";

function Delete({ onAnswer }: { onAnswer: (yes: boolean) => void }) {
  const confirm = useConfirm();
  return (
    <button
      type="button"
      onClick={async () =>
        onAnswer(
          await confirm("Delete “weekly”? It won't run again.", {
            confirmLabel: "Delete schedule",
            tone: "danger",
          }),
        )
      }
    >
      Delete
    </button>
  );
}

describe("useConfirm", () => {
  it("splits a question from what will happen", () => {
    expect(splitQuestion("Delete it? It won't run again.")).toEqual({
      title: "Delete it?",
      body: "It won't run again.",
    });
    expect(splitQuestion("Carry on")).toEqual({ title: "Carry on", body: "" });
  });

  it("asks in the app's own dialog and answers yes", async () => {
    const onAnswer = vi.fn();
    const native = vi.spyOn(window, "confirm");
    render(
      <ConfirmProvider>
        <Delete onAnswer={onAnswer} />
      </ConfirmProvider>,
    );
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Delete “weekly”?",
    });
    expect(within(dialog).getByText("It won't run again.")).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete schedule" }));
    expect(onAnswer).toHaveBeenCalledWith(true);
    expect(native).not.toHaveBeenCalled();
  });

  it("answers no on Cancel", async () => {
    const onAnswer = vi.fn();
    render(
      <ConfirmProvider>
        <Delete onAnswer={onAnswer} />
      </ConfirmProvider>,
    );
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(onAnswer).toHaveBeenCalledWith(false);
  });

  it("still asks, with the browser's dialog, outside a provider", async () => {
    const onAnswer = vi.fn();
    vi.spyOn(window, "confirm").mockReturnValue(true);
    render(<Delete onAnswer={onAnswer} />);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(onAnswer).toHaveBeenCalledWith(true);
  });
});
