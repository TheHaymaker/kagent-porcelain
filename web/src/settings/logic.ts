import { StartRole, type AutonomyTile, type ModelChoice } from "@/gen/workbench/v1/settings_pb";

export const START_CHOICES: { role: StartRole; label: string }[] = [
  { role: StartRole.MEMBERS, label: "Any member" },
  { role: StartRole.MAINTAINERS, label: "Maintainers" },
  { role: StartRole.PLATFORM, label: "Platform engineers only" },
];

/** How many bots are set above level, given the tiles in order, loosest last. */
export function botsAbove(tiles: AutonomyTile[], level: string): number {
  const at = tiles.findIndex((t) => t.level === level);
  if (at < 0) return 0;
  return tiles.slice(at + 1).reduce((n, t) => n + t.bots, 0);
}

export function botsLabel(n: number): string {
  return n === 0 ? "No bots" : n === 1 ? "1 bot" : `${n} bots`;
}

/**
 * The allowed models to save after ticking or unticking one: the names
 * allowed afterwards, or none when that is the whole list again (the
 * server's "no narrowing"). The default always stays allowed.
 */
export function toggledModels(models: ModelChoice[], name: string, on: boolean): string[] {
  const next = models.filter((m) => m.isDefault || (m.name === name ? on : m.allowed)).map((m) => m.name);
  return next.length === models.length ? [] : next;
}
