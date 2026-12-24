import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  contextStats,
  sessionGroups,
  saved,
  buckets,
  failures,
  sum,
  group,
  sessionKey,
} from "../web/src/trace.ts";

test("stable keys separate identical session names and join the correct usage", () => {
  const base = { project: "shop", session: "same", agent: "codex", at: 1 };
  const a = { ...base, projectId: "p1", sessionKey: "s1" };
  const b = { ...base, projectId: "p2", sessionKey: "s2" };
  const rows = sessionGroups([a, b], [{ ...b, at: 2, input: 7 }]);
  assert.equal(rows.length, 2);
  assert.equal(sessionKey(rows[0].head), "s2");
  assert.deepEqual(rows[0].calls, [b]);
  assert.equal(rows[1].points.length, 0);
});

test("charge follow-up reads to the same agent run only", () => {
  const run = { session: "a", agent: "codex", raw: 500, returned: 100 };
  const read = { ...run, raw: 0, returned: 150 };
  assert.equal(saved([run, read]), 250);
  assert.equal(saved([run, { ...read, subagent: "worker" }]), 400);
  assert.equal(saved([run, { ...read, session: "b" }]), 400);
  assert.equal(saved([read]), 0);
});

test("sample contains a recoverable failure and the output chart accounts for every byte", () => {
  const calls = JSON.parse(readFileSync(new URL("../demo/events.json", import.meta.url))).sort(
    (a, b) => b.at - a.at,
  );
  assert.equal(group(calls, sessionKey).length, 7);
  assert.equal(failures(calls), 3);
  assert.deepEqual(
    calls
      .slice(0, 3)
      .reverse()
      .map((c) => [c.tool, c.ok]),
    [
      ["ctx_execute", 0],
      ["apply_patch", 1],
      ["ctx_execute", 1],
    ],
  );
  const bins = buckets(calls);
  for (const key of ["raw", "returned"]) assert.equal(sum(calls, key), sum(bins, key));
  assert.equal(buckets([calls[0]])[0].count, 1);
});

test("input deltas use adjacent observations and keep compaction explicit", () => {
  const points = [{ input: 350 }, { input: 800 }, { compacted: true }, { input: 200 }];
  const stats = contextStats(points);
  assert.equal(stats.peak, 800);
  assert.equal(stats.largest, 450);
  assert.equal(stats.latest.delta, -600);
  assert.equal(stats.compactions, 1);
  assert.equal(contextStats([]).peak, undefined);
  const sessions = sessionGroups(
    [],
    points.map((p, i) => ({ ...p, project: "fixture", session: "no-calls", at: i })),
  );
  assert.equal(sessions[0].points.length, 4);
  assert.equal(sessions[0].calls.length, 0);
});
