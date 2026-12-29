import { useContext, useEffect, useMemo, useState, useSyncExternalStore, type ReactNode } from "react";
import { ChevronDown, FileDiff, Activity } from "lucide-react";
import { type FileEdit, type Call, type Observation, time, date } from "./trace";
import { fmtSource, fmtSources, usageSources } from "./usage";
import { SessionStatsCards } from "./SessionStats";
import {
  pointsVersion,
  snapshotRefreshRevision,
  statsFromPoints,
  statsScopeLabel,
  subscribeSnapshotRefresh,
  type SessionStats,
  type SessionStatsResponse,
} from "./stats";
import {
  analyzeContextTrend,
  compactionDiff,
  sameLocation,
  signedDelta,
  type ContextTrend,
  type TrendLocation,
} from "./trend";
import { TraceContext } from "./IndexStatus";
import "./review.css";

const fmt = (n?: number) => (n == null ? "—" : n.toLocaleString("en-US"));
const signed = (n?: number) => (n == null ? "—" : signedDelta(n));
const deltaText = (n?: number) => (n == null ? "未知" : signedDelta(n));
const actions = { add: "新增", update: "修改", delete: "删除", move: "移动" };

function Change({ c, file, index, onStale }: { c: Call; file: FileEdit; index: number; onStale: () => void }) {
  const [result, setResult] = useState<{ diff: string; truncated: boolean }>();
  const [error, setError] = useState(false);
  const [busy, setBusy] = useState(false);
  async function view() {
    if (result) {
      setResult(undefined);
      return;
    }
    setError(false);
    setBusy(true);
    try {
      const response = await fetch("/api/changes/" + c.id + "/" + index, {
        method: "POST",
        headers: { "X-Agent-Trace": "view-diff" },
      });
      if (response.status === 409) {
        onStale();
        return;
      }
      if (!response.ok) throw Error();
      setResult(await response.json());
    } catch {
      setError(true);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="change">
      <div className="change-head">
        <small>
          {time(c.at)} ·{" "}
          {c.ok === 1 ? "已执行" : c.ok === 0 ? "失败" : c.pending ? "待确认" : "结果未知"}
        </small>
        <span className="op">{actions[file.action]}</span>
        <strong>
          {file.path}
          {file.moveTo && " → " + file.moveTo}
        </strong>
        {file.hasDiff ? (
          <>
            <span className="plus">+{file.added}</span>
            <span className="minus">−{file.removed}</span>
            <button className="diff-link" disabled={busy} onClick={view} aria-expanded={!!result}>
              {busy ? "加载中" : result ? "收起差异" : "查看差异"}
            </button>
          </>
        ) : (
          <small>无差异正文</small>
        )}
      </div>
      {error && <p role="alert">差异不可用，请刷新会话后重试。</p>}
      {result && (
        <>
          <pre className="patch">
            {result.diff.split("\n").map((line, i) => (
              <span
                className={
                  line.startsWith("+")
                    ? "insert"
                    : line.startsWith("-")
                      ? "remove"
                      : line.startsWith("@@")
                        ? "hunk"
                        : ""
                }
                key={i}
              >
                {line + "\n"}
              </span>
            ))}
          </pre>
          {result.truncated && <small>预览仅显示前 400 行或 64 KiB。</small>}
        </>
      )}
    </div>
  );
}

export function Files({ calls }: { calls: Call[] }) {
  const [stale, setStale] = useState<Call>();
  if (stale && calls.includes(stale)) {
    return <p role="alert">来源已失效，请刷新会话后重新查看差异。</p>;
  }
  const edits = [...calls]
    .reverse()
    .flatMap((c) => (c.files ?? []).map((file, index) => ({ c, file, index })));
  if (!edits.length) return <p>日志未记录可解析的文件修改。</p>;
  return (
    <div className="files">
      <p>以下为日志记录的补丁。失败或未确认的请求可能没有写入文件。展开差异会显示代码原文。</p>
      {edits.map(({ c, file, index }) => (
        <Change
          key={[c.id, index, file.path, file.action].join(":")}
          c={c}
          file={file}
          index={index}
          onStale={() => setStale(c)}
        />
      ))}
    </div>
  );
}

type UsageQueryState =
  | { key: string; version: string; status: "loading" }
  | { key: string; version: string; status: "empty" }
  | { key: string; version: string; status: "error" }
  | { key: string; version: string; status: "ready"; data: SessionStatsResponse };

function rowsFromTrend(trend: ContextTrend): Observation[] {
  return trend.steps.map((step) => ({
    ...(step.sessionKey ? { sessionKey: step.sessionKey } : {}),
    session: "",
    project: "",
    at: step.at,
    turn: step.turn,
    ...(step.input != null ? { input: step.input } : {}),
    ...(step.compacted ? { compacted: true } : {}),
  }));
}

function UsageDetails({
  points,
  trend,
  stats,
  scopeLabel,
  sources: sourceList,
}: {
  points: Observation[];
  trend: ContextTrend;
  stats: SessionStats;
  scopeLabel: string;
  sources?: string[];
}) {
  const { peak, largestIncrease, compactions, validPoints } = trend.metrics;
  const rows = points.map((p, i) => ({ ...p, delta: trend.steps[i]?.delta }));
  let latestIndex = -1;
  rows.forEach((p, i) => {
    if (!p.compacted && p.input != null) latestIndex = i;
  });
  const latest = latestIndex >= 0 ? rows[latestIndex] : undefined;
  const [hover, setHover] = useState<number>();
  const [located, setLocated] = useState<TrendLocation>();
  // Switching sessions remounts this component through key={session}; the
  // explicit reset also covers callers that reuse the view for another scope.
  const scope = points.length
    ? [points[0].sessionKey, points[0].projectId, points[0].session, points[0].project].join("|")
    : "";
  useEffect(() => {
    setLocated(undefined);
    setHover(undefined);
  }, [scope]);
  const sources = sourceList ?? usageSources(points);
  const locatedIndex = located
    ? rows.findIndex((_, i) => sameLocation(trend.steps[i], located))
    : -1;
  const activeIndex = hover != null ? hover : locatedIndex >= 0 ? locatedIndex : latestIndex;
  const active = activeIndex >= 0 ? rows[activeIndex] : undefined;
  const activeCompaction =
    activeIndex >= 0 ? trend.compactions.find((c) => sameLocation(c, trend.steps[activeIndex])) : undefined;
  const toggle = (loc?: TrendLocation) => {
    if (!loc) return;
    setLocated((current) => (sameLocation(current, loc) ? undefined : loc));
  };
  const growthLoc = trend.largestIncreaseAt;
  const compactLoc = trend.compactions[0];
  const growthActive = !!located && sameLocation(located, growthLoc);
  const compactActive = !!located && sameLocation(located, compactLoc);
  return (
    <>
      <section className="review-box">
        <div className="between">
          <h2 className="flex">
            <Activity size={17} />
            上下文变化
          </h2>
          <small>按请求顺序 · Token</small>
        </div>
        <p className="usage-scope" role="status">
          {scopeLabel}
        </p>
        <div className="usage-grid">
          <div>
            最近输入<strong>{latest ? fmt(latest.input) : "未知"}</strong>
          </div>
          <div>
            输入峰值<strong>{peak == null ? "未知" : fmt(peak)}</strong>
          </div>
          <button
            type="button"
            className={"trend-locate" + (growthActive ? " active" : "")}
            disabled={!growthLoc}
            aria-label="定位最大单次增长"
            aria-pressed={growthActive}
            onClick={() => toggle(growthLoc)}
          >
            最大单次增长
            <strong>{largestIncrease == null ? "未知" : signed(largestIncrease)}</strong>
            {growthLoc && <small>第 {growthLoc.turn || "—"} 轮</small>}
          </button>
          <button
            type="button"
            className={"trend-locate" + (compactActive ? " active" : "")}
            disabled={!compactLoc}
            aria-label="定位压缩节点"
            aria-pressed={compactActive}
            onClick={() => toggle(compactLoc)}
          >
            压缩节点<strong>{compactions}</strong>
            {compactLoc && <small>第 {compactLoc.turn || "—"} 轮</small>}
          </button>
          <div>
            有效点数<strong>{validPoints}</strong>
          </div>
          <div className="usage-source">
            用量来源<strong>{fmtSources(sources)}</strong>
          </div>
        </div>
        {!latest && <p>未记录单次输入 Token，最近输入、峰值与增长显示为未知；压缩事件单独计数。</p>}
        {latest && (
          <>
            <div className="usage-chart" onPointerLeave={() => setHover(undefined)}>
              {rows.map((p, i) => {
                const step = trend.steps[i];
                const isLocated = locatedIndex === i;
                const classes = [
                  p.compacted ? "compact" : hover === i ? "focused" : "",
                  isLocated ? "located" : "",
                ]
                  .filter(Boolean)
                  .join(" ");
                return (
                  <button
                    key={i}
                    onPointerEnter={() => setHover(i)}
                    onFocus={() => setHover(i)}
                    onBlur={() => setHover(undefined)}
                    onClick={() => toggle(step)}
                    className={classes}
                    aria-pressed={isLocated}
                    aria-label={
                      p.compacted
                        ? "上下文压缩 · 第 " + (p.turn || "—") + " 轮"
                        : time(p.at) +
                          " 输入 " +
                          fmt(p.input) +
                          " 变化 " +
                          deltaText(step?.delta)
                    }
                    style={{
                      height: p.compacted
                        ? "100%"
                        : Math.max(3, (100 * (p.input ?? 0)) / (peak || 1)) + "%",
                    }}
                  />
                );
              })}
            </div>
            {active && (
              <div className={"usage-note" + (locatedIndex >= 0 ? " located" : "")}>
                {locatedIndex >= 0 && (
                  <span className="located-tag">已定位 · 第 {active.turn || "—"} 轮</span>
                )}
                {time(active.at)}　
                {active.compacted ? (
                  <>
                    压缩事件
                    {activeCompaction
                      ? "　" + compactionDiff(activeCompaction)
                      : "　压缩前后观测差未知"}
                    {"　仅表示压缩前后观测输入差，不代表费用节省"}
                  </>
                ) : (
                  <>
                    输入 {fmt(active.input)}　变化 {deltaText(active.delta)}　缓存 {fmt(active.cached)}
                    　输出 {fmt(active.output)}
                    {active.window && active.input != null
                      ? "　输入占窗口 " + ((100 * active.input) / active.window).toFixed(1) + "%"
                      : ""}
                    {"　来源 " + fmtSource(active)}
                  </>
                )}
              </div>
            )}
            <p>
              绿色柱表示单次请求的输入量，橙线标记压缩。点击最大增长或压缩节点可定位对应轮次。相邻输入差（与上一次有效观测相比）与压缩前后观测差仅反映
              Token 观测变化，不代表节省费用，也不能直接归因于某个工具或压缩操作。
            </p>
          </>
        )}
        {!!rows.length && (
          <details>
            <summary>
              <ChevronDown size={15} />
              查看逐次记录（{rows.length}）
            </summary>
            <div className="scroll">
              <table>
                <thead>
                  <tr>
                    {["时间", "轮次", "输入", "变化", "缓存输入", "输出", "窗口上限", "来源"].map((h) => (
                      <th key={h}>{h}</th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {rows.map((p, i) => {
                    const step = trend.steps[i];
                    const compaction = p.compacted
                      ? trend.compactions.find((c) => sameLocation(c, step))
                      : undefined;
                    const isLocated = locatedIndex === i;
                    return (
                      <tr
                        key={i}
                        className={"clickable" + (isLocated ? " located" : "")}
                        onClick={() => toggle(step)}
                      >
                        <td>
                          {date(p.at).slice(5)} {time(p.at)}
                        </td>
                        <td>{p.turn || "—"}</td>
                        {p.compacted ? (
                          <td colSpan={6} className="marker">
                            上下文压缩
                            {compaction
                              ? " · " + compactionDiff(compaction) + "（不代表节省费用）"
                              : " · 压缩前后观测差未知"}
                          </td>
                        ) : (
                          <>
                            <td>{fmt(p.input)}</td>
                            <td>{deltaText(step?.delta)}</td>
                            <td>{fmt(p.cached)}</td>
                            <td>{fmt(p.output)}</td>
                            <td>{fmt(p.window)}</td>
                            <td>{fmtSource(p)}</td>
                          </>
                        )}
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </details>
        )}
      </section>
      <SessionStatsCards stats={stats} />
    </>
  );
}

function UsageShell({ scopeLabel, children }: { scopeLabel: string; children: ReactNode }) {
  return (
    <section className="review-box">
      <div className="between">
        <h2 className="flex">
          <Activity size={17} />
          上下文变化
        </h2>
        <small>按请求顺序 · Token</small>
      </div>
      <p className="usage-scope" role="status">
        {scopeLabel}
      </p>
      {children}
    </section>
  );
}

export function UsageReview({ points = [], projectId: projectProp }: { points?: Observation[]; projectId?: string }) {
  const trace = useContext(TraceContext) as { indexReady: boolean; sessionKey: string; projectId?: string };
  const key = trace.sessionKey || points[0]?.sessionKey || "";
  const projectId = projectProp || trace.projectId || points[0]?.projectId || "";
  const useRemote = trace.indexReady && !!key;
  // A refreshed snapshot keeps the same session but replaces its points, so
  // key the query on the points content rather than the rebuilt array. Calls
  // and their status can change without any point changing, so also follow
  // successful snapshot refreshes.
  const version = useMemo(() => pointsVersion(points), [points]);
  const revision = useSyncExternalStore(subscribeSnapshotRefresh, snapshotRefreshRevision);
  const [attempt, setAttempt] = useState(0);
  const [remote, setRemote] = useState<UsageQueryState>();

  useEffect(() => {
    if (!useRemote) {
      setRemote(undefined);
      return;
    }
    const controller = new AbortController();
    let live = true;
    setRemote((prev) => {
      const keep =
        prev && prev.key === key && prev.version === version && prev.status === "ready" ? prev : undefined;
      return keep ?? { key, version, status: "loading" };
    });
    const failed = () => {
      // A refresh that cannot reach a usable index keeps the last rendered
      // figures for this exact snapshot instead of replacing them with an error.
      setRemote((prev) => {
        if (prev && prev.key === key && prev.version === version && prev.status === "ready") return prev;
        return { key, version, status: "error" };
      });
    };
    const params = new URLSearchParams();
    if (projectId) params.set("projectId", projectId);
    const query = params.toString();
    const url = "/api/sessions/" + encodeURIComponent(key) + "/stats" + (query ? "?" + query : "");
    // A refresh can update points and calls in separate renders; wait a tick
    // so the view issues one stats query for the settled snapshot.
    const timer = window.setTimeout(() => {
      (async () => {
        try {
          const response = await fetch(url, { signal: controller.signal });
          if (!live || controller.signal.aborted) return;
          if (response.status === 404) {
            setRemote({ key, version, status: "empty" });
            return;
          }
          if (!response.ok) {
            failed();
            return;
          }
          const data = (await response.json()) as SessionStatsResponse;
          if (!live || controller.signal.aborted) return;
          // Never let a late response addressed to another session replace this view.
          if (data.sessionKey && data.sessionKey !== key) return;
          setRemote({ key, version, status: "ready", data });
        } catch {
          if (live && !controller.signal.aborted) failed();
        }
      })();
    }, 30);
    return () => {
      live = false;
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [useRemote, key, projectId, version, revision, attempt]);

  if (!useRemote) {
    return (
      <UsageDetails
        points={points}
        trend={analyzeContextTrend(points)}
        stats={statsFromPoints(points)}
        scopeLabel="统计范围：整段会话 · 不随分页变化"
      />
    );
  }

  const current = remote && remote.key === key && remote.version === version ? remote : undefined;
  if (!current || current.status === "loading") {
    return (
      <UsageShell scopeLabel={statsScopeLabel(undefined)}>
        <p role="status">正在加载会话统计…</p>
      </UsageShell>
    );
  }
  if (current.status === "empty") {
    return (
      <UsageShell scopeLabel={statsScopeLabel(undefined)}>
        <p role="status">未找到该会话的统计记录。</p>
        <button type="button" onClick={() => setAttempt((n) => n + 1)}>
          刷新
        </button>
      </UsageShell>
    );
  }
  if (current.status === "error") {
    return (
      <UsageShell scopeLabel={statsScopeLabel(undefined)}>
        <p role="alert">无法加载会话统计，请检查索引状态后重试。</p>
        <button type="button" onClick={() => setAttempt((n) => n + 1)}>
          重试
        </button>
      </UsageShell>
    );
  }

  const data = current.data;
  const trend = data.trend ?? analyzeContextTrend(data.observations ?? []);
  // Always take rows from the same response as stats and trend; never pair a
  // freshly refreshed snapshot with figures from an older stats response.
  const viewPoints = data.observations?.length ? data.observations : rowsFromTrend(trend);
  const stats: SessionStats = {
    calls: data.calls,
    duration: data.duration,
    input: data.input,
    outputBytes: data.outputBytes,
    cost: data.cost,
  };
  return (
    <UsageDetails
      points={viewPoints}
      trend={trend}
      stats={stats}
      scopeLabel={statsScopeLabel(data.scope)}
      sources={data.sources ?? usageSources(viewPoints)}
    />
  );
}

export function FileReview({ calls }: { calls: Call[] }) {
  const count = calls.reduce((n, c) => n + (c.files?.length ?? 0), 0);
  return (
      <section className="review-box">
        <h2 className="flex">
          <FileDiff size={17} />
          文件修改 <small>{count} 条</small>
        </h2>
        <Files calls={calls} />
      </section>
  );
}
