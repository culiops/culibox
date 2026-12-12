"use strict";
// Library 1c Task 13: the update count on the Library nav item (libuSetCount, libuRefreshCount, openSettings, loadLibrary) and the one
// Library row of the Health tab's CuliBox card (hlCuliboxCard / renderHealth with `library`), and the phone leaving both out.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const strip = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const NOW = Date.parse("2026-12-12T10:00:00Z");

// fnSrc: one function's source out of a script.
function fnSrc(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// ---- the count on the nav item
function navPage() {
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const chip = doc.createElement("span");
  chip.className = "chip tnum lib-tab-count";
  chip.hidden = true;
  doc.getElementById = (id) => (id === "lib-tab-count" ? chip : null);
  const box = { document: doc, console, Math, JSON, Promise, Number, Array, Object, String, fetched: [], answer: () => Promise.resolve({ updates: { on: true, offers: 2 } }) };
  box.api = (p) => { box.fetched.push(p); return box.answer(); };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("libraryupdates.js"), { filename: "libraryupdates.js" }).runInContext(ctx);
  return { box, chip };
}
const flush = () => new Promise((r) => setImmediate(r));

test("libuSetCount: the chip shows the offers, carries the aria-label, hides at 0", () => {
  const { box, chip } = navPage();
  box.libuSetCount({ on: true, offers: 2 });
  assert.strictEqual(chip.textContent, "2");
  assert.strictEqual(chip.hidden, false);
  assert.strictEqual(chip.getAttribute("aria-label"), "2 updates available");
  box.libuSetCount({ on: true, offers: 1 });
  assert.strictEqual(chip.textContent, "1");
  assert.strictEqual(chip.getAttribute("aria-label"), "1 update available");
  box.libuSetCount({ on: true, offers: 0 });
  assert.strictEqual(chip.hidden, true);
  assert.strictEqual(chip.textContent, "");
  assert.strictEqual(chip.getAttribute("aria-label"), null);
  box.libuSetCount({ on: true, offers: 3 });
  box.libuSetCount(undefined); // no update service: nothing on offer
  assert.strictEqual(chip.hidden, true);
});

test("libuRefreshCount: GET /api/library sets the chip; a failed load leaves it as it was", async () => {
  const { box, chip } = navPage();
  box.libuRefreshCount();
  await flush();
  assert.deepStrictEqual(box.fetched, ["/api/library"]);
  assert.strictEqual(chip.textContent, "2");
  box.answer = () => Promise.reject(new Error("down"));
  box.libuRefreshCount();
  await flush();
  assert.strictEqual(chip.textContent, "2");
  assert.strictEqual(chip.hidden, false);
});

test("libuRefreshCount: an answer that arrives after a newer count was set is dropped", async () => {
  const { box, chip } = navPage();
  let release;
  box.answer = () => new Promise((r) => { release = r; });
  box.libuRefreshCount();
  box.libuSetCount({ on: true, offers: 1 });
  release({ updates: { on: true, offers: 5 } });
  await flush();
  assert.strictEqual(chip.textContent, "1");
});

test("index.html: the Library nav button ends with span.chip.tnum.lib-tab-count, hidden, no text", () => {
  const html = read("index.html");
  const btn = /<button[^>]*data-tab="library"[^>]*>([\s\S]*?)<\/button>/.exec(html);
  assert.ok(btn);
  const m = /<span class="chip tnum lib-tab-count" id="lib-tab-count"[^>]*><\/span>\s*$/.exec(btn[1]);
  assert.ok(m, btn[1]);
  assert.match(m[0], /\bhidden\b/);
});

test("openSettings asks for the count when libuRefreshCount exists, and not for the Library tab (loadLibrary sets it)", () => {
  const calls = [];
  const ctx = vm.createContext({
    settingsLeave: () => true, credFocusGroup() {}, selectSettingsTab() {}, openDialog() {}, pfvShow() {}, pfContextVMSync() {},
    paintSettingsHead() {}, initNotifyToggle() {}, libuRefreshCount: () => calls.push("count"),
  });
  new vm.Script(fnSrc(read("shell.js"), "openSettings"), { filename: "shell.js#openSettings" }).runInContext(ctx);
  vm.runInContext('openSettings("health")', ctx);
  vm.runInContext("openSettings()", ctx);
  assert.deepStrictEqual(calls, ["count", "count"]);
  vm.runInContext('openSettings("library")', ctx);
  assert.deepStrictEqual(calls, ["count", "count"]);
  // without the function (a page that has no library script): no ReferenceError
  const bare = vm.createContext({
    settingsLeave: () => true, credFocusGroup() {}, selectSettingsTab() {}, openDialog() {}, pfvShow() {}, pfContextVMSync() {},
    paintSettingsHead() {}, initNotifyToggle() {},
  });
  new vm.Script(fnSrc(read("shell.js"), "openSettings"), { filename: "shell.js#openSettings" }).runInContext(bare);
  vm.runInContext('openSettings("health")', bare);
});

