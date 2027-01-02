import { copyFile, mkdtemp, mkdir, writeFile, appendFile, readFile, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer, request } from "node:http";
import { DatabaseSync } from "node:sqlite";
import { setTimeout as delay } from "node:timers/promises";
import test from "node:test";
import { mergeProgress } from "./src/liveProgress.ts";

test("mergeProgress consumes updates only on successful refresh and resets on a lower poll", () => {
  const progress = (seq, retryable = false) => ({ seq, retryable });
  const initial = mergeProgress(undefined, progress(3), "poll");
  const polled = mergeProgress(initial, progress(5), "poll");
  assert.deepEqual(polled, { latest: progress(5), seen: 3 });
  const failed = mergeProgress(polled, progress(6, true), "refresh");
  assert.deepEqual(failed, { latest: progress(6, true), seen: 3 });
  for (const seq of [5, 6]) assert.equal(mergeProgress(failed, progress(seq), "event"), failed);
  const pushed = mergeProgress(failed, progress(7), "event");
  assert.deepEqual(pushed, { latest: progress(7), seen: 3 });
  const refreshed = mergeProgress(pushed, progress(7), "refresh");
  assert.deepEqual(refreshed, { latest: progress(7), seen: 7 });
  assert.deepEqual(mergeProgress(refreshed, progress(1), "poll"), { latest: progress(1), seen: 1 });
});

async function openDashboard(t, args) {
  // Isolate both home paths even if the CLI defaults change.
  const home = await mkdtemp(join(tmpdir(), "agent-trace-test-"));
  const logs = join(home, "sessions");
  await mkdir(logs);
  if (typeof args === "function") args = args(home, logs);
  const url = "http://127.0.0.1:19527/";
  const server = spawn("./bin/agent-trace", [...args, "-port", "19527"], {
    stdio: "inherit",
    env: { ...process.env, HOME: home, CODEX_HOME: home },
  });
  t.after(async () => {
    if (server.exitCode === null && server.signalCode === null) {
      const done = once(server, "exit");
      server.kill();
      await done;
    }
    await rm(home, { recursive: true, force: true });
  });
  let ready = false;
  for (let n = 0; n < 60; n++) {
    if (server.exitCode !== null) break;
    if (
      await fetch(url)
        .then((r) => r.ok)
        .catch(() => false)
    ) {
      ready = true;
      break;
    }
    await delay(150);
  }
  assert.ok(ready, "demo server did not start");
  const browser = await chromium.launch({ channel: process.env.CHROME_CHANNEL || "chrome" });
  t.after(() => browser.close());
  const p = await browser.newPage({ viewport: { width: 1366, height: 900 } });
  p.setDefaultTimeout(8000);
  const errors = [];
  p.on("pageerror", (e) => errors.push(e.message));
  p.on("response", (r) => {
    if (r.status() === 404 && r.url() === url + "api/sessions" && Array.isArray(args) && !args.includes("-index")) return;
    if (!r.ok()) errors.push([r.status(), r.url()]);
  });
  return { p, errors, url, logs };
}

test(
  "dashboard: find a failed test, inspect the fix and switch project",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url } = await openDashboard(t, ["-demo"]);
    await p.goto(url);
    const rows = p.locator("tbody tr");
    assert.equal(await p.locator(".number").first().innerText(), "7");
    await p.getByLabel("按状态筛选").selectOption("失败");
    assert.equal(await rows.count(), 3);
    await rows.first().click();
    assert.match(await p.locator("dialog").innerText(), /退出码\s+1/);
    await p.getByText("查看会话时间线").click();
    assert.equal(await rows.count(), 12);
    assert.match(await rows.nth(9).innerText(), /npm test -- login[\s\S]*失败/);
    assert.match(await rows.nth(10).innerText(), /修改 src\/login.ts/);
    assert.match(await rows.last().innerText(), /npm test -- login[\s\S]*成功/);
    await p.getByRole("navigation").getByText("工具分析").click();
    await rows.first().click();
    assert.equal(await p.locator("h1").innerText(), "ctx_execute");
    await p.getByRole("navigation").getByText("运行概览").click();
    await p.getByLabel("选择项目").selectOption("api-server");
    assert.equal(await p.locator(".number").first().innerText(), "3");
    await p.setViewportSize({ width: 390, height: 844 });
    assert.equal(await p.evaluate(() => document.documentElement.scrollWidth), 390);
    assert.deepEqual(errors, []);
  },
);

