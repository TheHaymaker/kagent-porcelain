/** The "Editor and terminal" screen (P5.14): tokens are shown once, revoked at once, and CI keys belong to crews you maintain. */
import { afterEach, describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { AccessScope, AccessTokenKind, AccessTokenStatus } from "@/gen/workbench/v1/access_pb";
import { renderMockPage, useMockWorld } from "@/test/render";
import { AccessPage, clientSnippet } from "./AccessPage";

afterEach(() => setApiTransport(undefined));

describe("client settings", () => {
  it("point every client at /mcp and never contain a secret", () => {
    for (const client of ["claude", "cursor", "vscode", "other"] as const) {
      const { text } = clientSnippet(client, "https://wb.example/mcp");
      expect(text).toContain("https://wb.example/mcp");
      expect(text).not.toMatch(/wb[pk]_[a-z2-7]{8,}/);
    }
  });
});

describe("the Editor and terminal screen", () => {
  it("shows the endpoint, the tools and your tokens", async () => {
    useMockWorld();
    renderMockPage(<AccessPage />, "/access");
    expect(await screen.findByRole("heading", { name: "Use Workbench from your editor" })).toBeInTheDocument();
    expect(screen.getByLabelText("The /mcp address")).toHaveTextContent(/\/mcp$/);
    const tools = await screen.findByRole("table", { name: /What your editor can do here/ });
    expect(within(tools).getByText("workbench_whoami")).toBeInTheDocument();
    const tokens = await screen.findByRole("table", { name: /Tokens/ });
    expect(within(tokens).getByText("laptop")).toBeInTheDocument();
    expect(await screen.findByRole("table", { name: /Recent calls/ })).toBeInTheDocument();
  });

  it("makes a token and shows its secret once", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderMockPage(<AccessPage />, "/access");
    await user.click(await screen.findByRole("button", { name: "New token" }));
    const dialog = await screen.findByRole("dialog", { name: "New token" });
    expect(within(dialog).getByRole("button", { name: "Make token" })).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Name"), "ci laptop");
    await user.click(within(dialog).getByRole("radio", { name: /Can run bots/ }));
    await user.click(within(dialog).getByRole("button", { name: "Make token" }));

    const shown = await screen.findByRole("dialog", { name: "Copy your token now" });
    const secret = within(shown).getByLabelText("The secret of ci laptop").textContent ?? "";
    expect(secret).toMatch(/^wbp_/);
    await user.click(within(shown).getByRole("button", { name: "Done" }));

    const tokens = await screen.findByRole("table", { name: /Tokens/ });
    expect(await within(tokens).findByText("ci laptop")).toBeInTheDocument();
    expect(document.body.textContent).not.toContain(secret);
  });

  it("revokes a token after asking", async () => {
    useMockWorld();
    const user = userEvent.setup();
    renderMockPage(<AccessPage />, "/access");
    await user.click(await screen.findByRole("button", { name: "Revoke laptop" }));
    const confirm = await screen.findByRole("dialog", { name: "Revoke laptop?" });
    await user.click(within(confirm).getByRole("button", { name: "Revoke" }));
    const tokens = await screen.findByRole("table", { name: /Tokens/ });
    expect(await within(tokens).findByText("Revoked")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Revoke laptop" })).not.toBeInTheDocument();
  });
});

describe("the mock's rules match the server's", () => {
  it("offers CI keys only for crews you maintain, and refuses the rest", async () => {
    useMockWorld();
    const access = await api.access.getAccess({});
    const crews = (await api.crews.listCrews({})).crews;
    const other = crews.find((c) => !access.keyCrews.some((k) => k.id === c.id));
    for (const crew of access.keyCrews) {
      const made = await api.access.createAccessToken({ kind: AccessTokenKind.CI, name: "pipeline", scope: AccessScope.READ, crew: crew.id });
      expect(made.secret).toMatch(/^wbk_/);
      expect(made.token?.crewId).toBe(crew.id);
    }
    if (other) {
      await expect(api.access.createAccessToken({ kind: AccessTokenKind.CI, name: "pipeline", scope: AccessScope.READ, crew: other.id })).rejects.toThrow();
    }
    await expect(api.access.createAccessToken({ kind: AccessTokenKind.PERSONAL, name: "x", scope: AccessScope.READ, crew: "anything" })).rejects.toThrow(/CI key/);
    await expect(api.access.createAccessToken({ kind: AccessTokenKind.PERSONAL, name: "x", scope: AccessScope.READ, days: 91 })).rejects.toThrow(/90 days/);
  });

  it("revokes once, and a revoked token stays revoked", async () => {
    useMockWorld();
    const made = await api.access.createAccessToken({ kind: AccessTokenKind.PERSONAL, name: "phone", scope: AccessScope.RUN });
    const revoked = await api.access.revokeAccessToken({ id: made.token!.id });
    expect(revoked.token?.status).toBe(AccessTokenStatus.REVOKED);
    expect(revoked.token?.canRevoke).toBe(false);
    await expect(api.access.revokeAccessToken({ id: made.token!.id })).rejects.toThrow(/already revoked/);
  });
});
