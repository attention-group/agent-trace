import { copyFile, mkdtemp, mkdir, writeFile, appendFile, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { setTimeout as delay } from "node:timers/promises";
import test from "node:test";
import { isValidPoint, validPoints, usageSources, fmtSources, fmtSource } from "./src/usage.ts";
import { inputSummary, statsCells, statsFromPoints, statsScopeLabel, fmtMs } from "./src/stats.ts";
import { analyzeContextTrend, compactionDiff, sameLocation, signedDelta } from "./src/trend.ts";

test("usage helpers count measured input, keep zero values and label missing unknown", () => {
  const points = [
    { input: 120, source: "token_count" },
    { input: 120, source: "token_count+token_usage_record" },
    { input: 0 },
    { compacted: true, source: "compaction" },
    { source: "token_usage_record" },
  ];
  assert.equal(validPoints(points), 3);
  assert.equal(isValidPoint(points[3]), false);
  assert.deepEqual(usageSources(points), ["token_count", "token_usage_record"]);
  assert.equal(fmtSources([]), "未知");
  assert.equal(fmtSource(points[4]), "token_usage_record");
  assert.equal(fmtSource({}), "未知");
  assert.equal(fmtSource({ input: 120, source: "token_count+token_usage_record" }), "token_count + token_usage_record");
});

test("stats card renders fixed whole-session response with explicit units", () => {
  const fixed = {
    calls: { total: 4, success: 3, failed: 1, unknown: 0, pending: 0 },
    duration: { samples: 2, meanMs: 60000 },
    input: { peak: 12500, latest: 3900, compactions: 1, validPoints: 7 },
    outputBytes: 26,
    cost: null,
  };
  const cells = Object.fromEntries(statsCells(fixed).map((c) => [c.label, c.value]));
  assert.equal(cells["输入峰值"], "12,500 Token");
  assert.equal(cells["最近输入"], "3,900 Token");
  assert.equal(cells["压缩次数"], "1 次");
  assert.equal(cells["有效点数"], "7");
  assert.equal(cells["调用状态"], "成功 3 · 失败 1 · 未知 0 · 未完成 0");
  assert.equal(cells["有效耗时样本"], "2 项 · 平均 60.00 s");
  assert.equal(cells["输出字节"], "26 字节");
  assert.equal(cells["费用"], "未知");

  const zero = {
    duration: { samples: 1, meanMs: 0 },
    input: { peak: 0, latest: 0, compactions: 0, validPoints: 1 },
    outputBytes: 0,
    cost: 0,
  };
  const measured = Object.fromEntries(statsCells(zero).map((c) => [c.label, c.value]));
  assert.equal(measured["输入峰值"], "0 Token");
  assert.equal(measured["有效耗时样本"], "1 项 · 平均 0 ms");
  assert.equal(measured["输出字节"], "0 字节");
  assert.equal(measured["费用"], "¥0.00");
  assert.equal(measured["调用状态"], "未知");

  const live = statsFromPoints([
    { input: 120, source: "token_count" },
    { compacted: true, source: "compaction" },
    { input: 0, source: "token_count" },
    {},
  ]);
  assert.deepEqual(live.input, { peak: 120, latest: 0, compactions: 1, validPoints: 2 });
  const derived = Object.fromEntries(statsCells(live).map((c) => [c.label, c.value]));
  assert.equal(derived["调用状态"], "未知");
  assert.equal(derived["输出字节"], "未知");
  assert.equal(derived["费用"], "未知");
  assert.equal(inputSummary([]).peak, null);
  assert.equal(fmtMs(249.6), "250 ms");
});

test("stats helpers keep measured zero separate from unknown", () => {
  const unknown = Object.fromEntries(
    statsCells({ calls: null, duration: null, input: { peak: null, latest: null, compactions: 0, validPoints: 0 }, outputBytes: null, cost: null }).map((c) => [c.label, c.value]),
  );
  assert.equal(unknown["输入峰值"], "未知");
  assert.equal(unknown["最近输入"], "未知");
  assert.equal(unknown["压缩次数"], "0 次");
  assert.equal(unknown["调用状态"], "未知");
  assert.equal(unknown["有效耗时样本"], "未知");
  assert.equal(unknown["输出字节"], "未知");
  assert.equal(unknown["费用"], "未知");

  const emptyAverage = Object.fromEntries(
    statsCells({
      calls: { total: 1, success: 1, failed: 0, unknown: 0, pending: 0 },
      duration: { samples: 0, meanMs: null },
      input: { peak: 0, latest: 0, compactions: 0, validPoints: 1 },
      outputBytes: 0,
      cost: null,
    }).map((c) => [c.label, c.value]),
  );
  assert.equal(emptyAverage["有效耗时样本"], "0 项");
  assert.equal(emptyAverage["输入峰值"], "0 Token");
  assert.equal(emptyAverage["输出字节"], "0 字节");

  const fromMissing = statsFromPoints([{ source: "token_usage_record" }, { compacted: true }]);
  assert.deepEqual(fromMissing.input, { peak: null, latest: null, compactions: 1, validPoints: 0 });
  assert.equal(fmtMs(null), "未知");
  assert.equal(fmtMs(0), "0 ms");
  assert.equal(fmtMs(999.4), "999 ms");
  assert.equal(fmtMs(1000), "1.00 s");
});

test("stats scope label names the whole-session range", () => {
  assert.match(statsScopeLabel({ calls: 4, points: 8 }), /整段会话.*4 次调用.*8 个用量点/);
  assert.match(statsScopeLabel(undefined), /整段会话/);
});

async function openSessions(t, files, { index = false, port = 19528 } = {}) {
  const home = await mkdtemp(join(tmpdir(), "agent-trace-usage-"));
  const logs = join(home, "sessions");
  await mkdir(logs);
  for (const [name, source] of files) {
    if (source.lines) await writeFile(join(logs, name), source.lines.join("\n") + "\n");
    else await copyFile(source, join(logs, name));
  }
  const url = `http://127.0.0.1:${port}/`;
  const args = ["-port", String(port)];
  if (index) args.push("-sessions", logs, "-index", join(home, "trace.db"));
  const server = spawn("./bin/agent-trace", args, {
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
  await p.goto(url);
  return { p, errors, logs };
}

async function openSession(p, name) {
  await p.getByRole("navigation").getByText("会话记录").click();
  await p.getByRole("table").getByText(name).click();
  await p.getByText("上下文变化").waitFor();
  return p.locator(".usage-grid").innerText();
}

test("usage view: example-login shows 7 valid points and 1 compaction", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openSessions(t, [["rollout-example.jsonl", "demo/codex/rollout-example.jsonl"]]);
  const grid = await openSession(p, "example-login");
  assert.match(grid, /最近输入\s*3,900/);
  assert.match(grid, /压缩节点\s*1/);
  assert.match(grid, /有效点数\s*7/);
  assert.match(grid, /用量来源\s*token_count/);
  assert.equal(await p.locator(".usage-chart .compact").count(), 1);
  assert.equal(await p.locator(".usage-chart button").count(), 8);
  await p.getByText("查看逐次记录", { exact: false }).click();
  assert.equal(await p.locator(".review table tbody tr").count(), 8);
  assert.equal(await p.locator(".review table tbody td.marker").count(), 1);
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /输入峰值\s*12,500 Token/);
  assert.match(stats, /最近输入\s*3,900 Token/);
  assert.match(stats, /压缩次数\s*1 次/);
  assert.match(stats, /有效点数\s*7/);
  assert.match(stats, /输出字节\s*未知/);
  assert.match(stats, /费用\s*未知/);
  assert.deepEqual(errors, []);
});

test("usage view: mirror, missing input, zero input and compaction stay separate", { timeout: 45000 }, async (t) => {
  const lines = [
    `{"timestamp":"2025-01-02T00:00:00Z","type":"session_meta","payload":{"id":"synthetic","cwd":"/tmp/demo"}}`,
    `{"timestamp":"2025-01-02T00:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":120,"cached_input_tokens":90,"output_tokens":10},"total_token_usage":{"total_tokens":130},"model_context_window":1000}}}`,
    `{"timestamp":"2025-01-02T00:00:02Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":120,"output_tokens":10}}}`,
    `{"timestamp":"2025-01-02T00:00:03Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":120,"output_tokens":10}}}`,
    `{"timestamp":"2025-01-02T00:00:04Z","type":"token_usage_record","payload":{"response_id":"r-missing","usage":{"output_tokens":5}}}`,
    `{"timestamp":"2025-01-02T00:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":99999}}}}`,
    `{"timestamp":"2025-01-02T00:00:06Z","type":"token_usage_record","payload":{"response_id":"r-zero","usage":{"input_tokens":0}}}`,
    `{"timestamp":"2025-01-02T00:00:07Z","type":"compacted","payload":{}}`,
    `{"timestamp":"2025-01-02T00:00:08Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
  ];
  const { p, errors } = await openSessions(t, [["synthetic.jsonl", { lines }]]);
  const grid = await openSession(p, "synthetic");
  assert.match(grid, /最近输入\s*0/);
  assert.match(grid, /压缩节点\s*1/);
  assert.match(grid, /有效点数\s*2/);
  assert.match(grid, /用量来源\s*token_count \+ token_usage_record/);
  assert.equal(await p.locator(".usage-chart .compact").count(), 1);
  assert.equal(await p.locator(".usage-chart button").count(), 3);
  await p.getByText("查看逐次记录", { exact: false }).click();
  assert.equal(await p.locator(".review table tbody tr").count(), 3);
  assert.equal(await p.locator(".review table tbody td.marker").count(), 1);
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /输入峰值\s*120 Token/);
  assert.match(stats, /最近输入\s*0 Token/);
  assert.match(stats, /有效点数\s*2/);
  assert.deepEqual(errors, []);
});

test("trend helpers compute observed deltas and compaction gaps", () => {
  const point = (at, extra) => ({
    sessionKey: "sk",
    session: "s",
    project: "p",
    at,
    turn: 1,
    ...extra,
  });
  const trend = analyzeContextTrend([
    point(1000, { input: 100 }),
    point(2000, { input: 160 }),
    point(3000, { compacted: true, source: "compaction" }),
    point(4000, { input: 20 }),
  ]);
  assert.deepEqual(trend.metrics, { peak: 160, largestIncrease: 60, compactions: 1, validPoints: 3 });
  assert.equal(trend.steps[0].delta, undefined);
  assert.equal(trend.steps[1].delta, 60);
  assert.equal(trend.steps[2].delta, undefined);
  assert.equal(trend.steps[3].delta, -140);
  assert.equal(trend.compactions[0].before, 160);
  assert.equal(trend.compactions[0].after, 20);
  assert.equal(trend.compactions[0].delta, -140);
  assert.equal(trend.largestIncreaseAt?.at, 2000);
  assert.equal(trend.peakAt?.at, 2000);
  assert.equal(sameLocation(trend.compactions[0], trend.steps[2]), true);
  assert.equal(signedDelta(-9100), "-9,100");
  assert.equal(compactionDiff(undefined), "压缩前后观测差未知");
});

test("trend locations disambiguate observations sharing one timestamp", () => {
  const point = (extra) => ({
    sessionKey: "sk",
    session: "s",
    project: "p",
    at: 1767225600000,
    turn: 1,
    ...extra,
  });
  const trend = analyzeContextTrend([
    point({ input: 100, source: "token_usage_record" }),
    point({ input: 160, source: "token_usage_record" }),
    point({ compacted: true, source: "compaction" }),
  ]);
  assert.deepEqual(trend.metrics, { peak: 160, largestIncrease: 60, compactions: 1, validPoints: 2 });
  assert.deepEqual(trend.largestIncreaseAt, { sessionKey: "sk", turn: 1, at: 1767225600000, index: 1 });
  assert.equal(trend.compactions[0].sessionKey, "sk");
  assert.equal(trend.compactions[0].turn, 1);
  assert.equal(trend.compactions[0].at, 1767225600000);
  assert.equal(trend.compactions[0].index, 2);
  assert.equal(trend.compactions[0].before, 160);
  assert.equal(trend.compactions[0].after, undefined);
  assert.equal(trend.compactions[0].delta, undefined);
  assert.equal(sameLocation(trend.largestIncreaseAt, trend.steps[0]), false);
  assert.equal(sameLocation(trend.largestIncreaseAt, trend.steps[1]), true);
  assert.equal(sameLocation(trend.compactions[0], trend.largestIncreaseAt), false);
  assert.equal(sameLocation(trend.compactions[0], trend.steps[2]), true);
});

test("usage view: clicking growth and compaction locates the matching turn", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openSessions(t, [["rollout-example.jsonl", "demo/codex/rollout-example.jsonl"]]);
  const grid = await openSession(p, "example-login");
  assert.match(grid, /最大单次增长\s*\+2,600\s*第 1 轮/);
  assert.match(grid, /压缩节点\s*1\s*第 2 轮/);

  await p.getByLabel("定位最大单次增长").click();
  assert.equal(await p.locator(".usage-chart button.located").count(), 1);
  assert.match(await p.locator(".usage-note").innerText(), /已定位 · 第 1 轮[\s\S]*变化 \+2,600/);
  await p.getByText("查看逐次记录", { exact: false }).click();
  assert.equal(await p.locator(".review table tbody tr.located").count(), 1);
  assert.match(await p.locator(".review table tbody tr.located").innerText(), /^\S+ \S+\s+1\s+6,800\s+\+2,600/);

  await p.getByLabel("定位压缩节点").click();
  assert.equal(await p.locator(".usage-chart button.located.compact").count(), 1);
  const note = await p.locator(".usage-note").innerText();
  assert.match(note, /已定位 · 第 2 轮/);
  assert.match(note, /压缩前 12,500 → 压缩后 3,400 · 观测差 -9,100/);
  assert.match(note, /不代表费用节省/);
  const marker = await p.locator(".review table tbody td.marker").innerText();
  assert.match(marker, /压缩前 12,500 → 压缩后 3,400 · 观测差 -9,100/);
  assert.match(await p.locator(".review table tbody tr").first().innerText(), /\t4,200\t未知\t/);
  assert.deepEqual(errors, []);
});

test("usage view: same-timestamp observations locate growth and compaction uniquely", { timeout: 45000 }, async (t) => {
  const lines = [
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"session_meta","payload":{"id":"same-ms","cwd":"/tmp/demo"}}`,
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"turn_context","payload":{"turn_id":"turn-1"}}`,
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":100,"output_tokens":5}}}`,
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"token_usage_record","payload":{"response_id":"r2","usage":{"input_tokens":160,"output_tokens":5}}}`,
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"compacted","payload":{}}`,
  ];
  const other = [
    `{"timestamp":"2026-01-01T00:00:01.000Z","type":"session_meta","payload":{"id":"other","cwd":"/tmp/demo"}}`,
    `{"timestamp":"2026-01-01T00:00:02.000Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":50}}}`,
  ];
  const { p, errors } = await openSessions(t, [
    ["same-ms.jsonl", { lines }],
    ["other.jsonl", { lines: other }],
  ]);
  const grid = await openSession(p, "same-ms");
  assert.match(grid, /最大单次增长\s*\+60\s*第 1 轮/);
  assert.match(grid, /压缩节点\s*1\s*第 1 轮/);
  assert.equal(await p.locator(".usage-chart button").count(), 3);

  await p.getByLabel("定位最大单次增长").click();
  assert.equal(await p.locator(".usage-chart button.located").count(), 1);
  assert.match(await p.locator(".usage-chart button.located").getAttribute("aria-label"), /输入 160 变化 \+60/);
  assert.match(await p.locator(".usage-note").innerText(), /已定位 · 第 1 轮[\s\S]*输入 160/);

  await p.getByLabel("定位压缩节点").click();
  assert.equal(await p.locator(".usage-chart button.located").count(), 1);
  assert.equal(await p.locator(".usage-chart button.located.compact").count(), 1);
  assert.match(await p.locator(".usage-note").innerText(), /压缩事件/);

  await p.getByLabel("定位最大单次增长").click();
  assert.equal(await p.locator(".usage-chart button.located").count(), 1);
  assert.match(await p.locator(".usage-chart button.located").getAttribute("aria-label"), /输入 160/);

  await openSession(p, "other");
  assert.equal(await p.locator(".usage-chart button.located").count(), 0);
  assert.equal(await p.locator(".usage-note.located").count(), 0);
  assert.deepEqual(errors, []);
});