test(
  "default source: read and refresh an isolated Codex rollout",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url, logs } = await openDashboard(t, []);
    const file = join(logs, "rollout-fixture.jsonl");
    const line = (type, payload, second = 0) =>
      JSON.stringify({ type, payload, timestamp: "2025-01-01T00:00:0" + second + "Z" }) + "\n";
    await writeFile(
      file,
      line("session_meta", { id: "synthetic", cwd: "/fake/fixture" }) +
        line(
          "response_item",
          { type: "function_call", call_id: "a", name: "exec_command", arguments: "private text" },
          1,
        ),
    );
    await p.goto(url);
    await p.getByText("Codex 只读").waitFor();
    await p.getByText("索引未启用").waitFor();
    await p.getByText("未完成", { exact: true }).filter({ visible: true }).first().waitFor();
    assert.equal(await p.getByText("输出节省率").count(), 0);
    await appendFile(
      file,
      line(
        "response_item",
        { type: "function_call_output", call_id: "a", output: "Exit code: 1\nprivate output" },
        2,
      ),
    );
    await p.getByRole("button", { name: "刷新" }).click();
    await p.locator("tbody").getByText("失败").waitFor();
    assert.equal(await p.locator("tbody tr").count(), 1);
    await p.locator("tbody tr").click();
    assert.match(await p.locator("dialog").innerText(), /1.00 s/);
    assert.doesNotMatch(await p.locator("body").innerText(), /private/);
    assert.deepEqual(await readdir(join(logs, "..")), ["sessions"]);
    assert.deepEqual(await readdir(logs), ["rollout-fixture.jsonl"]);
    assert.deepEqual(errors, []);
  },
);

test(
  "index initialization keeps the session view available until ready",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url } = await openDashboard(t, (home, logs) => [
      "-sessions", logs, "-index", join(home, "index.db"),
    ]);
    await p.route("**/api/index/status", (route) =>
      route.fulfill({ json: { enabled: true, ready: false, failed: false } }),
    );
    await p.goto(url);
    await p.getByText("索引初始化中").waitFor();
    await p.getByText("当前项目没有工具调用。", { exact: false }).waitFor();
    await p.unroute("**/api/index/status");
    await p.getByText("索引已就绪").waitFor();
    assert.deepEqual(errors, []);
  },
);

test(
  "index progress separates skipped lines from incomplete tails and survives a status failure",
  { timeout: 45000 },
  async (t) => {
    const { p, logs, url } = await openDashboard(t, (home, logs) => [
      "-sessions", logs, "-index", join(home, "index.db"),
    ]);
    const file = join(logs, "progress.jsonl");
    await writeFile(file, '{"type":"session_meta","payload":{"id":"demo"}}\nbad\n{"type":"turn_');
    await p.goto(url);
    const bar = p.getByRole("status").filter({ hasText: "已提交" });
    await bar.getByText("已提交 1 条").waitFor();
    await bar.getByText("跳过坏行 1 条").waitFor();
    await bar.getByText("待补全尾行 1 条").waitFor();
    const refresh = p.getByRole("button", { name: "刷新" });
    await p.route("**/api/sessions", (route) => route.abort(), { times: 1 });
    await refresh.click();
    await p.getByRole("alert").filter({ hasText: "保留上次结果" }).waitFor();
    assert.match(await bar.innerText(), /已提交 1 条/);
    await p.route("**/api/index/status", (route) => route.abort(), { times: 1 });
    await refresh.click();
    await bar.getByText("无法读取索引状态").waitFor();
    assert.match(await bar.innerText(), /已提交 1 条/);
    await appendFile(file, 'context"}\n');
    // Hold a real writer lock while the service tries to commit the completed tail.
    const db = new DatabaseSync(join(logs, "..", "index.db"));
    try {
      db.exec("BEGIN IMMEDIATE");
      await refresh.click();
      await bar.getByText("导入中断，点击刷新重试").waitFor();
      const status = await (await fetch(url + "api/index/status")).json();
      assert.equal(status.ready, true);
      assert.equal(status.retryable, true);
      assert.equal(status.committed, 1);
      assert.match(await bar.innerText(), /已提交 1 条/);
    } finally {
      db.close();
    }
    await refresh.click();
    await bar.getByText("已提交 2 条").waitFor();
    await bar.getByText("索引已就绪").waitFor();
    await bar.getByText("待补全尾行 0 条").waitFor();
    assert.match(await bar.innerText(), /跳过坏行 1 条/);
  },
);

