import { useEffect, useState } from "react";
import { Activity, Clock, Database, RefreshCw } from "lucide-react";
import { date, time } from "./trace";

type Progress = {
  seq: number;
  committedAt: number;
  lastSuccess: number;
  committed: number;
  partial: number;
  skipped: number;
  retryable: boolean;
};

type Feed = { latest: Progress; seen: number };

// Only a successful refresh consumes pending updates. A lower sequence on a
// fresh status snapshot signals an index reset. Ignore late event replays.
export function mergeProgress(previous: Feed | undefined, next: Progress, source: "poll" | "refresh" | "event"): Feed {
  if (source === "event" && previous && next.seq <= previous.latest.seq) return previous;
  if (!previous || next.seq < previous.latest.seq || (source === "refresh" && !next.retryable)) {
    return { latest: next, seen: next.seq };
  }
  return { latest: next, seen: previous.seen };
}

function stamp(ms: number) {
  return ms ? <time dateTime={new Date(ms).toISOString()}>{time(ms)}</time> : "—";
}

export function Live() {
  const [feed, setFeed] = useState<Feed>();
  const [offline, setOffline] = useState(false);
  const [busy, setBusy] = useState(false);
  const [request, setRequest] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let timer: number;
    async function read(refresh: boolean) {
      try {
        const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]);
        const response = await fetch("/api/live/status" + (refresh ? "?refresh=1" : ""), { signal });
        if (!response.ok) throw Error();
        const next: Progress = await response.json();
        if (![next.seq, next.committedAt, next.lastSuccess, next.committed, next.partial, next.skipped]
          .every((n) => Number.isSafeInteger(n) && n >= 0) || next.lastSuccess > 8.64e15 || next.committedAt > 8.64e15 || typeof next.retryable !== "boolean") throw Error();
        if (controller.signal.aborted) return;
        setFeed((old) => mergeProgress(old, next, refresh ? "refresh" : "poll"));
        setOffline(false);
      } catch {
        if (!controller.signal.aborted) setOffline(true);
      } finally {
        if (!controller.signal.aborted) {
          setBusy(false);
          timer = window.setTimeout(() => read(false), 2000);
        }
      }
    }
    void read(request > 0);
    return () => {
      controller.abort();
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
          setRequest((value) => value + 1);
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
      </div>
    </main>
  );
}
