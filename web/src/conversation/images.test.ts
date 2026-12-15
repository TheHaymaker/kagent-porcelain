import { describe, expect, it } from "vitest";
import type { ChatFilePart } from "@/api/chat/types";
import { designerImageFromResponse, designerImageOf, inlineImageSrc, isDesignMakeImage } from "./images";

const RESULT = { imageId: "0b7e5c1a-4d2e-4f7a-9a51-2f3c8d6e1b90", mediaType: "image/png", prompt: "A lighthouse at dusk", costUsd: 0.034 };

describe("the Designer's image tool", () => {
  it("is matched with or without a server prefix", () => {
    expect(isDesignMakeImage("design_make_image")).toBe(true);
    expect(isDesignMakeImage("workbench-api.design_make_image")).toBe(true);
    expect(isDesignMakeImage("workbench_api__design_make_image")).toBe(true);
    expect(isDesignMakeImage("mcp:design_make_image")).toBe(true);
    expect(isDesignMakeImage("redesign_make_image")).toBe(false);
    expect(isDesignMakeImage("design_make_image_later")).toBe(false);
    expect(isDesignMakeImage(undefined)).toBe(false);
  });

  it("reads the image from structuredContent", () => {
    expect(designerImageFromResponse({ content: [{ type: "text", text: "Made an image." }], structuredContent: RESULT, isError: false })).toEqual(RESULT);
  });

  it("reads the image from JSON text content, the response itself, or response.result", () => {
    expect(designerImageFromResponse({ content: [{ type: "text", text: JSON.stringify(RESULT) }] })).toEqual(RESULT);
    expect(designerImageFromResponse(RESULT)).toEqual(RESULT);
    expect(designerImageFromResponse({ result: RESULT })).toEqual(RESULT);
    expect(designerImageFromResponse(JSON.stringify(RESULT))).toEqual(RESULT);
  });

  it("gives nothing for a refusal that carries no imageId", () => {
    expect(designerImageFromResponse({ content: [{ type: "text", text: "The monthly image budget is spent." }], isError: true })).toBeUndefined();
    expect(designerImageFromResponse({ content: [{ type: "text", text: "The monthly image budget is spent." }] })).toBeUndefined();
    expect(designerImageFromResponse({ error: "budget_exceeded" })).toBeUndefined();
    expect(designerImageFromResponse({ structuredContent: { imageId: "" } })).toBeUndefined();
    expect(designerImageFromResponse(undefined)).toBeUndefined();
  });

  it("is read only from a finished step of that tool", () => {
    const result = { structuredContent: RESULT };
    expect(designerImageOf({ name: "workbench-api.design_make_image", result, status: "done" })).toEqual(RESULT);
    expect(designerImageOf({ name: "design_make_image", result, status: "running" })).toBeUndefined();
    expect(designerImageOf({ name: "write_file", result, status: "done" })).toBeUndefined();
  });
});

describe("which file parts draw inline", () => {
  const ORIGIN = "https://workbench.example.com";
  const file = (mediaType: string, url?: string): ChatFilePart => ({ kind: "file", name: "f", mediaType, url });

  it("draws an image in a data: URL or on this origin", () => {
    expect(inlineImageSrc(file("image/png", "data:image/png;base64,iVBORw=="), ORIGIN)).toBe("data:image/png;base64,iVBORw==");
    expect(inlineImageSrc(file("image/jpeg", "/api/files/a.jpg"), ORIGIN)).toBe("/api/files/a.jpg");
    expect(inlineImageSrc(file("image/jpeg", "files/a.jpg"), ORIGIN)).toBe("files/a.jpg");
    expect(inlineImageSrc(file("IMAGE/PNG", `${ORIGIN}/a.png`), ORIGIN)).toBe(`${ORIGIN}/a.png`);
  });

  it("keeps the chip for an image at another host", () => {
    expect(inlineImageSrc(file("image/png", "https://images.example.net/a.png"), ORIGIN)).toBeUndefined();
    expect(inlineImageSrc(file("image/png", "//images.example.net/a.png"), ORIGIN)).toBeUndefined();
    expect(inlineImageSrc(file("image/png", "http://workbench.example.com/a.png"), ORIGIN)).toBeUndefined();
  });

  it("keeps the chip for a file that is not an image, a non-image data: URL, or no url", () => {
    expect(inlineImageSrc(file("application/pdf", "/api/files/spec.pdf"), ORIGIN)).toBeUndefined();
    expect(inlineImageSrc(file("image/png", "data:text/html,<b>x</b>"), ORIGIN)).toBeUndefined();
    expect(inlineImageSrc(file("image/png", "javascript:alert(1)"), ORIGIN)).toBeUndefined();
    expect(inlineImageSrc(file("image/png"), ORIGIN)).toBeUndefined();
  });
});
