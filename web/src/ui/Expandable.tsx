import { useId, useState, type ReactNode } from "react";
import { ChevronRight } from "lucide-react";

/**
 * One expandable row for every screen (P2.23): a full-width button with a
 * chevron that shows or hides its detail. Controlled with `open`/`onToggle`,
 * or left to itself with `defaultOpen`.
 */
export function Expandable({
  summary,
  children,
  open,
  defaultOpen = false,
  onToggle,
  className,
}: {
  summary: ReactNode;
  children: ReactNode;
  open?: boolean;
  defaultOpen?: boolean;
  onToggle?: (open: boolean) => void;
  className?: string;
}) {
  const [own, setOwn] = useState(defaultOpen);
  const isOpen = open ?? own;
  const id = useId();
  return (
    <div className={["expandable", isOpen ? "is-open" : "", className].filter(Boolean).join(" ")}>
      <button
        type="button"
        className="expandable-summary"
        aria-expanded={isOpen}
        aria-controls={id}
        onClick={() => {
          setOwn(!isOpen);
          onToggle?.(!isOpen);
        }}
      >
        <ChevronRight size={16} className="chev" aria-hidden />
        <span className="expandable-title">{summary}</span>
      </button>
      <div id={id} className="expandable-body" hidden={!isOpen}>
        {children}
      </div>
    </div>
  );
}
