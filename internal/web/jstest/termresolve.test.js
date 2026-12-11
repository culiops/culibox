"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { TermResolver } = require("../static/termresolve.js");

// A fake fetchFn that records every call. `answers` maps a token to its candidates; a token
// it does not know is a miss. `ctl.truncated` flips the truncated flag of every answer.
function rig(answers, opts) {
  const calls = [];
  const ctl = { truncated: false, fail: null, hold: null };
  const clock = { t: 1000 };
  const fetchFn = async (base, tokens, detail, signal) => {
    calls.push({ base, tokens: [...tokens], detail: !!detail, signal });
    if (ctl.hold) await ctl.hold;
    if (ctl.fail) throw ctl.fail;
    return {
      results: tokens.map((token) => ({ token, candidates: (answers || {})[token] || [], more: false, elsewhere: false })),
      truncated: ctl.truncated,
    };
  };
  const r = new TermResolver({ fetchFn, now: () => clock.t, ...(opts || {}) });
  return { r, calls, ctl, clock };
}
const cand = (p) => [{ path: "/w/" + p, rel: p, worktree: "", mtime: 1, match: "exact", same: 0 }];

test("a second hover on the same line sends nothing", async () => {
  const { r, calls } = rig({ "a.md": cand("a.md") });
  const first = await r.lookup("/w", ["a.md", "v0.17.0.x"]);
  assert.strictEqual(first.ok, true);
  assert.strictEqual(first.results.get("a.md").candidates.length, 1);
  assert.strictEqual(first.results.get("v0.17.0.x").candidates.length, 0);
  const second = await r.lookup("/w", ["a.md", "v0.17.0.x"]);
  assert.strictEqual(calls.length, 1);
  assert.strictEqual(second.ok, true);
  assert.strictEqual(second.results.get("a.md").candidates.length, 1);
  assert.strictEqual(second.results.get("v0.17.0.x").candidates.length, 0);
});

test("only uncached tokens are sent", async () => {
  const { r, calls } = rig({ "a.md": cand("a.md"), "b.md": cand("b.md") });
  await r.lookup("/w", ["a.md"]);
  const out = await r.lookup("/w", ["a.md", "b.md"]);
  assert.deepStrictEqual(calls.map((c) => c.tokens), [["a.md"], ["b.md"]]);
  assert.deepStrictEqual([...out.results.keys()].sort(), ["a.md", "b.md"]);
  assert.strictEqual(calls[0].base, "/w");
  assert.strictEqual(calls[0].detail, false);
});

test("identical in-flight requests are shared", async () => {
  const { r, calls, ctl } = rig({ "a.md": cand("a.md"), "b.md": cand("b.md") });
  let release;
  ctl.hold = new Promise((res) => { release = res; });
  const p1 = r.lookup("/w", ["a.md"]);
  const p2 = r.lookup("/w", ["a.md", "b.md"]);
  await new Promise((res) => setImmediate(res));
  release();
  const [o1, o2] = await Promise.all([p1, p2]);
  assert.deepStrictEqual(calls.map((c) => c.tokens), [["a.md"], ["b.md"]], "b.md alone goes in the second request");
  assert.strictEqual(o1.results.get("a.md").candidates.length, 1);
  assert.strictEqual(o2.results.get("a.md").candidates.length, 1);
  assert.strictEqual(o2.results.get("b.md").candidates.length, 1);
});

test("a hit lives 30 s, a miss 5 s", async () => {
  const { r, calls, clock } = rig({ "a.md": cand("a.md") });
  await r.lookup("/w", ["a.md", "nope.md"]);
  assert.strictEqual(calls.length, 1);
  clock.t += 4999;
  await r.lookup("/w", ["a.md", "nope.md"]);
  assert.strictEqual(calls.length, 1, "both still cached at 4.999 s");
  clock.t += 2; // 5.001 s
  await r.lookup("/w", ["a.md", "nope.md"]);
  assert.strictEqual(calls.length, 2);
  assert.deepStrictEqual(calls[1].tokens, ["nope.md"], "only the expired miss is asked again");
  clock.t += 24000; // 29.001 s after the hit was stored (it was stored at t0, now t0+5001+24000)
  await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 2, "the hit is still cached just under 30 s");
  clock.t += 1500; // past 30 s
  await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 3);
  assert.deepStrictEqual(calls[2].tokens, ["a.md"]);
});

test("base change clears the cache", async () => {
  const { r, calls } = rig({ "a.md": cand("a.md") });
  await r.lookup("/w", ["a.md"]);
  await r.lookup("/w2", ["a.md"]);
  assert.strictEqual(calls.length, 2);
  assert.strictEqual(calls[1].base, "/w2");
  await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 3, "going back is a change too: nothing of /w survived");
});

