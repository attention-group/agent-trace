import type { Observation } from "./trace";

/** A point is valid when it reports a measured input; compaction markers are not samples. */
export const isValidPoint = (p: Observation) => !p.compacted && p.input != null;

export const validPoints = (points: Observation[]) => points.filter(isValidPoint).length;

/** Origins of valid points, in first-seen order. Mirror reports list both origins. */
export function usageSources(points: Observation[]): string[] {
  const seen = new Set<string>();
  for (const p of points) {
    if (!isValidPoint(p)) continue;
    for (const s of (p.source ?? "").split("+")) {
      if (s) seen.add(s);
    }
  }
  return [...seen];
}

export const fmtSources = (sources: string[]) => (sources.length ? sources.join(" + ") : "未知");

export const fmtSource = (p: Observation) =>
  p.source ? p.source.split("+").join(" + ") : "未知";
