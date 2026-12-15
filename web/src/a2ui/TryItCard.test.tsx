import { afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { clearComposerHint, useComposerHint } from "@/conversation/composerHint";
import { AppService, AppStatus, EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { TaskStatus, VerificationKind, WorkService, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface, type ActionEvent } from "./Renderer";
import { SurfaceStore } from "./store";
import { tryChecks } from "./TryItCard";

afterEach(() => {
  setApiTransport(undefined);
  act(() => clearComposerHint());
});

/** What the message box would show as its placeholder. */
function ComposerHint() {
  return <p data-testid="composer-hint">{useComposerHint()}</p>;
}

const task = (init: object) => create(WorkTaskSchema, { goalId: "g_1", status: TaskStatus.DONE, ...init });
const check = (passed: boolean) => ({ kind: VerificationKind.VERIFIER, passed, summary: "" });
const phaseTasks = (checks: { passed: boolean }[]) => [
  task({ id: "t1", title: "Phase 1", verification: { attempt: 1, checks } }),
  task({ id: "t1a", verifiesTaskId: "t1", title: "Check the build" }),
  task({ id: "t1b", verifiesTaskId: "t1", title: "Try it: Phase 1" }),
];

function card(props: Record<string, unknown>, sendAction?: (e: ActionEvent) => Promise<void>) {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "TryItCard", ...props }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" sendAction={sendAction} />);
}

function useTryServices(opts: { url?: string; tasks?: ReturnType<typeof phaseTasks>; appError?: boolean } = {}) {
  const getGoal = vi.fn(async () => ({ goal: { id: "g_1" }, tasks: opts.tasks ?? phaseTasks([]) }));
  let appCalls = 0;
  useServices((r) => {
    r.service(AppService, {
      getApp: async () => {
        appCalls++;
        if (opts.appError && appCalls === 1) throw new ConnectError("down", Code.Unavailable);
        const environments = opts.url === undefined ? [] : [{ name: EnvironmentName.PREVIEW, url: opts.url }];
        return { app: { id: "app_1", name: "Supplier issues", status: AppStatus.LIVE, environments } };
      },
    });
    r.service(WorkService, { getGoal });
  });
  return { getGoal };
}

describe("tryChecks", () => {
  it("counts recorded checks out of the check tasks that verify the phase", () => {
    expect(tryChecks(phaseTasks([]), "t1")).toEqual({ passed: 0, failed: 0, total: 2 });
    expect(tryChecks(phaseTasks([check(true)]), "t1")).toEqual({ passed: 1, failed: 0, total: 2 });
    expect(tryChecks(phaseTasks([check(true), check(false)]), "t1")).toEqual({ passed: 1, failed: 1, total: 2 });
    expect(tryChecks(phaseTasks([]), "nope")).toBeUndefined();
  });
});

describe("TryItCard", () => {
  it("lists the steps and opens the app's own preview, not an address from the agent", async () => {
    useTryServices({ url: "https://preview.example.com/" });
    card({ appId: "app_1", title: "Phase 1: add and see issues", steps: ["Add an issue", "See it in the list"], url: "https://evil.example" });
    expect(screen.getByText("Phase 1: add and see issues")).toBeInTheDocument();
    expect([...document.querySelectorAll(".a2-tryit-steps li")].map((l) => l.textContent)).toEqual(["Add an issue", "See it in the list"]);
    expect(await screen.findByRole("link", { name: /Open the test version/ })).toHaveAttribute("href", "https://preview.example.com/");
    expect(screen.queryByText(/checks? passed/)).toBeNull();
  });

  it("shows the checks from the work board", async () => {
    const { getGoal } = useTryServices({ url: "https://preview.example.com/", tasks: phaseTasks([check(true), check(true)]) });
    card({ appId: "app_1", goalId: "g_1", taskId: "t1", steps: ["Add an issue"] });
    expect(await screen.findByText("All 2 checks passed")).toBeInTheDocument();
    expect(getGoal).toHaveBeenCalled();
  });

  it("says when a check failed, and how many are still to come", async () => {
    useTryServices({ url: "https://preview.example.com/", tasks: phaseTasks([check(false)]) });
    card({ appId: "app_1", goalId: "g_1", taskId: "t1", steps: [] });
    expect(await screen.findByText("1 of 2 checks failed")).toBeInTheDocument();
  });

  it("counts checks still running", async () => {
    useTryServices({ url: "https://preview.example.com/", tasks: phaseTasks([check(true)]) });
    card({ appId: "app_1", goalId: "g_1", taskId: "t1", steps: [] });
    expect(await screen.findByText("1 of 2 checks passed so far")).toBeInTheDocument();
  });

  it("sends ask_for_change to the conversation and takes the person to the message box", async () => {
    useTryServices({ url: "https://preview.example.com/" });
    const sendAction = vi.fn(async () => {});
    const { container } = card({ appId: "app_1", taskId: "t1", steps: ["Add an issue"] }, sendAction);
    const box = document.createElement("textarea");
    box.id = "composer-input";
    container.appendChild(box);
    render(<ComposerHint />);
    fireEvent.click(screen.getByRole("button", { name: "Ask for a change" }));
    await waitFor(() => expect(sendAction).toHaveBeenCalledTimes(1));
    expect(sendAction).toHaveBeenCalledWith({ surfaceId: "s", name: "ask_for_change", sourceComponentId: "root", context: { appId: "app_1", taskId: "t1" } });
    await waitFor(() => expect(box).toHaveFocus());
    expect(screen.getByTestId("composer-hint")).toHaveTextContent("What should change?");
    expect(screen.getByRole("button", { name: "Ask for a change" })).toBeEnabled();
    expect(screen.queryByText(/Asked for a change/)).toBeNull();
  });

  it("shows why Ask for a change failed", async () => {
    useTryServices({ url: "https://preview.example.com/" });
    card({ appId: "app_1", steps: [] }, async () => {
      throw new ConnectError("agent away", Code.Unavailable);
    });
    fireEvent.click(screen.getByRole("button", { name: "Ask for a change" }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Ask for a change" })).toBeEnabled();
  });

  it("says when the preview isn't up, and never links a non-https address", async () => {
    useTryServices({ url: "http://preview.example.com/" });
    card({ appId: "app_1", steps: ["Add an issue"] });
    expect(await screen.findByText("The preview isn't up yet.")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Open the test version/ })).toBeNull();
  });

  it("offers Try again when the app can't be loaded", async () => {
    useTryServices({ url: "https://preview.example.com/", appError: true });
    card({ appId: "app_1", steps: [] });
    fireEvent.click(await screen.findByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("link", { name: /Open the test version/ })).toBeInTheDocument();
  });

  it("falls back quietly without an app", () => {
    card({ steps: [] });
    expect(screen.getByText("A try-it card is missing its app.")).toBeInTheDocument();
  });
});
