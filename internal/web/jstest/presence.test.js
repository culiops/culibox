"use strict";
// "Somebody uses CuliBox" (presence.js): one word to the server in a minute, for what a person did, a key in a terminal included.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { PRES_EVERY_MS, presMake } = require("../static/presence.js");

const real = { isTrusted: true };

test("the first touch speaks at once, the next ones not before a minute has gone", () => {
  let now = 1000, sent = 0;
  const on = presMake(() => sent++, () => now);
  on(real); on(real);
  assert.strictEqual(sent, 1);
  now += PRES_EVERY_MS - 1; on(real);
  assert.strictEqual(sent, 1);
  now += 1; on(real);
  assert.strictEqual(sent, 2);
  now -= 3600000; on(real);
  assert.strictEqual(sent, 3, "a clock that was set back does not silence it");
});

test("an event a script made is nobody", () => {
  let sent = 0;
  const on = presMake(() => sent++, () => 0);
  for (const e of [{ isTrusted: false }, {}, null, undefined, { isTrusted: 1 }]) on(e);
  assert.strictEqual(sent, 0);
});

test("the page listens in the capture phase, posts nothing but the word, and a failure is quiet", async () => {
  const heard = {}, calls = [];
  const box = {
    Date, Infinity,
    document: { addEventListener: (t, f, o) => { heard[t] = { f, o }; } },
    fetch: (...a) => { calls.push(a); return calls.length > 1 ? Promise.reject(new Error("away")) : Promise.resolve({ status: 404 }); },
  };
  vm.runInContext(fs.readFileSync(path.join(__dirname, "..", "static", "presence.js"), "utf8"), vm.createContext(box));
  assert.deepStrictEqual(Object.keys(heard), ["keydown", "pointerdown", "touchstart"]);
  for (const { o } of Object.values(heard)) assert.ok(o.capture && o.passive);
  assert.strictEqual(calls.length, 0, "opening the page is not a touch");
  heard.keydown.f(real); heard.pointerdown.f(real); heard.touchstart.f(real);
  assert.strictEqual(calls.length, 1, "one minute for the three together");
  assert.strictEqual(calls[0][0], "/api/presence");
  assert.strictEqual(calls[0][1].method, "POST");
  assert.strictEqual("body" in calls[0][1], false);
  await new Promise((r) => setImmediate(r));
});
