import { useState } from "react";
import { ChevronDown, FileDiff, Activity } from "lucide-react";
import { type FileEdit, type Call, type Observation, contextStats, time, date } from "./trace";
import { fmtSource, fmtSources, usageSources, validPoints } from "./usage";
import { SessionStatsCards } from "./SessionStats";
import { statsFromPoints } from "./stats";
import "./review.css";

const fmt = (n?: number) => (n == null ? "—" : n.toLocaleString("en-US"));
const signed = (n?: number) => (n == null ? "—" : (n > 0 ? "+" : "") + fmt(n));
const actions = { add: "新增", update: "修改", delete: "删除", move: "移动" };

function Change({ c, file, index }: { c: Call; file: FileEdit; index: number }) {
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
        />
      ))}
    </div>
  );
}

export function UsageReview({ points }: { points: Observation[] }) {
  const { rows, latest, peak, compactions, largest } = contextStats(points);
  const [hover, setHover] = useState<number>();
  const valid = validPoints(points);
  const sources = usageSources(points);
  const active = hover == null ? latest : rows[hover];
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
        <div className="usage-grid">
          <div>
            最近输入<strong>{latest ? fmt(latest.input) : "未知"}</strong>
          </div>
          <div>
            输入峰值<strong>{peak == null ? "未知" : fmt(peak)}</strong>
          </div>
          <div>
            最大单次增长<strong>{largest == null ? "未知" : signed(largest)}</strong>
          </div>
          <div>
            压缩节点<strong>{compactions}</strong>
          </div>
          <div>
            有效点数<strong>{valid}</strong>
          </div>
          <div className="usage-source">
            用量来源<strong>{fmtSources(sources)}</strong>
          </div>
        </div>
        {!latest && <p>未记录单次输入 Token，最近输入、峰值与增长显示为未知；压缩事件单独计数。</p>}
        {latest && (
          <>
            <div className="usage-chart" onPointerLeave={() => setHover(undefined)}>
              {rows.map((p, i) => (
                <button
                  key={i}
                  onPointerEnter={() => setHover(i)}
                  onFocus={() => setHover(i)}
                  onBlur={() => setHover(undefined)}
                  onClick={() => setHover(i)}
                  className={p.compacted ? "compact" : hover === i ? "focused" : ""}
                  aria-label={p.compacted ? "上下文压缩" : time(p.at) + " 输入 " + fmt(p.input)}
                  style={{
                    height: p.compacted
                      ? "100%"
                      : Math.max(3, (100 * (p.input ?? 0)) / (peak || 1)) + "%",
                  }}
                />
              ))}
            </div>
            {active && (
              <div className="usage-note">
                {time(active.at)}　
                {active.compacted ? (
                  "压缩事件"
                ) : (
                  <>
                    输入 {fmt(active.input)}　变化 {signed(active.delta)}　缓存 {fmt(active.cached)}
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
              绿色柱表示单次请求的输入量，橙线标记压缩。相邻输入差值仅反映变化，不能直接归因于某个工具或压缩操作。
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
                  {rows.map((p, i) => (
                    <tr key={i}>
                      <td>
                        {date(p.at).slice(5)} {time(p.at)}
                      </td>
                      <td>{p.turn || "—"}</td>
                      {p.compacted ? (
                        <td colSpan={6} className="marker">
                          上下文压缩
                        </td>
                      ) : (
                        <>
                          <td>{fmt(p.input)}</td>
                          <td>{signed(p.delta)}</td>
                          <td>{fmt(p.cached)}</td>
                          <td>{fmt(p.output)}</td>
                          <td>{fmt(p.window)}</td>
                          <td>{fmtSource(p)}</td>
                        </>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        )}
      </section>
      <SessionStatsCards stats={statsFromPoints(points)} />
    </>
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
