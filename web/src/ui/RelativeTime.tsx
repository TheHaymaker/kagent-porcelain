import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { fullTime, relativeTime } from "@/lib/format";

/**
 * "2 hours ago", with the exact date and time on hover and in the markup,
 * so a reader who needs the moment itself can get it.
 */
export function RelativeTime({ at }: { at: Timestamp | Date | string | undefined }) {
  if (!at) return null;
  const date = at instanceof Date ? at : typeof at === "string" ? new Date(at) : timestampDate(at);
  if (Number.isNaN(date.getTime())) return null;
  return (
    <time dateTime={date.toISOString()} title={fullTime(date)}>
      {relativeTime(date)}
    </time>
  );
}
