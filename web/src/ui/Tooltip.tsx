import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Info } from "lucide-react";

/**
 * A short explanation beside a control. It shows while the pointer is over
 * the control or the control has keyboard focus (not after a click, so it
 * doesn't stay over what the person moves on to), stays while the pointer
 * moves onto it, and Escape hides it. The control names the text with
 * aria-describedby, so a screen reader reads it too: the render prop gets
 * the id to put there, and `toggle` for a control that pins it open on a
 * tap, where there is no hover.
 *
 * `below` puts it under the control instead of over it, for controls at the
 * top of a page. `block` makes it as wide as the control, for the rail,
 * which scrolls and so cuts off anything wider than itself. `align` lines it
 * up with the control's left ("start") or right ("end") edge instead of centring
 * it, for a control near the side of a narrow box, such as a board card or a
 * toolbar at the edge of the screen.
 */
export function Tooltip({
  text,
  children,
  below = false,
  block = false,
  align = "center",
  className,
}: {
  text: string;
  children: (describedBy: string, toggle: () => void) => ReactNode;
  below?: boolean;
  block?: boolean;
  align?: "center" | "start" | "end";
  className?: string;
}) {
  const id = useId();
  const wrap = useRef<HTMLSpanElement>(null);
  // "auto" follows hover and focus; "on" is pinned by a tap; "off" is hidden with Escape.
  const [state, setState] = useState<"auto" | "on" | "off">("auto");
  // Escape hides it whether the pointer or the keyboard opened it, without moving either.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = wrap.current;
      if (e.key === "Escape" && el && (el.matches(":hover") || el.contains(document.activeElement))) setState("off");
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
  const classes = ["tip-wrap", below && "tip-below", block && "tip-block", align !== "center" && `tip-${align}`, state === "on" && "tip-on", state === "off" && "tip-off", className];
  return (
    <span
      ref={wrap}
      className={classes.filter(Boolean).join(" ")}
      onMouseLeave={() => setState("auto")}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) setState("auto");
      }}
    >
      {children(id, () => setState((s) => (s === "on" ? "off" : "on")))}
      <span id={id} role="tooltip" className="tip">
        {text}
      </span>
    </span>
  );
}

/** A small (i) button that shows a tooltip, for a word on the page that needs explaining. */
export function InfoHint({
  label,
  text,
  below = false,
  align = "center",
  className,
}: {
  label: string;
  text: string;
  below?: boolean;
  align?: "center" | "start" | "end";
  className?: string;
}) {
  return (
    <Tooltip text={text} below={below} align={align} className={className}>
      {(id, toggle) => (
        <button type="button" className="info-hint" aria-label={label} aria-describedby={id} onClick={toggle}>
          <Info size={14} aria-hidden />
        </button>
      )}
    </Tooltip>
  );
}
