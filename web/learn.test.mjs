import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { setTimeout as delay } from "node:timers/promises";
import test from "node:test";
import {
  formatLocalDateTime,
  inRange,
  localDateString,
  parseLocalDate,
  resolveRange,
  spanLabel,
  timezoneLabel,
  withRange,
} from "./src/learnRange.ts";

const HOUR = 3_600_000;

test("range helpers keep start included, end excluded and label real lengths", () => {
  const range = { from: 1_700_000_000_000, to: 1_700_086_400_000 };
  assert.equal(inRange(range.from - 1, range), false);
  assert.equal(inRange(range.from, range), true);
  assert.equal(inRange(range.from + 1, range), true);
  assert.equal(inRange(range.to - 1, range), true);
  assert.equal(inRange(range.to, range), false);
  assert.equal(inRange(range.to + 1, range), false);

  assert.equal(spanLabel(7 * HOUR), "7 小时");
  assert.equal(spanLabel(23 * HOUR), "23 小时");
  assert.equal(spanLabel(25 * HOUR), "25 小时");
  assert.equal(spanLabel(24 * HOUR), "24 小时");
  assert.equal(spanLabel(7 * 24 * HOUR), "7 天");
  assert.equal(spanLabel(30 * 24 * HOUR), "30 天");
  assert.equal(spanLabel(47 * HOUR), "47 小时");
  assert.equal(spanLabel(49 * HOUR), "2 天 1 小时");
  assert.equal(spanLabel(23.5 * HOUR), "23.5 小时");
});

test("local date parsing is strict and date strings use local fields", () => {
  const parsed = parseLocalDate("2026-01-15");
  assert.ok(parsed);
  assert.deepEqual(
    [parsed.getFullYear(), parsed.getMonth(), parsed.getDate()],
    [2026, 0, 15],
  );
  assert.equal(parseLocalDate("2026-02-30"), null);
  assert.equal(parseLocalDate("2026-13-01"), null);
  assert.equal(parseLocalDate("2026-1-5"), null);
  assert.equal(parseLocalDate(""), null);
  assert.equal(localDateString(new Date(2026, 0, 5, 23, 59)), "2026-01-05");
  assert.equal(formatLocalDateTime(new Date(2026, 0, 5, 8, 7).getTime()), "2026-01-05 08:07");
  assert.match(timezoneLabel(new Date(2026, 0, 5)), /（UTC[+-]\d{2}:\d{2}）$/);
});

test("changing the range clears the previous selection", () => {
  const before = { choice: { mode: "custom", start: "2026-01-10", end: "2026-01-12" }, picked: ["snippet-a", "snippet-b"] };
  const after = withRange(before, { mode: "recent", days: 7 });
  assert.deepEqual(after.choice, { mode: "recent", days: 7 });
  assert.deepEqual(after.picked, []);
  assert.deepEqual(before.picked, ["snippet-a", "snippet-b"]);
});

test("custom and recent ranges resolve to half-open local midnights", () => {
  const today = new Date(2026, 0, 15, 10, 30);
  const sameDay = resolveRange({ mode: "custom", start: "2026-01-15", end: "2026-01-15" }, today);
  assert.equal(sameDay.ok, true);
  if (sameDay.ok) {
    assert.deepEqual(sameDay.range, {
      from: new Date(2026, 0, 15).getTime(),
      to: new Date(2026, 0, 16).getTime(),
    });
    assert.equal(sameDay.spanMs, sameDay.range.to - sameDay.range.from);
  }

  const reversed = resolveRange({ mode: "custom", start: "2026-01-12", end: "2026-01-10" }, today);
  assert.equal(reversed.ok, false);
  if (!reversed.ok) assert.match(reversed.error, /结束日期不能早于开始日期/);

  const missing = resolveRange({ mode: "custom", start: "2026-01-10", end: "" }, today);
  assert.equal(missing.ok, false);

  const recent = resolveRange({ mode: "recent", days: 7 }, today);
  assert.equal(recent.ok, true);
  if (recent.ok) {
    assert.equal(recent.range.from, new Date(2026, 0, 9).getTime());
    assert.equal(recent.range.to, new Date(2026, 0, 16).getTime());
    assert.equal(recent.startDate, "2026-01-09");
    assert.equal(recent.endDate, "2026-01-15");
  }

  assert.equal(resolveRange({ mode: "recent", days: 0 }, today).ok, false);
});

