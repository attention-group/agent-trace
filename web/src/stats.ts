import type { Observation } from "./trace";
import type { ContextTrend } from "./trend";

/** Aggregate response of GET /api/sessions/{id}/stats (D02 local shape, wired in D05). */
export type CallCounts = {
  total: number;
  success: number;
  failed: number;
  unknown: number;
  pending: number;
};

export type DurationStats = {
  samples: number;
  meanMs?: number | null;
};

export type InputStats = {
  peak?: number | null;
  latest?: number | null;
  compactions: number;
  validPoints: number;
};

export type SessionStats = {
  calls?: CallCounts | null;
  duration?: DurationStats | null;
  input: InputStats;
  /** Log output bytes; distinct from Token counts. */
  outputBytes?: number | null;
  /** No pricing is recorded yet, so null is shown as unknown. */
  cost?: number | null;
};

export type StatsCell = { label: string; value: string };

/** Coverage of the single-session stats response: always the whole session. */
export type StatsScope = { calls: number; points: number };

export type SessionStatsResponse = SessionStats & {
  sessionKey?: string;
  projectId?: string;
  scope?: StatsScope;
  trend?: ContextTrend;
  observations?: Observation[];
  sources?: string[];
};

/**
 * Content fingerprint of the loaded session's usage points. The prop array is
 * rebuilt on every render, so compare what it actually contains: a refreshed
 * snapshot changes the fingerprint even when its point count stays the same.
 */
export function pointsVersion(points: Observation[]): string {
  return points
    .map((p) =>
      [
        p.sessionKey ?? "",
        p.projectId ?? "",
        p.at,
        p.turn,
        p.input ?? "",
        p.cached ?? "",
        p.output ?? "",
        p.window ?? "",
        p.compacted ? 1 : 0,
        p.source ?? "",
      ].join(":"),
    )
    .join("|");
}

/**
 * A successful snapshot reload can change calls or their status while every
 * usage point stays identical. Watch the snapshot responses the shared mount
 * point requests (GET /api/calls in legacy mode, GET /api/sessions/{id}/snapshot
 * in index mode) so the usage view can refetch its whole-session stats without
 * asking the shared mount point to pass an extra prop.
 */
const snapshotListeners = new Set<() => void>();
let snapshotRevision = 0;
let snapshotWatchInstalled = false;

function snapshotPath(input: RequestInfo | URL): string {
  const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  try {
    return new URL(raw, "http://agent-trace.local").pathname;
  } catch {
    return raw;
  }
}

function installSnapshotWatch() {
  if (snapshotWatchInstalled || typeof window === "undefined" || typeof window.fetch !== "function") return;
  snapshotWatchInstalled = true;
  const original = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const response = await original(input, init);
    if (!response.ok) return response;
    const path = snapshotPath(input);
    if (path !== "/api/calls" && !/^\/api\/sessions\/[^/]+\/snapshot$/.test(path)) return response;
    snapshotRevision += 1;
    for (const listener of [...snapshotListeners]) listener();
    return response;
  };
}

export function subscribeSnapshotRefresh(listener: () => void): () => void {
  installSnapshotWatch();
  snapshotListeners.add(listener);
  return () => {
    snapshotListeners.delete(listener);
  };
}

export function snapshotRefreshRevision(): number {
  return snapshotRevision;
}

export function statsScopeLabel(scope?: StatsScope): string {
  if (!scope) return "统计范围：整段会话";
  return `统计范围：整段会话 · ${scope.calls} 次调用 · ${scope.points} 个用量点`;
}

export function inputSummary(points: Observation[]): InputStats {
  let peak: number | null = null;
  let latest: number | null = null;
  let compactions = 0;
  let validPoints = 0;
  for (const p of points) {
    if (p.compacted) {
      compactions++;
      continue;
    }
    if (p.input == null || p.input < 0) continue;
    validPoints++;
    peak = peak == null ? p.input : Math.max(peak, p.input);
    latest = p.input;
  }
  return { peak, latest, compactions, validPoints };
}

/** Whole-session token metrics from the selected session's points. */
export function statsFromPoints(points: Observation[]): SessionStats {
  return {
    calls: null,
    duration: null,
    input: inputSummary(points),
    outputBytes: null,
    cost: null,
  };
}

export const fmtMs = (ms?: number | null) =>
  ms == null ? "未知" : ms < 1000 ? Math.round(ms) + " ms" : (ms / 1000).toFixed(2) + " s";

const num = (n: number) => n.toLocaleString("en-US");

export function statsCells(stats: SessionStats): StatsCell[] {
  const { calls, duration, input, outputBytes, cost } = stats;
  return [
    { label: "输入峰值", value: input.peak == null ? "未知" : num(input.peak) + " Token" },
    { label: "最近输入", value: input.latest == null ? "未知" : num(input.latest) + " Token" },
    { label: "压缩次数", value: input.compactions + " 次" },
    { label: "有效点数", value: String(input.validPoints) },
    {
      label: "调用状态",
      value: calls
        ? `成功 ${calls.success} · 失败 ${calls.failed} · 未知 ${calls.unknown} · 未完成 ${calls.pending}`
        : "未知",
    },
    {
      label: "有效耗时样本",
      value: duration
        ? `${duration.samples} 项` + (duration.meanMs == null ? "" : " · 平均 " + fmtMs(duration.meanMs))
        : "未知",
    },
    { label: "输出字节", value: outputBytes == null ? "未知" : num(outputBytes) + " 字节" },
    { label: "费用", value: cost == null ? "未知" : "¥" + cost.toFixed(2) },
  ];
}