test(
  "failed index hides its path and offers retry without legacy fallback",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url, logs } = await openDashboard(t, (home, logs) => [
      "-sessions", logs, "-index", join(home, "private-missing-dir", "index.db"),
    ]);
    await copyFile("demo/codex/rollout-example.jsonl", join(logs, "fixture.jsonl"));
    const paths = [];
    p.on("request", (r) => paths.push(new URL(r.url()).pathname));
    await p.goto(url);
    await p.getByText("索引初始化失败", { exact: false }).waitFor();
    assert.doesNotMatch(await p.locator("body").innerText(), /private-missing-dir|index\.db/);
    await p.getByRole("button", { name: "重试" }).click();
    await p.getByRole("alert").waitFor();
    assert.deepEqual(errors, [[503, url + "api/sessions"], [503, url + "api/sessions"]]);
    assert.ok(!paths.includes("/api/calls"));
  },
);

test(
  "keep the selected session when a namesake project moves ahead",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url, logs } = await openDashboard(t, []);
    const rollout = (root, name, second) =>
      JSON.stringify({ type: "session_meta", payload: { id: "same", cwd: root + "/shop" } }) +
      "\n" +
      JSON.stringify({
        type: "response_item",
        timestamp: "2026-01-01T00:00:0" + second + "Z",
        payload: { type: "function_call", name, call_id: "shared" },
      }) + "\n";
    await writeFile(join(logs, "b.jsonl"), rollout("/one", "first_tool", 1));
    await p.goto(url);
    await p.getByRole("navigation").getByText("会话记录").click();
    await p.getByRole("table").getByText("same").click();
    await p.getByText("会话时间线").waitFor();
    await writeFile(join(logs, "a.jsonl"), rollout("/two", "second_tool", 2));
    await p.getByRole("button", { name: "刷新" }).click();
    await p.locator(".recent button.selected:nth-of-type(2)").waitFor();
    assert.equal(await p.locator("tbody tr").count(), 1);
    assert.match(await p.locator("tbody").innerText(), /first_tool/);
    assert.equal(await p.getByLabel("选择项目").locator("option").count(), 3);
    assert.deepEqual(errors, []);
  },
);

test(
  "index rebuild discards open diffs, rejects stale requests and keeps the selected session",
  { timeout: 45000 },
  async (t) => {
    const { p, logs, url, errors } = await openDashboard(t, (home, dir) => [
      "-sessions", dir, "-index", join(home, "index.db"),
    ]);
    const path = join(logs, "fixture.jsonl");
    const original = await readFile("demo/codex/rollout-example.jsonl", "utf8");
    await writeFile(path, original);
    await p.goto(url);
    await p.getByRole("navigation").getByText("会话记录").click();
    await p.getByRole("table").getByText("example-login").click();
    const preview = p.locator("pre.patch");
    const view = p.getByText("查看差异", { exact: true });
    await view.first().click();
    assert.match(await preview.innerText(), /return user\?\.id/);
    await writeFile(path, original.replaceAll("return user", "return test") + "\n");
    await view.last().click();
    await p.getByRole("alert").filter({ hasText: "来源已失效" }).waitFor();
    assert.equal(await preview.count(), 0);
    assert.equal(errors.length, 1);
    assert.equal(errors[0][0], 409);
    const commands = p.locator("section.table tbody tr").filter({ hasText: "exec_command" });
    assert.equal(await commands.count(), 2);
    assert.match(await commands.first().innerText(), /成功/);
    assert.match(await commands.last().innerText(), /失败/);
    await p.getByRole("button", { name: "刷新" }).click();
    await p.getByText(/已重建 1 个文件/).waitFor();
    assert.equal(await preview.count(), 0);
    assert.equal(await p.getByText("会话时间线").count(), 1);
    await view.first().click();
    assert.match(await preview.innerText(), /return test\?\.id/);
    assert.equal(errors.length, 1);
    // A failed replacement keeps the committed session, but the displayed
    // patch no longer describes the bytes on disk.
    const db = new DatabaseSync(join(logs, "..", "index.db"));
    const refresh = p.getByRole("button", { name: "刷新" });
    try {
      db.exec("BEGIN IMMEDIATE");
      await writeFile(path, original);
      await refresh.click();
      await p.getByText("导入中断，点击刷新重试").waitFor();
      assert.equal(await p.getByText("会话时间线").count(), 1);
      assert.equal(await p.locator(".usage-chart button").count(), 8);
      assert.equal(await preview.count(), 0);
      assert.equal(await view.count(), 0);
    } finally {
      db.close();
    }
    // Force the background retry to win. Reading status must not start a scan.
    await p.waitForFunction(async () => {
      const status = await (await fetch("/api/live/status")).json();
      return !status.retryable && status.rebuilt === 1;
    }, undefined, { polling: 100 });
    const updated = p.waitForResponse(url + "api/index/status");
    await refresh.click();
    assert.equal((await (await updated).json()).rebuilt, 1);
    await p.getByText(/已重建 1 个文件/).waitFor();
    await view.first().click();
    assert.match(await preview.innerText(), /return user\?\.id/);
    assert.equal(errors.length, 1);
  },
);

