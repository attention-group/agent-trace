import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { setTimeout as delay } from "node:timers/promises";
import test from "node:test";

test(
  "dashboard: find a failed test, inspect the fix and switch project",
  { timeout: 45000 },
  async (t) => {
    const url = "http://127.0.0.1:19527/";
    const server = spawn("./bin/agent-trace", ["-port", "19527"], { stdio: "inherit" });
    t.after(async () => {
      if (server.exitCode === null && server.signalCode === null) {
        const done = once(server, "exit");
        server.kill();
        await done;
      }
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
      if (!r.ok()) errors.push([r.status(), r.url()]);
    });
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
