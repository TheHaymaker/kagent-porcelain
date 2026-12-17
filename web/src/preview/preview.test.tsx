import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { Code, ConnectError } from "@connectrpc/connect";
import { AppSchema, AppService, EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { TaskStatus, WorkService, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { renderWithRouter, useMockWorld, useServices } from "@/test/render";
import { PreviewPanel, VERIFIER_HINT } from "./PreviewPanel";
import { framableLink, PREVIEW_SANDBOX, previewTarget } from "./previewUrl";
import { latestVerifierRun, readRun, safeImageSrc } from "./verifier";

afterEach(() => setApiTransport(undefined));

const HERE = "https://workbench.example.com/c/s1";

describe("previewTarget", () => {
  it("gives each app its own origin from a {app} template, or one origin for all", () => {
    expect(previewTarget("invoice-reminders", "https://{app}.preview.example.com", HERE)).toEqual({ kind: "framed", origin: "https://invoice-reminders.preview.example.com" });
    expect(previewTarget("lunch-poll", "https://preview.example.com/", HERE)).toEqual({ kind: "framed", origin: "https://preview.example.com" });
    // One shared origin has no app name in it, so any name will do.
    expect(previewTarget("Lunch Poll", "https://preview.example.com", HERE)).toMatchObject({ kind: "framed" });
  });

  it("is unconfigured without a preview origin", () => {
    expect(previewTarget("lunch-poll", undefined, HERE)).toEqual({ kind: "unconfigured" });
  });

  it("refuses Workbench's own origin, plain http, credentials and odd app names", () => {
    expect(previewTarget("lunch-poll", "https://workbench.example.com/preview", HERE)).toMatchObject({ kind: "refused", reason: expect.stringMatching(/origin of its own/) });
    expect(previewTarget("lunch-poll", "http://{app}.preview.example.com", HERE)).toMatchObject({ kind: "refused", reason: expect.stringMatching(/HTTPS/) });
    expect(previewTarget("lunch-poll", "https://u:p@{app}.preview.example.com", HERE)).toMatchObject({ kind: "refused" });
    expect(previewTarget("../evil", "https://{app}.preview.example.com", HERE)).toMatchObject({ kind: "refused" });
    // Local development may use http on localhost.
    expect(previewTarget("lunch-poll", "http://localhost:9090", HERE)).toMatchObject({ kind: "framed", origin: "http://localhost:9090" });
  });
});

describe("framableLink", () => {
  const origin = "https://preview.example.com";
  it("frames only the proxy's open path on the configured preview origin", () => {
    expect(framableLink("https://preview.example.com/_workbench/preview/open?t=abc", origin)).toBe("https://preview.example.com/_workbench/preview/open?t=abc");
    expect(framableLink("https://evil.example.com/_workbench/preview/open?t=abc", origin)).toBeUndefined();
    expect(framableLink("https://preview.example.com/elsewhere?t=abc", origin)).toBeUndefined();
    expect(framableLink("https://u:p@preview.example.com/_workbench/preview/open?t=abc", origin)).toBeUndefined();
    expect(framableLink("javascript:alert(1)", origin)).toBeUndefined();
    expect(framableLink(undefined, origin)).toBeUndefined();
  });
});

describe("Verifier report", () => {
  it("only shows data: images and https screenshots", () => {
    expect(safeImageSrc("data:image/png;base64,iVBORw0KGgo=")).toBeDefined();
    expect(safeImageSrc("https://evidence.example.com/a.png")).toBeDefined();
    expect(safeImageSrc("javascript:alert(1)")).toBeUndefined();
    expect(safeImageSrc("http://evidence.example.com/a.png")).toBeUndefined();
    expect(safeImageSrc("data:text/html;base64,PHNjcmlwdD4=")).toBeUndefined();
    expect(safeImageSrc(42)).toBeUndefined();
  });

  it("reads steps, evidence and the verdict from the task's report", () => {
    const task = create(WorkTaskSchema, {
      id: "t1",
      status: TaskStatus.DONE,
      phase: "verifier",
      report: {
        verdict: "fail",
        url: "https://x.example.com",
        summary: "Dates are wrong.",
        steps: [
          { step: "Open it", expected: "Loads", observed: "Loaded", result: "pass", evidence: ["sha256:a"] },
          { step: "Send", expected: "Queued", observed: "11/03/2026", result: "fail", evidence: ["sha256:b"] },
          { step: "Odd", result: "maybe" },
        ],
        evidence: [
          { ref: "sha256:a", caption: "Loaded", image: "data:image/png;base64,AAAA" },
          { ref: "sha256:b", caption: "Sent", url: "javascript:alert(1)" },
        ],
      },
    });
    const run = readRun(task);
    expect(run.verdict).toBe("fail");
    expect(run.live).toBe(false);
    expect(run.steps.map((s) => s.result)).toEqual(["pass", "fail", "running"]);
    expect(run.steps[0]!.evidence[0]).toMatchObject({ caption: "Loaded", image: "data:image/png;base64,AAAA" });
    expect(run.steps[1]!.evidence[0]!.image).toBeUndefined();
  });

  it("finds the Verifier's run on the mock app's board", async () => {
    useMockWorld();
    const { board } = await api.work.getBoard({ appId: "app_invoice" });
    const run = latestVerifierRun(board)!;
    expect(run.task.id).toBe("wt_inv_preview_verify");
    expect(run.steps.length).toBe(5);
    expect(run.verdict).toBe("fail");
    expect(run.steps.every((s) => s.evidence.some((e) => e.image?.startsWith("data:image/svg+xml;base64,")))).toBe(true);
  });
});

describe("PreviewPanel", () => {
  it("frames the test version through the preview proxy in a sandbox, and switches device widths", async () => {
    const world = useMockWorld({ previewOrigin: "https://{app}.preview.example.com" });
    const app = world.apps.get("app_invoice")!;
    renderWithRouter(<PreviewPanel app={app} onClose={() => undefined} />);
    const frame = await screen.findByTitle("Test version of invoice-reminders");
    const first = frame.getAttribute("src")!;
    expect(first).toMatch(/^https:\/\/invoice-reminders\.preview\.example\.com\/_workbench\/preview\/open\?t=mock-/);
    expect(frame).toHaveAttribute("sandbox", PREVIEW_SANDBOX);
    expect(frame.getAttribute("sandbox")).not.toMatch(/top-navigation/);
    // A new tab opens the test version itself, not a one-use link.
    expect(screen.getByRole("link", { name: "Open in a new tab" })).toHaveAttribute("href", new URL(app.environments.find((e) => e.name === EnvironmentName.PREVIEW)!.url).toString());

    // Reload asks for a new link: each one opens once.
    fireEvent.click(screen.getByRole("button", { name: "Reload the test version" }));
    await waitFor(() => expect(screen.getByTitle("Test version of invoice-reminders").getAttribute("src")).not.toBe(first));

    const device = screen.getByTitle("Test version of invoice-reminders").closest(".preview-device") as HTMLElement;
    fireEvent.click(within(screen.getByRole("group", { name: "Device width" })).getByRole("button", { name: /Phone/ }));
    expect(device.style.width).toBe("390px");
    expect(device).toHaveClass("device-phone");

    // The Verifier's steps come from the work ledger, with screenshots to show.
    const verifier = await screen.findByRole("region", { name: "The Verifier's run" });
    // The button that shows it says who the Verifier is.
    expect(screen.getByRole("button", { name: "Hide the Verifier" })).toHaveAccessibleDescription(VERIFIER_HINT);
    await within(verifier).findByText(/Press .Send reminder now./);
    fireEvent.click(within(verifier).getByText(/Open INV-1042/));
    expect(await screen.findByRole("figure", { name: "The Verifier's screenshot" })).toBeInTheDocument();
  });

  it("refuses to frame a preview served from Workbench's own origin", () => {
    const world = useMockWorld({ previewOrigin: `${window.location.origin}/preview/{app}` });
    renderWithRouter(<PreviewPanel app={world.apps.get("app_invoice")!} />);
    expect(screen.queryByTitle("Test version of invoice-reminders")).toBeNull();
    expect(screen.getByText("This test version can't be shown here")).toBeInTheDocument();
  });

  it("says why, and offers a new tab, when the API won't give a link", async () => {
    useMockWorld({ previewOrigin: "https://preview.example.com" });
    useServices((r) => {
      r.service(AppService, {
        getPreviewLink: async () => {
          throw new ConnectError("only the app's owner, its crew and platform engineers can preview it here", Code.PermissionDenied);
        },
      });
      r.service(WorkService, { getBoard: async () => ({}) });
    });
    const app = create(AppSchema, { id: "app_1", name: "tracker", environments: [{ name: EnvironmentName.PREVIEW, url: "https://wb-preview-tracker-abc.a.run.app/" }] });
    renderWithRouter(<PreviewPanel app={app} />);
    expect(await screen.findByText("This test version can't be shown here")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open it in a new tab" })).toHaveAttribute("href", "https://wb-preview-tracker-abc.a.run.app/");
    expect(screen.queryByTitle("Test version of tracker")).toBeNull();
  });

  it("never frames a link that is not on the preview origin", async () => {
    useMockWorld({ previewOrigin: "https://preview.example.com" });
    useServices((r) => {
      r.service(AppService, { getPreviewLink: async () => ({ url: "https://evil.example.com/_workbench/preview/open?t=x" }) });
      r.service(WorkService, { getBoard: async () => ({}) });
    });
    const app = create(AppSchema, { id: "app_1", name: "tracker", environments: [{ name: EnvironmentName.PREVIEW, url: "https://wb-preview-tracker-abc.a.run.app/" }] });
    renderWithRouter(<PreviewPanel app={app} />);
    expect(await screen.findByText("This test version can't be shown here")).toBeInTheDocument();
    expect(document.querySelector("iframe")).toBeNull();
  });

  it("frames a script-less stand-in in mock mode when no preview origin is set", async () => {
    const world = useMockWorld();
    renderWithRouter(<PreviewPanel app={world.apps.get("app_invoice")!} />);
    const frame = await screen.findByTitle("Test version of invoice-reminders");
    expect(frame).toHaveAttribute("sandbox", "");
    expect(frame.getAttribute("srcdoc")).toMatch(/Overdue invoices/);
    await waitFor(() => expect(frame).not.toHaveAttribute("src"));
  });
});