test("openSettings does not ask for the count when the Library nav button is not displayed (the phone); the desktop still asks", () => {
  const calls = [];
  const mk = (display) => {
    const btn = {};
    const ctx = vm.createContext({
      settingsLeave: () => true, credFocusGroup() {}, selectSettingsTab() {}, openDialog() {}, pfvShow() {}, pfContextVMSync() {},
      paintSettingsHead() {}, initNotifyToggle() {}, libuRefreshCount: () => calls.push("count"),
      document: { querySelector: (sel) => (sel === '#settings-tabs .t[data-tab="library"]' ? btn : null) },
      getComputedStyle: (e) => (e === btn ? { display } : {}),
    });
    new vm.Script(fnSrc(read("shell.js"), "openSettings"), { filename: "shell.js#openSettings" }).runInContext(ctx);
    return ctx;
  };
  vm.runInContext('openSettings("health")', mk("none"));
  assert.deepStrictEqual(calls, [], "phone: the Library button is display:none, no GET");
  vm.runInContext('openSettings("health")', mk("flex"));
  vm.runInContext("openSettings()", mk("block"));
  assert.deepStrictEqual(calls, ["count", "count"], "desktop: asked on every open");
});

test("loadLibrary sets the count from the view it painted, so it goes away after an update", async () => {
  const seen = [];
  const ctx = vm.createContext({
    libLoadSeq: 0, setLibraryErr() {}, pendingRegion: () => () => {}, document: { getElementById: () => ({}) },
    api: () => Promise.resolve({ entries: [], updates: { on: true, offers: 0 } }), renderLibrary: () => seen.push("render"),
    libuSetCount: (u) => seen.push("count:" + u.offers),
  });
  new vm.Script("let libLoadSeq = 0;" + fnSrc(read("librarypage.js"), "loadLibrary"), { filename: "librarypage.js#loadLibrary" }).runInContext(ctx);
  await vm.runInContext("loadLibrary()", ctx);
  assert.deepStrictEqual(seen, ["render", "count:0"]);
  // a page with no libuSetCount still paints
  const bare = vm.createContext({
    setLibraryErr() {}, pendingRegion: () => () => {}, document: { getElementById: () => ({}) },
    api: () => Promise.resolve({ entries: [] }), renderLibrary: () => seen.push("bare"),
  });
  new vm.Script("let libLoadSeq = 0;" + fnSrc(read("librarypage.js"), "loadLibrary"), { filename: "librarypage.js#loadLibrary" }).runInContext(bare);
  await vm.runInContext("loadLibrary()", bare);
  assert.strictEqual(seen[seen.length - 1], "bare");
});

// ---- the Health row
function healthPage(withLib = true) {
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const chip = doc.createElement("span");
  chip.className = "chip tnum lib-tab-count";
  chip.hidden = true;
  doc.getElementById = (id) => (id === "lib-tab-count" ? chip : null);
  const box = { document: doc, console, Date, Math, JSON, Promise, Number, Array, Object, String, selected: [] };
  box.selectSettingsTab = (n) => box.selected.push(n);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  const files = ["healthmodel.js", "healthtab.js"];
  if (withLib) files.splice(1, 0, "libraryupdates.js");
  for (const f of files) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const root = doc.createElement("div");
  return { box, root, chip };
}
const snap = () => ({
  snapshot: {
    at: new Date(NOW - 3000).toISOString(),
    server: { rss_bytes: 210 * 2 ** 20, cpu_percent: 3, goroutines: 412, open_files: 61, uptime_seconds: 3 * 86400, version: "v0.51.2" },
    children: { sessions: 14, rss_bytes: 4 * 2 ** 30, cpu_percent: 38, abduco: 14, docker: 2, git: 0, other: 1 },
    host: { memory: { used_bytes: 5 * 2 ** 30, total_bytes: 11 * 2 ** 30 }, cpu: { percent: 18, cores: 6 }, load: { one: 3.6, five: 3.7, fifteen: 2.5 } },
    disks: [],
  },
  paths: {},
});
const cb = (root) => root.querySelectorAll(".hl-card")[0];
const rowsOf = (card) => card.querySelectorAll(".hl-row");
const text = (row) => [row.querySelector(".hl-k").textContent, row.querySelector(".hl-v").textContent];

test("renderHealth: no library row without `library`, or with no entries", () => {
  const { box, root } = healthPage();
  box.renderHealth(root, snap(), NOW);
  assert.strictEqual(rowsOf(cb(root)).length, 3);
  for (const lib of [undefined, null, { on: true, offers: 0, look: 0, entries: 0 }]) {
    const d = snap(); d.library = lib;
    box.renderHealth(root, d, NOW);
    assert.strictEqual(rowsOf(cb(root)).length, 3, JSON.stringify(lib));
  }
});

