import { useEffect, useState } from "react";
import { Activity, Clock, Database, RefreshCw } from "lucide-react";
import { date, time } from "./trace";
import { mergeProgress, type Feed, type Progress } from "./liveProgress";

function stamp(ms: number) {
  return ms ? <time dateTime={new Date(ms).toISOString()}>{time(ms)}</time> : "—";
}

type Row = {
  sessionKey: string;
  callKey: string;
  session: string;
  project: string;
  tool: string;
  status: "pending" | "success" | "failed" | "unknown";
  at: number;
};

const labels = { pending: "未完成", success: "成功", failed: "失败", unknown: "未知" };

function updateRows(previous: Row[], changes: Row[]) {
  const rows = new Map(previous.map((row) => [row.callKey, row]));
  for (const row of changes) rows.set(row.callKey, row);
  return [...rows.values()].sort((a, b) => b.at - a.at || b.callKey.localeCompare(a.callKey)).slice(0, 20);
}

export function Live() {
  const [feed, setFeed] = useState<Feed>();
  const [rows, setRows] = useState<Row[]>([]);
  const [failed, setFailed] = useState(false);
  const [disconnected, setDisconnected] = useState(false);
  const offline = failed || disconnected;
  const [busy, setBusy] = useState(false);
  const [request, setRequest] = useState({ refresh: false });

  useEffect(() => {
    const controller = new AbortController();
    const dirty = new Set<string>();
    let timer: number;
    let stream: EventSource | undefined;
    let reading = false;
    // A progress poll can overtake replay. Only advance this cursor on
    // a full snapshot or an event, never on a partial status response.
    let cursor: number | undefined;

    function reset() {
      if (controller.signal.aborted) return;
      controller.abort();
      stream?.close();
      setRows([]);
      setRequest({ refresh: false });
    }

    function connect(after: number) {
      const source = new EventSource("/api/events?after=" + after);
      stream = source;
      source.onopen = () => { if (!controller.signal.aborted) setDisconnected(false); };
      source.onerror = () => { if (!controller.signal.aborted) setDisconnected(true); };
      source.addEventListener("reset", reset);
      source.addEventListener("call", (event) => {
        const seq = Number(event.lastEventId);
        if (controller.signal.aborted || cursor === undefined || seq <= cursor) return;
        if (seq !== cursor + 1) return reset();
        const { sessionKey } = JSON.parse(event.data);
        cursor = seq;
        dirty.add(sessionKey);
        if (!reading && dirty.size === 1) schedule(40);
      });
    }

    function schedule(ms: number) {
      window.clearTimeout(timer);
      timer = window.setTimeout(() => read(false), ms);
    }

    async function read(refresh: boolean) {
      if (controller.signal.aborted) return;
      reading = true;
      const full = cursor === undefined;
      const sessions = [...dirty].slice(0, 50);
      for (const key of sessions) dirty.delete(key);
      const params = new URLSearchParams();
      if (refresh) params.set("refresh", "1");
      else if (full || sessions.length) params.set("recent", "1");
      for (const key of sessions) params.append("sessionKey", key);
      let retry = false;
      try {
        const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]);
        const response = await fetch("/api/live/status" + (params.size ? "?" + params : ""), { signal });
        if (!response.ok) throw Error();
        const next: Progress & { recent?: Row[] } = await response.json();
        if (![next.seq, next.committedAt, next.lastSuccess, next.committed, next.partial, next.skipped]
          .every((n) => Number.isSafeInteger(n) && n >= 0) || next.lastSuccess > 8.64e15 || next.committedAt > 8.64e15 || typeof next.retryable !== "boolean") throw Error();
        if (controller.signal.aborted) return;
        if (full || sessions.length) {
          const changes = next.recent;
          if (!Array.isArray(changes)) throw Error();
          setRows((old) => full ? changes : updateRows(old, changes));
        }
        setFeed((old) => mergeProgress(old, next, refresh ? "refresh" : "poll"));
        setFailed(false);
        if (cursor === undefined) cursor = next.seq;
        if (!stream || stream.readyState === EventSource.CLOSED) connect(cursor);
      } catch {
        if (controller.signal.aborted) return;
        retry = true;
        for (const key of sessions) dirty.add(key);
        setFailed(true);
      } finally {
        reading = false;
        if (!controller.signal.aborted) {
          setBusy(false);
          schedule(!retry && dirty.size ? 40 : 2000);
        }
      }
    }
    void read(request.refresh);
    return () => {
      controller.abort();
      stream?.close();
      window.clearTimeout(timer);
    };
  }, [request]);
  const latest = feed?.latest;
  const pending = feed ? feed.latest.seq - feed.seen : 0;
  return (
    <main>
      <header className="between">
        <span>全部项目 / 实时采集</span>
        <button className="refresh flex" disabled={busy} onClick={() => {
          setBusy(true);
          setRequest({ refresh: true });
        }}>
          <RefreshCw size={14} className={busy ? "spin" : ""} />
          刷新
        </button>
      </header>
      <div className="content">
        <div className="between heading">
          <h1>实时采集</h1>
          <span role="status" className={"index-status flex " + (offline || latest?.retryable ? "retry" : "ready")}>
            <Activity size={16} />
            {offline ? "连接已断开，正在重试" : latest?.retryable ? "导入中断，正在重试" :
              latest?.lastSuccess ? "采集中" : "正在连接"}
          </span>
        </div>
        {latest && (
          <div className="metrics">
            <section>
              <div className="flex"><Clock size={16} /> 最近成功采集</div>
              <div className="number">{stamp(latest.lastSuccess)}</div>
              <small>{latest.lastSuccess ? date(latest.lastSuccess) : "等待首次成功"}</small>
            </section>
            <section>
              <div className="flex"><Database size={16} /> 最近提交</div>
              <div className="number">{stamp(latest.committedAt)}</div>
              <small>{latest.committedAt ? date(latest.committedAt) : "暂无提交"}</small>
            </section>
            <section>
              <div className="flex"><Activity size={16} /> 已提交记录</div>
              <div className="number">{latest.committed} 条</div>
              <small>坏行 {latest.skipped} 条 · 待补全 {latest.partial} 条</small>
            </section>
            <section>
              <div className="flex"><RefreshCw size={16} /> 待更新</div>
              <div className="number">{pending} 次</div>
              <small>刷新后确认本次更新</small>
            </section>
          </div>
        )}
        <section className="table">
          <div className="filters flex between">
            <h2>最近调用 <small>{rows.length}</small></h2>
            <span className="range">按开始时间显示最近 20 条</span>
          </div>
          {!rows.length ? <div className="empty">等待调用记录</div> : (
            <div className="scroll">
              <table aria-label="最近调用">
                <thead>
                  <tr><th>开始时间</th><th>项目</th><th>会话</th><th>工具</th><th>状态</th></tr>
                </thead>
                <tbody>
                  {rows.map((row) => (
                    <tr key={row.callKey}>
                      <td>{date(row.at)} {time(row.at)}</td>
                      <td>{row.project}</td><td>{row.session}</td>
                      <td className="tool">{row.tool}</td><td>{labels[row.status]}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      </div>
    </main>
  );
}
