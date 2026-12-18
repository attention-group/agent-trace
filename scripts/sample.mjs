// Regenerate only synthetic calls through the sibling Context Mode checkout.
import { mkdtemp, mkdir, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const core = resolve(process.env.CONTEXT_MODE_DIR || join(root, "../context-mode"), "src/core");
const load = (name) => import(pathToFileURL(join(core, name + ".ts")).href);
const { openDb, closeDb } = await load("store/db");
const { appendEvent, ownCallRow } = await load("journal/append");
const { readSessionEvents } = await load("journal/read");
const { chunkText } = await load("index/chunk");
const { selectChunksInMemory } = await load("index/select");

const base = join(root, ".agent-trace");
await mkdir(base, { recursive: true });
const projectDir = await mkdtemp(join(base, "sample-"));
const dbPath = join(projectDir, "context.db");
const project = {
  projectKey: "sample",
  projectDir,
  dbPath,
  agent: "codex",
  worktree: "/demo/agent-trace",
};
const db = await openDb(project);
const events = [];
const tasks = [
  ["agent-trace", "接入会话索引", "store", 8],
  ["api-server", "修复缓存过期", "cache", 11],
  ["agent-trace", "优化工具筛选", "filter", 9],
  ["api-server", "检查请求限流", "quota", 13],
  ["agent-trace", "排查事件排序", "timeline", 8],
  ["agent-trace", "补充导出测试", "export", 10],
  ["api-server", "修复登录测试", "login", 12],
];

try {
  for (const [i, [repo, title, file, count]] of tasks.entries()) {
    const sessionId = "demo-0" + (i + 1);
    const worktree = "/demo/" + repo;
    const agent = i % 2 ? "claude-code" : "codex";
    const start = Date.UTC(2026, 11, 18, 1, 0) + i * 36 * 60000;
    for (let n = 0; n < count; n++) {
      const failed = n === count - 3 && [1, 3, 6].includes(i);
      const calls = [
        ["Bash", "git status --short"],
        ["ctx_execute", "扫描 " + file + " 相关依赖"],
        ["Read", "src/" + file + ".ts"],
        ["ctx_search", "查找 " + file + " 调用位置"],
        ["ctx_execute", "分析 " + file + " 运行日志"],
        ["Read", "tests/" + file + ".test.ts"],
      ];
      const end = [
        ["ctx_execute", "npm test -- " + file],
        ["apply_patch", "修改 src/" + file + ".ts"],
        ["ctx_execute", "npm test -- " + file],
      ];
      const [tool, key] = n < count - 3 ? calls[n % calls.length] : end[n - count + 3];
      const scale = ((i * 17 + n * 13) % 23) + 1;
      const lines =
        tool === "ctx_execute" ? 220 + scale * 78 : tool === "apply_patch" ? 1 : 3 + scale * 3;
      const output = Array.from(
        { length: lines },
        (_, k) =>
          (failed && k === lines - 1 ? "FAIL assertion" : "OK") +
          "  " +
          file +
          " case " +
          k +
          "  " +
          key,
      ).join("\n");
      const text =
        tool === "ctx_execute"
          ? selectChunksInMemory(
              chunkText(output, "text", 512),
              failed ? "FAIL" : file,
              2000 + scale * 200,
            ).text
          : output;
      const row = ownCallRow(
        { ...project, worktree, agent },
        { sessionId, turn: 1 + Math.floor(n / 4) },
        tool,
        {
          isError: failed,
          text,
          sandboxBytes: tool === "ctx_search" ? 0 : Buffer.byteLength(output),
          journal: {
            key,
            kind: tool === "apply_patch" ? "edit" : "cmd",
            exit_code: tool === "ctx_execute" || tool === "Bash" ? Number(failed) : null,
          },
        },
      );
      appendEvent(db, row, start + n * 157000);
    }
    for (const r of readSessionEvents(db, sessionId)) {
      events.push({
        id: r.seq,
        session: r.session_id,
        project: repo,
        title,
        agent: r.agent,
        tool: r.tool,
        kind: r.kind,
        summary: r.key,
        ok: r.ok,
        exit: r.exit_code,
        turn: r.turn,
        raw: r.sandbox_bytes,
        returned: r.returned_bytes,
        at: r.created_at,
      });
    }
  }
} finally {
  closeDb(db);
}
await writeFile(
  join(root, "demo/events.json"),
  "[\n" + events.map((e) => "  " + JSON.stringify(e)).join(",\n") + "\n]\n",
);
console.log(events.length, "synthetic calls recorded in", dbPath);
