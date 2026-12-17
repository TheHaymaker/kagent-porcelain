import { sortedKeys } from "@/api/sameValue";

/**
 * Structured data shown as text. Never parsed as HTML. Keys are sorted, so
 * the same content always prints the same way: a Struct read from the
 * server comes in a new key order on every response.
 */
export function JsonView({ value, label }: { value: unknown; label?: string }) {
  let text: string;
  try {
    text = typeof value === "string" ? value : JSON.stringify(sortedKeys(value), null, 2);
  } catch {
    text = String(value);
  }
  return (
    <pre className="json" aria-label={label} tabIndex={0}>
      {text}
    </pre>
  );
}