test("an answer that lands after a base change is not cached for the new base", async () => {
  const { r, calls, ctl } = rig({ "a.md": cand("a.md") });
  let release;
  ctl.hold = new Promise((res) => { release = res; });
  const old = r.lookup("/w", ["a.md"]);
  await new Promise((res) => setImmediate(res));
  ctl.hold = null;
  const fresh = r.lookup("/w2", ["a.md"]);
  await fresh;
  release();
  await old;
  assert.strictEqual(calls.length, 2, "the new base asked for itself and did not share the old request");
  await r.lookup("/w2", ["a.md"]);
  assert.strictEqual(calls.length, 2, "the /w2 answer is cached, the late /w answer did not replace or clear it");
});

test("the 2,000-entry bound drops the oldest first", async () => {
  const { r, calls } = rig({}, { max: 3 });
  await r.lookup("/w", ["a.md", "b.md", "c.md"]);
  await r.lookup("/w", ["d.md"]);
  assert.strictEqual(calls.length, 2);
  await r.lookup("/w", ["b.md", "c.md", "d.md"]);
  assert.strictEqual(calls.length, 2, "the three newest are still cached");
  await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 3, "a.md, the oldest, was dropped");
});

test("the default bound is 2,000", async () => {
  const { r, calls } = rig({});
  const names = Array.from({ length: 2001 }, (_, i) => "f" + i + ".md");
  await r.lookup("/w", names);
  const before = calls.length;
  await r.lookup("/w", [names[2000]]);
  assert.strictEqual(calls.length, before, "newest kept");
  await r.lookup("/w", [names[0]]);
  assert.strictEqual(calls.length, before + 1, "oldest dropped");
});

test("failure caches nothing and reports ok:false", async () => {
  const { r, calls, ctl } = rig({ "a.md": cand("a.md") });
  ctl.fail = new Error("HTTP 503");
  const bad = await r.lookup("/w", ["a.md"]);
  assert.strictEqual(bad.ok, false);
  assert.strictEqual(bad.results.size, 0);
  ctl.fail = null;
  const good = await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 2, "asked again, nothing was cached");
  assert.strictEqual(good.ok, true);
  assert.strictEqual(good.results.get("a.md").candidates.length, 1);
});

test("no answer in 1.5 s counts as failure", async () => {
  let signal;
  const fetchFn = (base, tokens, detail, sig) => { signal = sig; return new Promise(() => {}); };
  const r = new TermResolver({ fetchFn, timeoutMs: 20 });
  const t0 = Date.now();
  const out = await r.lookup("/w", ["a.md"]);
  assert.strictEqual(out.ok, false);
  assert.ok(Date.now() - t0 < 1000);
  assert.strictEqual(signal.aborted, true, "the stuck request is aborted");
  assert.strictEqual(new TermResolver({}).timeoutMs, 1500, "the default is 1.5 s");
});

test("a truncated answer caches no misses", async () => {
  const { r, calls, ctl } = rig({ "a.md": cand("a.md") });
  ctl.truncated = true;
  const out = await r.lookup("/w", ["a.md", "new.md"]);
  assert.strictEqual(out.ok, true);
  await r.lookup("/w", ["a.md", "new.md"]);
  assert.strictEqual(calls.length, 2);
  assert.deepStrictEqual(calls[1].tokens, ["new.md"], "the hit stays cached, the miss is asked again");
});

test("at most 32 tokens go in a request, and a token over 512 bytes is never sent", async () => {
  const { r, calls } = rig({});
  const names = Array.from({ length: 70 }, (_, i) => "f" + i + ".md");
  const long = "a".repeat(513) + ".md";
  const out = await r.lookup("/w", [...names, long, "f1.md"]);
  assert.deepStrictEqual(calls.map((c) => c.tokens.length), [32, 32, 6]);
  assert.ok(calls.every((c) => c.tokens.every((t) => t.length <= 512)));
  assert.strictEqual(out.ok, true);
  assert.strictEqual(out.results.has(long), false);
  assert.strictEqual(out.results.size, 70);
});

test("one chunk failing makes the lookup ok:false but keeps the answers it did get", async () => {
  const calls = [];
  const fetchFn = async (base, tokens) => {
    calls.push(tokens);
    if (calls.length === 2) throw new Error("boom");
    return { results: tokens.map((token) => ({ token, candidates: cand(token) })), truncated: false };
  };
  const r = new TermResolver({ fetchFn });
  const names = Array.from({ length: 40 }, (_, i) => "f" + i + ".md");
  const out = await r.lookup("/w", names);
  assert.strictEqual(out.ok, false);
  assert.strictEqual(out.results.size, 32);
});

test("detail asks in detail mode, returns the one result and never caches", async () => {
  const { r, calls } = rig({ "a.md": cand("a.md") });
  const one = await r.detail("/w", "a.md");
  assert.strictEqual(one.token, "a.md");
  assert.strictEqual(one.candidates.length, 1);
  await r.detail("/w", "a.md");
  assert.deepStrictEqual(calls.map((c) => c.detail), [true, true]);
  await r.lookup("/w", ["a.md"]);
  assert.strictEqual(calls.length, 3, "a detail answer does not feed the lookup cache");
});

test("detail returns null on failure", async () => {
  const { r, ctl } = rig({});
  ctl.fail = new Error("x");
  assert.strictEqual(await r.detail("/w", "a.md"), null);
});
