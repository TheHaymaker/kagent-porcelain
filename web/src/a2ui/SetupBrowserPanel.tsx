/**
 * The setup browser panel (integration setup agent, ADR 0022, phase 2): a
 * picture-in-picture view of the browser Workbench runs for this setup.
 * The person sees the real page, its real host and whether it is HTTPS,
 * who is driving and what Workbench asks of them. Their mouse, wheel, keys
 * and pastes reach the page only on their turn: when Workbench hands it to
 * them (to sign in or press Create) or when they take control. Frames and
 * input pass through the Workbench server; nothing typed is kept.
 */
import { useCallback, useEffect, useRef, useState, type ClipboardEvent, type CompositionEvent, type FormEvent, type KeyboardEvent, type MouseEvent, type PointerEvent, type WheelEvent } from "react";
import { Code, ConnectError } from "@connectrpc/connect";
import { Lock, LockOpen, Maximize2, Minimize2, PanelRightClose, PanelRightOpen } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError, isAbort } from "@/api/errors";
import { SetupBrowserDriver, type SetupBrowserInput, type SetupBrowserState } from "@/gen/workbench/v1/integrations_pb";
import { Badge } from "@/ui/Badge";
import { Button } from "@/ui/Button";

/** How long to wait before watching again after the stream drops. */
export const RECONNECT_MS = 2000;
/** Mouse moves are sent at most this often (about 30 a second). */
export const MOVE_MS = 33;
/** A paste is cut to what the browser takes in one go. */
const MAX_PASTE_BYTES = 4096;
/**
 * What the hidden typing box holds between edits, so a phone keyboard's
 * backspace still has something to delete (and so still tells us).
 */
const IME_REST = " ";

type Frame = { url: string; width: number; height: number };
type Layout = "float" | "docked" | "expanded";
type InputFields = Omit<SetupBrowserInput, "$typeName" | "$unknown">;