function sessionUsageLines(id, input, cached) {
  return [
    `{"timestamp":"2026-01-01T00:00:00.000Z","type":"session_meta","payload":{"id":"${id}","cwd":"/tmp/demo"}}`,
    `{"timestamp":"2026-01-01T00:00:01.000Z","type":"turn_context","payload":{"turn_id":"turn-1"}}`,
    `{"timestamp":"2026-01-01T00:00:01.000Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"echo hi"}}`,
    `{"timestamp":"2026-01-01T00:00:01.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"ok"}}`,
    `{"timestamp":"2026-01-01T00:00:02.000Z","type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":${input},"cached_input_tokens":${cached},"output_tokens":5}}}`,
  ];
}

test("usage view: indexed endpoint feeds whole-session cards and scope", { timeout: 45000 }, async (t) => {
  const requests = [];
  const { p, errors } = await openSessions(t, [["rollout-example.jsonl", "demo/codex/rollout-example.jsonl"]], {
    index: true,
    port: 19529,
  });
  p.on("request", (req) => {
    if (req.url().includes("/api/sessions/")) requests.push(req.url());
  });
  await openSession(p, "example-login");
  await p.getByText("成功 3 · 失败 1 · 未知 0 · 未完成 0").waitFor();
  assert.ok(requests.some((url) => url.includes("/api/sessions/") && url.includes("/stats")));
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /输入峰值\s*12,500 Token/);
  assert.match(stats, /最近输入\s*3,900 Token/);
  assert.match(stats, /压缩次数\s*1 次/);
  assert.match(stats, /有效点数\s*7/);
  assert.match(stats, /调用状态\s*成功 3 · 失败 1 · 未知 0 · 未完成 0/);
  assert.match(stats, /有效耗时样本\s*2 项 · 平均 60\.00 s/);
  assert.match(stats, /输出字节\s*26 字节/);
  assert.match(stats, /费用\s*未知/);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 4 次调用 · 8 个用量点/);
  const grid = await p.locator(".usage-grid").innerText();
  assert.match(grid, /最近输入\s*3,900/);
  assert.match(grid, /压缩节点\s*1/);
  assert.match(grid, /有效点数\s*7/);
  assert.match(grid, /用量来源\s*token_count/);
  assert.equal(await p.locator(".usage-chart .compact").count(), 1);
  assert.deepEqual(errors, []);
});

