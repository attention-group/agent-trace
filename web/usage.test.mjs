import { copyFile, mkdtemp, mkdir, writeFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { setTimeout as delay } from "node:timers/promises";
import test from "node:test";
import { isValidPoint, validPoints, usageSources, fmtSources, fmtSource } from "./src/usage.ts";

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

async function openSessions(t, files) {
  const home = await mkdtemp(join(tmpdir(), "agent-trace-usage-"));
  const logs = join(home, "sessions");
  await mkdir(logs);
  for (const [name, source] of files) {
    if (source.lines) await writeFile(join(logs, name), source.lines.join("\n") + "\n");
    else await copyFile(source, join(logs, name));
  }
  const url = "http://127.0.0.1:19528/";
  const server = spawn("./bin/agent-trace", ["-port", "19528"], {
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
  return { p, errors };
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
  assert.deepEqual(errors, []);
});
