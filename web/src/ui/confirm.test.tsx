import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConfirmDialog } from "./ConfirmDialog";
import { ToastProvider, useToast } from "./Toast";
import { UNDO_SECONDS, useUndoToast } from "./UndoToast";

function confirm(props: Partial<Parameters<typeof ConfirmDialog>[0]> = {}) {
  const onConfirm = vi.fn();
  const onCancel = vi.fn();
  render(
    <ConfirmDialog open title="Pause the Implementer?" confirmLabel="Pause bot" onConfirm={onConfirm} onCancel={onCancel} {...props}>
      It stops picking up work until someone resumes it.
    </ConfirmDialog>,
  );
  return { onConfirm: (props.onConfirm as typeof onConfirm) ?? onConfirm, onCancel };
}

describe("ConfirmDialog", () => {
  it("confirms without a reason when none is asked", async () => {
    const { onConfirm } = confirm();
    expect(screen.getByRole("dialog", { name: "Pause the Implementer?" })).toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Pause bot" }));
    expect(onConfirm).toHaveBeenCalledWith("");
  });

  it("needs a reason when one is required, and passes it on trimmed", async () => {
    const { onConfirm } = confirm({ reason: "required" });
    const go = screen.getByRole("button", { name: "Pause bot" });
    expect(go).toBeDisabled();
    await userEvent.type(screen.getByRole("textbox", { name: "Reason" }), "   ");
    expect(go).toBeDisabled();
    await userEvent.type(screen.getByRole("textbox", { name: "Reason" }), "Runaway spend ");
    expect(go).toBeEnabled();
    await userEvent.click(go);
    expect(onConfirm).toHaveBeenCalledWith("Runaway spend");
  });

  it("lets an optional reason be left empty", async () => {
    const { onConfirm } = confirm({ reason: "optional" });
    expect(screen.getByRole("textbox", { name: "Reason (optional)" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Pause bot" }));
    expect(onConfirm).toHaveBeenCalledWith("");
  });

  it("cancels", async () => {
    const { onConfirm, onCancel } = confirm();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onCancel).toHaveBeenCalled();
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("stays open and shows the error when the action fails", async () => {
    confirm({ onConfirm: vi.fn().mockRejectedValue(new Error("The bot is already paused")) });
    await userEvent.click(screen.getByRole("button", { name: "Pause bot" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The bot is already paused");
    expect(screen.getByRole("button", { name: "Pause bot" })).toBeEnabled();
  });
});

function UndoHarness({ onUndo, onExpire }: { onUndo: () => void; onExpire: () => void }) {
  const undoable = useUndoToast();
  const toast = useToast();
  return (
    <>
      <button onClick={() => undoable("Ignored #44", { onUndo, onExpire })}>Ignore</button>
      <button onClick={() => toast("Saved")}>Save</button>
    </>
  );
}

describe("Undo toast", () => {
  afterEach(() => vi.useRealTimers());

  function setup() {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const onUndo = vi.fn();
    const onExpire = vi.fn();
    render(
      <ToastProvider>
        <UndoHarness onUndo={onUndo} onExpire={onExpire} />
      </ToastProvider>,
    );
    return { onUndo, onExpire, user: userEvent.setup({ advanceTimers: vi.advanceTimersByTime }) };
  }

  it("undoes when Undo is pressed, and then goes", async () => {
    const { onUndo, onExpire, user } = setup();
    await user.click(screen.getByRole("button", { name: "Ignore" }));
    expect(screen.getByRole("status")).toHaveTextContent("Ignored #44");
    await user.click(screen.getByRole("button", { name: "Undo" }));
    expect(onUndo).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("button", { name: "Undo" })).not.toBeInTheDocument();
    act(() => vi.advanceTimersByTime(UNDO_SECONDS * 1000));
    expect(onExpire).not.toHaveBeenCalled();
  });

  it(`offers Undo for ${UNDO_SECONDS} seconds`, async () => {
    const { onUndo, onExpire, user } = setup();
    await user.click(screen.getByRole("button", { name: "Ignore" }));
    act(() => vi.advanceTimersByTime(UNDO_SECONDS * 1000 - 100));
    expect(screen.getByRole("button", { name: "Undo" })).toBeInTheDocument();
    act(() => vi.advanceTimersByTime(200));
    expect(screen.queryByRole("button", { name: "Undo" })).not.toBeInTheDocument();
    expect(onExpire).toHaveBeenCalledTimes(1);
    expect(onUndo).not.toHaveBeenCalled();
  });

  it("keeps plain toasts working", async () => {
    const { user } = setup();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByRole("status")).toHaveTextContent("Saved");
    act(() => vi.advanceTimersByTime(5000));
    expect(screen.getByRole("status")).not.toHaveTextContent("Saved");
  });
});
