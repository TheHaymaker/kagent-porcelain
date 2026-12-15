import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { askInComposer, clearComposerHint, COMPOSER_ID, useComposerHint } from "./composerHint";

function Box() {
  const hint = useComposerHint();
  return <textarea id={COMPOSER_ID} aria-label="Message" placeholder={hint ?? "Default"} />;
}

afterEach(() => {
  act(() => clearComposerHint());
});

describe("the message box's hint", () => {
  it("focuses the box and shows what a card asked the person to say, until cleared", () => {
    render(<Box />);
    const box = screen.getByRole("textbox", { name: "Message" });
    expect(box).toHaveAttribute("placeholder", "Default");
    act(() => {
      expect(askInComposer("What should change?")).toBe(true);
    });
    expect(box).toHaveFocus();
    expect(box).toHaveAttribute("placeholder", "What should change?");
    act(() => clearComposerHint());
    expect(box).toHaveAttribute("placeholder", "Default");
  });

  it("says so when there is no message box to go to", () => {
    expect(askInComposer("What should change?")).toBe(false);
  });
});
