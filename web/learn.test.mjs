import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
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
import {
  buildLearningSelection,
  emptySelection,
  sessionPickState,
  summarizeSelection,
  toggleSession,
  toggleSnippet,
} from "./src/learnSelection.ts";
import { parsePreviewPayload, previewMatchesRequest } from "./src/learnPreview.ts";
import { credentialFromPreview, credentialState, PREVIEW_TARGET } from "./src/learnConsent.ts";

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

async function openLearnWithFiles(t, time, timezoneId, files, port = "19532", { index = false } = {}) {
  const home = await mkdtemp(join(tmpdir(), "agent-trace-learn-"));
  const logs = join(home, "sessions");
  const indexDb = join(home, "test.db");
  await mkdir(logs, { recursive: true });
  for (const [name, content] of Object.entries(files)) {
    await writeFile(join(logs, name), content);
  }
  const url = `http://127.0.0.1:${port}/learn.html`;
  const args = ["-sessions", logs, "-port", port];
  if (index) args.push("-index", indexDb);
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
    // The index lives inside home, so it is released only after the server
    // has exited; retries cover Windows releasing SQLite handles first.
    await rm(home, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 });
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
  const previewRequests = [];
  const cancelRequests = [];
  p.on("request", (r) => {
    if (r.url().includes("/api/learning/candidates")) requests.push(r.url());
    if (r.url().includes("/api/learning/preview") && r.method() === "POST") previewRequests.push(r);
    if (r.url().includes("/api/learning/preview/") && r.method() === "DELETE") cancelRequests.push(r);
  });
  await p.clock.setFixedTime(time);
  await p.goto(url);
  return { p, errors, requests, previewRequests, cancelRequests, logs, home, indexDb };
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

test("learn page: cross-midnight range, pure Q&A and project switching keep rows scoped", { timeout: 45000 }, async (t) => {
  const files = {
    "s1.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-01T15:59:00Z", role: "user", text: "S1 before midnight question", turn: 1 },
      { at: "2026-03-01T16:01:00Z", role: "assistant", text: "S1 after midnight answer", turn: 1 },
    ]),
    "s2.jsonl": rolloutLines("pure-qa-session", "/synthetic/notes", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "pure question never shown", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "pure answer never shown", turn: 1 },
    ]),
    "s3.jsonl": rolloutLines("blog-session", "/synthetic/blog", [
      { at: "2026-03-02T03:00:00Z", role: "user", text: "blog question never shown", turn: 1 },
      { at: "2026-03-03T10:00:00Z", role: "assistant", text: "EXCLUDED_3", turn: 2 },
    ]),
  };
  const { p, errors, requests, indexDb } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
    "19533",
    { index: true },
  );
  assert.equal(requests.length, 0);
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(await p.locator(".learn-candidate").count(), 3);
  const rows = await p.locator(".learn-candidate").allInnerTexts();
  const shopRow = rows.find((row) => row.includes("shop"));
  assert.ok(shopRow, "shop session should be listed");
  assert.match(shopRow, /1 个片段/);
  assert.match(shopRow, /2026-03-02 00:01 → 2026-03-02 00:01/);
  const notesRow = rows.find((row) => row.includes("notes"));
  assert.ok(notesRow, "pure Q&A session should be listed");
  assert.match(notesRow, /2 个片段/);
  assert.match(notesRow, /2026-03-02 10:00 → 2026-03-02 10:05/);
  const blogRow = rows.find((row) => row.includes("blog"));
  assert.ok(blogRow, "third project should be listed");
  assert.match(blogRow, /1 个片段/);
  assert.match(await p.locator(".learn-candidates-head + .learn-hint").innerText(), /4 个片段/);

  const body = await p.locator("body").innerText();
  for (const forbidden of [
    "S1 before midnight question",
    "S1 after midnight answer",
    "pure question never shown",
    "pure answer never shown",
    "blog question never shown",
    "EXCLUDED_3",
  ]) {
    assert.ok(!body.includes(forbidden), `page should not show ${forbidden}`);
  }

  // Trigger index ingestion, then make sure the SQLite index holds no raw Q&A either.
  await fetch("http://127.0.0.1:19533/api/calls");
  for (const file of [indexDb, `${indexDb}-wal`]) {
    const bytes = await readFile(file).catch(() => Buffer.alloc(0));
    const text = bytes.toString("utf8");
    for (const forbidden of [
      "S1 before midnight question",
      "S1 after midnight answer",
      "pure question never shown",
      "pure answer never shown",
      "blog question never shown",
      "EXCLUDED_3",
    ]) {
      assert.ok(!text.includes(forbidden), `index ${file} should not store ${forbidden}`);
    }
  }

  // Switch projects: previous project's rows disappear as soon as the filter changes.
  await p.getByLabel("切换项目").selectOption({ label: "shop" });
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  assert.match(await p.locator(".learn-candidate").innerText(), /shop[\s\S]*1 个片段/);

  await p.getByLabel("切换项目").selectOption({ label: "notes" });
  await p.locator(".learn-candidate").filter({ hasText: "notes" }).waitFor();
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  const notesOnly = await p.locator(".learn-candidate").innerText();
  assert.match(notesOnly, /notes/);
  assert.match(notesOnly, /2 个片段/);
  assert.doesNotMatch(notesOnly, /shop|blog/);

  await p.getByLabel("切换项目").selectOption({ label: "全部项目" });
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).waitFor();
  assert.equal(await p.locator(".learn-candidate").count(), 3);
  assert.equal(requests.length, 4);

  // A range without messages still renders the empty state rather than an error.
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-05");
  await p.getByLabel("结束日期").fill("2026-03-05");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.getByText("该范围内没有学习候选。").waitFor();
  assert.equal(await p.locator(".learn-candidate").count(), 0);
  assert.equal(await p.locator(".learn-candidates-error").count(), 0);
  assert.deepEqual(errors, []);
});

