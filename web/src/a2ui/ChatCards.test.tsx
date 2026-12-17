import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { normaliseConfig, setConfig } from "@/config";
import { ApprovalPanel } from "@/approvals/ApprovalPanel";
import { AppService, AppStatus, EnvironmentName } from "@/gen/workbench/v1/apps_pb";
import { ApprovalService, ApprovalState, RememberScope, type DecideRequest } from "@/gen/workbench/v1/approvals_pb";
import { approval, ME } from "@/test/fixtures";
import { renderWithRouter, useServices } from "@/test/render";
import { A2uiSurface } from "./Renderer";
import { SurfaceStore } from "./store";

afterEach(() => setApiTransport(undefined));

function surface(component: Record<string, unknown>) {
  const store = new SurfaceStore();
  store.apply([
    { createSurface: { surfaceId: "s", catalogId: "https://workbench.dev/catalogs/workbench/v1/catalog.json" } },
    { updateComponents: { surfaceId: "s", components: [{ id: "root", ...component }] } },
  ]);
  return renderWithRouter(<A2uiSurface store={store} surfaceId="s" />);
}

const app = (environments: object[]) => ({
  app: { id: "app_1", name: "Supplier issues", status: AppStatus.LIVE, environments },
});

describe("PreviewCard", () => {
  it("draws the thumbnail from the app's own preview address, not the agent's", async () => {
    useServices((r) =>
      r.service(AppService, {
        getApp: async () =>
          app([
            { name: EnvironmentName.PREVIEW, url: "https://preview.example.com/", revision: "r7", updatedAt: timestampFromDate(new Date(Date.now() - 60_000)) },
            { name: EnvironmentName.PRODUCTION, url: "https://live.example.com/" },
          ]),
      }),
    );
    surface({ component: "PreviewCard", appId: "app_1", title: "agent title" });
    expect(await screen.findByRole("link", { name: "Supplier issues" })).toHaveAttribute("href", "/apps/app_1");
    expect(screen.queryByText("agent title")).toBeNull();
    const frame = document.querySelector("iframe")!;
    expect(frame).toHaveAttribute("src", "https://preview.example.com/");
    expect(frame).toHaveAttribute("sandbox", "allow-scripts allow-same-origin");
    expect(frame).toHaveAttribute("tabindex", "-1");
    expect(screen.getByRole("link", { name: /Open the test version/ })).toHaveAttribute("href", "https://preview.example.com/");
    expect(screen.getByText(/Version r7 · updated/)).toBeInTheDocument();
  });

  it("draws a test version's thumbnail through the preview proxy when there is one", async () => {
    setConfig(normaliseConfig({ previewOrigin: "https://{app}.preview.example.com" }));
    let asked = "";
    useServices((r) =>
      r.service(AppService, {
        getApp: async () => ({ app: { id: "app_1", name: "supplier-issues", status: AppStatus.PREVIEW, environments: [{ name: EnvironmentName.PREVIEW, url: "https://wb-preview-x.a.run.app/", revision: "r7" }] } }),
        getPreviewLink: async (req) => {
          asked = req.appId;
          return { url: "https://supplier-issues.preview.example.com/_workbench/preview/open?t=abc" };
        },
      }),
    );
    surface({ component: "PreviewCard", appId: "app_1" });
    await waitFor(() => expect(document.querySelector("iframe")).toHaveAttribute("src", "https://supplier-issues.preview.example.com/_workbench/preview/open?t=abc"));
    expect(asked).toBe("app_1");
    // Open still goes to the test version itself.
    expect(screen.getByRole("link", { name: /Open the test version/ })).toHaveAttribute("href", "https://wb-preview-x.a.run.app/");
    setConfig(normaliseConfig({}));
  });

  it("shows production when asked, and says so when there is nothing to show yet", async () => {
    useServices((r) => r.service(AppService, { getApp: async () => app([{ name: EnvironmentName.PREVIEW, url: "https://preview.example.com/" }]) }));
    surface({ component: "PreviewCard", appId: "app_1", environment: "production" });
    expect(await screen.findByText("Not live yet.")).toBeInTheDocument();
    expect(screen.getByText("Live version")).toBeInTheDocument();
    expect(document.querySelector("iframe")).toBeNull();
    expect(screen.queryByRole("link", { name: /Open the live version/ })).toBeNull();
  });

  it("never frames an address that isn't https", async () => {
    useServices((r) => r.service(AppService, { getApp: async () => app([{ name: EnvironmentName.PREVIEW, url: "javascript:alert(1)" }]) }));
    surface({ component: "PreviewCard", appId: "app_1" });
    expect(await screen.findByText(/No test version yet/)).toBeInTheDocument();
    expect(document.querySelector("iframe")).toBeNull();
  });

  it("offers Try again when the app can't be loaded", async () => {
    let calls = 0;
    useServices((r) =>
      r.service(AppService, {
        getApp: async () => {
          calls++;
          if (calls === 1) throw new ConnectError("down", Code.Unavailable);
          return app([{ name: EnvironmentName.PREVIEW, url: "https://preview.example.com/" }]);
        },
      }),
    );
    surface({ component: "PreviewCard", appId: "app_1", title: "Supplier issues" });
    fireEvent.click(await screen.findByRole("button", { name: /Try again/ }));
    expect(await screen.findByRole("link", { name: /Open the test version/ })).toBeInTheDocument();
  });

  it("falls back quietly without an app", () => {
    surface({ component: "PreviewCard" });
    expect(screen.getByText("A preview card is missing its app.")).toBeInTheDocument();
  });
});

describe("approval in chat", () => {
  // The server writes the audit event from the Decide call, so a decision in
  // chat is the same event as one on the Approvals page when the request is.
  it("sends the same Decide request as the Approvals page", async () => {
    const decide = vi.fn(async (req: DecideRequest) => ({
      approval: approval({ state: req.approved ? ApprovalState.APPROVED : ApprovalState.REJECTED, decidedBy: ME, callerMayDecide: false }),
    }));
    useServices((r) => r.service(ApprovalService, { getApproval: async () => ({ approval: approval() }), decide }));

    const approveWith = async (root: HTMLElement) => {
      const scope = within(root);
      fireEvent.change(await scope.findByLabelText(/Reason/), { target: { value: "looks right" } });
      fireEvent.click(scope.getByLabelText("For the rest of this conversation"));
      fireEvent.click(scope.getByRole("button", { name: "Approve" }));
    };

    const chat = surface({ component: "ApprovalCard", approvalId: "apr_1", title: "Create the bucket" });
    await approveWith(chat.container);
    await waitFor(() => expect(decide).toHaveBeenCalledTimes(1));
    chat.unmount();

    const page = renderWithRouter(<ApprovalPanel approvalId="apr_1" variant="detail" showConversationLink />);
    await approveWith(page.container);
    await waitFor(() => expect(decide).toHaveBeenCalledTimes(2));

    const [fromChat, fromPage] = decide.mock.calls.map((c) => c[0]);
    expect(fromChat).toMatchObject({ approvalId: "apr_1", approved: true, reason: "looks right", remember: RememberScope.CONVERSATION });
    expect(fromChat).toEqual(fromPage);
  });
});
