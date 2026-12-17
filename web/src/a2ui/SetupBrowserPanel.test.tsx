import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import {
  IntegrationService,
  IntegrationSetupSchema,
  IntegrationSetupStatus,
  IntegrationSetupStepState,
  IntegrationSetupWayIn,
  SetupBrowserDriver,
  SetupBrowserStateSchema,
  type SendSetupBrowserInputRequest,
} from "@/gen/workbench/v1/integrations_pb";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { cutUtf8, modifierBits, pagePoint } from "./SetupBrowserPanel";
import { SurfaceStore } from "./store";

type SetupInit = MessageInitShape<typeof IntegrationSetupSchema>;

function run(init: SetupInit = {}) {
  const base: SetupInit = {
    id: "set_1",
    url: "https://gitlab.com/platform/api/-/merge_requests/3",
    baseUrl: "https://gitlab.com",
    target: "platform/api",
    crewId: "crew_1",
    crewSlug: "payments",
    wayIn: IntegrationSetupWayIn.BROWSER,
    plan: { tokenName: "workbench-payments", tokenRole: "developer", tokenScopes: ["api"], tokenDays: 90, secretName: "gitlab-token" },
    status: IntegrationSetupStatus.OFFERED,
    steps: [{ key: "sign_in", label: "Sign in to GitLab in the setup browser", state: IntegrationSetupStepState.PENDING }],
    canCancel: true,
  };
  return create(IntegrationSetupSchema, { ...base, ...init } as SetupInit);
}

function card() {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", component: "SetupCard", setupId: "set_1", title: "agent title" }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
}

function browserState(init: MessageInitShape<typeof SetupBrowserStateSchema> = {}) {
  return create(SetupBrowserStateSchema, {
    url: "https://gitlab.com/users/sign_in",
    host: "gitlab.com",
    secure: true,
    title: "Sign in · GitLab",
    driver: SetupBrowserDriver.AGENT,
    step: "sign_in",
    ...init,
  });
}

/** Waits until the watch is aborted, so the stream stays open like the server's. */
function untilAborted(signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    if (signal.aborted) resolve();
    signal.addEventListener("abort", () => resolve(), { once: true });
  });
}

const created: string[] = [];
beforeEach(() => {
  created.length = 0;
  URL.createObjectURL = vi.fn(() => {
    const u = `blob:frame-${created.length + 1}`;
    created.push(u);
    return u;
  });
  URL.revokeObjectURL = vi.fn();
});
afterEach(() => setApiTransport(undefined));

describe("setup browser helpers", () => {
  it("maps a point on the drawn frame to the page", () => {
    // A box the page's own shape: no bars, a straight scale.
    expect(pagePoint(150, 75, { left: 100, top: 50, width: 640, height: 400 }, { width: 1280, height: 800 })).toEqual({ x: 100, y: 50 });
    // Points off the frame stay on the page.
    expect(pagePoint(0, 900, { left: 100, top: 50, width: 640, height: 400 }, { width: 1280, height: 800 })).toEqual({ x: 0, y: 800 });
  });
  it("maps against the letterboxed picture, not the whole box", () => {
    // The panel's 3:2 box around a 16:10 page: the picture is 480x300,
    // with 10px bars above and below.
    const box = { left: 100, top: 50, width: 480, height: 320 };
    const page = { width: 1280, height: 800 };
    expect(pagePoint(100, 60, box, page)).toEqual({ x: 0, y: 0 });
    expect(pagePoint(340, 210, box, page)).toEqual({ x: 640, y: 400 });
    expect(pagePoint(580, 360, box, page)).toEqual({ x: 1280, y: 800 });
    // A tap on a bar lands on the page's nearest edge.
    expect(pagePoint(340, 52, box, page)).toEqual({ x: 640, y: 0 });
  });
  it("maps a tap on a tall phone screen to where the person sees it", () => {
    // A 390x700 phone panel: the page draws 390x243.75, centred, so a
    // checkbox at page (40, 290) shows about 316px down the screen.
    const box = { left: 0, top: 0, width: 390, height: 700 };
    const page = { width: 1280, height: 800 };
    const scale = 390 / 1280;
    const p = pagePoint(40 * scale, (700 - 800 * scale) / 2 + 290 * scale, box, page);
    expect(p.x).toBeCloseTo(40);
    expect(p.y).toBeCloseTo(290);
  });
  it("maps nothing on an empty frame", () => {
    expect(pagePoint(10, 10, { left: 0, top: 0, width: 480, height: 320 }, { width: 0, height: 0 })).toEqual({ x: 0, y: 0 });
  });
  it("sends the browser's modifier bits", () => {
    expect(modifierBits({ altKey: true, ctrlKey: false, metaKey: true, shiftKey: true })).toBe(13);
  });
  it("cuts a paste without splitting a character", () => {
    expect(cutUtf8("abc", 4096)).toBe("abc");
    expect(cutUtf8("aé€", 4)).toBe("aé");
  });
});

