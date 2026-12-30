import { useEffect, useRef, useState } from "react";
import type { Call, Snapshot } from "./trace";

const states: Record<string, string> = { 成功: "success", 失败: "failed", 未知: "unknown", 未完成: "pending" };
type Page = { items: Call[]; nextCursor: string | null };
type Result = Page & { snapshot: Snapshot; filter: string; error?: string; busy?: boolean; stale?: boolean };

// Snapshot identity is the refresh boundary. Never append a response from
// the previous project, session, filter or refresh to the current page.
export function useCallPages(snapshot: Snapshot | undefined, tool: string, state: string, key: string) {
  const [result, setResult] = useState<Result>();
  const request = useRef<AbortController | null>(null);
  const params = new URLSearchParams();
  if (tool) params.set("tool", tool);
  if (state) params.set("status", states[state]);
  if (key) params.set("callKey", key);
  const filter = params.toString();
  const remote = snapshot?.nextCursor ? snapshot : undefined;
  const current = result?.snapshot === remote && result?.filter === filter ? result : undefined;
  const first = remote && !filter ? { items: remote.calls, nextCursor: remote.nextCursor! } : undefined;
  const page = current ?? first;

  async function load(previous?: Page) {
    if (!remote) return;
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    const { signal } = controller;
    const head = remote.calls[0];
    const q = new URLSearchParams(filter);
    q.set("projectId", head.projectId!);
    if (previous?.nextCursor) q.set("cursor", previous.nextCursor);
    const base = { snapshot: remote, filter, items: previous?.items ?? [], nextCursor: previous?.nextCursor ?? null };
    setResult({ ...base, busy: true });
    try {
      const response = await fetch("/api/sessions/" + head.sessionKey + "/calls?" + q, { signal });
      if (response.status === 409) {
        if (!signal.aborted) setResult({ ...base, stale: true, error: "调用已变化，请刷新会话。" });
        return;
      }
      if (!response.ok) throw Error("无法加载调用，请重试。");
      const next: Page = await response.json();
      if (!Array.isArray(next.items) || next.items.some((c) =>
        !c.callKey || c.sessionKey !== head.sessionKey || c.projectId !== head.projectId
      ) || (next.nextCursor !== null && typeof next.nextCursor !== "string")) {
        throw Error("调用数据无效，请重试。");
      }
      if (!signal.aborted) setResult({ ...base, items: base.items.concat(next.items), nextCursor: next.nextCursor });
    } catch (e) {
      if (!signal.aborted) setResult({ ...base, error: e instanceof Error ? e.message : "读取调用失败" });
    }
  }

  useEffect(() => {
    if (remote && filter) void load();
    else setResult(undefined);
    return () => request.current?.abort();
  }, [remote, filter]);

  if (!remote) return;
  return {
    items: page?.items ?? [],
    nextCursor: page?.nextCursor,
    error: current?.error,
    stale: current?.stale,
    busy: !!current?.busy || !page,
    load: () => load(page),
  };
}