test("learn page: project switch and retry after midnight drop yesterday's range", { timeout: 60000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-01T15:59:00Z", role: "user", text: "SHOP_BEFORE_MIDNIGHT_QUESTION", turn: 1 },
      { at: "2026-03-01T16:00:00Z", role: "assistant", text: "SHOP_AFTER_MIDNIGHT_ANSWER", turn: 1 },
      { at: "2026-03-01T16:03:00Z", role: "user", text: "SHOP_LATE_QUESTION", turn: 2 },
    ]),
    "notes.jsonl": rolloutLines("notes-session", "/synthetic/notes", [
      { at: "2026-03-01T14:00:00Z", role: "user", text: "NOTES_QUESTION", turn: 1 },
      { at: "2026-03-01T14:05:00Z", role: "assistant", text: "NOTES_ANSWER", turn: 1 },
    ]),
  };
  // 2026-03-01 23:50 in Asia/Shanghai; 今天（03-01）is the default range.
  const { p, errors, requests } = await openLearnWithFiles(
    t,
    new Date("2026-03-01T15:50:00Z"),
    "Asia/Shanghai",
    files,
  );
  let failNext = false;
  await p.route("**/api/learning/candidates*", async (route) => {
    if (!failNext) return route.continue();
    failNext = false;
    return route.fulfill({ status: 200, contentType: "application/json", body: "{" });
  });

  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 1);
  assert.match(requests[0], /from=1772294400000&to=1772380800000/);
  assert.equal(await p.locator(".learn-candidate").count(), 2);
  const shopBefore = (await p.locator(".learn-candidate").allInnerTexts()).find((row) => row.includes("shop"));
  assert.ok(shopBefore);
  assert.match(shopBefore, /1 个片段/);
  assert.match(shopBefore, /2026-03-01 23:59 → 2026-03-01 23:59/);

  // Cross local midnight without a reload, then switch projects: yesterday's
  // confirmed window must not be reused, and the rows disappear.
  await p.clock.setFixedTime(new Date("2026-03-01T16:01:00Z")); // 2026-03-02 00:01
  await p.getByLabel("切换项目").selectOption({ label: "shop" });
  await p.locator(".learn-candidates").waitFor({ state: "detached" });
  assert.equal(requests.length, 1, "switching projects must not query yesterday's window");
  assert.equal(await p.locator(".learn-candidate").count(), 0);
  assert.equal(await p.locator(".learn-confirmed").count(), 0);
  assert.equal(await p.getByText("该范围内没有学习候选。").count(), 0);
  let summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-03-02 00:00/);
  assert.match(summary, /结束（不含）\s*2026-03-03 00:00/);

  // Confirming again queries today's window and shows today's snippets only.
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 2);
  assert.match(requests[1], /from=1772380800000&to=1772467200000/);
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  const shopToday = await p.locator(".learn-candidate").innerText();
  assert.match(shopToday, /shop/);
  assert.match(shopToday, /2 个片段/);
  assert.match(shopToday, /2026-03-02 00:00 → 2026-03-02 00:03/);

  // Custom dates keep their values across midnight and still query the same
  // window from the project switcher after the day moves on.
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-01");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 3);
  assert.match(requests[2], /from=1772294400000&to=1772467200000/);
  assert.equal(await p.locator(".learn-candidate").count(), 2);
  await p.clock.setFixedTime(new Date("2026-03-02T16:01:00Z")); // 2026-03-03 00:01
  await p.getByLabel("切换项目").selectOption({ label: "shop" });
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).waitFor();
  assert.equal(requests.length, 4);
  assert.match(requests[3], /from=1772294400000&to=1772467200000&projectId=/);
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  assert.match(await p.locator(".learn-candidate").innerText(), /shop[\s\S]*3 个片段/);
  assert.equal(await p.getByLabel("开始日期").inputValue(), "2026-03-01");
  assert.equal(await p.getByLabel("结束日期").inputValue(), "2026-03-02");
  assert.match(await p.locator(".learn-confirmed").innerText(), /2026-03-01 00:00 → 2026-03-03 00:00/);

  // A relative range failing just before midnight: retrying after midnight
  // must drop the failed window instead of re-querying it.
  await p.getByRole("button", { name: "最近 7 天" }).click();
  await p.locator(".learn-summary").filter({ hasText: "2026-02-25 00:00" }).waitFor();
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 5);
  assert.match(requests[4], /from=1771948800000&to=1772553600000/);
  failNext = true;
  await p.getByLabel("切换项目").selectOption({ label: "notes" });
  const alert = p.locator(".learn-candidates-error");
  await alert.waitFor();
  assert.equal(requests.length, 6);
  await p.clock.setFixedTime(new Date("2026-03-03T16:01:00Z")); // 2026-03-04 00:01
  await alert.getByRole("button", { name: "重试" }).click();
  await p.locator(".learn-candidates").waitFor({ state: "detached" });
  assert.equal(requests.length, 6, "retry must not query the failed window after midnight");
  assert.equal(await p.locator(".learn-candidate").count(), 0);
  assert.equal(await p.locator(".learn-confirmed").count(), 0);
  summary = await p.locator(".learn-summary").innerText();
  assert.match(summary, /开始（含）\s*2026-02-26 00:00/);
  assert.match(summary, /结束（不含）\s*2026-03-05 00:00/);

  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 7);
  assert.match(requests[6], /from=1772035200000&to=1772640000000/);
  assert.equal(await p.locator(".learn-candidate").count(), 2);
  assert.deepEqual(errors, []);
});

