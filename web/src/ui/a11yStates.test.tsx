import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { ErrorBoundary } from "./ErrorBoundary";
import { ToastProvider, useToast } from "./Toast";

function Broken(): never {
  throw new Error("bad data");
}

describe("ErrorBoundary", () => {
  it("shows a plain message instead of a blank page, and clears when the page changes", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const { rerender } = render(
      <ErrorBoundary resetKey="/a">
        <Broken />
      </ErrorBoundary>,
    );
    expect(screen.getByText("This page couldn't be shown")).toBeInTheDocument();
    rerender(
      <ErrorBoundary resetKey="/b">
        <p>Next page</p>
      </ErrorBoundary>,
    );
    expect(screen.getByText("Next page")).toBeInTheDocument();
  });
});

function Buttons() {
  const toast = useToast();
  return (
    <>
      <button onClick={() => toast("Saved.", "success")}>ok</button>
      <button onClick={() => toast("Couldn't save.", "danger")}>fail</button>
    </>
  );
}

describe("toasts", () => {
  it("announces a failure as an alert and anything else as a status", () => {
    render(
      <ToastProvider>
        <Buttons />
      </ToastProvider>,
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "ok" }));
    expect(screen.getByRole("status")).toHaveTextContent("Saved.");
    fireEvent.click(screen.getByRole("button", { name: "fail" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't save.");
    expect(screen.getByRole("status")).not.toHaveTextContent("Couldn't save.");
  });
});
