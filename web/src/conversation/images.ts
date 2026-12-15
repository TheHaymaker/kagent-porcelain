/**
 * Images made in a conversation (P0.14): which ones the chat draws inline.
 *
 * Two sources. The Designer's `design_make_image` tool returns an image ID,
 * whose bytes are fetched behind sign-in with ImageService.GetImage. A file
 * part draws inline only when its bytes are in the message (a `data:` URL) or
 * on this app's own origin: an image at another host could track who looks.
 */
import type { ChatFilePart } from "@/api/chat/types";

/** The Designer's image tool. MCP tool names may carry a server prefix. */
export const DESIGN_MAKE_IMAGE_TOOL = "design_make_image";

export function isDesignMakeImage(name: unknown): boolean {
  return typeof name === "string" && (name === DESIGN_MAKE_IMAGE_TOOL || /(^|[_.:/-])design_make_image$/.test(name));
}

/** What a `design_make_image` call returned, when it made an image. */
export interface DesignerImage {
  imageId: string;
  mediaType: string;
  prompt: string;
  costUsd?: number;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function parseJson(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

/**
 * The image in a `design_make_image` result, read as tolerantly as
 * `a2uiFromToolResponse` reads `workbench_show`: `structuredContent`, the
 * response itself, `response.result`, then any text content that is JSON.
 * A refusal (the monthly budget spent) carries no imageId and gives nothing.
 */
export function designerImageFromResponse(response: unknown): DesignerImage | undefined {
  const candidates: unknown[] = [];
  if (isObject(response)) {
    if (response.isError === true) return undefined;
    candidates.push(response.structuredContent, response, response.result);
    if (Array.isArray(response.content)) {
      for (const item of response.content) {
        if (isObject(item) && item.type === "text" && typeof item.text === "string") candidates.push(parseJson(item.text));
      }
    }
  } else if (typeof response === "string") {
    candidates.push(parseJson(response));
  }
  for (const candidate of candidates) {
    if (!isObject(candidate) || typeof candidate.imageId !== "string" || candidate.imageId === "") continue;
    return {
      imageId: candidate.imageId,
      mediaType: typeof candidate.mediaType === "string" ? candidate.mediaType : "",
      prompt: typeof candidate.prompt === "string" ? candidate.prompt : "",
      ...(typeof candidate.costUsd === "number" ? { costUsd: candidate.costUsd } : {}),
    };
  }
  return undefined;
}

/** The image a finished tool step made, if it was the Designer's image tool. */
export function designerImageOf(tool: { name: string; result?: unknown; status: string }): DesignerImage | undefined {
  if (tool.status !== "done" || !isDesignMakeImage(tool.name)) return undefined;
  return designerImageFromResponse(tool.result);
}

const DATA_IMAGE_URL = /^data:image\/[a-z0-9.+-]+[;,]/i;

/**
 * The address to draw a file part from inline, or undefined to keep the link
 * chip: an `image/*` part whose url is a `data:image/...` URL, or relative,
 * or on this page's own origin.
 */
export function inlineImageSrc(part: ChatFilePart, origin: string = window.location.origin): string | undefined {
  if (!part.mediaType.toLowerCase().startsWith("image/") || !part.url) return undefined;
  const url = part.url.trim();
  if (DATA_IMAGE_URL.test(url)) return url;
  // Any other scheme (http:, https:, blob:, javascript:...) must resolve to this origin.
  try {
    return new URL(url, origin).origin === origin ? url : undefined;
  } catch {
    return undefined;
  }
}