test("learn page: crossing local midnight refreshes relative ranges and keeps custom dates", { timeout: 45000 }, async (t) => {
  // 2026-01-31 20:00 in Asia/Shanghai.
  const { p, errors } = await openLearn(t, new Date("2026-01-31T12:00:00Z"), "Asia/Shanghai");
  const query = p.getByRole("button", { name: "查询学习候选" });

  await p.getByRole("button", { name: "最近 7 天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-01-25 00:00" }).waitFor();
  let summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-01-25 00:00/);
  assert.match(summary, /结束（不含）\s*2026-02-01 00:00/);
  await query.click();
  await p.locator(".learn-confirmed").waitFor();
  assert.match(await p.locator(".learn-confirmed").innerText(), /2026-01-25 00:00 → 2026-02-01 00:00/);

  // Same page, clock moves to 2026-02-01 00:01 without a reload.
  await p.clock.setFixedTime(new Date("2026-01-31T16:01:00Z"));

  await p.getByRole("button", { name: "最近 7 天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-01-26 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-01-26 00:00/);
  assert.match(summary, /结束（不含）\s*2026-02-02 00:00/);
  assert.equal(await p.locator(".learn-confirmed").count(), 0);

  await p.getByRole("button", { name: "今天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-02-01 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-02-01 00:00/);
  assert.match(summary, /结束（不含）\s*2026-02-02 00:00/);
  await query.click();
  await p.locator(".learn-confirmed").waitFor();
  assert.match(await p.locator(".learn-confirmed").innerText(), /2026-02-01 00:00 → 2026-02-02 00:00/);

  // Custom dates survive midnight and are still confirmed as typed.
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-01-10");
  await p.getByLabel("结束日期").fill("2026-01-12");
  await query.click();
  await p.locator(".learn-confirmed").filter({ hasText: "2026-01-13 00:00" }).waitFor();

  await p.clock.setFixedTime(new Date("2026-02-01T16:05:00Z"));
  assert.equal(await p.getByLabel("开始日期").inputValue(), "2026-01-10");
  assert.equal(await p.getByLabel("结束日期").inputValue(), "2026-01-12");
  await query.click();
  await p.locator(".learn-confirmed").filter({ hasText: "2026-01-10 00:00 → 2026-01-13 00:00" }).waitFor();
  assert.equal(await p.getByLabel("开始日期").inputValue(), "2026-01-10");
  assert.equal(await p.getByLabel("结束日期").inputValue(), "2026-01-12");
  assert.deepEqual(errors, []);
});

test("learn page: Santiago skips local midnight and the day starts at 01:00", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openLearn(t, new Date("2026-09-06T12:00:00Z"), "America/Santiago");
  // 2026-09-06 09:00 in America/Santiago.
  let summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-09-06 01:00/);
  assert.match(summary, /结束（不含）\s*2026-09-07 00:00/);
  assert.match(summary, /窗口长度\s*23 小时/);

  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-09-05");
  await p.getByLabel("结束日期").fill("2026-09-05");
  await p.locator(".learn-summary").filter({ hasText: "2026-09-05 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /结束（不含）\s*2026-09-06 01:00/);
  assert.match(summary, /窗口长度\s*24 小时/);
  assert.deepEqual(errors, []);
});

test("learn page: repeated local midnight starts at the earlier midnight", { timeout: 45000 }, async (t) => {
  // America/St_Johns fell back at 00:01 on 2009-11-01, so local midnight
  // happens twice (02:30Z -02:30 and 03:30Z -03:30). The day must start at
  // the earlier midnight and span 25 hours, matching Go's LocalDayRange.
  const { p, errors } = await openLearn(t, new Date("2009-11-01T02:45:00Z"), "America/St_Johns");
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2009-11-01");
  await p.getByLabel("结束日期").fill("2009-11-01");
  await p.locator(".learn-summary").filter({ hasText: "2009-11-01 00:00" }).waitFor();
  let summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2009-11-01 00:00/);
  assert.match(summary, /结束（不含）\s*2009-11-02 00:00/);
  assert.match(summary, /窗口长度\s*25 小时/);

  // The previous day ends exactly where this one starts.
  await p.getByLabel("开始日期").fill("2009-10-31");
  await p.getByLabel("结束日期").fill("2009-10-31");
  await p.locator(".learn-summary").filter({ hasText: "2009-10-31 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2009-10-31 00:00/);
  assert.match(summary, /结束（不含）\s*2009-11-01 00:00/);
  assert.match(summary, /窗口长度\s*24 小时/);
  assert.deepEqual(errors, []);
});


function rolloutLines(sessionId, cwd, messages) {
  const lines = [
    JSON.stringify({ timestamp: messages[0].at, type: "session_meta", payload: { id: sessionId, cwd } }),
  ];
  let turnId = "";
  let turn = 0;
  for (const message of messages) {
    if (message.turn !== turn) {
      turn = message.turn;
      turnId = `${sessionId}-t${turn}`;
      lines.push(JSON.stringify({ timestamp: message.at, type: "turn_context", payload: { turn_id: turnId, cwd } }));
    }
    lines.push(
      JSON.stringify({
        timestamp: message.at,
        type: "response_item",
        payload: {
          type: "message",
          role: message.role,
          content: [{ type: message.role === "user" ? "input_text" : "output_text", text: message.text }],
        },
      }),
    );
  }
  return lines.join("\n") + "\n";
}

async function openLearnWithFiles(t, time, timezoneId, files, port = "19532") {
  const home = await mkdtemp(join(tmpdir(), "agent-trace-learn-"));
  const logs = join(home, "sessions");
  await mkdir(logs, { recursive: true });
  for (const [name, content] of Object.entries(files)) {
    await writeFile(join(logs, name), content);
  }
  const url = `http://127.0.0.1:${port}/learn.html`;
  const server = spawn("./bin/agent-trace", ["-sessions", logs, "-port", port], {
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
  assert.ok(ready, "sessions server did not start");
  const browser = await chromium.launch({ channel: process.env.CHROME_CHANNEL || "chrome" });
  t.after(() => browser.close());
  const context = await browser.newContext({
    viewport: { width: 1366, height: 900 },
    timezoneId,
    locale: "zh-CN",
  });
  const p = await context.newPage();
  p.setDefaultTimeout(8000);
  const errors = [];
  p.on("pageerror", (e) => errors.push(e.message));
  const requests = [];
  p.on("request", (r) => {
    if (r.url().includes("/api/learning/candidates")) requests.push(r.url());
  });
  await p.clock.setFixedTime(time);
  await p.goto(url);
  return { p, errors, requests, logs };
}

test("learn page: confirmed range lists candidates only after the query", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-01T10:00:00Z", role: "user", text: "how does the login test work?", turn: 1 },
      { at: "2026-03-01T10:05:00Z", role: "assistant", text: "check the null guard first", turn: 1 },
    ]),
  };
  const { p, errors, requests } = await openLearnWithFiles(
    t,
    new Date("2026-03-01T12:00:00Z"),
    "Asia/Shanghai",
    files,
  );
  assert.equal(requests.length, 0, "opening the page must not build the learning index");
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-01");
  await p.getByLabel("结束日期").fill("2026-03-01");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").waitFor();
  assert.equal(requests.length, 1);
  assert.match(requests[0], /from=\d+&to=\d+/);
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  const row = await p.locator(".learn-candidate").innerText();
  assert.match(row, /shop/);
  assert.match(row, /2026-03-01 18:00 → 2026-03-01 18:05/);
  assert.match(row, /2 个片段/);
  const body = await p.locator("body").innerText();
  assert.doesNotMatch(body, /how does the login test work/);
  assert.doesNotMatch(body, /check the null guard first/);

  // Changing the range drops the previous candidates until the next query.
  await p.getByRole("button", { name: "今天" }).click();
  assert.equal(await p.locator(".learn-candidate").count(), 0);
  assert.equal(await p.locator(".learn-candidates").count(), 0);
  assert.deepEqual(errors, []);
});

async function openLearn(t, time, timezoneId) {
  const home = await mkdtemp(join(tmpdir(), "agent-trace-learn-"));
  const url = "http://127.0.0.1:19531/learn.html";
  const server = spawn("./bin/agent-trace", ["-demo", "-port", "19531"], {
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
  const context = await browser.newContext({
    viewport: { width: 1366, height: 900 },
    timezoneId,
    locale: "zh-CN",
  });
  const p = await context.newPage();
  p.setDefaultTimeout(8000);
  const errors = [];
  p.on("pageerror", (e) => errors.push(e.message));
  await p.clock.setFixedTime(time);
  await p.goto(url);
  return { p, errors };
}

test("learn page: today, recent and custom range select local midnights", { timeout: 45000 }, async (t) => {
  const { p, errors } = await openLearn(t, new Date("2026-01-15T02:00:00Z"), "Asia/Shanghai");
  assert.equal(await p.getByRole("heading", { name: "个人学习" }).count(), 1);
  assert.match(await p.locator(".learn-zone").innerText(), /时区：Asia\/Shanghai（UTC\+08:00）/);

  const query = p.getByRole("button", { name: "查询学习候选" });
  const today = p.getByRole("button", { name: "今天" });
  assert.equal(await today.getAttribute("aria-pressed"), "true");
  let summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-01-15 00:00/);
  assert.match(summary, /结束（不含）\s*2026-01-16 00:00/);
  assert.match(summary, /窗口长度\s*24 小时/);

  await p.getByRole("button", { name: "最近 7 天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-01-09 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-01-09 00:00/);
  assert.match(summary, /结束（不含）\s*2026-01-16 00:00/);
  assert.match(summary, /窗口长度\s*7 天/);

  await query.click();
  await p.locator(".learn-confirmed").waitFor();
  assert.match(await p.locator(".learn-confirmed").innerText(), /2026-01-09 00:00 → 2026-01-16 00:00/);

  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByRole("alert").waitFor();
  assert.match(await p.getByRole("alert").innerText(), /请选择开始日期和结束日期/);
  assert.equal(await query.isDisabled(), true);
  assert.equal(await p.locator(".learn-confirmed").count(), 0);

  await p.getByLabel("开始日期").fill("2026-01-10");
  await p.getByLabel("结束日期").fill("2026-01-12");
  await p.locator(".learn-summary").filter({ hasText: "2026-01-13 00:00" }).waitFor();
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-01-10 00:00/);
  assert.match(summary, /结束（不含）\s*2026-01-13 00:00/);
  assert.match(summary, /窗口长度\s*3 天/);
  assert.equal(await query.isDisabled(), false);
  await query.click();
  await p.locator(".learn-confirmed").waitFor();
  assert.match(await p.locator(".learn-confirmed").innerText(), /2026-01-10 00:00 → 2026-01-13 00:00/);

  await p.getByLabel("结束日期").fill("2026-01-09");
  await p.getByRole("alert").waitFor();
  assert.match(await p.getByRole("alert").innerText(), /结束日期不能早于开始日期，无法查询/);
  assert.equal(await query.isDisabled(), true);
  assert.equal(await p.locator(".learn-summary").count(), 0);
  assert.equal(await p.locator(".learn-confirmed").count(), 0);
  await query.click({ force: true });
  assert.equal(await p.locator(".learn-confirmed").count(), 0);

  await p.getByRole("button", { name: "今天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-01-15 00:00" }).waitFor();
  assert.equal(await p.locator(".learn-confirmed").count(), 0);
  await p.getByRole("button", { name: "自定义" }).click();
  assert.equal(await p.getByLabel("开始日期").inputValue(), "");
  assert.equal(await p.getByLabel("结束日期").inputValue(), "");
  assert.deepEqual(errors, []);
});
