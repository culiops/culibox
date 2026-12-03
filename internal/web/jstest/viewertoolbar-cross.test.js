"use strict";
// A window that crosses the phone edge repaints every viewer toolbar: the model reads the edge (Edit, Changes), and a
// toolbar left as painted on the other side would offer Edit on a phone (or lack it on a desktop) until the next poll.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

function harness() {
  const listeners = { window: {}, document: {} };
  const on = (bag) => (ev, fn) => { (bag[ev] = bag[ev] || []).push(fn); };
  const painted = [];
  const win = { innerWidth: 1280, addEventListener: on(listeners.window) };
  const ctx = {
    window: win, document: { addEventListener: on(listeners.document) },
    mobileActive: (w) => Number(w) <= 700,
    ViewerTab: { allViewers: () => [{ toolbarApi: { paint: () => painted.push("a") } }, {}, { toolbarApi: { paint: () => painted.push("b") } }] },
    console,
  };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../static/viewertoolbar.js"), "utf8"), ctx);
  const fire = (ev) => (listeners.window[ev] || []).forEach((f) => f());
  return { win, painted, fire };
}

test("crossing to a phone repaints every viewer toolbar once; a resize on the same side does not", () => {
  const h = harness();
  h.fire("load");
  h.win.innerWidth = 1100; h.fire("resize");
  assert.deepEqual(h.painted, []);
  h.win.innerWidth = 390; h.fire("resize");
  assert.deepEqual(h.painted, ["a", "b"]);
  h.win.innerWidth = 360; h.fire("resize");
  assert.deepEqual(h.painted, ["a", "b"]);
});

test("crossing back to a desktop repaints too", () => {
  const h = harness();
  h.win.innerWidth = 390; h.fire("load");
  h.win.innerWidth = 1280; h.fire("resize");
  assert.deepEqual(h.painted, ["a", "b"]);
});