test(
  "inspect file changes and context without fetching code until requested",
  { timeout: 45000 },
  async (t) => {
    const { p, errors, url, logs } = await openDashboard(t, []);
    await copyFile("demo/codex/rollout-example.jsonl", join(logs, "rollout-example.jsonl"));
    let diffRequests = 0;
    p.on("request", (r) => {
      if (r.url().includes("/api/changes/")) diffRequests++;
    });
    await p.goto(url);
    await p.getByRole("navigation").getByText("会话记录").click();
    await p.getByRole("table").getByText("example-login").click();
    await p.getByText("上下文变化").waitFor();
    assert.match(await p.locator(".usage-grid").innerText(), /12,500/);
    assert.equal(await p.locator(".usage-chart .compact").count(), 1);
    assert.equal(await p.locator(".change").count(), 2);
    assert.equal(diffRequests, 0);
    await p.getByText("查看差异").first().click();
    assert.match(await p.locator("pre.patch").innerText(), /return user\?\.id/);
    await p.getByText("查看逐次记录", { exact: false }).click();
    assert.match(await p.locator(".review table").innerText(), /-9,100/);
    await p.setViewportSize({ width: 390, height: 844 });
    assert.equal(await p.evaluate(() => document.documentElement.scrollWidth), 390);
    assert.equal(diffRequests, 1);
    assert.deepEqual(errors, []);
  },
);

test("session list retries 503 and reads only the selected session", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "fixture.db"),
  ]);
  await copyFile("demo/codex/rollout-example.jsonl", join(logs, "demo.jsonl"));
  const paths = [];
  p.on("request", (r) => paths.push(new URL(r.url()).pathname));
  await p.route("**/api/sessions", (route) => route.fulfill({ status: 503, body: "unavailable" }), { times: 1 });
  await p.goto(url);
  await p.waitForLoadState("networkidle");
  assert.ok(paths.includes("/api/sessions"));
  await p.getByRole("button", { name: "重试" }).click();
  await p.getByRole("table").getByText("example-login").click();
  await p.getByText("会话时间线").waitFor();
  assert.equal(await p.locator("section.table tbody tr").count(), 4);
  assert.equal(paths.filter((path) => path === "/api/sessions").length, 2);
  assert.ok(!paths.includes("/api/calls"));
  assert.deepEqual(errors, [[503, url + "api/sessions"]]);
});

async function writePagedSession(logs) {
  const lines = [{ type: "session_meta", payload: { id: "paged", cwd: "/sample/shop" } }];
  for (let i = 0; i < 26; i++) {
    const timestamp = i ? "2026-01-02T00:00:00Z" : "2026-01-01T00:00:00Z";
    const call_id = "run-" + i;
    lines.push(
      { timestamp, type: "response_item", payload: { type: "function_call", call_id, name: i ? "read" : "exec_command" } },
      { timestamp, type: "response_item", payload: { type: "function_call_output", call_id, output: i ? { isError: false } : "Exit code: 1\n" } },
    );
  }
  await writeFile(join(logs, "paged.jsonl"), lines.map((line) => JSON.stringify(line)).join("\n") + "\n");
}

test("switching sessions discards a late call page", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  await writePagedSession(logs);
  await copyFile("demo/codex/rollout-example.jsonl", join(logs, "demo.jsonl"));
  await p.goto(url);
  await p.getByRole("table").getByText("paged", { exact: true }).click();
  let release, started;
  const gate = new Promise((resolve) => { release = resolve; });
  const pending = new Promise((resolve) => { started = resolve; });
  await p.route("**/calls?*cursor=*", async (route) => {
    const response = await route.fetch();
    started();
    await gate;
    await route.fulfill({ response });
  }, { times: 1 });
  const rows = p.locator("section.table tbody tr");
  const loading = p.getByText("正在加载调用…", { exact: true });
  try {
    await p.getByRole("button", { name: "加载更多" }).click();
    await pending;
    await loading.waitFor();
    await p.locator(".recent").getByText("example-login", { exact: true }).click();
    await rows.getByText("src/login.ts", { exact: true }).waitFor();
    assert.equal(await loading.count(), 0);
  } finally {
    release();
  }
  await p.waitForLoadState("networkidle");
  assert.equal(await rows.count(), 4);
  assert.equal(await rows.getByText("失败", { exact: true }).count(), 1);
  assert.equal(await loading.count(), 0);
  assert.deepEqual(errors, []);
});