test("usage view: switching sessions drops a delayed previous stats response", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openSessions(
    t,
    [
      ["alpha.jsonl", { lines: sessionUsageLines("alpha", 111, 50) }],
      ["beta.jsonl", { lines: sessionUsageLines("beta", 222, 80) }],
    ],
    { index: true, port: 19530 },
  );
  const seen = [];
  let first = true;
  await p.route("**/api/sessions/*/stats*", async (route) => {
    seen.push(route.request().url());
    if (first) {
      first = false;
      await delay(1200);
    }
    try {
      await route.continue();
    } catch {
      // The page may have aborted the request after switching sessions.
    }
  });
  await p.getByRole("navigation").getByText("会话记录").click();
  await p.getByRole("table").getByText("alpha").click();
  for (let i = 0; i < 60 && !seen.length; i++) await delay(50);
  assert.ok(seen.length >= 1, "alpha stats request did not start");
  await p.getByLabel("返回列表").click();
  await p.getByRole("table").getByText("beta").click();
  await p.locator(".session-stats").getByText("222 Token").first().waitFor();
  await delay(1500);
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /输入峰值\s*222 Token/);
  assert.doesNotMatch(stats, /111 Token/);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 1 次调用 · 1 个用量点/);
  assert.match(stats, /有效耗时样本\s*1 项 · 平均 0 ms/);
  assert.match(stats, /费用\s*未知/);
  assert.deepEqual(errors, []);
});

