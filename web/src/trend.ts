import type { Observation } from "./trace";

/** Same shape as Go contextTrend: metrics plus locations for the trend view. */
export type TrendLocation = {
  sessionKey?: string;
  turn: number;
  at: number;
  /** Zero-based position in recorded observation order; disambiguates identical timestamps. */
  index: number;
};

export type TrendStep = TrendLocation & {
  input?: number;
  /** Difference from the previous valid observed input; undefined when unknown. */
  delta?: number;
  compacted?: boolean;
};

export type CompactionTrend = TrendLocation & {
  before?: number;
  after?: number;
  /** Observed input gap across a compaction, not a cost saving. */
  delta?: number;
};

export type TrendMetrics = {
  peak?: number;
  largestIncrease?: number;
  compactions: number;
  validPoints: number;
};

export type ContextTrend = {
  metrics: TrendMetrics;
  peakAt?: TrendLocation;
  largestIncreaseAt?: TrendLocation;
  steps: TrendStep[];
  compactions: CompactionTrend[];
};

const location = (p: Observation, index: number): TrendLocation => ({
  ...(p.sessionKey ? { sessionKey: p.sessionKey } : {}),
  turn: p.turn || 0,
  at: p.at,
  index,
});

const isInput = (p: Observation) => !p.compacted && p.input != null && p.input >= 0;

/**
 * Mirrors analyzeContextTrend in context_trend.go. Observations keep their
 * recorded order; a missing input or a compaction marker never becomes a
 * sample and never moves the previous observed input. Deltas only compare two
 * valid observations and stay undefined when evidence is missing.
 */
export function analyzeContextTrend(points: Observation[]): ContextTrend {
  const result: ContextTrend = {
    metrics: { compactions: 0, validPoints: 0 },
    steps: [],
    compactions: [],
  };
  let previous: number | undefined;
  let pending: number[] = [];
  for (let index = 0; index < points.length; index++) {
    const p = points[index];
    const loc = location(p, index);
    const step: TrendStep = { ...loc, compacted: !!p.compacted };
    if (p.compacted) {
      result.metrics.compactions++;
      pending = [];
      result.compactions.push({ ...loc, before: previous });
      pending.push(result.compactions.length - 1);
      result.steps.push(step);
      continue;
    }
    if (!isInput(p)) {
      result.steps.push(step);
      continue;
    }
    const value = p.input!;
    step.input = value;
    result.metrics.validPoints++;
    if (previous != null) {
      const delta = value - previous;
      step.delta = delta;
      if (delta > 0 && (result.metrics.largestIncrease == null || delta > result.metrics.largestIncrease)) {
        result.metrics.largestIncrease = delta;
        result.largestIncreaseAt = { ...loc };
      }
    }
    if (result.metrics.peak == null || value > result.metrics.peak) {
      result.metrics.peak = value;
      result.peakAt = { ...loc };
    }
    for (const i of pending) {
      result.compactions[i].after = value;
      if (result.compactions[i].before != null) {
        result.compactions[i].delta = value - result.compactions[i].before!;
      }
    }
    pending = [];
    previous = value;
    result.steps.push(step);
  }
  return result;
}

export const sameLocation = (a?: TrendLocation, b?: TrendLocation) =>
  !!a &&
  !!b &&
  a.index === b.index &&
  a.at === b.at &&
  a.turn === b.turn &&
  (a.sessionKey ?? "") === (b.sessionKey ?? "");

export const signedDelta = (n?: number | null) => (n == null ? "未知" : (n > 0 ? "+" : "") + n.toLocaleString("en-US"));

/** Text for a compaction's observed input gap; never presented as money saved. */
export function compactionDiff(c?: CompactionTrend): string {
  if (!c || c.before == null || c.after == null || c.delta == null) return "压缩前后观测差未知";
  return (
    "压缩前 " +
    c.before.toLocaleString("en-US") +
    " → 压缩后 " +
    c.after.toLocaleString("en-US") +
    " · 观测差 " +
    signedDelta(c.delta)
  );
}