test("timeline retries a page and locates a filtered call without changing stats", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  await writePagedSession(logs);
  await p.goto(url);
  const detail = p.waitForResponse((r) => new URL(r.url()).pathname.endsWith("/snapshot"));
  await p.getByRole("table").getByText("paged", { exact: true }).click();
  const first = await (await detail).json();
  assert.equal(first.calls.length, 25);
  assert.ok(first.nextCursor);
  const rows = p.locator("section.table tbody tr");
  await rows.nth(24).waitFor();
  const firstTime = await rows.first().locator("td").first().innerText();
  assert.match(firstTime, /^\d{2}-\d{2} /);
  const scope = p.locator(".usage-scope");
  await scope.filter({ hasText: /整段会话 · 26 次调用/ }).waitFor();
  const stats = await scope.innerText();
  assert.match(stats, /整段会话 · 26 次调用/);
  await p.route("**/calls?*cursor=*", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await p.getByRole("button", { name: "加载更多" }).click();
  await p.getByRole("alert").getByText("重试").waitFor();
  assert.equal(await rows.count(), 25);
  await p.getByRole("button", { name: "重试" }).click();
  await rows.nth(25).getByText("失败").waitFor();
  assert.equal(await rows.count(), 26);
  assert.equal(await rows.first().locator("td").first().innerText(), firstTime);
  await rows.nth(25).click();
  await p.getByRole("button", { name: "关闭" }).click();
  await p.getByLabel("按状态筛选").selectOption("成功");
  await rows.nth(24).waitFor();
  const exact = p.waitForResponse((r) => new URL(r.url()).searchParams.has("callKey"));
  await p.getByRole("button", { name: "定位已选调用" }).click();
  assert.equal((await (await exact).json()).items.length, 1);
  await rows.getByText("失败").waitFor();
  assert.equal(await rows.count(), 1);
  assert.equal(await rows.first().getAttribute("aria-selected"), "true");
  assert.match(await rows.first().locator("td").first().innerText(), /^\d{2}-\d{2} /);
  await p.getByRole("button", { name: "全部调用" }).click();
  await rows.nth(24).waitFor();
  await p.getByLabel("按状态筛选").selectOption("失败");
  await rows.getByText("失败").waitFor();
  assert.equal(await rows.count(), 1);
  assert.equal(await scope.innerText(), stats);
  assert.equal(errors.length, 1);
  assert.equal(errors[0][0], 503);
});

test("paging keeps equal timestamps distinct and switches between namesake projects", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  for (let i = 0; i < 52; i++) {
    const cwd = i === 51 ? "/other/shop" : "/sample/shop";
    const meta = { type: "session_meta", payload: { id: "row-" + i, cwd } };
    const call = { type: "response_item", timestamp: "2026-01-01T00:00:00Z",
      payload: { type: "function_call", name: "read", call_id: "shared" } };
    await writeFile(join(logs, i + ".jsonl"), JSON.stringify(meta) + "\n" + JSON.stringify(call) + "\n");
  }
  const first = p.waitForResponse(url + "api/sessions");
  await p.goto(url);
  const { items } = await (await first).json();
  const project = items.find((item) => item.session !== "row-51").projectId;
  const picker = p.getByLabel("选择项目");
  // Delay the real project response while the user reopens the session tab.
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  await p.route("**/api/sessions?projectId=" + project, async (route) => {
    const response = await route.fetch();
    await gate;
    await route.fulfill({ response });
  }, { times: 1 });
  const scoped = p.waitForResponse((r) => new URL(r.url()).searchParams.get("projectId") === project);
  await picker.selectOption(project);
  await p.getByRole("navigation").getByText("会话记录").click();
  const rows = p.locator("tbody tr");
  await p.getByText("正在加载…", { exact: true }).waitFor();
  assert.equal(await rows.count(), 0);
  release();
  const more = p.getByRole("button", { name: "加载更多" });
  await scoped;
  for (const size of [25, 50, 51]) {
    if (size > 25) await more.click();
    await rows.nth(size - 1).waitFor();
    assert.equal(await rows.count(), size);
  }
  const ids = await rows.locator("button").allTextContents();
  assert.deepEqual(new Set(ids), new Set(Array.from({ length: 51 }, (_, i) => "row-" + i)));
  assert.equal(await more.count(), 0);
  // Let an older response arrive after switching back to the smaller project.
  let finish, started;
  const delayed = new Promise((resolve) => { finish = resolve; });
  const pending = new Promise((resolve) => { started = resolve; });
  await p.route("**/api/sessions", async (route) => {
    const response = await route.fetch();
    started();
    await delayed;
    await route.fulfill({ response });
  }, { times: 1 });
  await picker.selectOption("");
  await pending;
  const options = await picker.locator("option").evaluateAll((opts) => opts.map((o) => o.value));
  await picker.selectOption(options.find((id) => id && id !== project));
  await rows.getByText("row-51", { exact: true }).waitFor();
  finish();
  await p.waitForLoadState("networkidle");
  assert.deepEqual(await rows.locator("button").allTextContents(), ["row-51"]);
  assert.equal(await more.count(), 0);
  assert.deepEqual(errors, []);
});

