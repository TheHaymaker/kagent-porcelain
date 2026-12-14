import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { TaskStatus, WorkTaskSchema } from "@/gen/workbench/v1/work_pb";
import { renderWithRouter, useMockWorld } from "@/test/render";
import { PreviewPanel } from "./PreviewPanel";
import { PREVIEW_SANDBOX, previewTarget } from "./previewUrl";
import { latestVerifierRun, readRun, safeImageSrc } from "./verifier";

afterEach(() => setApiTransport(undefined));

const HERE = "https://workbench.example.com/c/s1";

describe("previewTarget", () => {
  it("puts the app's name into a {app} template, or appends it as a path", () => {
    expect(previewTarget("invoice-reminders", "https://{app}.preview.example.com", HERE)).toEqual({
      kind: "framed",
      url: "https://invoice-reminders.preview.example.com/",
      origin: "https://invoice-reminders.preview.example.com",
    });
    expect(previewTarget("lunch-poll", "https://preview.example.com/", HERE)).toMatchObject({ kind: "framed", url: "https://preview.example.com/lunch-poll/" });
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
    expect(previewTarget("lunch-poll", "http://localhost:9090/{app}/", HERE)).toMatchObject({ kind: "framed", url: "http://localhost:9090/lunch-poll/" });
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
  it("frames the test version from the preview origin in a sandbox, and switches device widths", async () => {
    const world = useMockWorld({ previewOrigin: "https://{app}.preview.example.com" });
    renderWithRouter(<PreviewPanel app={world.apps.get("app_invoice")!} onClose={() => undefined} />);
    const frame = screen.getByTitle("Test version of invoice-reminders");
    expect(frame).toHaveAttribute("src", "https://invoice-reminders.preview.example.com/");
    expect(frame).toHaveAttribute("sandbox", PREVIEW_SANDBOX);
    expect(frame.getAttribute("sandbox")).not.toMatch(/top-navigation/);
    expect(screen.getByRole("link", { name: "Open in a new tab" })).toHaveAttribute("href", "https://invoice-reminders.preview.example.com/");

    const device = frame.closest(".preview-device") as HTMLElement;
    fireEvent.click(within(screen.getByRole("group", { name: "Device width" })).getByRole("button", { name: /Phone/ }));
    expect(device.style.width).toBe("390px");
    expect(device).toHaveClass("device-phone");

    // The Verifier's steps come from the work ledger, with screenshots to show.
    const verifier = await screen.findByRole("region", { name: "The Verifier's run" });
    await within(verifier).findByText(/Press .Send reminder now./);
    fireEvent.click(within(verifier).getByText(/Open INV-1042/));
    expect(await screen.findByRole("figure", { name: "The Verifier's screenshot" })).toBeInTheDocument();
  });

  it("refuses to frame a preview served from Workbench's own origin", () => {
    const world = useMockWorld({ previewOrigin: `${window.location.origin}/preview/{app}` });
    renderWithRouter(<PreviewPanel app={world.apps.get("app_invoice")!} />);
    expect(screen.queryByTitle("Test version of invoice-reminders")).toBeNull();
    expect(screen.getByText("This preview can't be shown here")).toBeInTheDocument();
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