test("usage view: stats failure shows retry and recovers without stale numbers", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openSessions(t, [["alpha.jsonl", { lines: sessionUsageLines("alpha", 111, 50) }]], {
    index: true,
    port: 19531,
  });
  let fail = true;
  let calls = 0;
  await p.route("**/api/sessions/*/stats*", async (route) => {
    calls++;
    if (fail) {
      fail = false;
      await route.fulfill({ status: 503, contentType: "application/json", body: '{"error":"session index is not ready"}' });
    } else {
      await route.continue();
    }
  });
  await p.getByRole("navigation").getByText("会话记录").click();
  await p.getByRole("table").getByText("alpha").click();
  await p.getByRole("alert").waitFor();
  assert.match(await p.getByRole("alert").innerText(), /无法加载会话统计/);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话/);
  assert.equal(await p.locator(".session-stats").count(), 0);
  await p.getByRole("button", { name: "重试" }).click();
  await p.locator(".session-stats").getByText("111 Token").first().waitFor();
  assert.equal(calls, 2);
  assert.deepEqual(errors, []);
});

test("usage view: missing indexed session shows an explicit empty state", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openSessions(t, [["alpha.jsonl", { lines: sessionUsageLines("alpha", 111, 50) }]], {
    index: true,
    port: 19532,
  });
  await p.route("**/api/sessions/*/stats*", (route) =>
    route.fulfill({ status: 404, contentType: "application/json", body: '{"error":"session not found"}' }),
  );
  await p.getByRole("navigation").getByText("会话记录").click();
  await p.getByRole("table").getByText("alpha").click();
  await p.getByText("未找到该会话的统计记录。").waitFor();
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话/);
  assert.equal(await p.locator(".session-stats").count(), 0);
  assert.deepEqual(errors, []);
});

