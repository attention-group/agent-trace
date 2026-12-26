import { createContext, useEffect, useState } from "react";
import { AlertCircle, Database } from "lucide-react";

const labels = {
  disabled: "索引未启用",
  initializing: "索引初始化中",
  ready: "索引已就绪",
  failed: "索引初始化失败",
  unavailable: "无法读取索引状态",
};

export const TraceContext = createContext({ indexReady: false, sessionKey: "" });

export function useIndexStatus() {
  const [state, setState] = useState<keyof typeof labels>();
  useEffect(() => {
    const controller = new AbortController();
    let timer: number;
    async function check() {
      try {
        const response = await fetch("/api/index/status", { signal: controller.signal });
        if (!response.ok) throw Error();
        const { enabled, ready, failed } = await response.json();
        if (controller.signal.aborted) return;
        if (!enabled) setState("disabled");
        else if (failed) setState("failed");
        else if (ready) setState("ready");
        else {
          setState("initializing");
          timer = window.setTimeout(check, 500);
        }
      } catch {
        if (!controller.signal.aborted) setState("unavailable");
      }
    }
    void check();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, []);
  return state;
}

export function IndexStatus({ state }: { state?: keyof typeof labels }) {
  if (!state) return null;
  const error = state === "failed" || state === "unavailable";
  const Icon = error ? AlertCircle : Database;
  return (
    <div role="status" className={"index-status flex " + state}>
      <Icon size={15} />
      <span>{labels[state]}</span>
      {state === "failed" && <span>仍可查看会话。请检查索引版本和目录权限后重启服务。</span>}
      {state === "unavailable" && <span>请重新加载页面。</span>}
    </div>
  );
}