test("learn page: custom-date retry after midnight keeps the selected project in sync", { timeout: 60000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-01T15:59:00Z", role: "user", text: "SHOP_LATE_QUESTION", turn: 1 },
      { at: "2026-03-01T15:59:30Z", role: "assistant", text: "SHOP_LATE_ANSWER", turn: 1 },
    ]),
    "notes.jsonl": rolloutLines("notes-session", "/synthetic/notes", [
      { at: "2026-03-01T14:00:00Z", role: "user", text: "NOTES_QUESTION", turn: 1 },
      { at: "2026-03-01T14:05:00Z", role: "assistant", text: "NOTES_ANSWER", turn: 1 },
    ]),
  };
  // 2026-03-01 23:59 in Asia/Shanghai.
  const { p, errors, requests } = await openLearnWithFiles(
    t,
    new Date("2026-03-01T15:59:00Z"),
    "Asia/Shanghai",
    files,
  );
  let failNext = false;
  await p.route("**/api/learning/candidates*", async (route) => {
    if (!failNext) return route.continue();
    failNext = false;
    return route.fulfill({ status: 200, contentType: "application/json", body: "{" });
  });

  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-01");
  await p.getByLabel("结束日期").fill("2026-03-01");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(requests.length, 1);
  assert.match(requests[0], /from=1772294400000&to=1772380800000/);
  assert.equal(await p.locator(".learn-candidate").count(), 2);

  // Switching to shop fails while still on 03-01.
  failNext = true;
  await p.getByLabel("切换项目").selectOption({ label: "shop" });
  const alert = p.locator(".learn-candidates-error");
  await alert.waitFor();
  assert.equal(requests.length, 2);
  const shopKey = await p.getByLabel("切换项目").inputValue();
  assert.ok(shopKey, "shop option should carry a project key");
  assert.equal(new URL(requests[1]).searchParams.get("projectId"), shopKey);

  // After midnight the custom range is still valid, so retry must keep the
  // dropdown on shop to match the rows it asks for.
  await p.clock.setFixedTime(new Date("2026-03-02T16:01:00Z")); // 2026-03-02 00:01
  await alert.getByRole("button", { name: "重试" }).click();
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).waitFor();
  assert.equal(requests.length, 3);
  assert.equal(new URL(requests[2]).searchParams.get("from"), "1772294400000");
  assert.equal(new URL(requests[2]).searchParams.get("to"), "1772380800000");
  assert.equal(new URL(requests[2]).searchParams.get("projectId"), shopKey);
  assert.equal(await p.getByLabel("切换项目").inputValue(), shopKey);
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  assert.equal(await p.getByLabel("开始日期").inputValue(), "2026-03-01");
  assert.equal(await p.getByLabel("结束日期").inputValue(), "2026-03-01");

  // Picking "全部项目" now fires a query and brings the notes row back.
  await p.getByLabel("切换项目").selectOption("");
  await p.locator(".learn-candidate").filter({ hasText: "notes" }).waitFor();
  assert.equal(requests.length, 4);
  assert.equal(new URL(requests[3]).searchParams.get("projectId") ?? "", "");
  assert.equal(await p.locator(".learn-candidate").count(), 2);
  assert.deepEqual(errors, []);
});