describe("SetupCard on the browser way in", () => {
  it("starts the setup browser on the page, with no window", async () => {
    let started = "";
    const open = vi.spyOn(window, "open");
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ canStart: true }) };
        },
        startIntegrationSetup(req) {
          started = req.id;
          return { setup: run({ status: IntegrationSetupStatus.STARTED, canStart: false }) };
        },
      }),
    );
    card();
    expect(await screen.findByText(/Start opens GitLab in a setup browser on this page/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(started).toBe("set_1"));
    expect(open).not.toHaveBeenCalled();
    expect(await screen.findByText("Running")).toBeInTheDocument();
    open.mockRestore();
  });

  it("tells someone else the browser is the starter's", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: false }) };
        },
      }),
    );
    card();
    expect(await screen.findByText("The setup browser is open for the person who started this run.")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Setup browser" })).toBeNull();
  });

  it("shows the live page, and passes input only on the person's turn", async () => {
    const inputs: SendSetupBrowserInputRequest[] = [];
    let taken: boolean | undefined;
    let cancelled = false;
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: !cancelled, canCancel: !cancelled }) };
        },
        async *watchSetupBrowser(_req, ctx) {
          yield { event: { case: "state" as const, value: browserState() } };
          yield { event: { case: "frame" as const, value: { jpeg: new Uint8Array([0xff, 0xd8]), width: 1280, height: 800, seq: 1n } } };
          await untilAborted(ctx.signal);
        },
        sendSetupBrowserInput(req) {
          inputs.push(req);
          return {};
        },
        setSetupBrowserControl(req) {
          taken = req.take;
          return { state: browserState({ driver: req.take ? SetupBrowserDriver.PERSON : SetupBrowserDriver.AGENT }) };
        },
        cancelIntegrationSetup() {
          cancelled = true;
          return { setup: run({ status: IntegrationSetupStatus.CANCELLED, canCancel: false }) };
        },
      }),
    );
    card();
    const panel = await screen.findByRole("region", { name: "Setup browser" });
    await waitFor(() => expect(panel).toHaveTextContent("gitlab.com"));
    expect(screen.getByLabelText("HTTPS")).toBeInTheDocument();
    const img = await screen.findByRole("img", { name: "Sign in · GitLab" });
    expect(img).toHaveAttribute("src", "blob:frame-1");

    // Workbench is driving: keys go nowhere.
    const page = screen.getByRole("application");
    fireEvent.keyDown(page, { key: "a", code: "KeyA", keyCode: 65 });
    await new Promise((r) => setTimeout(r, 20));
    expect(inputs).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "Take control" }));
    expect(await screen.findByRole("button", { name: "Hand back" })).toBeInTheDocument();
    expect(taken).toBe(true);
    expect(screen.getByText("Your turn")).toBeInTheDocument();

    fireEvent.keyDown(page, { key: "a", code: "KeyA", keyCode: 65 });
    fireEvent.keyUp(page, { key: "a", code: "KeyA", keyCode: 65 });
    fireEvent.paste(page, { clipboardData: { getData: () => "hunter2" } });
    await waitFor(() => expect(inputs).toHaveLength(3));
    expect(inputs.map((i) => [i.input?.kind, i.input?.type, i.input?.text])).toEqual([
      ["key", "down", "a"],
      ["key", "up", ""],
      ["text", "", "hunter2"],
    ]);
    expect(inputs.every((i) => i.id === "set_1")).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "Hand back" }));
    expect(await screen.findByRole("button", { name: "Take control" })).toBeInTheDocument();
    expect(taken).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    expect(await screen.findByText("Cancelled")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Setup browser" })).toBeNull();
  });

  it("takes a phone keyboard's typing as text", async () => {
    const inputs: SendSetupBrowserInputRequest[] = [];
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: true }) };
        },
        async *watchSetupBrowser(_req, ctx) {
          yield { event: { case: "state" as const, value: browserState({ driver: SetupBrowserDriver.PERSON }) } };
          yield { event: { case: "frame" as const, value: { jpeg: new Uint8Array([0xff, 0xd8]), width: 1280, height: 800, seq: 1n } } };
          await untilAborted(ctx.signal);
        },
        sendSetupBrowserInput(req) {
          inputs.push(req);
          return {};
        },
      }),
    );
    card();
    const box = (await screen.findByLabelText("Type into the page on gitlab.com")) as HTMLTextAreaElement;
    const page = screen.getByRole("application");
    // A tap on the page puts the typing in the box, which opens a phone's keyboard.
    fireEvent.pointerDown(page, { clientX: 10, clientY: 10, button: 0 });
    expect(document.activeElement).toBe(box);

    // A phone keyboard's key press says nothing about the key: skip it.
    fireEvent.keyDown(box, { key: "Unidentified", keyCode: 229 });
    fireEvent.keyUp(box, { key: "Unidentified", keyCode: 229 });
    // Its text arrives as input, then backspace, a composed word and Enter.
    fireEvent(box, new InputEvent("input", { bubbles: true, inputType: "insertText", data: "b" }));
    fireEvent(box, new InputEvent("input", { bubbles: true, inputType: "deleteContentBackward" }));
    fireEvent(box, new InputEvent("input", { bubbles: true, inputType: "insertCompositionText", data: "bre" }));
    fireEvent.compositionEnd(box, { data: "brett@example.com" });
    fireEvent(box, new InputEvent("input", { bubbles: true, inputType: "insertLineBreak" }));
    await waitFor(() => expect(inputs.length).toBeGreaterThanOrEqual(7));
    const sent = inputs.filter((i) => i.input?.kind !== "mouse").map((i) => [i.input?.kind, i.input?.type, i.input?.key, i.input?.text]);
    expect(sent).toEqual([
      ["text", "", "", "b"],
      ["key", "down", "Backspace", ""],
      ["key", "up", "Backspace", ""],
      ["text", "", "", "brett@example.com"],
      ["key", "down", "Enter", "\r"],
      ["key", "up", "Enter", ""],
    ]);
    // The box is reset after each edit, so backspace always has something to delete.
    expect(box.value).toBe(" ");
  });

  it("says when a page was refused and what Workbench asks", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: true }) };
        },
        async *watchSetupBrowser(_req, ctx) {
          yield {
            event: {
              case: "state" as const,
              value: browserState({ secure: false, host: "127.0.0.1", driver: SetupBrowserDriver.PERSON, prompt: "Your turn: sign in to gitlab.com", blocked: "evil.example" }),
            },
          };
          await untilAborted(ctx.signal);
        },
      }),
    );
    card();
    expect(await screen.findByText("Your turn: sign in to gitlab.com")).toBeInTheDocument();
    expect(screen.getByText(/Workbench didn't open evil.example/)).toBeInTheDocument();
    expect(screen.getByLabelText("Not HTTPS")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hand back" })).toBeInTheDocument();
  });

  it("waits quietly while the browser is still starting", async () => {
    let calls = 0;
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: true }) };
        },
        async *watchSetupBrowser(_req, ctx) {
          calls++;
          if (calls === 1) throw new ConnectError("the setup browser is starting", Code.Unavailable);
          yield { event: { case: "state" as const, value: browserState({ driver: SetupBrowserDriver.PERSON, prompt: "Your turn: sign in" }) } };
          await untilAborted(ctx.signal);
        },
      }),
    );
    card();
    await waitFor(() => expect(calls).toBe(1));
    expect(screen.queryByText(/went wrong/i)).toBeNull();
    expect(await screen.findByText("Your turn: sign in", {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.queryByText(/went wrong/i)).toBeNull();
  });

  it("maps clicks to the page and sends mouse moves about 30 times a second", async () => {
    const inputs: SendSetupBrowserInputRequest[] = [];
    useServices((r) =>
      r.service(IntegrationService, {
        getIntegrationSetup() {
          return { setup: run({ status: IntegrationSetupStatus.STARTED, browserLive: true }) };
        },
        async *watchSetupBrowser(_req, ctx) {
          yield { event: { case: "state" as const, value: browserState({ driver: SetupBrowserDriver.PERSON }) } };
          yield { event: { case: "frame" as const, value: { jpeg: new Uint8Array([1]), width: 1280, height: 800, seq: 1n } } };
          await untilAborted(ctx.signal);
        },
        sendSetupBrowserInput(req) {
          inputs.push(req);
          return {};
        },
      }),
    );
    card();
    await screen.findByRole("img");
    const page = screen.getByRole("application");
    page.getBoundingClientRect = () => ({ left: 0, top: 0, width: 640, height: 400, right: 640, bottom: 400, x: 0, y: 0, toJSON: () => ({}) });
    fireEvent.pointerDown(page, { clientX: 320, clientY: 100, button: 0 });
    fireEvent.pointerUp(page, { clientX: 320, clientY: 100, button: 0 });
    for (let i = 0; i < 20; i++) fireEvent.pointerMove(page, { clientX: i, clientY: i });
    await waitFor(() => expect(inputs.some((i) => i.input?.type === "move" && i.input.x === 38)).toBe(true));
    const [down, up] = inputs;
    expect([down?.input?.type, down?.input?.button, down?.input?.x, down?.input?.y]).toEqual(["down", "left", 640, 200]);
    expect(up?.input?.type).toBe("up");
    // Twenty moves at once go out as the first and the latest.
    expect(inputs.filter((i) => i.input?.type === "move")).toHaveLength(2);
  });
});
