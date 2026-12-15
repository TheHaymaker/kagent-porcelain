import { useState } from "react";
import { Button } from "@/ui/Button";
import { key, rank, type ServerOptions } from "./logic";

/**
 * Picks a bot's tools from what its crew was granted (ADR 0020 section 4).
 * A tool its autonomy level may not hold is shown but cannot be ticked, and
 * a tool the crew may not use can only be taken away. On a server the crew
 * was granted whole, other tools can be added by name.
 */
export function ToolPicker({
  options,
  selected,
  onChange,
  autonomy,
  onAddTool,
}: {
  options: ServerOptions[];
  selected: ReadonlySet<string>;
  onChange: (next: Set<string>) => void;
  autonomy: string;
  onAddTool?: (server: string, tool: string) => void;
}) {
  const toggle = (k: string, on: boolean) => {
    const next = new Set(selected);
    if (on) next.add(k);
    else next.delete(k);
    onChange(next);
  };
  return (
    <fieldset className="tool-picker">
      <legend>Tools</legend>
      {options.length === 0 && <p className="muted small">The crew has no tools granted, so its bots may use none. A platform engineer adds tools on the crew's page.</p>}
      {options.map((s) => (
        <div key={s.server} className="tool-picker-server">
          <p className="grant-server">
            {s.server}
            {s.whole && <span className="muted small"> · every tool granted to the crew</span>}
          </p>
          <div className="tool-picker-tools">
            {s.tools.map((t) => {
              const k = key(s.server, t.tool);
              const on = selected.has(k);
              const tooHigh = !!t.needs && rank(t.needs) > rank(autonomy);
              const needs = t.needs ?? "";
              const why = !t.granted ? "not granted to the crew" : tooHigh ? `needs the ${needs.charAt(0).toUpperCase()}${needs.slice(1)} level` : "";
              return (
                <label key={k} title={why || undefined}>
                  <input type="checkbox" checked={on} disabled={!on && (!t.granted || tooHigh)} onChange={(e) => toggle(k, e.target.checked)} />
                  <code>{t.tool}</code>
                  {why && <span className="muted small">({why})</span>}
                </label>
              );
            })}
          </div>
          {s.whole && onAddTool && <AddTool server={s.server} onAdd={(tool) => onAddTool(s.server, tool)} />}
        </div>
      ))}
      <p className="small muted">No bot may merge, approve, deploy, change access or delete, whatever its crew was granted.</p>
    </fieldset>
  );
}

function AddTool({ server, onAdd }: { server: string; onAdd: (tool: string) => void }) {
  const [tool, setTool] = useState("");
  const add = () => {
    const t = tool.trim();
    if (/^[a-z][a-z0-9_]*$/.test(t)) {
      onAdd(t);
      setTool("");
    }
  };
  return (
    <div className="form-row">
      <input
        className="input"
        aria-label={`Another ${server} tool`}
        placeholder="another_tool_name"
        value={tool}
        onChange={(e) => setTool(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            add();
          }
        }}
      />
      <Button size="sm" variant="ghost" onClick={add}>
        Add
      </Button>
    </div>
  );
}