test("learn page: malformed candidates response shows error and retry restores rows", { timeout: 45000 }, async (t) => {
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
  const responses = [
    { status: 200, body: "{" },
    { status: 200, body: JSON.stringify({ projects: [], items: [], snippets: "0" }) },
  ];
  await p.route("**/api/learning/candidates*", async (route) => {
    const next = responses.shift();
    if (!next) return route.continue();
    return route.fulfill({ status: next.status, contentType: "application/json", body: next.body });
  });
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-01");
  await p.getByLabel("结束日期").fill("2026-03-01");
  await p.getByRole("button", { name: "查询学习候选" }).click();

  // Truncated JSON must surface as an error, never as the empty state.
  const alert = p.locator(".learn-candidates-error");
  await alert.waitFor();
  assert.match(await alert.innerText(), /无法读取学习候选，请稍后重试。/);
  assert.equal(await p.getByText("该范围内没有学习候选。").count(), 0);
  assert.equal(await p.locator(".learn-candidate").count(), 0);

  // Wrong field types are rejected the same way.
  await alert.getByRole("button", { name: "重试" }).click();
  await p.locator(".learn-candidates-error").filter({ hasText: "无法读取学习候选" }).waitFor();
  assert.equal(requests.length, 2);
  assert.equal(await p.getByText("该范围内没有学习候选。").count(), 0);

  // Retrying then reaches the real server and restores the session rows.
  await alert.getByRole("button", { name: "重试" }).click();
  await p.locator(".learn-candidate").waitFor();
  assert.equal(requests.length, 3);
  assert.equal(await p.locator(".learn-candidates-error").count(), 0);
   assert.equal(await p.locator(".learn-candidate").count(), 1);
  const row = await p.locator(".learn-candidate").innerText();
  assert.match(row, /shop/);
  assert.match(row, /2 个片段/);
  assert.match(row, /2026-03-01 18:00 → 2026-03-01 18:05/);

  // A normal empty result still shows the empty state.
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-05");
  await p.getByLabel("结束日期").fill("2026-03-05");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.getByText("该范围内没有学习候选。").waitFor();
  assert.equal(await p.locator(".learn-candidates-error").count(), 0);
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

test("selection helpers dedupe picks and narrow payloads to listed snippets", () => {
  const sessions = [
    { projectId: "p-shop", sessionKey: "sk-shop", snippets: [{ id: "a1" }, { id: "a2" }] },
    { projectId: "p-notes", sessionKey: "sk-notes", snippets: [{ id: "b1" }] },
  ];
  assert.deepEqual(emptySelection(), []);
  let picked = toggleSession([], sessions[0], true);
  assert.deepEqual(picked, ["a1", "a2"]);
  assert.equal(sessionPickState(picked, sessions[0]), "all");
  picked = toggleSnippet(picked, "a2", false);
  assert.deepEqual(picked, ["a1"]);
  assert.equal(sessionPickState(picked, sessions[0]), "some");
  picked = toggleSession(picked, sessions[1], true);
  assert.deepEqual(picked, ["a1", "b1"]);
  assert.deepEqual(summarizeSelection(picked, sessions), { sessions: 2, snippets: 2 });

  // Repeated picks and IDs from an earlier list never count or travel.
  const payload = buildLearningSelection([...picked, "a1", "stale"], sessions, { from: 10, to: 20 });
  assert.deepEqual(payload, {
    from: 10,
    to: 20,
    items: [
      { projectId: "p-shop", sessionKey: "sk-shop", snippetId: "a1" },
      { projectId: "p-notes", sessionKey: "sk-notes", snippetId: "b1" },
    ],
  });
  assert.deepEqual(summarizeSelection(["stale"], sessions), { sessions: 0, snippets: 0 });
  assert.equal(sessionPickState(["a1", "stale"], sessions[0]), "some");

  // Unchecking the last snippet of a session drops that session entirely.
  picked = toggleSnippet(picked, "b1", false);
  assert.deepEqual(summarizeSelection(picked, sessions), { sessions: 1, snippets: 1 });
  assert.deepEqual(toggleSession(picked, sessions[0], false), []);
});

test("selection helpers keep S1 and S2 after excluding S3 and drop picks from an earlier project", () => {
  const sessions = [
    { projectId: "p-shop", sessionKey: "sk-s1", snippets: [{ id: "s1-a" }, { id: "s1-b" }] },
    { projectId: "p-shop", sessionKey: "sk-s2", snippets: [{ id: "s2-a" }] },
    { projectId: "p-notes", sessionKey: "sk-s3", snippets: [{ id: "s3-a" }] },
  ];
  let picked = toggleSession([], sessions[0], true);
  picked = toggleSession(picked, sessions[1], true);
  picked = toggleSession(picked, sessions[2], true);
  assert.deepEqual(summarizeSelection(picked, sessions), { sessions: 3, snippets: 4 });
  assert.equal(sessionPickState(picked, sessions[2]), "all");

  // Excluding S3's only snippet leaves S1 and S2; S3 no longer counts or travels.
  picked = toggleSnippet(picked, "s3-a", false);
  assert.deepEqual(summarizeSelection(picked, sessions), { sessions: 2, snippets: 3 });
  assert.equal(sessionPickState(picked, sessions[2]), "none");
  assert.deepEqual(
    buildLearningSelection(picked, sessions, { from: 10, to: 20 }).items,
    [
      { projectId: "p-shop", sessionKey: "sk-s1", snippetId: "s1-a" },
      { projectId: "p-shop", sessionKey: "sk-s1", snippetId: "s1-b" },
      { projectId: "p-shop", sessionKey: "sk-s2", snippetId: "s2-a" },
    ],
  );

  // The shop list no longer lists S3, so a leftover S3 pick neither counts nor travels.
  const shop = sessions.filter((session) => session.projectId === "p-shop");
  assert.deepEqual(summarizeSelection(["s1-a", "s3-a"], shop), { sessions: 1, snippets: 1 });
  assert.deepEqual(buildLearningSelection(["s1-a", "s3-a"], shop, { from: 10, to: 20 }).items, [
    { projectId: "p-shop", sessionKey: "sk-s1", snippetId: "s1-a" },
  ]);
  // Only stale picks left over from the previous project leave nothing to preview.
  assert.deepEqual(summarizeSelection(["s3-a"], shop), { sessions: 0, snippets: 0 });
  assert.deepEqual(buildLearningSelection(["s3-a"], shop, { from: 10, to: 20 }).items, []);
});

test("learn page: sessions can be picked across projects and one snippet excluded", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "shop question never shown", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "shop answer never shown", turn: 1 },
    ]),
    "notes.jsonl": rolloutLines("notes-session", "/synthetic/notes", [
      { at: "2026-03-02T03:00:00Z", role: "user", text: "notes question never shown", turn: 1 },
    ]),
  };
  const { p, errors } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
  );
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();

  const summary = p.locator(".learn-selection-summary");
  const continueButton = p.locator(".learn-continue");
  const clearButton = p.locator(".learn-clear");
  assert.match(await summary.innerText(), /已选 0 个会话 · 0 个片段/);
  assert.equal(await continueButton.isDisabled(), true);
  assert.equal(await clearButton.isDisabled(), true);
  assert.match(await p.locator(".learn-selection-empty").innerText(), /至少勾选一个片段后才能继续到预览/);
  await continueButton.click({ force: true });
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);

  const shopRow = p.locator(".learn-candidate").filter({ hasText: "shop" });
  const notesRow = p.locator(".learn-candidate").filter({ hasText: "notes" });
  // Snippets stay collapsed until the session is expanded.
  assert.equal(await shopRow.locator(".learn-snippet").count(), 0);

  await shopRow.locator(".learn-session-check").check();
  assert.match(await summary.innerText(), /已选 1 个会话 · 2 个片段/);
  assert.equal(await continueButton.isDisabled(), false);
  assert.equal(await clearButton.isDisabled(), false);
  assert.equal(await p.locator(".learn-selection-empty").count(), 0);

  await shopRow.getByRole("button", { name: "展开片段" }).click();
  const snippets = shopRow.locator(".learn-snippet");
  assert.equal(await snippets.count(), 2);
  const snippetText = await snippets.allInnerTexts();
  assert.match(snippetText[0], /2026-03-02 10:00[\s\S]*第 1 轮 · 用户/);
  assert.match(snippetText[1], /2026-03-02 10:05[\s\S]*第 1 轮 · 助手/);
  assert.equal(await shopRow.locator(".learn-snippet-check").nth(0).isChecked(), true);
  assert.equal(await shopRow.locator(".learn-snippet-check").nth(1).isChecked(), true);

  // Excluding one snippet leaves the session partially picked.
  await shopRow.locator(".learn-snippet-check").nth(1).uncheck();
  assert.match(await summary.innerText(), /已选 1 个会话 · 1 个片段/);
  assert.equal(await shopRow.locator(".learn-session-check").evaluate((el) => el.indeterminate), true);
  assert.equal(await shopRow.locator(".learn-session-check").isChecked(), false);

  // A second session can be added; the count follows both projects.
  await notesRow.locator(".learn-session-check").check();
  assert.match(await summary.innerText(), /已选 2 个会话 · 2 个片段/);
  assert.equal(await notesRow.locator(".learn-session-check").isChecked(), true);
  const shopProject = await shopRow.getAttribute("data-project-id");
  assert.notEqual(await notesRow.getAttribute("data-project-id"), shopProject);

  await continueButton.click();
  await p.locator(".learn-selection-ready").waitFor();
  assert.match(await p.locator(".learn-selection-ready").innerText(), /选区已就绪：2 个会话 · 2 个片段/);

  // Changing the selection withdraws the ready state until it is confirmed again.
  await notesRow.locator(".learn-session-check").uncheck();
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);
  assert.match(await summary.innerText(), /已选 1 个会话 · 1 个片段/);

  // Clearing drops picks, expanded rows and the ready state together.
  await clearButton.click();
  assert.match(await summary.innerText(), /已选 0 个会话 · 0 个片段/);
  assert.equal(await continueButton.isDisabled(), true);
  assert.equal(await clearButton.isDisabled(), true);
  assert.equal(await p.locator(".learn-selection-empty").count(), 1);
  assert.equal(await p.locator(".learn-snippet").count(), 0);
  assert.equal(await shopRow.getByRole("button", { name: "展开片段" }).count(), 1);
  const body = await p.locator("body").innerText();
  for (const forbidden of ["shop question never shown", "shop answer never shown", "notes question never shown"]) {
    assert.ok(!body.includes(forbidden), `page should not show ${forbidden}`);
  }
  assert.deepEqual(errors, []);
});

