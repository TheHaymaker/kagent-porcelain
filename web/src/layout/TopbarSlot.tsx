/**
 * Phone layouts (plan item P2.19). On a phone the shell shows a top bar in
 * place of the rail, and a page may put one short thing in it: the budget
 * pill on New goal, the waiting count on Approvals.
 *
 * The bar is found by its class, so the shell did not have to change. A
 * page that is not inside the shell, or is shown at desktop width, has no
 * bar and gets `fallback` drawn in place.
 */
import {
  useEffect,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

/** The same width at which the shell swaps its rail for the top bar. */
const PHONE = "(max-width: 760px)";

export function usePhone(): boolean {
  return useSyncExternalStore(
    (onChange) => {
      const list = window.matchMedia?.(PHONE);
      list?.addEventListener("change", onChange);
      return () => list?.removeEventListener("change", onChange);
    },
    () => window.matchMedia?.(PHONE).matches ?? false,
    () => false,
  );
}

export function TopbarSlot({
  children,
  fallback = null,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const phone = usePhone();
  const [bar, setBar] = useState<Element | null>(null);
  // The shell draws its bar in the same pass as the page, so look once both are in the document.
  useEffect(() => {
    setBar(phone ? document.querySelector(".topbar .topbar-right") : null);
  }, [phone]);
  if (!phone) return fallback;
  if (!bar) return null;
  return createPortal(<div className="topbar-slot">{children}</div>, bar);
}
