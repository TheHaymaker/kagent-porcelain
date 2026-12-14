import { useRef, type KeyboardEvent, type ReactNode } from "react";

export interface Tile<T extends string> {
  id: T;
  title: string;
  description: ReactNode;
  /** Why it cannot be chosen; the tile is shown but disabled. */
  disabledReason?: string;
}

/**
 * A radio group drawn as tiles (the autonomy dial). Arrow keys move between
 * the tiles that can be chosen, as in a native radio group.
 */
export function RadioTiles<T extends string>({
  label,
  tiles,
  value,
  onChange,
  readOnly,
}: {
  label: string;
  tiles: Tile<T>[];
  value: T;
  onChange: (id: T) => void;
  /** Shown, but nothing can be picked: the person may not change it. */
  readOnly?: boolean;
}) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const enabled = tiles.map((t, i) => (!t.disabledReason && !readOnly ? i : -1)).filter((i) => i >= 0);
  const move = (e: KeyboardEvent, from: number) => {
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    if (!step || enabled.length === 0) return;
    e.preventDefault();
    const at = enabled.indexOf(from);
    const next = enabled[(at + step + enabled.length) % enabled.length]!;
    refs.current[next]?.focus();
    onChange(tiles[next]!.id);
  };
  const focusable = tiles.some((t) => t.id === value) ? value : tiles[enabled[0] ?? 0]?.id;
  return (
    <div role="radiogroup" aria-label={label} aria-readonly={readOnly || undefined} className="tiles">
      {tiles.map((t, i) => {
        const on = t.id === value;
        const off = !!t.disabledReason || !!readOnly;
        return (
          <button
            key={t.id}
            ref={(el) => {
              refs.current[i] = el;
            }}
            type="button"
            role="radio"
            aria-checked={on}
            aria-disabled={off || undefined}
            tabIndex={t.id === focusable ? 0 : -1}
            className="tile"
            title={t.disabledReason}
            onClick={() => !off && onChange(t.id)}
            onKeyDown={(e) => move(e, i)}
          >
            <strong>{t.title}</strong>
            <span>{t.description}</span>
            {t.disabledReason && <span className="tile-note">{t.disabledReason}</span>}
          </button>
        );
      })}
    </div>
  );
}
