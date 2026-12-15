import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ChatHistory } from "@/api/chat/types";
import { api } from "@/api/clients";
import { renderMockPage, useMockWorld } from "@/test/render";
import { useMockWorldWhere } from "@/test/states";
import { ChatImage, DesignerImage } from "./ChatImage";
import { ConversationPage, PartView } from "./ConversationPage";

const chat = vi.hoisted(() => ({ history: { messages: [], turns: [] } as ChatHistory }));

vi.mock("@/api/chat/a2aChatClient", async (original) => ({
  ...(await original<typeof import("@/api/chat/a2aChatClient")>()),
  chatClient: () => ({
    history: async () => chat.history,
    send: async function* () {},
    follow: async function* () {},
    cancel: async () => {},
  }),
}));

const image = (imageId: string) => ({ imageId, mediaType: "image/png", prompt: "A lighthouse at dusk" });

beforeEach(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
  let n = 0;
  URL.createObjectURL = vi.fn(() => `blob:test/${++n}`);
  URL.revokeObjectURL = vi.fn();
});
afterEach(() => vi.restoreAllMocks());

describe("ChatImage", () => {
  it("enlarges on a tap, and closes with Escape, giving focus back to the image", async () => {
    render(<ChatImage src="data:image/png;base64,iVBORw==" alt="A lighthouse at dusk" />);
    const open = screen.getByRole("button", { name: "Enlarge image: A lighthouse at dusk" });
    expect(screen.getByRole("img", { name: "A lighthouse at dusk" })).toHaveAttribute("src", "data:image/png;base64,iVBORw==");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    await userEvent.click(open);
    const dialog = screen.getByRole("dialog", { name: "Image", hidden: true });
    expect(dialog).toHaveTextContent("A lighthouse at dusk");
    // A browser fires `cancel` on the dialog when Escape is pressed.
    fireEvent(dialog, new Event("cancel", { cancelable: true }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Close", hidden: true })).not.toBeInTheDocument());
    expect(open).toHaveFocus();
  });

  it("closes with its Close button and with a click on the backdrop", async () => {
    render(<ChatImage src="/api/files/a.png" alt="A chart" />);
    await userEvent.click(screen.getByRole("button", { name: "Enlarge image: A chart" }));
    await userEvent.click(screen.getByRole("button", { name: "Close", hidden: true }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Close", hidden: true })).not.toBeInTheDocument());

    await userEvent.click(screen.getByRole("button", { name: "Enlarge image: A chart" }));
    fireEvent.click(screen.getByRole("dialog", { hidden: true }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Close", hidden: true })).not.toBeInTheDocument());
  });
});

describe("DesignerImage", () => {
  it("shows a loading state, then the image from ImageService, and frees it when it goes", async () => {
    useMockWorld();
    const { unmount } = render(<DesignerImage image={image("img-1")} />);
    expect(screen.getByRole("status", { name: "Loading image" })).toBeInTheDocument();
    const img = await screen.findByRole("img", { name: "A lighthouse at dusk" });
    expect(img).toHaveAttribute("src", "blob:test/1");
    expect(screen.getByRole("button", { name: "Enlarge image: A lighthouse at dusk" })).toBeInTheDocument();
    const blob = vi.mocked(URL.createObjectURL).mock.calls[0]![0] as Blob;
    expect(blob.type).toBe("image/png");
    unmount();
    expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:test/1");
  });

  it("says plainly when the image isn't available", async () => {
    useMockWorld();
    render(<DesignerImage image={image("missing-1")} />);
    expect(await screen.findByText("This image isn't available.")).toBeInTheDocument();
    expect(screen.queryByText(/not found/i)).not.toBeInTheDocument();
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
  });

  it("says plainly when the image can't be loaded", async () => {
    useMockWorldWhere({ GetImage: "fail" });
    render(<DesignerImage image={image("img-2")} />);
    expect(await screen.findByText("This image couldn't be loaded right now.")).toBeInTheDocument();
  });
});

describe("file parts in a message", () => {
  it("draws an image in the message inline", () => {
    render(<PartView part={{ kind: "file", name: "logo.png", mediaType: "image/png", url: "data:image/png;base64,iVBORw==" }} />);
    expect(screen.getByRole("button", { name: "Enlarge image: logo.png" })).toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("keeps the link chip for an image at another host, and for other files", () => {
    const { rerender } = render(<PartView part={{ kind: "file", name: "tracker.png", mediaType: "image/png", url: "https://images.example.net/t.png" }} />);
    expect(screen.getByRole("link", { name: "tracker.png" })).toHaveAttribute("href", "https://images.example.net/t.png");
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
    rerender(<PartView part={{ kind: "file", name: "spec.pdf", mediaType: "application/pdf" }} />);
    expect(screen.getByText("spec.pdf")).toHaveClass("file-chip");
  });
});

describe("in a conversation", () => {
  it("draws the Designer's image under its step, and nothing for a refused one", async () => {
    const at = "2026-12-15T10:00:00Z";
    const step = (id: string, response: unknown) => [
      { id: `${id}-call`, role: "agent" as const, createdAt: at, taskId: "t1", parts: [{ kind: "data" as const, dataKind: "tool_call" as const, data: { id, name: "workbench-api.design_make_image", args: { prompt: "A lighthouse at dusk" } } }] },
      { id: `${id}-result`, role: "agent" as const, createdAt: at, taskId: "t1", parts: [{ kind: "data" as const, dataKind: "tool_result" as const, data: { id, name: "workbench-api.design_make_image", response } }] },
    ];
    chat.history = {
      messages: [
        ...step("c1", { content: [{ type: "text", text: "Made it." }], structuredContent: { ...image("img-9"), costUsd: 0.034 } }),
        { id: "m1", role: "agent", createdAt: at, taskId: "t1", parts: [{ kind: "text", text: "Here is a second try." }] },
        ...step("c2", { content: [{ type: "text", text: "The monthly image budget is spent." }], isError: true }),
      ],
      turns: [{ taskId: "t1", state: "completed" }],
    };
    useMockWorld();
    const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "workbench-builder" }, requestId: "r1" });
    renderMockPage(<ConversationPage />, `/c/${session!.id}`, "/c/:sessionId");
    expect(await screen.findByRole("button", { name: "Enlarge image: A lighthouse at dusk" })).toBeInTheDocument();
    expect(screen.getAllByRole("img", { name: "A lighthouse at dusk" })).toHaveLength(1);
  });
});