test("renderHealth: the Library row is the last row of the CuliBox card, before its note, in each state", () => {
  const { box, root } = healthPage();
  const cases = [
    [{ on: true, offers: 2, look: 0, entries: 7 }, "2 updates available"],
    [{ on: true, offers: 1, look: 0, entries: 7 }, "1 update available"],
    [{ on: true, offers: 0, look: 0, entries: 7 }, "Up to date"],
    [{ on: false, offers: 0, look: 0, entries: 7 }, "Updates are not checked"],
    [{ on: true, offers: 0, look: 1, entries: 7 }, "1 skill needs a look"],
    [{ on: true, offers: 0, look: 2, entries: 7 }, "2 skills need a look"],
  ];
  for (const [lib, v] of cases) {
    const d = snap(); d.library = lib;
    box.renderHealth(root, d, NOW);
    const card = cb(root);
    const rows = rowsOf(card);
    assert.strictEqual(rows.length, 4, v);
    assert.strictEqual(text(rows[3])[0], "Library");
    assert.strictEqual(rows[3].querySelector(".hl-v").textContent.startsWith(v), true, v);
    // order in the card: the Library row is followed by the note, nothing else
    const kids = card.children;
    assert.strictEqual(kids[kids.length - 2], rows[3]);
    assert.strictEqual(kids[kids.length - 1].className, "hl-note");
  }
});

test("renderHealth: the Library row has an Open Library button.link that selects the Library tab", () => {
  const { box, root } = healthPage();
  const d = snap(); d.library = { on: true, offers: 2, look: 0, entries: 7 };
  box.renderHealth(root, d, NOW);
  const v = rowsOf(cb(root))[3].querySelector(".hl-v");
  const link = v.querySelector("button");
  assert.ok(link);
  assert.match(link.className, /\blink\b/);
  assert.match(link.className, /\bhl-lib-link\b/);
  assert.strictEqual(link.textContent, "Open Library");
  assert.strictEqual(link.getAttribute("type"), "button");
  assert.strictEqual(v.textContent, "2 updates available Open Library");
  link.click();
  assert.deepStrictEqual(box.selected, ["library"]);
});

test("renderHealth: the nav count chip follows the Health answer, so the tab and the chip never disagree", () => {
  const { box, root, chip } = healthPage();
  const d = snap(); d.library = { on: true, offers: 2, look: 0, entries: 7 };
  box.renderHealth(root, d, NOW);
  assert.strictEqual(chip.hidden, false);
  assert.strictEqual(chip.textContent, "2");
  assert.strictEqual(chip.getAttribute("aria-label"), "2 updates available");
  d.library = { on: true, offers: 0, look: 0, entries: 7 };
  box.renderHealth(root, d, NOW);
  assert.strictEqual(chip.hidden, true, "no offer: the chip goes away");
  d.library = { on: true, offers: 1, look: 0, entries: 7 };
  box.renderHealth(root, d, NOW);
  assert.strictEqual(chip.textContent, "1");
  // No `library` in the answer (no Library): the chip is left as it is.
  delete d.library;
  box.renderHealth(root, d, NOW);
  assert.strictEqual(chip.textContent, "1");
  // A page without libraryupdates.js: no ReferenceError.
  const bare = healthPage(false);
  const d2 = snap(); d2.library = { on: true, offers: 2, look: 0, entries: 7 };
  bare.box.renderHealth(bare.root, d2, NOW);
  assert.strictEqual(bare.chip.hidden, true);
});

test("renderHealth: a page without libraryupdates.js draws no Library row and does not throw", () => {
  const { box, root } = healthPage(false);
  const d = snap(); d.library = { on: true, offers: 2, look: 0, entries: 7 };
  box.renderHealth(root, d, NOW);
  assert.strictEqual(rowsOf(cb(root)).length, 3);
});

test("renderHealth: a Library row while the card is measuring still draws, with no note", () => {
  const { box, root } = healthPage();
  const d = snap(); d.library = { on: true, offers: 2, look: 0, entries: 7 };
  d.snapshot.measuring = true; delete d.snapshot.server; delete d.snapshot.children;
  box.renderHealth(root, d, NOW);
  assert.strictEqual(rowsOf(cb(root)).length, 1);
  assert.strictEqual(cb(root).querySelector(".hl-note"), null);
});

// ---- the phone
test("phone.css hides the Open Library link and the count; the desktop styles the link at the row's font", () => {
  const phone = strip(read("phone.css"));
  assert.match(phone, /#health \.hl-v \.hl-lib-link\s*\{[^}]*display:\s*none/);
  assert.match(phone, /#settings-tabs \.t\[data-tab="library"\]\s*\{\s*display:\s*none/, "the Library tab (and so its count) has no place on the phone");
  const desk = strip(read("desktop.css"));
  assert.match(desk, /\.lib-tab-count\[hidden\]\s*\{\s*display:\s*none/);
  assert.match(desk, /#health \.hl-v \.hl-lib-link\s*\{[^}]*font:\s*inherit/);
});