test("refresh clears a vanished session and keeps the project selector honest", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  const original = await readFile("demo/codex/rollout-example.jsonl", "utf8");
  const file = join(logs, "login.jsonl");
  await writeFile(file, original);
  await writeFile(join(logs, "other.jsonl"), original.replace("example-login", "other-session").replace("/sample/shop", "/other/work"));
  await p.goto(url);
  const picker = p.getByLabel("选择项目");
  await picker.selectOption({ label: "shop" });
  await p.getByRole("table").getByText("example-login").click();
  await p.getByText("查看差异", { exact: true }).first().click();
  await p.locator("pre.patch").waitFor();

  const scope = await picker.inputValue();
  // A transient snapshot failure keeps the last good view.
  await p.route("**/api/sessions/*/snapshot?*", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await p.getByRole("button", { name: "刷新", exact: true }).click();
  await p.getByRole("alert").filter({ hasText: "保留上次结果" }).waitFor();
  assert.equal(await p.locator("pre.patch").count(), 1);

  await rm(file);
  await p.getByRole("button", { name: "刷新", exact: true }).click();
  await p.getByRole("alert").filter({ hasText: "所选会话已不存在" }).waitFor();
  assert.equal(await p.locator("pre.patch, .session-stats").count(), 0);
  assert.equal(await p.getByText("example-login").count(), 0);
  assert.equal(await picker.inputValue(), scope);
  assert.equal(await picker.locator("option:checked").innerText(), "所选项目暂无会话");
  await picker.selectOption("");
  await p.getByRole("table").getByText("other-session").click();
  await p.getByText("会话时间线").waitFor();
  assert.deepEqual(errors.map(([status]) => status), [503, 404]);
  assert.equal(errors[0][1], errors[1][1]);
});

test("indexed patches load once, cancel on session change and respect byte limits", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  const demo = await readFile("demo/codex/rollout-example.jsonl", "utf8");
  await writeFile(join(logs, "demo.jsonl"), demo);
  await writeFile(join(logs, "other.jsonl"), demo.replaceAll("example-login", "other-session")
    .replaceAll("src/login.ts", "src/other.ts").replaceAll("+return user?.id ?? null;", "+" + "a".repeat(65535) + "界"));
  const requests = [];
  p.on("request", (r) => {
    if (r.url().includes("/api/changes/")) requests.push(r.method());
  });
  await p.goto(url);
  await p.getByRole("table").getByText("example-login", { exact: true }).click();
  const login = p.locator(".change").filter({ hasText: "src/login.ts" });
  await login.waitFor();
  assert.deepEqual(requests, []);
  await login.getByText("src/login.ts").click();
  assert.match(await login.locator(".patch").innerText(), /return user\?\.id/);
  assert.deepEqual(requests, ["POST"]);

  // An already loaded preview must not survive a round trip or refetch itself.
  const other = p.locator(".change").filter({ hasText: "src/other.ts" });
  const switchTo = async (name, target) => {
    await p.locator(".recent").getByText(name, { exact: true }).click();
    await target.waitFor();
    assert.equal(await p.locator(".patch").count(), 0);
    assert.doesNotMatch(await p.locator("body").textContent(), /return user\?\.id/);
  };
  await switchTo("other-session", other);
  await switchTo("example-login", login);
  assert.deepEqual(requests, ["POST"]);
  await login.getByText("src/login.ts").click();
  assert.match(await login.locator(".patch").innerText(), /return user\?\.id/);
  assert.deepEqual(requests, ["POST", "POST"]);

  // Delay a real response for the second file while the first preview is open.
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  await p.route("**/api/changes/**", async (route) => {
    const response = await route.fetch();
    await gate;
    await route.fulfill({ response });
  }, { times: 1 });
  const cancelled = p.waitForEvent("requestfailed", (r) => r.url().includes("/api/changes/"));
  try {
    await p.locator(".change").filter({ hasText: "tests/login.test.ts" }).getByText("查看差异").click();
    await p.getByText("取消加载").waitFor();
    await switchTo("other-session", other);
  } finally {
    release();
  }
  await cancelled;
  await p.waitForLoadState("networkidle");
  assert.equal(await p.locator(".patch").count(), 0);
  await other.getByText("查看差异").click();
  await p.getByText(/预览仅显示前/).waitFor();
  const patch = await p.locator(".patch").textContent();
  assert.ok(!patch.includes("�") && Buffer.byteLength(patch.trimEnd()) <= 65536);
  assert.deepEqual(requests, ["POST", "POST", "POST", "POST"]);
  assert.deepEqual(errors, []);
});

