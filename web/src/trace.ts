export type Call = {
  id: number;
  session: string;
  project: string;
  agent: string;
  subagent?: string;
  tool: string;
  kind: string;
  ok: number | null;
  exit: number | null;
  turn: number;
  raw: number;
  returned: number;
  at: number;
  title?: string;
  summary?: string;
  pending?: boolean;
  outputBytes?: number;
  durationMs?: number;
};

export type Snapshot = {
  source?: "codex";
  skipped?: number;
  demo: boolean;
  truncated: boolean;
  calls: Call[];
};

export function group(calls: Call[], key: (c: Call) => string) {
  const groups = new Map<string, Call[]>();
  for (const c of calls) {
    const k = key(c);
    if (!groups.has(k)) groups.set(k, []);
    groups.get(k)!.push(c);
  }
  return [...groups.values()];
}

export const sessionKey = (c: Call) => JSON.stringify([c.project, c.session, c.agent]);
export const title = (c: Call) => c.title || c.session || "未命名会话";
export const summary = (c: Call) =>
  c.summary ||
  (
    {
      tool: "工具调用",
      cmd: "执行命令",
      edit: "修改文件",
      toolerr: "工具报错",
      index: "建立索引",
    } as Record<string, string>
  )[c.kind] ||
  c.kind;
export const agent = (c: Call) =>
  c.agent === "codex" ? "Codex" : c.agent === "claude-code" ? "Claude Code" : c.agent;
export const status = (c: Call) =>
  c.pending ? "未完成" : c.ok === 1 ? "成功" : c.ok === 0 ? "失败" : "未知";
export const duration = (ms?: number) =>
  ms == null ? "—" : ms < 1000 ? ms + " ms" : (ms / 1000).toFixed(2) + " s";
export const bytes = (c: Call) => c.outputBytes ?? c.raw;
export const sum = (calls: Call[], key: "returned" | "raw") =>
  calls.reduce((n, c) => n + (key === "raw" ? bytes(c) : c[key]), 0);
export const failures = (calls: Call[]) => calls.filter((c) => c.ok === 0).length;
export function saved(calls: Call[]) {
  // Follow ctx_stats: retrieval overhead offsets savings within each agent run.
  const runs = group(calls, (c) => JSON.stringify([c.session, c.agent, c.subagent]));
  return runs.reduce((n, g) => n + Math.max(0, sum(g, "raw") - sum(g, "returned")), 0);
}
export function size(n: number) {
  const i = Math.min(4, Math.max(0, Math.floor(Math.log(n || 1) / Math.log(1024))));
  const value = n / 1024 ** i;
  return (
    Number(value.toFixed(i === 0 ? 0 : value < 10 ? 2 : 1)) +
    " " +
    ["B", "KiB", "MiB", "GiB", "TiB"][i]
  );
}

export const time = (ms: number) => new Date(ms).toTimeString().slice(0, 8);
export const date = (ms: number) => new Date(ms).toLocaleDateString("sv-SE");
export const tools = (calls: Call[]) =>
  group(calls, (c) => c.tool).sort((a, b) => b.length - a.length);

export function buckets(calls: Call[]) {
  const first = calls.at(-1)!.at;
  const span = calls[0].at - first;
  const step = Math.max(1, Math.ceil((span + 1) / 12));
  const bins = Array.from({ length: Math.min(12, Math.floor(span / step) + 1) }, (_, i) => ({
    at: first + i * step,
    raw: 0,
    returned: 0,
    count: 0,
  }));
  for (const c of calls) {
    const bin = bins[Math.floor((c.at - first) / step)];
    bin.count++;
    bin.raw += bytes(c);
    bin.returned += c.returned;
  }
  return bins;
}
