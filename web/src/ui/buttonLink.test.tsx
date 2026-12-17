import { describe, expect, it } from "vitest";
import { screen } from "@testing-library/react";
import { renderWithRouter } from "@/test/render";
import { Button, ButtonLink } from "./Button";

describe("ButtonLink", () => {
  it("is a link with a button's look", () => {
    renderWithRouter(
      <ButtonLink to="/inbox" variant="primary" size="sm">
        Inbox
      </ButtonLink>,
    );
    const link = screen.getByRole("link", { name: "Inbox" });
    expect(link).toHaveAttribute("href", "/inbox");
    expect(link).toHaveClass("btn", "btn-primary", "btn-sm");
  });
});

describe("Button variant link", () => {
  it("is still a button, drawn as a text link", () => {
    renderWithRouter(<Button variant="link">Undo</Button>);
    expect(screen.getByRole("button", { name: "Undo" })).toHaveClass("btn-link");
  });
});