test("live collection counts committed changes and preserves pending updates on disconnect", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  const changes = [];
  p.on("request", (request) => {
    const params = new URL(request.url()).searchParams;
    if (params.has("recent") && params.has("sessionKey")) changes.push(params.getAll("sessionKey"));
  });
  const first = join(logs, "a.jsonl");
  const second = join(logs, "b.jsonl");
  const meta = (id) => JSON.stringify({ type: "session_meta", payload: { id, cwd: "/demo/live" } }) + "\n";
  const line = JSON.stringify({
    timestamp: "2026-01-02T00:00:01Z", type: "response_item",
    payload: { type: "function_call", name: "exec_command", call_id: "x", arguments: "private-synthetic-command" },
  }) + "\n";
  await writeFile(first, meta("one"));
  await writeFile(second, meta("two"));
  await p.goto(url);
  await p.getByRole("button", { name: "实时采集" }).click();
  await p.getByText("采集中", { exact: true }).waitFor();
  const pending = p.locator("section").filter({ hasText: "待更新" }).locator(".number");
  const progress = p.locator("section").filter({ hasText: "已提交记录" });
  assert.equal(await pending.innerText(), "0 次");
  await appendFile(first, line.slice(0, 50));
  await appendFile(second, line);
  await progress.getByText(/待补全 1 条/).waitFor();
  assert.equal(await pending.innerText(), "1 次");
  assert.equal(await progress.locator(".number").innerText(), "3 条");
  const recent = p.getByRole("table", { name: "最近调用" });
  await recent.getByText("two", { exact: true }).waitFor();
  assert.equal(await recent.locator("tbody tr").count(), 1);
  await appendFile(first, line.slice(50));
  await pending.filter({ hasText: /^2 次$/ }).waitFor();
  assert.equal(await progress.locator(".number").innerText(), "4 条");
  await recent.getByText("one", { exact: true }).waitFor();
  assert.equal(await recent.locator("tbody tr").count(), 2);
  assert.deepEqual(changes.map((keys) => keys.length), [1, 1]);
  assert.notEqual(changes[0][0], changes[1][0]);

  const refresh = p.getByRole("button", { name: "刷新", exact: true });
  await p.route("**/api/live/status?refresh=1", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await refresh.click();
  await p.getByText(/连接已断开/).waitFor();
  assert.equal(await pending.innerText(), "2 次");
  const success = p.waitForResponse((r) => r.url() === url + "api/live/status?refresh=1" && r.ok());
  await refresh.click();
  const response = await success;
  assert.equal(response.headers()["cache-control"], "no-store");
  const status = await response.json();
  assert.equal(status.seq, 2);
  assert.ok(status.committedAt > 0 && status.lastSuccess >= status.committedAt);
  assert.ok(!JSON.stringify(status).includes("private-synthetic-command"));
  await p.getByText("采集中", { exact: true }).waitFor();
  assert.equal(await pending.innerText(), "0 次");
  const commit = p.locator("section").filter({ hasText: "最近提交" }).locator("time");
  assert.equal(await commit.getAttribute("datetime"), new Date(status.committedAt).toISOString());
  await p.getByRole("button", { name: "会话记录", exact: true }).click();
  await p.getByRole("table").getByText("one", { exact: true }).waitFor();
  assert.equal(await p.getByRole("table").getByText("two", { exact: true }).count(), 1);
  assert.deepEqual(errors, [[503, url + "api/live/status?refresh=1"]]);
});