test("learn page: switching projects clears picked sessions and ready state", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "shop question", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "shop answer", turn: 1 },
    ]),
    "notes.jsonl": rolloutLines("notes-session", "/synthetic/notes", [
      { at: "2026-03-02T03:00:00Z", role: "user", text: "notes question", turn: 1 },
    ]),
  };
  const { p, errors, requests } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
  );
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();

  const summary = p.locator(".learn-selection-summary");
  const continueButton = p.locator(".learn-continue");
  const clearButton = p.locator(".learn-clear");
  const shopRow = p.locator(".learn-candidate").filter({ hasText: "shop" });
  const notesRow = p.locator(".learn-candidate").filter({ hasText: "notes" });

  // Pick across both projects, exclude one snippet and open the ready notice.
  await shopRow.locator(".learn-session-check").check();
  await shopRow.getByRole("button", { name: "展开片段" }).click();
  await shopRow.locator(".learn-snippet-check").nth(1).uncheck();
  await notesRow.locator(".learn-session-check").check();
  assert.match(await summary.innerText(), /已选 2 个会话 · 2 个片段/);
  await continueButton.click();
  await p.locator(".learn-selection-ready").waitFor();
  assert.match(await p.locator(".learn-selection-ready").innerText(), /选区已就绪：2 个会话 · 2 个片段/);

  // Switching projects drops the picks, expanded rows and ready notice together.
  await p.getByLabel("切换项目").selectOption({ label: "shop" });
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).waitFor();
  assert.equal(requests.length, 2);
  assert.equal(await p.locator(".learn-candidate").count(), 1);
  assert.match(await summary.innerText(), /已选 0 个会话 · 0 个片段/);
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);
  assert.equal(await p.locator(".learn-selection-empty").count(), 1);
  assert.equal(await continueButton.isDisabled(), true);
  assert.equal(await clearButton.isDisabled(), true);
  assert.equal(await p.locator(".learn-snippet").count(), 0);
  assert.equal(await shopRow.locator(".learn-session-check").isChecked(), false);
  assert.equal(await p.locator(".learn-candidate").filter({ hasText: "notes" }).count(), 0);

  // A fresh pick in the filtered list is dropped again when returning to all projects.
  await shopRow.locator(".learn-session-check").check();
  assert.match(await summary.innerText(), /已选 1 个会话 · 2 个片段/);
  await continueButton.click();
  await p.locator(".learn-selection-ready").waitFor();
  await p.getByLabel("切换项目").selectOption({ label: "全部项目" });
  await p.locator(".learn-candidate").filter({ hasText: "notes" }).waitFor();
  assert.equal(requests.length, 3);
  assert.equal(await p.locator(".learn-candidate").count(), 2);
  assert.match(await summary.innerText(), /已选 0 个会话 · 0 个片段/);
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);
  assert.equal(await continueButton.isDisabled(), true);
  assert.equal(await clearButton.isDisabled(), true);
  assert.deepEqual(errors, []);
});

test("preview payload parser rejects malformed shapes and keeps redaction flags", () => {
  const valid = {
    previewId: "p1",
    from: 10,
    to: 20,
    target: "offline-mock",
    selectionDigest: "d1",
    sessions: ["sk-1"],
    snippets: [
      {
        projectId: "p",
        projectName: "shop",
        sessionKey: "sk-1",
        snippetId: "s1",
        at: 15,
        turn: 1,
        role: "user",
        text: "redacted",
        redacted: true,
        truncated: false,
      },
    ],
    modelCalls: 0,
    expiresAt: 1_700_000_600_000,
  };
  assert.deepEqual(parsePreviewPayload(valid), valid);
  assert.equal(parsePreviewPayload(null), null);
  assert.equal(parsePreviewPayload({ ...valid, previewId: "" }), null);
  assert.equal(parsePreviewPayload({ ...valid, expiresAt: undefined }), null);
  assert.equal(parsePreviewPayload({ ...valid, expiresAt: "soon" }), null);
  assert.equal(parsePreviewPayload({ ...valid, snippets: [{ ...valid.snippets[0], text: 1 }] }), null);
  assert.equal(parsePreviewPayload({ ...valid, snippets: [{ ...valid.snippets[0], redacted: "yes" }] }), null);
  assert.equal(parsePreviewPayload({ ...valid, sessions: [1] }), null);
  assert.equal(parsePreviewPayload({ ...valid, modelCalls: "0" }), null);
});