test("usage view: refreshing the same session refetches cards, scope and trend", { timeout: 45000 }, async (t) => {
  const statsRequests = [];
  const { p, errors, logs } = await openSessions(
    t,
    [["rollout-example.jsonl", "demo/codex/rollout-example.jsonl"]],
    { index: true, port: 19533 },
  );
  p.on("request", (req) => {
    if (req.url().includes("/stats")) statsRequests.push(req.url());
  });
  await openSession(p, "example-login");
  await p.locator(".session-stats").getByText("12,500 Token").first().waitFor();
  assert.equal(statsRequests.length, 1);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 4 次调用 · 8 个用量点/);

  const file = join(logs, "rollout-example.jsonl");
  await appendFile(
    file,
    `{"timestamp":"2026-02-10T02:18:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":32000,"last_token_usage":{"input_tokens":18000,"output_tokens":200,"cached_input_tokens":12000},"total_token_usage":{"total_tokens":69560}}}}\n`,
  );
  await p.getByRole("button", { name: "刷新" }).click();
  await p.locator(".session-stats").getByText("18,000 Token").first().waitFor();
  assert.equal(statsRequests.length, 2);

  const grid = await p.locator(".usage-grid").innerText();
  assert.match(grid, /最近输入\s*18,000/);
  assert.match(grid, /输入峰值\s*18,000/);
  assert.match(grid, /压缩节点\s*1/);
  assert.match(grid, /有效点数\s*8/);
  assert.match(grid, /最大单次增长\s*\+14,100/);
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /输入峰值\s*18,000 Token/);
  assert.match(stats, /最近输入\s*18,000 Token/);
  assert.match(stats, /有效点数\s*8/);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 4 次调用 · 9 个用量点/);
  assert.equal(await p.locator(".usage-chart button").count(), 9);

  await p.getByText("查看逐次记录", { exact: false }).click();
  await p.getByLabel("定位最大单次增长").click();
  await p.locator(".usage-note.located").waitFor();
  await delay(300);
  assert.equal(statsRequests.length, 2);
  assert.deepEqual(errors, []);
});