test("live stream replays after 7 without duplicates and closes on navigation", { timeout: 45000 }, async (t) => {
  const { p, url, logs, errors } = await openDashboard(t, (home, dir) => [
    "-sessions", dir, "-index", join(home, "index.db"),
  ]);
  const path = join(logs, "stream.jsonl");
  const line = (n) => JSON.stringify({ type: "response_item", timestamp: "2026-01-02T00:00:01Z",
    payload: { type: "function_call", call_id: "x" + n, name: "tool_" + n, arguments: "synthetic-private" } }) + "\n";
  const scan = async () => (await (await fetch(url + "api/live/status?refresh=1")).json()).seq;
  await writeFile(path, JSON.stringify({ type: "session_meta", payload: { id: "stream", cwd: "/demo/live" } }) +
    "\n" + Array.from({ length: 6 }, (_, i) => line(i + 1)).join(""));
  assert.equal(await scan(), 6);

  // Forward the actual event stream. End the first connection, and gate
  // the next one until the offline writes have been committed.
  const ready = Promise.withResolvers();
  const held = Promise.withResolvers();
  let holdChanges = false;
  const connections = new Set();
  const headers = [];
  const proxy = createServer(async (req, res) => {
    const stream = req.url.startsWith("/api/events");
    if (stream) {
      headers.push(req.headers["last-event-id"]);
      if (headers.length > 1) await ready.promise;
    }
    if (res.destroyed) return;
    const upstream = request(url, {
      path: req.url,
      headers: { ...req.headers, host: new URL(url).host },
    }, (response) => {
      if (holdChanges && req.url.includes("sessionKey=")) {
        // Keep a real response from the previous generation in flight.
        held.resolve(res);
        return;
      }
      if (stream) connections.add(res);
      res.writeHead(response.statusCode, response.headers);
      response.pipe(res);
    });
    res.on("close", () => {
      connections.delete(res);
      upstream.destroy();
    });
    upstream.on("error", () => res.destroy());
    req.pipe(upstream);
  });
  proxy.listen(0, "127.0.0.1");
  await once(proxy, "listening");
  t.after(() => { ready.resolve(); proxy.closeAllConnections(); proxy.close(); });

  const session = await p.context().newCDPSession(p);
  await session.send("Network.enable");
  const frames = [];
  session.on("Network.eventSourceMessageReceived", (event) => frames.push(event));
  const pages = [];
  p.on("request", (req) => {
    const query = new URL(req.url());
    if (query.pathname === "/api/live/status" && query.searchParams.has("recent")) pages.push(query.searchParams);
  });
  await p.goto("http://127.0.0.1:" + proxy.address().port + "/");
  await p.getByRole("button", { name: "实时采集" }).click();
  const table = p.getByRole("table", { name: "最近调用" });
  await table.getByText("tool_6").waitFor();
  await appendFile(path, line(7));
  assert.equal(await scan(), 7);
  await table.getByText("tool_7").waitFor();
  assert.equal(connections.size, 1);
  [...connections][0].end();
  await p.getByText(/连接已断开/).waitFor();
  await appendFile(path, line(8) + line(9));
  assert.equal(await scan(), 9);
  const reconnect = p.waitForResponse((res) => res.url().includes("/api/events?"));
  ready.resolve();
  await reconnect;
  await appendFile(path, line(10));
  assert.equal(await scan(), 10);
  await table.getByText("tool_10").waitFor();
  assert.deepEqual(headers, [undefined, "7"]);
  assert.deepEqual(frames.map((event) => event.eventId), ["7", "8", "9", "10"]);
  assert.ok(frames.every((event) => event.eventName === "call" && !event.data.includes("synthetic-private")));
  const key = JSON.parse(frames[0].data).sessionKey;
  assert.ok(pages.length >= 3 && pages.slice(1).every((query) => query.get("sessionKey") === key));
  assert.equal(await table.locator("tbody tr").count(), 10);
  for (const n of [8, 9, 10]) assert.equal(await table.getByText("tool_" + n, { exact: true }).count(), 1);
  await appendFile(path, JSON.stringify({ type: "response_item", payload: {
    type: "function_call_output", call_id: "x10", output: { isError: false } } }) + "\n");
  assert.equal(await scan(), 11);
  await table.getByRole("row").filter({ hasText: "tool_10" }).getByText("成功").waitFor();
  assert.equal(await table.locator("tbody tr").count(), 10);
  holdChanges = true;
  await appendFile(path, line(11));
  assert.equal(await scan(), 12);
  const stale = await held.promise;
  const cancelled = once(stale, "close");
  const restarted = p.waitForResponse((res) => res.url().endsWith("/api/events?after=13"));
  await writeFile(path, "");
  assert.equal(await scan(), 13);
  await Promise.all([cancelled, restarted]);
  assert.equal(stale.writableEnded, false);
  await p.getByText("等待调用记录").waitFor();
  assert.equal(await table.count(), 0);
  assert.ok(frames.some((frame) => frame.eventName === "reset" && frame.eventId === "13"));
  assert.equal(connections.size, 1);
  const closed = once([...connections][0], "close");
  await p.getByRole("button", { name: "会话记录", exact: true }).click();
  await closed;
  assert.equal(connections.size, 0);
  assert.deepEqual(errors, []);
});
