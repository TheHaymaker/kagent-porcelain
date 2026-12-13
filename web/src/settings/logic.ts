import { StartRole, type AutonomyTile } from "@/gen/workbench/v1/settings_pb";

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