test("learn page: preview redacts picked snippets, can be cancelled and asks to reselect after source changes", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      {
        at: "2026-03-02T02:00:00Z",
        role: "user",
        text: "please use sk-synth-SECRET1234567890 and password=hunter2 for login",
        turn: 1,
      },
      {
        at: "2026-03-02T02:05:00Z",
        role: "assistant",
        text:
          "visible head\n" +
          "run this patch:\n```diff\n+return user?.id;\n```\n" +
          "before block\n-----BEGIN PRIVATE KEY-----\nSYNTHETIC_KEY_BODY\n-----END PRIVATE KEY-----\n\n" +
          "Command output:\nSYNTHETIC_RESULT\n\n" +
          "*** Begin Patch\n*** Add File: demo.txt\n+SYNTHETIC_PATCH\n*** End Patch\n" +
          "after block\nExit code: 0\nvisible tail",
        turn: 1,
      },
    ]),
    "blog.jsonl": rolloutLines("blog-session", "/synthetic/blog", [
      { at: "2026-03-02T03:00:00Z", role: "assistant", text: "EXCLUDED_3", turn: 1 },
    ]),
  };
  const { p, errors, logs, previewRequests } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
    "19534",
  );
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  assert.equal(previewRequests.length, 0, "listing candidates must not preview anything");

  const shopRow = p.locator(".learn-candidate").filter({ hasText: "shop" });
  const summary = p.locator(".learn-selection-summary");
  const continueButton = p.locator(".learn-continue");
  await shopRow.locator(".learn-session-check").check();
  await continueButton.click();
  await p.locator(".learn-preview").waitFor();
  assert.equal(previewRequests.length, 1);
  assert.equal(previewRequests[0].method(), "POST");
  const posted = JSON.parse(previewRequests[0].postData() ?? "{}");
  assert.equal(posted.items.length, 2);
  assert.ok(posted.items.every((item) => item.projectId && item.sessionKey && item.snippetId));
  assert.match(await p.locator(".learn-preview").innerText(), /离线模拟器（offline-mock）/);
  assert.match(await p.locator(".learn-preview").innerText(), /模型调用 0 次/);
  const previewText = await p.locator(".learn-preview").innerText();
  assert.match(previewText, /\[已移除凭据\]/);
  assert.match(previewText, /\[已移除代码块\]/);
  assert.match(previewText, /\[已移除命令结果\]/);
  assert.match(previewText, /\[已移除补丁\]/);
  assert.match(previewText, /visible head/);
  assert.match(previewText, /before block/);
  assert.match(previewText, /after block/);
  assert.match(previewText, /visible tail/);
  for (const forbidden of [
    "sk-synth-SECRET1234567890", "hunter2", "return user?.id", "Exit code: 0", "EXCLUDED_3",
    "SYNTHETIC_KEY_BODY", "SYNTHETIC_RESULT", "SYNTHETIC_PATCH", "BEGIN PRIVATE KEY", "Begin Patch",
  ]) {
    assert.ok(!previewText.includes(forbidden), `preview should not show ${forbidden}`);
  }
  assert.equal(await p.locator(".learn-preview-badge").count(), 2);

  // Cancelling clears the preview panel and ready notice but keeps the picks.
  await p.locator(".learn-preview").getByRole("button", { name: "取消预览" }).click();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);
  assert.match(await summary.innerText(), /已选 1 个会话 · 2 个片段/);

  // Rewriting the source makes the old picks stale on the next preview.
  const rewritten = rolloutLines("shop-session", "/synthetic/shop", [
    { at: "2026-03-02T02:00:00Z", role: "user", text: "changed question", turn: 1 },
    { at: "2026-03-02T02:05:00Z", role: "assistant", text: "changed answer", turn: 1 },
  ]);
  await writeFile(join(logs, "shop.jsonl"), rewritten);
  await continueButton.click();
  await p.locator(".learn-preview-stale").waitFor();
  assert.match(await p.locator(".learn-preview-stale").innerText(), /来源已变化，请重新选择片段/);
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(previewRequests.length, 2);
  assert.match(await summary.innerText(), /已选 0 个会话 · 0 个片段/);
  assert.equal(await continueButton.isDisabled(), true);
  assert.deepEqual(errors, []);
});

test("preview response must match the requested target, window and snippet identities", () => {
  const request = {
    from: 10,
    to: 20,
    target: "offline-mock",
    items: [
      { projectId: "p1", sessionKey: "s1", snippetId: "id-1" },
      { projectId: "p1", sessionKey: "s1", snippetId: "id-2" },
    ],
  };
  const snippet = (snippetId, extra = {}) => ({
    projectId: "p1", projectName: "shop", sessionKey: "s1", snippetId,
    at: 15, turn: 1, role: "user", text: "visible", redacted: false, truncated: false, ...extra,
  });
  const base = {
    previewId: "preview-1", from: 10, to: 20, target: "offline-mock", selectionDigest: "d1",
    sessions: ["s1"], snippets: [snippet("id-1"), snippet("id-2")], modelCalls: 0, expiresAt: 5000,
  };
  assert.equal(previewMatchesRequest(request, base), true);
  // Same snippet count but one identity swapped out cannot pass.
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [snippet("id-1"), snippet("id-3")] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [snippet("id-1"), snippet("id-2", { projectId: "p2" })] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [snippet("id-1"), snippet("id-2", { sessionKey: "s2" })] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [base.snippets[0]] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [...base.snippets, snippet("id-3")] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, snippets: [snippet("id-1"), snippet("id-1")] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, from: 11 }), false);
  assert.equal(previewMatchesRequest(request, { ...base, to: 21 }), false);
  assert.equal(previewMatchesRequest(request, { ...base, target: "cloud-model" }), false);
  assert.equal(previewMatchesRequest(request, { ...base, sessions: ["s1", "s2"] }), false);
  assert.equal(previewMatchesRequest(request, { ...base, sessions: ["s2"] }), false);
});

