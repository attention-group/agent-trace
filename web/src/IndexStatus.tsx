import { createContext, useEffect, useState } from "react";
import { AlertCircle, Database } from "lucide-react";

const labels = {
  disabled: "索引未启用",
  initializing: "索引初始化中",
  ready: "索引已就绪",
  retry: "导入中断，点击刷新重试",
  failed: "索引初始化失败",
  unavailable: "无法读取索引状态",
};

export const TraceContext = createContext({ indexReady: false, sessionKey: "", projectId: "" });

type Progress = { committed: number; skipped: number; partial: number; resumed: number; rebuilt: number };
type Status = { label: keyof typeof labels; progress?: Progress };

export function useIndexStatus(snapshot: object) {
  const [state, setState] = useState<Status>();
  useEffect(() => {
    const controller = new AbortController();
    let timer: number;
    async function check() {
      try {
        const response = await fetch("/api/index/status", { signal: controller.signal });
        if (!response.ok) throw Error();
        const { enabled, ready, failed, retryable, committed, skipped, partial, resumed, rebuilt } = await response.json();
        if (controller.signal.aborted) return;
        if (!enabled) setState({ label: "disabled" });
        else if (failed) setState({ label: "failed" });
        else if (ready) {
          setState({
            label: retryable ? "retry" : "ready",
            progress: committed == null ? undefined : { committed, skipped, partial, resumed, rebuilt },
          });
        } else {
          setState({ label: "initializing" });
          timer = window.setTimeout(check, 500);
        }
      } catch {
        if (!controller.signal.aborted)
          setState((last) => ({ label: "unavailable", progress: last?.progress }));
      }
    }
    void check();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [snapshot]);
  return state;
}

export function IndexStatus({ state }: { state?: Status }) {
  if (!state) return null;
  const { label, progress } = state;
  const error = label === "failed" || label === "unavailable" || label === "retry";
  const Icon = error ? AlertCircle : Database;
  return (
    <div role="status" className={"index-status flex " + label}>
      <Icon size={15} />
      <span>{labels[label]}</span>
      {progress && (
        <>
          <span>已提交 {progress.committed} 条</span>
          <span>跳过坏行 {progress.skipped} 条</span>
          <span>待补全尾行 {progress.partial} 条</span>
          {progress.resumed > 0 && <span>已从断点续读 {progress.resumed} 个文件</span>}
          {progress.rebuilt > 0 && <span>来源已变化，已重建 {progress.rebuilt} 个文件，旧差异定位已失效</span>}
        </>
      )}
      {label === "failed" && <span>仍可查看会话。请检查索引版本和目录权限后重启服务。</span>}
      {label === "unavailable" && <span>点击刷新重试。</span>}
    </div>
  );
}
