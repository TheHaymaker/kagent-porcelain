import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Expandable } from "./Expandable";
import { FilterPills } from "./FilterPills";
import { countChanges, SaveBar, useChangeCount } from "./SaveBar";
import { TabPanel, Tabs } from "./Tabs";

describe("countChanges", () => {
  it("counts each changed field once", () => {
    const saved = { name: "Payments", ceiling: "suggest", repos: ["a", "b"] };
    expect(countChanges(saved, { ...saved })).toBe(0);
    expect(countChanges(saved, { ...saved, name: "Payments team" })).toBe(1);
    expect(countChanges(saved, { name: "x", ceiling: "act", repos: ["a"] })).toBe(3);
  });
});

function Form({ onSave }: { onSave: (v: { name: string; cap: number }) => void }) {
  const [saved, setSaved] = useState({ name: "Payments", cap: 200 });
  const [draft, setDraft] = useState(saved);
  const changes = useChangeCount(saved, draft);
  return (
    <>
      <input aria-label="Name" value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
      <input aria-label="Cap" value={draft.cap} onChange={(e) => setDraft({ ...draft, cap: Number(e.target.value) })} />
      <SaveBar
        changes={changes}
        onCancel={() => setDraft(saved)}
        onSave={() => {
          onSave(draft);
          setSaved(draft);
        }}
      />
    </>
  );
}

describe("SaveBar", () => {
  it("shows the number of changes, saves and cancels", async () => {
    const onSave = vi.fn();
    render(<Form onSave={onSave} />);
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Name"), " team");
    expect(screen.getByRole("region", { name: "Unsaved changes" })).toHaveTextContent("1 change not saved");
    await userEvent.clear(screen.getByLabelText("Cap"));
    await userEvent.type(screen.getByLabelText("Cap"), "300");
    expect(screen.getByRole("region", { name: "Unsaved changes" })).toHaveTextContent("2 changes not saved");
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByLabelText("Name")).toHaveValue("Payments");
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Name"), "!");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(onSave).toHaveBeenCalledWith({ name: "Payments!", cap: 200 });
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
  });
});

describe("Expandable", () => {
  it("shows and hides its detail", async () => {
    render(<Expandable summary="Run 41">Logs here</Expandable>);
    const row = screen.getByRole("button", { name: "Run 41" });
    expect(row).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByText("Logs here")).not.toBeVisible();
    await userEvent.click(row);
    expect(row).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("Logs here")).toBeVisible();
  });

  it("can be controlled", async () => {
    const onToggle = vi.fn();
    render(
      <Expandable summary="Run 41" open onToggle={onToggle}>
        Logs here
      </Expandable>,
    );
    await userEvent.click(screen.getByRole("button", { name: "Run 41" }));
    expect(onToggle).toHaveBeenCalledWith(false);
    expect(screen.getByText("Logs here")).toBeVisible();
  });
});

describe("FilterPills", () => {
  it("keeps exactly one pill on", async () => {
    function Pills() {
      const [v, setV] = useState<"all" | "waiting" | "bot">("all");
      return (
        <FilterPills
          label="Show"
          value={v}
          onChange={setV}
          options={[
            { id: "all", label: "All" },
            { id: "waiting", label: "Waiting" },
            { id: "bot", label: "With a bot" },
          ]}
        />
      );
    }
    render(<Pills />);
    await userEvent.click(screen.getByRole("button", { name: "Waiting" }));
    const on = screen.getAllByRole("button").filter((b) => b.getAttribute("aria-pressed") === "true");
    expect(on.map((b) => b.textContent)).toEqual(["Waiting"]);
  });
});

describe("TabPanel", () => {
  it("is labelled by the selected tab", () => {
    render(
      <>
        <Tabs label="Views" idPrefix="v" value="b" onChange={() => {}} items={[{ key: "a", label: "Alpha" }, { key: "b", label: "Beta" }]} />
        <TabPanel idPrefix="v" value="b">
          Beta things
        </TabPanel>
      </>,
    );
    expect(screen.getByRole("tabpanel", { name: "Beta" })).toHaveTextContent("Beta things");
  });
});
