import { useState } from "react";
import { Field, Select, TextInput } from "@/ui/Field";

export const FREQUENCIES = [
  { value: "daily", label: "Every day" },
  { value: "weekdays", label: "Every weekday" },
  { value: "weekly", label: "Every week" },
  { value: "monthly", label: "On the 1st of every month" },
];
export const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const CUSTOM = "custom";

/** Plain-language choices become a cron expression; the server owns scheduling. */
export function toCron(frequency: string, time: string, weekday: number): string {
  const [h = "9", m = "0"] = time.split(":");
  const hour = Number(h);
  const minute = Number(m);
  switch (frequency) {
    case "weekdays":
      return `${minute} ${hour} * * 1-5`;
    case "weekly":
      return `${minute} ${hour} * * ${weekday}`;
    case "monthly":
      return `${minute} ${hour} 1 * *`;
    default:
      return `${minute} ${hour} * * *`;
  }
}

/** The plain-language choices behind a cron expression, when toCron could have made it. */
export function fromCron(cron: string): { frequency: string; time: string; weekday: number } | undefined {
  const parts = cron.trim().split(/\s+/);
  if (parts.length !== 5) return undefined;
  const [minute, hour, dom, month, dow] = parts as [string, string, string, string, string];
  if (!/^\d{1,2}$/.test(minute) || !/^\d{1,2}$/.test(hour) || Number(minute) > 59 || Number(hour) > 23 || month !== "*") return undefined;
  const time = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
  if (dom === "*" && dow === "*") return { frequency: "daily", time, weekday: 1 };
  if (dom === "*" && dow === "1-5") return { frequency: "weekdays", time, weekday: 1 };
  if (dom === "*" && /^[0-6]$/.test(dow)) return { frequency: "weekly", time, weekday: Number(dow) };
  if (dom === "1" && dow === "*") return { frequency: "monthly", time, weekday: 1 };
  return undefined;
}

/**
 * When something runs, in plain words: how often, which day and what time
 * (T5-33). The New schedule dialog and a workflow's schedule trigger share
 * it. "Custom (cron)" is offered to engineers, and to anyone whose schedule
 * the plain choices can't show.
 */
export function CronPicker({ value, onChange, timeZone, allowCustom = false }: { value: string; onChange: (cron: string) => void; timeZone?: string; allowCustom?: boolean }) {
  const parsed = fromCron(value);
  const [custom, setCustom] = useState(false);
  const raw = custom || !parsed;
  const p = parsed ?? { frequency: "weekly", time: "09:00", weekday: 1 };
  return (
    <>
      <div className="form-row">
        <Field label="How often">
          {(id) => (
            <Select
              id={id}
              value={raw ? CUSTOM : p.frequency}
              onChange={(e) => {
                const f = e.target.value;
                setCustom(f === CUSTOM);
                if (f !== CUSTOM) onChange(toCron(f, p.time, p.weekday));
              }}
            >
              {FREQUENCIES.map((f) => (
                <option key={f.value} value={f.value}>
                  {f.label}
                </option>
              ))}
              {(allowCustom || raw) && <option value={CUSTOM}>Custom (cron)</option>}
            </Select>
          )}
        </Field>
        {!raw && p.frequency === "weekly" && (
          <Field label="On">
            {(id) => (
              <Select id={id} value={p.weekday} onChange={(e) => onChange(toCron("weekly", p.time, Number(e.target.value)))}>
                {DAYS.map((d, i) => (
                  <option key={d} value={i}>
                    {d}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        {!raw && (
          <Field label="At" hint={timeZone}>
            {(id, hintId) => <TextInput id={id} type="time" value={p.time} onChange={(e) => onChange(toCron(p.frequency, e.target.value, p.weekday))} aria-describedby={hintId} />}
          </Field>
        )}
      </div>
      {raw && (
        <Field label="Cron expression" hint={`Five fields: minute, hour, day of month, month, day of week. 0 9 * * 1 is Mondays at 09:00${timeZone ? `, ${timeZone}` : ""}.`}>
          {(id, hintId) => <TextInput id={id} aria-describedby={hintId} className="mono" value={value} onChange={(e) => onChange(e.target.value)} />}
        </Field>
      )}
    </>
  );
}
