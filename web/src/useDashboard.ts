import { useEffect, useRef, useState } from "react";
import type { Session, Snapshot } from "./trace";

type Row = Omit<Session, "agent"> & { sessionKey: string; projectId: string; calls: number; failures: number };
type Listing = {
  items: Row[];
  projects: Record<string, string>;
  nextCursor: string | null;
  skipped: number;
};
type View = { page: number; project: string; session: string; projectId: string };
type Dashboard = View & { indexed: boolean; snapshot: Snapshot; list?: Listing };
const empty: Snapshot = { source: "codex", calls: [], demo: false, truncated: false };
const initial: View = { page: 1, project: "", session: "", projectId: "" };

async function readSnapshot(response: Response) {
  if (!response.ok) throw Error("无法读取调用记录，请刷新重试。");
  const snap: Snapshot = await response.json();
  snap.calls.sort((a, b) =>
    b.at - a.at || (a.callKey && b.callKey ? b.callKey.localeCompare(a.callKey) : b.id - a.id),
  );
  return snap;
}

export function useDashboard() {
  const [data, setData] = useState<Dashboard>();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);

  async function load(view: View, action: "refresh" | "navigate" | "more"): Promise<void> {
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    const { signal } = controller;
    setBusy(true);
    setError("");
    const { page, project, session, projectId } = view;
    const target = { page, project, session, projectId };
    const previous = data?.list;
    const append = action === "more";
    const reuse = action === "navigate" && previous && previous.items.length > 0 && project === data.project;
    if (action === "navigate" && data) {
      // Clear the old detail immediately, even when the new request fails.
      const list = reuse ? previous : previous && { ...previous, items: [], nextCursor: null };
      setData({ ...target, indexed: true, snapshot: empty, list });
    }
    try {
      let indexed = data?.indexed ?? true;
      let list: Listing | undefined;
      if (indexed && page === 1) {
        if (reuse) list = previous;
        else {
          const params = new URLSearchParams();
          if (project) params.set("projectId", project);
          if (append && previous?.nextCursor) params.set("cursor", previous.nextCursor);
          const response = await fetch("/api/sessions" + (params.size ? "?" + params : ""), { signal });
          if (response.status === 404 && !data) {
            indexed = false;
            target.page = 0;
          } else {
            if (response.status === 409) throw Error("列表已变化，请刷新后再翻页。");
            if (!response.ok) throw Error("索引初始化失败或会话暂不可用，请重试。");
            const result: Listing = await response.json();
            list = append && previous
              ? { ...previous, items: previous.items.concat(result.items), nextCursor: result.nextCursor }
              : result;
          }
        }
      }
      if (signal.aborted) return;
      let snapshot: Snapshot = { ...empty, skipped: list?.skipped };
      if (!indexed || page !== 1) snapshot = await readSnapshot(await fetch("/api/calls", { signal }));
      else if (session && list) {
        // A session can be beyond page one, and an incomplete scan can omit
        // its project. Only a confirmed detail 404 should clear the selection.
        const response = await fetch(
          "/api/sessions/" + encodeURIComponent(session) + "/snapshot?view=timeline&projectId=" + encodeURIComponent(projectId),
          { signal },
        );
        if (signal.aborted) return;
        if (response.status === 404) {
          target.session = "";
          target.projectId = "";
          list = { ...list, items: list.items.filter((row) => row.sessionKey !== session) };
          if (reuse) {
            // Even if reloading the list fails, never leave a vanished row selected.
            setData({ ...target, indexed, list, snapshot });
            return load(target, "refresh");
          }
          setError("所选会话已不存在，已返回会话列表。");
        } else snapshot = await readSnapshot(response);
      }
      if (!signal.aborted) setData({ ...target, indexed, list, snapshot });
    } catch (e) {
      if (!signal.aborted) {
        const prefix = data && action === "refresh" ? "刷新失败，保留上次结果。" : "";
        setError(prefix + (e instanceof Error ? e.message : "无法连接本地服务"));
      }
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  }

  function navigate(page: number, project: string, session: string, projectId: string) {
    if (!data) return;
    const view = { page, project, session, projectId };
    if (busy && page === data.page && project === data.project && session === data.session) return;
    if (page === 3) {
      request.current?.abort();
      setBusy(false);
      setError("");
      setData({ ...view, indexed: true, snapshot: empty });
      return;
    }
    if (!data.indexed || (page !== 1 && data.page !== 1 && data.snapshot !== empty)) {
      request.current?.abort();
      setBusy(false);
      setData({ ...data, ...view });
    } else void load(view, "navigate");
  }
  const refresh = () => load(data ?? initial, "refresh");
  useEffect(() => {
    void refresh();
    return () => request.current?.abort();
  }, []);
  return { data, error, busy, refresh, navigate, more: () => data && load(data, "more") };
}
