"use strict";
// resline.js: the CPU and memory line on each desktop session row, the memory-cap warning and the OOM line under it
// (#130 Part C), against the shared fake DOM, with the page's real healthmodel.js beside it. api, the timers,
// document.hidden, the visibilitychange listener, lastSessions and isNestedShell are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const GiB = 2 ** 30;
const MiB = 2 ** 20;
const BOX = "ab-box-0123456789ab";

const bx = (over) => Object.assign({ name: BOX, at: "2026-12-01T10:00:00Z", mem_bytes: 1.2 * GiB, mem_cap: 5.7 * GiB,
  cpu_percent: 34, cpu_cap: 2, cpu_of: "cap", cores: 6, oom_kills: 0, oom_rose: false, at_cap: false,
  pressure_measured: true, measuring: false }, over);
const RES = (over) => Object.assign({
  schema: 1, at: "2026-12-01T10:00:00Z", measuring: false,
  sessions: [
    { id: "sh-1", box: BOX, rss: 1.2 * GiB, cpu_percent: 34, shared: false },
    { id: "sh-2", rss: 640 * MiB, cpu_percent: 12, procs: 6, shared: false },
  ],
  boxes: [bx()], box_top: [],
}, over);

function page() {
  const doc = { activeElement: null, hidden: false, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const timers = new Map();
  let nextTimer = 1;
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, window: { innerWidth: 1280 }, console, Date, Math, JSON, Promise,
    phone: false,
    mobileActive: () => box.phone,
    nested: new Set(),
    isNestedShell: (s) => box.nested.has(s.id),
    lastSessions: [],
    fetched: [],
    next: RES(),
    api: (p) => { box.fetched.push(p); return box.next instanceof Error ? Promise.reject(box.next) : Promise.resolve(box.next); },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["healthmodel.js", "resline.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const tick = () => { for (const t of [...timers.values()]) t.fn(); };
  const visible = (hidden) => { doc.hidden = hidden; for (const fn of doc.ev.visibilitychange || []) fn({}); };
  return { box, doc, timers, tick, visible };
}
const flush = () => new Promise((r) => setImmediate(r));

async function started(over) {
  const p = page();
  if (over) p.box.next = over;
  p.box.resStart();
  await flush();
  return p;
}

test("resRowEls: the line is a button with the text and the activity tile, collapsed", async () => {
  const { box } = await started();
  const els = box.resRowEls({ id: "sh-1" });
  assert.strictEqual(els.length, 1);
  const b = els[0];
  assert.strictEqual(b.tag, "button");
  assert.strictEqual(b.className, "hl-res");
  assert.strictEqual(b.getAttribute("type"), "button");
  assert.strictEqual(b.getAttribute("aria-expanded"), "false");
  assert.strictEqual(b.getAttribute("aria-label"), "1.2 / 5.7 GB · 34 % of 2 CPUs. Show processes");
  assert.strictEqual(b.title, "The box's memory against its cap, and CPU as a share of the box's 2-CPU cap. Read from the kernel every 30 s. Click to show the processes.");
  assert.deepStrictEqual(b.children.map((c) => c.className), ["hl-res-t", "hl-pchip"]);
  assert.strictEqual(b.children[0].tag, "span");
  assert.strictEqual(b.children[0].textContent, "1.2 / 5.7 GB · 34 % of 2 CPUs");
  const tile = b.children[1];
  assert.strictEqual(tile.tag, "span");
  assert.strictEqual(tile.getAttribute("aria-hidden"), "true");
  assert.strictEqual(tile.children[0].getAttribute("data-icon"), "activity");
  assert.strictEqual(tile.children[0].getAttribute("width"), "12");
  assert.strictEqual(box.resRowEls({ id: "sh-2" })[0].children[0].textContent, "640 MB · 12 % of host");
});

test("resRowEls: a box at its cap adds the warning under the line, with the biggest process", async () => {
  const { box } = await started(RES({
    boxes: [bx({ mem_bytes: 5.6 * GiB, at_cap: true })],
    box_top: [{ box: BOX, comm: "chromium", rss: 4.5 * GiB }],
  }));
  const els = box.resRowEls({ id: "sh-1" });
  assert.strictEqual(els.length, 2);
  const cap = els[1];
  assert.strictEqual(cap.tag, "div");
  assert.strictEqual(cap.className, "hl-cap");
  assert.strictEqual(cap.getAttribute("role"), "status");
  assert.strictEqual(cap.children[0].getAttribute("data-icon"), "triangle-alert");
  assert.strictEqual(cap.children[1].tag, "span");
  assert.strictEqual(cap.textContent, "Box at its memory cap: slowed down, not hung. Biggest: chromium 4.5 GB");
});

test("resRowEls: an OOM line, highlighted when it rose since the last sample", async () => {
  const { box } = await started(RES({ boxes: [bx({ oom_kills: 2, oom_rose: true })] }));
  const els = box.resRowEls({ id: "sh-1" });
  assert.strictEqual(els.length, 2);
  assert.strictEqual(els[1].className, "hl-cap hl-oom is-new");
  assert.strictEqual(els[1].getAttribute("role"), "status");
  assert.strictEqual(els[1].textContent, "2 processes in this box were killed for memory since it started");
});

test("resRowEls: a process name that is markup stays text (Review Focus 1)", async () => {
  const evil = "<img src=x onerror=alert(1)>";
  const { box, doc } = await started(RES({
    boxes: [bx({ at_cap: true })],
    box_top: [{ box: BOX, comm: evil, rss: 4.5 * GiB }],
  }));
  const holder = doc.createElement("div");
  holder.append(...box.resRowEls({ id: "sh-1" }));
  assert.strictEqual(holder.querySelector("img"), null);
  assert.strictEqual(holder.querySelector(".hl-cap").textContent, "Box at its memory cap: slowed down, not hung. Biggest: " + evil + " 4.5 GB");
});

test("resRowEls: nothing for a nested shell, an exited session, an unknown session, or before the first answer", async () => {
  const p = page();
  assert.strictEqual(p.box.resRowEls({ id: "sh-1" }).length, 0);
  p.box.resStart();
  await flush();
  p.box.nested.add("sh-1");
  assert.strictEqual(p.box.resRowEls({ id: "sh-1" }).length, 0);
  assert.strictEqual(p.box.resRowEls({ id: "sh-2", exited: true }).length, 0);
  assert.strictEqual(p.box.resRowEls({ id: "sh-9" }).length, 0);
  assert.strictEqual(p.box.resRowEls({ id: "sh-2" }).length, 1);
});

// refetch: one more poll tick, as if 30 s had passed.
const refetch = async (p) => { p.tick(); await flush(); };

test("resRowSig: moves with what the line says, not with the sample's time", async () => {
  const p = await started();
  const { box } = p;
  const s0 = box.resRowSig("sh-1");
  assert.notStrictEqual(s0, "");
  box.next = RES({ at: "2026-12-01T10:00:30Z", boxes: [bx({ at: "2026-12-01T10:00:30Z" })] });
  await refetch(p);
  assert.strictEqual(box.resRowSig("sh-1"), s0, "only new times: same signature");
  box.next = RES({ sessions: [{ id: "sh-1", box: BOX, rss: 1.3 * GiB, cpu_percent: 34, shared: false }] });
  await refetch(p);
  const s1 = box.resRowSig("sh-1");
  assert.notStrictEqual(s1, s0, "new numbers move it");
  box.next = RES({ sessions: [{ id: "sh-1", box: BOX, rss: 1.3 * GiB, cpu_percent: 34, shared: false }], boxes: [bx({ at_cap: true })] });
  await refetch(p);
  assert.notStrictEqual(box.resRowSig("sh-1"), s1, "the cap warning appearing moves it");
  assert.strictEqual(box.resRowSig("sh-9"), "");
});

test("resStart: fetches at once and every 30 s; a hidden tab skips its ticks; visible again fetches at once", async () => {
  const p = page();
  p.box.resStart();
  await flush();
  assert.deepStrictEqual(p.box.fetched, ["/api/resources"]);
  assert.strictEqual(p.timers.size, 1);
  assert.strictEqual([...p.timers.values()][0].ms, 30000);
  p.tick();
  await flush();
  assert.strictEqual(p.box.fetched.length, 2);
  p.visible(true);
  p.tick();
  p.tick();
  await flush();
  assert.strictEqual(p.box.fetched.length, 2, "nothing while hidden");
  p.visible(false);
  await flush();
  assert.strictEqual(p.box.fetched.length, 3, "at once when visible again");
});

test("resStart: one poller; on the phone nothing is fetched", async () => {
  const p = page();
  p.box.resStart();
  p.box.resStart();
  assert.strictEqual(p.timers.size, 1);
  assert.strictEqual((p.doc.ev.visibilitychange || []).length, 1);
  const q = page();
  q.box.phone = true;
  q.box.resStart();
  q.tick();
  await flush();
  assert.deepStrictEqual(q.box.fetched, []);
});

test("resStart: a failed fetch drops the numbers rather than keep old ones", async () => {
  const p = await started();
  const { box } = p;
  assert.strictEqual(box.resRowEls({ id: "sh-1" }).length, 1);
  box.next = new Error("500");
  await refetch(p);
  assert.strictEqual(box.resRowEls({ id: "sh-1" }).length, 0);
  assert.strictEqual(box.resRowSig("sh-1"), "");
});

test("wiring: script before app.js, started beside the disk banner, painted on the compact row, in the row signature", () => {
  const html = read("index.html");
  const order = [...html.matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  const at = (f) => order.indexOf(f);
  assert.ok(at("healthmodel.js") >= 0 && at("healthmodel.js") < at("resline.js") && at("resline.js") < at("app.js"));
  const app = read("app.js");
  assert.match(app, /\nif \(typeof resStart === "function"\) resStart\(\);/);
  assert.match(app, /res: typeof resRowSig === "function" \? resRowSig\(s\.id\) : "",/);
  const paint = app.slice(app.indexOf("function paintCompactRow("), app.indexOf("\nfunction renderDesktopEntry("));
  assert.match(paint, /if \(typeof resRowEls === "function"\) grow\.append\(\.\.\.resRowEls\(s\)\);/);
  assert.ok(paint.indexOf("resRowEls(s)") > paint.indexOf("grow.appendChild(d);"), "after the sub-line");
  assert.match(read("reconcile.js"), /l\.res \|\| ""/);
});