/** The modifier bits the browser takes: Alt=1, Ctrl=2, Meta=4, Shift=8. */
export function modifierBits(e: { altKey: boolean; ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): number {
  return (e.altKey ? 1 : 0) | (e.ctrlKey ? 2 : 0) | (e.metaKey ? 4 : 0) | (e.shiftKey ? 8 : 0);
}

/**
 * Where a point on the drawn frame falls on the page, in the page's own
 * pixels. The frame is drawn with object-fit: contain, so when the box's
 * shape differs from the page's (a 3:2 box around a 16:10 page, or a tall
 * phone screen) the picture is letterboxed: it fills the box one way and is
 * centred the other. Points are mapped against the picture, not the box,
 * so a tap lands where the person sees it; points on the bars stay on the
 * page's nearest edge.
 */
export function pagePoint(clientX: number, clientY: number, rect: { left: number; top: number; width: number; height: number }, frame: { width: number; height: number }) {
  if (rect.width <= 0 || rect.height <= 0 || frame.width <= 0 || frame.height <= 0) return { x: 0, y: 0 };
  const scale = Math.min(rect.width / frame.width, rect.height / frame.height);
  const left = rect.left + (rect.width - frame.width * scale) / 2;
  const top = rect.top + (rect.height - frame.height * scale) / 2;
  const clamp = (v: number, max: number) => Math.min(Math.max(v, 0), max);
  return {
    x: clamp((clientX - left) / scale, frame.width),
    y: clamp((clientY - top) / scale, frame.height),
  };
}

/** Cuts text to at most max UTF-8 bytes without splitting a character. */
export function cutUtf8(text: string, max: number): string {
  const enc = new TextEncoder();
  if (enc.encode(text).length <= max) return text;
  let out = "";
  let n = 0;
  for (const ch of text) {
    const len = enc.encode(ch).length;
    if (n + len > max) break;
    out += ch;
    n += len;
  }
  return out;
}

const BUTTONS = ["left", "middle", "right"];

export function SetupBrowserPanel({ setupId, onStop, onEnded }: { setupId: string; onStop: () => void; onEnded: () => void }) {
  const [state, setState] = useState<SetupBrowserState>();
  const [frame, setFrame] = useState<Frame>();
  const [connecting, setConnecting] = useState(true);
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [layout, setLayout] = useState<Layout>("float");
  const [attempt, setAttempt] = useState(0);
  const [offset, setOffset] = useState({ x: 0, y: 0 });
  const frameRef = useRef<Frame | undefined>(undefined);
  const screenRef = useRef<HTMLDivElement>(null);
  // Phone keyboards (and tools that type for someone) send text, not key
  // presses, and only to a box that takes text. This hidden box is where
  // the person's typing lands; what arrives is passed on and the box reset.
  const imeRef = useRef<HTMLTextAreaElement>(null);
  const onEndedRef = useRef(onEnded);
  // Whether the browser has answered yet: until it has, "not ready" is
  // the pod still starting, not something to show.
  const answeredRef = useRef(false);
  onEndedRef.current = onEnded;

  // Watch the browser: state and frames, reconnecting while the run lives.
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let over = false;
    let starting = false;
    setConnecting(true);
    void (async () => {
      try {
        for await (const res of api.integrations.watchSetupBrowser({ id: setupId }, { signal: controller.signal })) {
          setConnecting(false);
          setError(undefined);
          const ev = res.event;
          if (ev.case === "state") {
            answeredRef.current = true;
            setState(ev.value);
            if (ev.value.ended) over = true;
          } else if (ev.case === "frame") {
            const f = ev.value;
            const url = URL.createObjectURL(new Blob([f.jpeg as BlobPart], { type: "image/jpeg" }));
            const old = frameRef.current;
            frameRef.current = { url, width: f.width, height: f.height };
            setFrame(frameRef.current);
            if (old) URL.revokeObjectURL(old.url);
          }
        }
        // The stream ends cleanly once the browser has gone.
        over = true;
      } catch (err) {
        if (controller.signal.aborted || isAbort(err)) return;
        const code = ConnectError.from(err).code;
        if (code === Code.FailedPrecondition) over = true;
        else if (code === Code.Unavailable && !answeredRef.current) starting = true;
        else setError(friendlyError(err));
      }
      if (controller.signal.aborted) return;
      setConnecting(starting);
      if (over) {
        onEndedRef.current();
        return;
      }
      timer = setTimeout(() => setAttempt((n) => n + 1), RECONNECT_MS);
    })();
    return () => {
      controller.abort();
      if (timer) clearTimeout(timer);
    };
  }, [setupId, attempt]);

  // Let go of the last frame when the panel closes.
  useEffect(
    () => () => {
      if (frameRef.current) URL.revokeObjectURL(frameRef.current.url);
      frameRef.current = undefined;
    },
    [],
  );

  const yourTurn = state?.driver === SetupBrowserDriver.PERSON && !state.ended;

  // Input goes out one event at a time, in order.
  const queue = useRef<Promise<void>>(Promise.resolve());
  const send = useCallback(
    (input: Partial<InputFields>) => {
      queue.current = queue.current.then(async () => {
        try {
          await api.integrations.sendSetupBrowserInput({ id: setupId, input });
        } catch (err) {
          // Not their turn any more: the next state says whose it is.
          if (ConnectError.from(err).code !== Code.FailedPrecondition) setError(friendlyError(err));
        }
      });
    },
    [setupId],
  );

  // Mouse moves are throttled: the latest one is sent at most every MOVE_MS.
  const lastMove = useRef(0);
  const pendingMove = useRef<Partial<InputFields> | undefined>(undefined);
  const moveTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(moveTimer.current), []);
  const flushMove = useCallback(() => {
    moveTimer.current = undefined;
    const m = pendingMove.current;
    pendingMove.current = undefined;
    if (!m) return;
    lastMove.current = Date.now();
    send(m);
  }, [send]);

  /** Puts the person's typing on the page: the hidden box if there is one. */
  function focusScreen() {
    const ime = imeRef.current;
    if (ime) {
      ime.focus({ preventScroll: true });
      resetIme();
    } else screenRef.current?.focus();
  }

  function resetIme() {
    const ime = imeRef.current;
    if (!ime) return;
    ime.value = IME_REST;
    ime.setSelectionRange(IME_REST.length, IME_REST.length);
  }

  function pressKey(key: string, code: string, keyCode: number, text = "") {
    send({ kind: "key", type: "down", key, code, keyCode, text, modifiers: 0 });
    send({ kind: "key", type: "up", key, code, keyCode, text: "", modifiers: 0 });
  }

  function onImeInput(e: FormEvent<HTMLTextAreaElement>) {
    if (!yourTurn) {
      resetIme();
      return;
    }
    const ne = e.nativeEvent as InputEvent;
    switch (ne.inputType) {
      case "insertCompositionText":
        // A word still being composed: it comes whole at compositionend.
        return;
      case "insertLineBreak":
      case "insertParagraph":
        pressKey("Enter", "Enter", 13, "\r");
        break;
      case "deleteContentBackward":
        pressKey("Backspace", "Backspace", 8);
        break;
      case "deleteContentForward":
        pressKey("Delete", "Delete", 46);
        break;
      default: {
        const text = ne.data ?? "";
        if (text) send({ kind: "text", text: cutUtf8(text, MAX_PASTE_BYTES) });
      }
    }
    resetIme();
  }

  function onImeCompositionEnd(e: CompositionEvent<HTMLTextAreaElement>) {
    if (yourTurn && e.data) send({ kind: "text", text: cutUtf8(e.data, MAX_PASTE_BYTES) });
    resetIme();
  }

  function point(e: { clientX: number; clientY: number }) {
    const el = screenRef.current;
    const f = frameRef.current;
    if (!el || !f) return undefined;
    return pagePoint(e.clientX, e.clientY, el.getBoundingClientRect(), f);
  }

  function onPointerDown(e: PointerEvent<HTMLDivElement>) {
    if (!yourTurn) return;
    const p = point(e);
    if (!p) return;
    focusScreen();
    // A move waiting to go would land after the press.
    if (moveTimer.current) {
      clearTimeout(moveTimer.current);
      flushMove();
    }
    send({ kind: "mouse", type: "down", x: p.x, y: p.y, button: BUTTONS[e.button] ?? "left", clicks: Math.max(1, Math.min(e.detail || 1, 3)), modifiers: modifierBits(e) });
  }

  function onPointerUp(e: PointerEvent<HTMLDivElement>) {
    if (!yourTurn) return;
    const p = point(e);
    if (!p) return;
    send({ kind: "mouse", type: "up", x: p.x, y: p.y, button: BUTTONS[e.button] ?? "left", clicks: Math.max(1, Math.min(e.detail || 1, 3)), modifiers: modifierBits(e) });
  }

  function onPointerMove(e: PointerEvent<HTMLDivElement>) {
    if (!yourTurn) return;
    const p = point(e);
    if (!p) return;
    pendingMove.current = { kind: "mouse", type: "move", x: p.x, y: p.y, modifiers: modifierBits(e) };
    const wait = MOVE_MS - (Date.now() - lastMove.current);
    if (wait <= 0) flushMove();
    else moveTimer.current ??= setTimeout(flushMove, wait);
  }

  function onWheel(e: WheelEvent<HTMLDivElement>) {
    if (!yourTurn) return;
    const p = point(e);
    if (!p) return;
    const clamp = (v: number) => Math.max(-5000, Math.min(5000, v));
    send({ kind: "wheel", x: p.x, y: p.y, dx: clamp(e.deltaX), dy: clamp(e.deltaY), modifiers: modifierBits(e) });
  }

  function onKey(e: KeyboardEvent<HTMLDivElement>, type: "down" | "up") {
    if (!yourTurn) return;
    // A phone keyboard's key, or one mid-word: what it types arrives as
    // text in the hidden box instead.
    if (e.key === "Unidentified" || e.keyCode === 229 || e.nativeEvent.isComposing) return;
    // Paste is the browser's own: it arrives as text below.
    if (type === "down" && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "v") return;
    e.preventDefault();
    const printable = e.key.length === 1 && !e.ctrlKey && !e.metaKey;
    send({
      kind: "key",
      type,
      key: e.key.slice(0, 32),
      code: e.code.slice(0, 32),
      keyCode: e.keyCode > 0 && e.keyCode < 256 ? e.keyCode : 0,
      text: type === "down" ? (printable ? e.key : e.key === "Enter" ? "\r" : "") : "",
      modifiers: modifierBits(e),
    });
  }

  function onPaste(e: ClipboardEvent<HTMLDivElement>) {
    if (!yourTurn) return;
    e.preventDefault();
    const text = cutUtf8(e.clipboardData.getData("text/plain"), MAX_PASTE_BYTES);
    if (text) send({ kind: "text", text });
  }

  async function control(take: boolean) {
    setBusy(true);
    setError(undefined);
    try {
      const res = await api.integrations.setSetupBrowserControl({ id: setupId, take });
      if (res.state) setState(res.state);
      if (take) focusScreen();
    } catch (err) {
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  }

  // The floating panel moves by its header.
  const drag = useRef<{ x: number; y: number; ox: number; oy: number } | undefined>(undefined);
  function onHeadDown(e: PointerEvent<HTMLDivElement>) {
    if (layout !== "float" || (e.target as HTMLElement).closest("button")) return;
    drag.current = { x: e.clientX, y: e.clientY, ox: offset.x, oy: offset.y };
    (e.currentTarget as HTMLElement).setPointerCapture?.(e.pointerId);
  }
  function onHeadMove(e: PointerEvent<HTMLDivElement>) {
    const d = drag.current;
    if (!d) return;
    setOffset({ x: d.ox + e.clientX - d.x, y: d.oy + e.clientY - d.y });
  }
  function onHeadUp() {
    drag.current = undefined;
  }

  const host = state?.host || "";
  const style = layout === "float" ? { transform: `translate(${offset.x}px, ${offset.y}px)` } : undefined;

  return (
    <section className={`a2-browser layout-${layout}`} style={style} aria-label="Setup browser">
      <div className="a2-browser-head" onPointerDown={onHeadDown} onPointerMove={onHeadMove} onPointerUp={onHeadUp}>
        <span className={`a2-browser-host ${state?.secure ? "secure" : "insecure"}`} title={state?.url}>
          {state?.secure ? <Lock size={14} aria-label="HTTPS" /> : <LockOpen size={14} aria-label="Not HTTPS" />}
          <span>{host || "Opening…"}</span>
        </span>
        {state && <Badge tone={yourTurn ? "accent" : "neutral"}>{yourTurn ? "Your turn" : state.ended ? "Closed" : "Workbench"}</Badge>}
        <span className="a2-browser-tools">
          <button
            type="button"
            className="a2-browser-icon"
            onClick={() => setLayout(layout === "expanded" ? "float" : "expanded")}
            aria-label={layout === "expanded" ? "Make smaller" : "Make larger"}
          >
            {layout === "expanded" ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
          </button>
          <button
            type="button"
            className="a2-browser-icon"
            onClick={() => {
              setOffset({ x: 0, y: 0 });
              setLayout(layout === "docked" ? "float" : "docked");
            }}
            aria-label={layout === "docked" ? "Float the browser" : "Put the browser in the card"}
          >
            {layout === "docked" ? <PanelRightOpen size={14} /> : <PanelRightClose size={14} />}
          </button>
        </span>
      </div>
      {state?.prompt && (
        <p className="a2-browser-prompt" aria-live="polite">
          {state.prompt}
        </p>
      )}
      {state?.blocked && (
        <p className="a2-error" role="alert">
          Workbench didn't open {state.blocked}: the setup browser only goes to GitLab and your sign-in pages.
        </p>
      )}
      {/* The page is a remote screen: it takes the mouse and keys as they come, on the person's turn. */}
      {/* eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions */}
      <div
        ref={screenRef}
        className={`a2-browser-screen ${yourTurn ? "live" : "watching"}`}
        tabIndex={yourTurn ? 0 : -1}
        role="application"
        aria-label={yourTurn ? `The page on ${host}. Click and type here.` : `The page on ${host}. Workbench is working.`}
        onPointerDown={onPointerDown}
        onPointerUp={onPointerUp}
        onPointerMove={onPointerMove}
        onWheel={onWheel}
        onKeyDown={(e) => onKey(e, "down")}
        onKeyUp={(e) => onKey(e, "up")}
        onPaste={onPaste}
        onContextMenu={(e: MouseEvent) => yourTurn && e.preventDefault()}
      >
        {yourTurn && (
          <textarea
            ref={imeRef}
            className="a2-browser-ime"
            aria-label={`Type into the page on ${host}`}
            tabIndex={-1}
            autoCapitalize="off"
            autoComplete="off"
            autoCorrect="off"
            spellCheck={false}
            defaultValue={IME_REST}
            onInput={onImeInput}
            onCompositionEnd={onImeCompositionEnd}
          />
        )}
        {frame ? (
          <img src={frame.url} width={frame.width} height={frame.height} alt={state?.title || "The setup browser's page"} draggable={false} />
        ) : (
          <p className="muted small a2-browser-wait">{connecting ? "Opening the setup browser…" : "Waiting for the page…"}</p>
        )}
      </div>
      {error && (
        <p className="a2-error" role="alert">
          {error}
        </p>
      )}
      <div className="a2-browser-actions">
        {state && !state.ended && (
          yourTurn ? (
            <Button variant="ghost" onClick={() => void control(false)} disabled={busy}>
              Hand back
            </Button>
          ) : (
            <Button variant="ghost" onClick={() => void control(true)} disabled={busy}>
              Take control
            </Button>
          )
        )}
        <Button variant="ghost" onClick={onStop} disabled={busy}>
          Stop
        </Button>
      </div>
    </section>
  );
}
