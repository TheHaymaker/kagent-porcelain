/**
 * An image in the chat (P0.14): drawn inline, a tap to see it enlarged.
 * Used for image file parts and for what the Designer's image tool made.
 */
import { useEffect, useRef, useState } from "react";
import { Code, ConnectError } from "@connectrpc/connect";
import { api } from "@/api/clients";
import { isAbort } from "@/api/errors";
import type { DesignerImage as DesignerImageResult } from "@/conversation/images";
import { Dialog } from "@/ui/Dialog";
import { Spinner } from "@/ui/Spinner";

export function ChatImage({ src, alt }: { src: string; alt: string }) {
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const wasOpen = useRef(false);
  // Focus goes back to the image once the dialog has closed (its effect runs first).
  useEffect(() => {
    if (wasOpen.current && !open) button.current?.focus();
    wasOpen.current = open;
  }, [open]);
  const label = alt || "image";
  return (
    <>
      <button ref={button} type="button" className="chat-image" aria-label={`Enlarge image: ${label}`} onClick={() => setOpen(true)}>
        <img src={src} alt={alt} />
      </button>
      <Dialog open={open} onClose={() => setOpen(false)} title="Image">
        <figure className="chat-image-full">
          <img src={src} alt={alt} />
          {alt && <figcaption>{alt}</figcaption>}
        </figure>
      </Dialog>
    </>
  );
}

type Load = { status: "loading" } | { status: "shown"; url: string; prompt: string } | { status: "error"; message: string };

/** A plain line for a failed load; never the server's own words. */
function loadError(err: unknown): string {
  const code = err instanceof ConnectError ? err.code : undefined;
  if (code === Code.NotFound || code === Code.PermissionDenied) return "This image isn't available.";
  return "This image couldn't be loaded right now.";
}

/** An image the Designer made, fetched behind sign-in with ImageService.GetImage. */
export function DesignerImage({ image }: { image: DesignerImageResult }) {
  const { imageId, mediaType, prompt } = image;
  const [load, setLoad] = useState<Load>({ status: "loading" });
  useEffect(() => {
    const abort = new AbortController();
    let url: string | undefined;
    setLoad({ status: "loading" });
    api.images
      .getImage({ imageId }, { signal: abort.signal })
      .then((res) => {
        if (abort.signal.aborted) return;
        url = URL.createObjectURL(new Blob([res.data as Uint8Array<ArrayBuffer>], { type: res.contentType || mediaType || "image/png" }));
        setLoad({ status: "shown", url, prompt: res.prompt });
      })
      .catch((err: unknown) => {
        if (abort.signal.aborted || isAbort(err)) return;
        setLoad({ status: "error", message: loadError(err) });
      });
    return () => {
      abort.abort();
      if (url) URL.revokeObjectURL(url);
    };
  }, [imageId, mediaType]);

  if (load.status === "loading") {
    return (
      <div className="chat-image-pending">
        <Spinner label="Loading image" />
      </div>
    );
  }
  if (load.status === "error") return <p className="chat-image-note">{load.message}</p>;
  return <ChatImage src={load.url} alt={prompt || load.prompt} />;
}