test("consent helpers reject expired, foreign-target and mismatched credentials", () => {
  const payload = {
    previewId: "p1",
    from: 10,
    to: 20,
    target: "offline-mock",
    selectionDigest: "d1",
    sessions: ["sk-1"],
    snippets: [],
    modelCalls: 0,
    expiresAt: 5000,
  };
  const credential = credentialFromPreview(payload);
  assert.deepEqual(credential, {
    previewId: "p1",
    selectionDigest: "d1",
    target: "offline-mock",
    expiresAt: 5000,
  });
  assert.equal(PREVIEW_TARGET, "offline-mock");
  assert.equal(
    credentialState(credential, { selectionDigest: "d1", target: "offline-mock", now: 4999 }),
    "ok",
  );
  assert.equal(
    credentialState(credential, { selectionDigest: "d1", target: "offline-mock", now: 5000 }),
    "expired",
  );
  assert.equal(
    credentialState(credential, { selectionDigest: "d1", target: "offline-mock", now: 6000 }),
    "expired",
  );
  assert.equal(
    credentialState({ ...credential, target: "cloud-model" }, { selectionDigest: "d1", target: "cloud-model", now: 1 }),
    "target",
  );
  assert.equal(
    credentialState(credential, { selectionDigest: "d1", target: "cloud-model", now: 1 }),
    "target",
  );
  assert.equal(
    credentialState(credential, { selectionDigest: "d2", target: "offline-mock", now: 1 }),
    "selection",
  );
  assert.equal(
    credentialState({ ...credential, expiresAt: Number.NaN }, { selectionDigest: "d1", target: "offline-mock", now: 1 }),
    "expired",
  );
});

test("learn page: preview can be confirmed, narrowed by removing a snippet and previewed again", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "shop question one", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "shop answer one", turn: 1 },
    ]),
  };
  const { p, errors, previewRequests, cancelRequests } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
    "19535",
  );
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  const shopRow = p.locator(".learn-candidate").filter({ hasText: "shop" });
  const summary = p.locator(".learn-selection-summary");
  const continueButton = p.locator(".learn-continue");
  await shopRow.locator(".learn-session-check").check();
  await continueButton.click();
  await p.locator(".learn-preview").waitFor();
  assert.equal(previewRequests.length, 1);
  const posted = JSON.parse(previewRequests[0].postData() ?? "{}");
  assert.equal(posted.target, "offline-mock");
  assert.equal(await p.locator(".learn-preview-snippet").count(), 2);
  assert.equal(await p.locator(".learn-preview-confirmed").count(), 0);

  // Confirming keeps the preview on screen and marks it confirmed.
  await p.locator(".learn-preview-confirm").click();
  await p.locator(".learn-preview-confirmed").waitFor();
  assert.match(await p.locator(".learn-preview-confirmed").innerText(), /离线模拟器（offline-mock）/);
  assert.equal(await p.locator(".learn-preview-confirm").isDisabled(), true);
  assert.equal(await p.locator(".learn-preview-snippet").count(), 2);

  // Removing one snippet withdraws the credential on the server and closes
  // the panel; the selection is narrowed to the remaining snippet.
  const removedId = await p.locator(".learn-preview-snippet").first().getAttribute("data-snippet-id");
  await p.locator(".learn-preview-snippet").first().getByRole("button", { name: "移除片段" }).click();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(await p.locator(".learn-preview-confirmed").count(), 0);
  assert.match(await summary.innerText(), /已选 1 个会话 · 1 个片段/);
  for (let n = 0; n < 40 && cancelRequests.length < 1; n++) await delay(50);
  assert.equal(cancelRequests.length, 1);
  assert.match(cancelRequests[0].url(), /\/api\/learning\/preview\/[0-9a-f]{32}$/);

  // Previewing again only carries the remaining snippet.
  await continueButton.click();
  await p.locator(".learn-preview").waitFor();
  assert.equal(previewRequests.length, 2);
  const narrowed = JSON.parse(previewRequests[1].postData() ?? "{}");
  assert.equal(narrowed.items.length, 1);
  assert.notEqual(narrowed.items[0].snippetId, removedId);
  assert.equal(await p.locator(".learn-preview-snippet").count(), 1);
  assert.match(await p.locator(".learn-preview").innerText(), /shop answer one/);

  // Re-previewing the same selection withdraws the previous credential and
  // asks the server for a fresh one.
  await p.locator(".learn-preview-repreview").click();
  for (let n = 0; n < 40 && previewRequests.length < 3; n++) await delay(50);
  assert.equal(previewRequests.length, 3);
  for (let n = 0; n < 40 && cancelRequests.length < 2; n++) await delay(50);
  assert.equal(cancelRequests.length, 2);
  await p.locator(".learn-preview").waitFor();
  assert.equal(await p.locator(".learn-preview-snippet").count(), 1);

  // Cancelling clears the panel, keeps the picks, withdraws the credential and
  // leaves browser storage untouched.
  await p.locator(".learn-preview-cancel").click();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(await p.locator(".learn-selection-ready").count(), 0);
  assert.match(await summary.innerText(), /已选 1 个会话 · 1 个片段/);
  for (let n = 0; n < 40 && cancelRequests.length < 3; n++) await delay(50);
  assert.equal(cancelRequests.length, 3);
  assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
  assert.deepEqual(errors, []);
});

