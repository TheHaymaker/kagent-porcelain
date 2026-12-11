import { afterEach, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { setApiTransport } from "@/api/transport";
import { api } from "@/api/clients";
import { ApprovalState } from "@/gen/workbench/v1/approvals_pb";
import { LibraryEntryKind, LibraryEntrySchema, LibraryScope, LibraryVersionSchema, LibraryVersionStatus } from "@/gen/workbench/v1/library_pb";
import { LibraryEntryPage } from "@/pages/library/LibraryEntryPage";
import { renderMockPage, useMockWorld } from "@/test/render";
import { canTransition, mayAddVersion, nextSemver, parseManifest, versionActions } from "./logic";

afterEach(() => setApiTransport(undefined));

const S = LibraryVersionStatus;

describe("library lifecycle", () => {
  it("follows draft → in review → published → deprecated → retired", () => {
    expect(canTransition(S.DRAFT, S.IN_REVIEW)).toBe(true);
    expect(canTransition(S.IN_REVIEW, S.PUBLISHED)).toBe(true);
    expect(canTransition(S.PUBLISHED, S.DEPRECATED)).toBe(true);
    expect(canTransition(S.DEPRECATED, S.RETIRED)).toBe(true);
    expect(canTransition(S.DRAFT, S.PUBLISHED)).toBe(false);
    expect(canTransition(S.RETIRED, S.PUBLISHED)).toBe(false);
    expect(canTransition(S.DEPRECATED, S.PUBLISHED)).toBe(false);
  });

  it("offers actions by status and by who may edit the entry", () => {
    const entry = create(LibraryEntrySchema, { id: "e", kind: LibraryEntryKind.SKILL, scope: LibraryScope.CREW, scopeId: "crew_a", owner: { id: "u-ava" } });
    const viewer = { personId: "u-ava", platform: false, crewIds: ["crew_a"] };
    const draft = create(LibraryVersionSchema, { status: S.DRAFT });
    const published = create(LibraryVersionSchema, { status: S.PUBLISHED });
    expect(versionActions(entry, draft, viewer)).toMatchObject({ submit: true, install: false });
    expect(versionActions(entry, published, viewer)).toMatchObject({ submit: false, install: true, deprecate: true });
    const outsider = { personId: "u-zed", platform: false, crewIds: [] };
    expect(mayAddVersion(entry, viewer)).toBe(true);
    expect(mayAddVersion(entry, outsider)).toBe(false);
    expect(versionActions(entry, draft, outsider).submit).toBe(false);
  });

  it("suggests the next version and checks the manifest is a JSON object", () => {
    expect(nextSemver([create(LibraryVersionSchema, { semver: "1.0.0" }), create(LibraryVersionSchema, { semver: "1.1.0" })])).toBe("1.2.0");
    expect(nextSemver([])).toBe("0.1.0");
    expect(parseManifest("{").error).toBeDefined();
    expect(parseManifest("[1]").error).toBeDefined();
    expect(parseManifest('{"description":"x"}').manifest).toEqual({ description: "x" });
  });
});

describe("LibraryEntryPage", () => {
  it("shows the server's validation error for a new version", async () => {
    useMockWorld();
    renderMockPage(<LibraryEntryPage />, "/library/lib_fx_bot", "/library/:entryId");
    fireEvent.click(await screen.findByRole("button", { name: "New version" }));
    const dialog = await screen.findByRole("dialog", { name: /New version of fx-reconciliation-bot/ });
    fireEvent.change(within(dialog).getByLabelText("Manifest (JSON)"), { target: { value: '{"description": "Fixes FX rows", "bot": "FX Bot"}' } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save draft" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Workbench didn't accept this version.");
    expect(alert).toHaveTextContent("workflow: bot must be a lowercase name");
    expect(within(dialog).getByLabelText("Manifest (JSON)")).toHaveAttribute("aria-invalid", "true");
  });

  it("submits a draft for review and shows the approval it waits on", async () => {
    useMockWorld();
    renderMockPage(<LibraryEntryPage />, "/library/lib_fx_bot", "/library/:entryId");
    const draft = await screen.findByRole("article", { name: /1\.1\.0/ });
    fireEvent.click(within(draft).getByRole("button", { name: "Submit for review" }));
    const dialog = await screen.findByRole("dialog", { name: "Submit for review" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Submit for review" }));
    expect(await screen.findByRole("heading", { name: "Sent for review" })).toBeInTheDocument();
    const { entry } = await api.library.getLibraryEntry({ id: "lib_fx_bot" });
    const v = entry!.versions.find((x) => x.semver === "1.1.0")!;
    expect(v.status).toBe(S.IN_REVIEW);
    const { approval } = await api.approvals.getApproval({ id: v.approvalId });
    expect(approval!.state).toBe(ApprovalState.PENDING);
  });

  it("installs a published version into a crew through a merge request", async () => {
    useMockWorld();
    renderMockPage(<LibraryEntryPage />, "/library/lib_fx_bot", "/library/:entryId");
    const published = await screen.findByRole("article", { name: /1\.0\.0/ });
    fireEvent.click(within(published).getByRole("button", { name: "Install into a crew" }));
    const dialog = await screen.findByRole("dialog", { name: "Install into a crew" });
    await waitFor(() => expect(within(dialog).getByLabelText("Crew")).toBeInTheDocument());
    fireEvent.click(within(dialog).getByRole("button", { name: "Open merge request" }));
    const banner = (await screen.findByText(/Merge request opened into/)).closest(".banner") as HTMLElement;
    expect(banner).toHaveTextContent("Finance Systems");
    expect(within(banner).getByRole("link", { name: /Open merge request/ }).getAttribute("href")).toMatch(/^https:\/\/gitlab\.example\.com\/.*merge_requests\/\d+$/);
  });
});