test("usage view: equal-length replacement keeps cards, scope and trend in one snapshot", { timeout: 45000 }, async (t) => {
  const statsRequests = [];
  const { p, errors, logs } = await openSessions(
    t,
    [["rollout-example.jsonl", "demo/codex/rollout-example.jsonl"]],
    { index: true, port: 19534 },
  );
  p.on("request", (req) => {
    if (req.url().includes("/stats")) statsRequests.push(req.url());
  });
  await openSession(p, "example-login");
  await p.locator(".session-stats").getByText("3,900 Token").first().waitFor();
  assert.equal(statsRequests.length, 1);
  assert.match(await p.locator(".usage-grid").innerText(), /最大单次增长\s*\+2,600/);

  const file = join(logs, "rollout-example.jsonl");
  const original = await readFile(file, "utf8");
  const replaced = original.replace('"input_tokens":3900', '"input_tokens":9300').replace('"total_tokens":51560', '"total_tokens":58560');
  assert.equal(Buffer.byteLength(replaced), Buffer.byteLength(original));
  await writeFile(file, replaced);

  await p.getByRole("button", { name: "刷新" }).click();
  await p.locator(".session-stats").getByText("9,300 Token").first().waitFor();
  assert.equal(statsRequests.length, 2);

  const grid = await p.locator(".usage-grid").innerText();
  assert.match(grid, /最近输入\s*9,300/);
  assert.match(grid, /输入峰值\s*12,500/);
  assert.match(grid, /最大单次增长\s*\+5,900/);
  const stats = await p.locator(".session-stats").innerText();
  assert.match(stats, /最近输入\s*9,300 Token/);
  assert.match(stats, /输入峰值\s*12,500 Token/);
  assert.doesNotMatch(stats, /3,900 Token/);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 4 次调用 · 8 个用量点/);
  assert.equal(await p.locator(".usage-chart button").count(), 8);
  assert.match(await p.locator(".usage-chart button").last().getAttribute("aria-label"), /输入 9,300 变化 \+5,900/);
  assert.deepEqual(errors, []);
});

