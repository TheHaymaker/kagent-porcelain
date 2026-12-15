import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";
import { renderWithRouter } from "@/test/render";
import { DetailPending, EmptyState, ErrorState, Loading, Skeleton, States } from "./States";

const list = (items: string[]) => (
  <ul>
    {items.map((i) => (
      <li key={i}>{i}</li>
    ))}
  </ul>
);

function renderStates(rpc: { data?: string[]; error?: string; reload?: () => void }) {
  return render(
    <States
      rpc={{ data: rpc.data, error: rpc.error, reload: rpc.reload ?? (() => {}) }}
      loading={<Skeleton shape="rows" count={3} label="Loading bots" />}
      isEmpty={(d) => d.length === 0}
      empty={<EmptyState title="No bots yet" />}
      errorTitle="Bots didn't load"
    >
      {list}
    </States>,
  );
}

describe("States", () => {
  it("sketches the content while nothing has loaded, and names the wait", () => {
    renderStates({});
    expect(screen.getByRole("status")).toHaveTextContent("Loading bots…");
    expect(screen.getByRole("status")).toHaveAttribute("aria-busy", "true");
    expect(document.querySelectorAll(".skeleton-row")).toHaveLength(3);
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
  });

  it("puts an error in place of content that never loaded, with Try again", async () => {
    const reload = vi.fn();
    renderStates({ error: "We couldn't reach Workbench.", reload });
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Bots didn't load");
    expect(alert).toHaveTextContent("We couldn't reach Workbench.");
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(reload).toHaveBeenCalledOnce();
  });

  it("keeps what loaded when a refresh fails, and says so", () => {
    renderStates({ data: ["ci-watcher"], error: "Something went wrong." });
    expect(screen.getByRole("listitem")).toHaveTextContent("ci-watcher");
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't refresh: Something went wrong. Showing what loaded before.");
  });

  it("shows the empty state for an empty result, and the content otherwise", () => {
    const { unmount } = renderStates({ data: [] });
    expect(screen.getByText("No bots yet")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    unmount();
    renderStates({ data: ["ci-watcher", "mr-reviewer"] });
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(screen.queryByText("No bots yet")).not.toBeInTheDocument();
  });

  it("uses a plain Skeleton when no loading state is given", () => {
    render(<States rpc={{ data: undefined, error: undefined, reload: () => {} }}>{() => "done"}</States>);
    expect(screen.getByRole("status")).toHaveTextContent("Loading…");
    expect(document.querySelectorAll(".skeleton-line")).toHaveLength(3);
  });
});

describe("the state pieces", () => {
  it("announce themselves", () => {
    render(
      <>
        <Loading label="Signing you in" />
        <ErrorState title="Usage didn't load" />
        <Skeleton shape="cards" count={2} />
      </>,
    );
    expect(screen.getAllByRole("status")[0]).toHaveTextContent("Signing you in…");
    expect(screen.getByRole("alert")).toHaveTextContent("Usage didn't load");
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
    expect(document.querySelectorAll(".skeleton-card")).toHaveLength(2);
  });
});

describe("DetailPending", () => {
  it("keeps the way back while the record loads, then says what didn't load", () => {
    const crumbs = [{ label: "Bots", to: "/bots" }, { label: "Bot" }];
    const { rerender } = renderWithRouter(<DetailPending crumbs={crumbs} what="bot" />);
    expect(screen.getByRole("link", { name: "Bots" })).toHaveAttribute("href", "/bots");
    expect(screen.getByRole("status")).toHaveTextContent("Loading the bot");
    rerender(
      <MemoryRouter>
        <DetailPending crumbs={crumbs} what="bot" error="It timed out." onRetry={() => {}} />
      </MemoryRouter>,
    );
    expect(screen.getByText("The bot didn't load")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});
