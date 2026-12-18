import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { saved, buckets, failures, sum, group, sessionKey } from "../web/src/trace.ts";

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