test("usage view: refreshing call-only changes refetches stats and filters or paging do not", { timeout: 60000 }, async (t) => {
  const statsRequests = [];
  const base = Date.parse("2026-03-01T00:00:00.000Z");
  const iso = (ms) => new Date(ms).toISOString();
  const lines = [
    `{"timestamp":"${iso(base)}","type":"session_meta","payload":{"id":"call-stats","cwd":"/sample/stats"}}`,
  ];
  for (let i = 1; i <= 26; i++) {
    lines.push(
      `{"timestamp":"${iso(base + i * 2000)}","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"run-${i}","arguments":"{}"}}`,
      `{"timestamp":"${iso(base + i * 2000 + 1000)}","type":"response_item","payload":{"type":"function_call_output","call_id":"run-${i}","output":"Exit code: 0\\n"}}`,
    );
  }
  lines.push(
    `{"timestamp":"${iso(base + 60000)}","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":32000,"last_token_usage":{"input_tokens":1000,"output_tokens":20},"total_token_usage":{"total_tokens":1020}}}}`,
  );
  const { p, errors, logs } = await openSessions(t, [["call-stats.jsonl", { lines }]], { index: true, port: 19535 });
  p.on("request", (req) => {
    if (req.url().includes("/stats")) statsRequests.push(req.url());
  });
  const grid = await openSession(p, "call-stats");
  assert.match(grid, /最近输入\s*1,000/);
  await p.locator(".session-stats").getByText("成功 26 · 失败 0 · 未知 0 · 未完成 0").waitFor();
  assert.equal(statsRequests.length, 1);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 26 次调用 · 1 个用量点/);

  // Filter and timeline paging stay local and must not refetch whole-session stats.
  await p.getByRole("button", { name: "加载更多" }).click();
  await p.getByLabel("按状态筛选").selectOption("成功");
  await p.getByLabel("按工具筛选").selectOption("exec_command");
  await delay(200);
  assert.equal(statsRequests.length, 1);

  const file = join(logs, "call-stats.jsonl");
  await appendFile(
    file,
    `{"timestamp":"${iso(base + 70000)}","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"run-27","arguments":"{}"}}\n`,
  );
  await p.getByRole("button", { name: "刷新" }).click();
  await p.locator(".session-stats").getByText("成功 26 · 失败 0 · 未知 0 · 未完成 1").waitFor();
  assert.equal(statsRequests.length, 2);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 27 次调用 · 1 个用量点/);

  // The second refresh keeps the call count but flips the new call to failed.
  await appendFile(
    file,
    `{"timestamp":"${iso(base + 71000)}","type":"response_item","payload":{"type":"function_call_output","call_id":"run-27","output":"Exit code: 1\\n"}}\n`,
  );
  await p.getByRole("button", { name: "刷新" }).click();
  await p.locator(".session-stats").getByText("成功 26 · 失败 1 · 未知 0 · 未完成 0").waitFor();
  assert.equal(statsRequests.length, 3);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 27 次调用 · 1 个用量点/);
  assert.match(await p.locator(".usage-grid").innerText(), /最近输入\s*1,000/);

  await p.getByLabel("按状态筛选").selectOption("失败");
  await delay(200);
  assert.equal(await p.locator("section.table tbody tr").count(), 1);
  assert.equal(statsRequests.length, 3);
  await p.getByLabel("按状态筛选").selectOption("");
  await p.getByLabel("按工具筛选").selectOption("exec_command");
  await delay(200);
  assert.equal(statsRequests.length, 3);
  assert.deepEqual(errors, []);
});