test("learn page: failed preview withdrawal stays retryable and keeps the old id unusable", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "shop question one", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "shop answer one", turn: 1 },
    ]),
  };
  const { p, errors, cancelRequests } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
    "19538",
  );
  const reportRequests = [];
  p.on("request", (r) => {
    if (r.url().includes("/api/learning/reports")) reportRequests.push(r.url());
  });
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).locator(".learn-session-check").check();
  await p.locator(".learn-continue").click();
  await p.locator(".learn-preview").waitFor();
  await p.locator(".learn-preview-confirm").click();
  await p.locator(".learn-preview-confirmed").waitFor();

  const withdrawPattern = /\/api\/learning\/preview\/[0-9a-f]{32}$/;
  let failedWithdrawals = 0;
  await p.route(withdrawPattern, (route) => {
    if (route.request().method() !== "DELETE" || failedWithdrawals > 0) return route.fallback();
    failedWithdrawals += 1;
    return route.fulfill({ status: 503, contentType: "application/json", body: '{"cancelled":false}' });
  });

  await p.locator(".learn-preview-cancel").click();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(await p.locator(".learn-preview-confirmed").count(), 0);
  assert.ok(!(await p.locator("body").innerText()).includes("shop answer one"));
  const alert = p.locator(".learn-withdraw-error");
  await alert.waitFor();
  assert.match(await alert.innerText(), /撤销失败/);
  for (let n = 0; n < 40 && cancelRequests.length < 1; n++) await delay(50);
  assert.equal(cancelRequests.length, 1);
  const previewId = cancelRequests[0].url().match(/\/api\/learning\/preview\/([0-9a-f]{32})$/)?.[1];
  assert.ok(previewId);
  assert.equal(failedWithdrawals, 1);
  await p.unroute(withdrawPattern);

  const retryResponse = p.waitForResponse(
    (r) => r.url().endsWith(`/api/learning/preview/${previewId}`) && r.request().method() === "DELETE",
  );
  await p.getByRole("button", { name: "重试撤销" }).click();
  const retried = await retryResponse;
  assert.equal(retried.status(), 200);
  await p.locator(".learn-withdraw-error").waitFor({ state: "detached" });

  const again = await fetch(`http://127.0.0.1:19538/api/learning/preview/${previewId}`, { method: "DELETE" }).then((r) => r.json());
  assert.equal(again.cancelled, false);
  assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
  assert.deepEqual(reportRequests, []);
  assert.deepEqual(errors, []);
});

test("learn page: replayed preview response with an excluded snippet is rejected", { timeout: 45000 }, async (t) => {
  const files = {
    "shop.jsonl": rolloutLines("shop-session", "/synthetic/shop", [
      { at: "2026-03-02T02:00:00Z", role: "user", text: "shop question one", turn: 1 },
      { at: "2026-03-02T02:05:00Z", role: "assistant", text: "shop answer one", turn: 1 },
    ]),
    "blog.jsonl": rolloutLines("blog-session", "/synthetic/blog", [
      { at: "2026-03-02T03:00:00Z", role: "assistant", text: "EXCLUDED_3", turn: 1 },
    ]),
  };
  const { p, errors } = await openLearnWithFiles(
    t,
    new Date("2026-03-02T12:00:00Z"),
    "Asia/Shanghai",
    files,
    "19539",
  );
  const reportRequests = [];
  p.on("request", (r) => {
    if (r.url().includes("/api/learning/reports")) reportRequests.push(r.url());
  });
  await p.getByRole("button", { name: "自定义" }).click();
  await p.getByLabel("开始日期").fill("2026-03-02");
  await p.getByLabel("结束日期").fill("2026-03-02");
  await p.getByRole("button", { name: "查询学习候选" }).click();
  await p.locator(".learn-candidate").first().waitFor();
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).locator(".learn-session-check").check();
  await p.locator(".learn-candidate").filter({ hasText: "blog" }).locator(".learn-session-check").check();
  const oldPreview = p.waitForResponse(
    (r) => r.url().endsWith("/api/learning/preview") && r.request().method() === "POST",
  );
  await p.locator(".learn-continue").click();
  const oldBody = await (await oldPreview).text();
  assert.ok(oldBody.includes("EXCLUDED_3"));
  await p.locator(".learn-preview").waitFor();
  assert.ok((await p.locator(".learn-preview").innerText()).includes("EXCLUDED_3"));

  await p.locator(".learn-preview-cancel").click();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  await p.locator(".learn-clear").click();
  await p.locator(".learn-candidate").filter({ hasText: "shop" }).locator(".learn-session-check").check();
  assert.match(await p.locator(".learn-selection-summary").innerText(), /已选 1 个会话 · 2 个片段/);

  let replayOld = true;
  await p.route(/\/api\/learning\/preview$/, async (route) => {
    if (route.request().method() === "POST" && replayOld) {
      replayOld = false;
      return route.fulfill({ status: 200, contentType: "application/json", body: oldBody });
    }
    return route.continue();
  });
  await p.locator(".learn-continue").click();
  const mismatch = p.locator(".learn-preview-error").filter({ hasText: "预览响应与当前选择不一致" });
  await mismatch.waitFor();
  assert.equal(await p.locator(".learn-preview").count(), 0);
  assert.equal(await p.locator(".learn-preview-confirm").count(), 0);
  assert.equal(await p.locator(".learn-preview-confirmed").count(), 0);
  assert.equal(await p.locator(".learn-preview-snippet").count(), 0);
  assert.ok(!(await p.locator("body").innerText()).includes("EXCLUDED_3"));
  assert.equal(replayOld, false);

  // A normal request for the remaining S1 selection still works afterwards.
  await p.locator(".learn-continue").click();
  await p.locator(".learn-preview").waitFor();
  assert.equal(await p.locator(".learn-preview-snippet").count(), 2);
  const previewText = await p.locator(".learn-preview").innerText();
  assert.ok(previewText.includes("shop question one") && previewText.includes("shop answer one"));
  assert.ok(!previewText.includes("EXCLUDED_3"));
  await p.locator(".learn-preview-confirm").click();
  await p.locator(".learn-preview-confirmed").waitFor();
  assert.deepEqual(reportRequests, []);
  assert.deepEqual(errors, []);
});