test("usage view: failed refresh shows retry instead of stale stats", { timeout: 60000 }, async (t) => {
  const base = Date.parse("2026-03-01T00:00:00.000Z");
  const iso = (ms) => new Date(ms).toISOString();
  const lines = [
    `{"timestamp":"${iso(base)}","type":"session_meta","payload":{"id":"stale-refresh","cwd":"/sample/stale"}}`,
  ];
  for (let i = 1; i <= 5; i++) {
    lines.push(
      `{"timestamp":"${iso(base + i * 2000)}","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"run-${i}","arguments":"{}"}}`,
      `{"timestamp":"${iso(base + i * 2000 + 1000)}","type":"response_item","payload":{"type":"function_call_output","call_id":"run-${i}","output":"Exit code: 0\\n"}}`,
    );
  }
  lines.push(
    `{"timestamp":"${iso(base + 30000)}","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":32000,"last_token_usage":{"input_tokens":1000,"output_tokens":20},"total_token_usage":{"total_tokens":1020}}}}`,
  );
  const { p, errors, logs } = await openSessions(t, [["stale-refresh.jsonl", { lines }]], { index: true, port: 19536 });
  const statsRequests = [];
  p.on("request", (req) => {
    if (req.url().includes("/stats")) statsRequests.push(req.url());
  });
  await openSession(p, "stale-refresh");
  await p.locator(".session-stats").getByText("成功 5 · 失败 0 · 未知 0 · 未完成 0").waitFor();
  assert.equal(statsRequests.length, 1);
  assert.equal(await p.locator("section.table tbody tr").count(), 5);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 5 次调用 · 1 个用量点/);

  const file = join(logs, "stale-refresh.jsonl");
  await appendFile(
    file,
    `{"timestamp":"${iso(base + 40000)}","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"run-6","arguments":"{}"}}\n`,
  );
  await p.getByRole("button", { name: "刷新" }).click();
  await p.locator(".session-stats").getByText("成功 5 · 失败 0 · 未知 0 · 未完成 1").waitFor();
  assert.equal(statsRequests.length, 2);
  assert.equal(await p.locator("section.table tbody tr").count(), 6);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 6 次调用 · 1 个用量点/);

  // The next refresh flips run-6 to failed without touching usage points. Fail
  // that stats request once: the pending figures must not stay on screen.
  await appendFile(
    file,
    `{"timestamp":"${iso(base + 41000)}","type":"response_item","payload":{"type":"function_call_output","call_id":"run-6","output":"Exit code: 1\\n"}}\n`,
  );
  let failNext = true;
  await p.route("**/api/sessions/*/stats*", async (route) => {
    if (failNext) {
      failNext = false;
      await route.fulfill({ status: 503, contentType: "application/json", body: '{"error":"unavailable"}' });
    } else {
      await route.continue();
    }
  });
  await p.getByRole("button", { name: "刷新" }).click();
  await p.getByRole("alert").waitFor();
  assert.match(await p.getByRole("alert").innerText(), /无法加载会话统计/);
  assert.equal(await p.locator(".session-stats").count(), 0);
  assert.equal(statsRequests.length, 3);
  // The timeline already shows the failed call while stats ask for a retry.
  assert.equal(await p.locator("section.table tbody tr").count(), 6);
  await p.getByLabel("按状态筛选").selectOption("失败");
  assert.equal(await p.locator("section.table tbody tr").count(), 1);
  await p.getByLabel("按状态筛选").selectOption("");

  await p.getByRole("button", { name: "重试" }).click();
  await p.locator(".session-stats").getByText("成功 5 · 失败 1 · 未知 0 · 未完成 0").waitFor();
  assert.equal(await p.getByRole("alert").count(), 0);
  assert.equal(statsRequests.length, 4);
  assert.equal(await p.locator("section.table tbody tr").count(), 6);
  assert.match(await p.locator(".usage-scope").innerText(), /统计范围：整段会话 · 6 次调用 · 1 个用量点/);
  assert.match(await p.locator(".usage-grid").innerText(), /最近输入\s*1,000/);
  assert.deepEqual(errors, []);
});

test("usage view: only a committed snapshot replaces the displayed statistics", { timeout: 45000 }, async (t) => {
  const lines = sessionUsageLines("snapshot-race", 111, 50);
  const { p, logs, errors } = await openSessions(t, [["race.jsonl", { lines }]], { index: true, port: 19537 });
  await openSession(p, "snapshot-race");
  const cards = p.locator(".session-stats");
  const rows = p.locator("section.table tbody tr");
  assert.equal(await rows.count(), 1);
  await appendFile(join(logs, "race.jsonl"),
    '{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call","name":"read","call_id":"c2"}}\n');
  const refresh = p.getByRole("button", { name: "刷新", exact: true });

  // Response headers alone do not commit a snapshot. Keep the previous pair
  // if parsing the body fails, even though the server saw the new call.
  await p.route("**/api/sessions/*/snapshot?*", (route) => route.fulfill({ status: 200, body: "{" }), { times: 1 });
  await refresh.click();
  await p.getByText(/刷新失败，保留上次结果/).waitFor();
  await p.waitForLoadState("networkidle");
  assert.equal(await rows.count(), 1);
  assert.match(await cards.innerText(), /未完成 0/);

  // Call-only changes require new stats even if token usage is identical.
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  await p.route("**/api/sessions/*/stats?*", async (route) => {
    await gate;
    await route.continue();
  }, { times: 1 });
  const stats = p.waitForRequest("**/api/sessions/*/stats?*");
  try {
    await refresh.click();
    await stats;
    await rows.nth(1).waitFor();
    assert.equal(await cards.count(), 0);
    assert.equal(await p.getByText("正在加载会话统计…").count(), 1);
  } finally {
    release();
  }
  await cards.getByText(/未完成 1/).waitFor();
  assert.deepEqual(errors, []);
});
