"use strict";
// resline.js: the CPU and memory line on each desktop session row, the memory-cap warning and the OOM line under it
// (#130 Part C), against the shared fake DOM, with the page's real healthmodel.js beside it. api, the timers,
// document.hidden, the visibilitychange listener, lastSessions and isNestedShell are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const FSI = "\u2068"; // process names are isolated from the text around them
const PDI = "\u2069";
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

// The reconcile walk (reconcile.js) needs three things the shared fake DOM does not have; this file's own process only.
if (!Object.getOwnPropertyDescriptor(Node.prototype, "nextElementSibling")) {
  Object.defineProperty(Node.prototype, "nextElementSibling", { get() {
    const p = this.parent;
    return p ? p.children[p.children.indexOf(this) + 1] || null : null;
  } });
  Object.defineProperty(Node.prototype, "firstElementChild", { get() { return this.children[0] || null; } });
  Node.prototype.replaceChild = function (n, old) {
    if (n.parent) n.parent.children.splice(n.parent.children.indexOf(n), 1);
    this.children.splice(this.children.indexOf(old), 1, n);
    old.parent = null;
    n.parent = this;
    return old;
  };
}

function page() {
  const doc = { activeElement: null, hidden: false, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const timers = new Map();
  let nextTimer = 1;
  const media = [];
  const sessions = doc.createElement("ul");
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, console, Date, Math, JSON, Promise,
    window: { innerWidth: 1280, matchMedia: () => ({ addEventListener: (type, fn) => media.push(fn) }) },
    mobileMediaQuery: () => "(max-width: 700px)",
    phone: false,
    mobileActive: () => box.phone,
    nested: new Set(),
    isNestedShell: (s) => box.nested.has(s.id),
    lastSessions: [],
    fetched: [],
    next: RES(),
    held: null, // an array: requests wait here as {resolve, reject} until the test settles them
    api: (p) => {
      box.fetched.push(p);
      if (box.held) return new Promise((resolve, reject) => box.held.push({ resolve, reject }));
      return box.next instanceof Error ? Promise.reject(box.next) : Promise.resolve(box.next);
    },
    setTimeout: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms, once: true }); return id; },
    clearTimeout: (id) => { timers.delete(id); },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  doc.getElementById = (id) => (id === "sessions" ? sessions : null);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["healthmodel.js", "reconcile.js", "resline.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  // tick: every live timer fires once, as if its time had passed (a timeout is gone after it fires).
  const tick = () => {
    for (const [id, t] of [...timers.entries()]) {
      if (!timers.has(id)) continue;
      if (t.once) timers.delete(id);
      t.fn();
    }
  };
  const visible = (hidden) => { doc.hidden = hidden; for (const fn of doc.ev.visibilitychange || []) fn({}); };
  const crossed = () => { for (const fn of media) fn({}); };
  return { box, doc, timers, tick, visible, crossed, sessions };
}
const flush = () => new Promise((r) => setImmediate(r));
const delays = (timers) => [...timers.values()].map((t) => t.ms);

async function started(over) {
  const p = page();
  if (over) p.box.next = over;
  p.box.resStart();
  await flush();
  return p;
}

// paintList: the desktop list as app.js paints it: reconcileRows over the rows, each signed with rowSig and the
// line's resRowSig, each row a name button, a ⋯ button and resRowEls.
function paintList(p, ids) {
  const { box, doc, sessions } = p;
  const render = (s) => {
    const li = doc.createElement("li");
    li.className = "srow drow";
    li.dataset.sid = s.id;
    const grow = doc.createElement("div");
    grow.className = "grow";
    const kb = doc.createElement("button");
    kb.className = "kbtn";
    grow.append(kb, ...box.resRowEls(s));
    li.appendChild(grow);
    return li;
  };
  return box.reconcileRows(sessions, ids.map((id) => ({ id })), render, (s) => box.rowSig(s, { res: box.resRowSig(s.id) }));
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
  assert.strictEqual(cap.textContent, "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + "chromium" + PDI + " 4.5 GB");
});

test("resRowEls: an OOM line, highlighted when it rose since the last sample", async () => {
  const { box } = await started(RES({ boxes: [bx({ oom_kills: 2, oom_rose: true })] }));
  const els = box.resRowEls({ id: "sh-1" });
  assert.strictEqual(els.length, 2);
  assert.strictEqual(els[1].className, "hl-cap hl-oom is-new");
  assert.strictEqual(els[1].getAttribute("role"), "status");
  assert.strictEqual(els[1].textContent, "2 processes in this box were killed for memory since it started");
});

test("resRowEls: a box that lost a guard's read-only mount adds a warning line under the line (#400)", async () => {
  const { box, doc } = await started();
  const one = box.resRowEls({ id: "sh-1", guard_dropped: ["CLAUDE.md"] });
  assert.strictEqual(one.length, 2);
  const g = one[1];
  assert.strictEqual(g.tag, "div");
  assert.strictEqual(g.className, "hl-cap");
  assert.strictEqual(g.getAttribute("role"), "status");
  assert.strictEqual(g.dataset.res, "guard");
  assert.strictEqual(g.children[0].getAttribute("data-icon"), "triangle-alert");
  assert.strictEqual(g.textContent, "CLAUDE.md is no longer read-only in this box");
  assert.strictEqual(box.resRowEls({ id: "sh-1", guard_dropped: ["CLAUDE.md", ".mcp.json"] })[1].textContent,
    "CLAUDE.md, .mcp.json are no longer read-only in this box");
  // The warning comes from the session record: it shows for a session the poll does not know, and not for an exited one.
  assert.strictEqual(box.resRowEls({ id: "sh-9", guard_dropped: ["CLAUDE.md"] }).map((e) => e.textContent).join("|"), "CLAUDE.md is no longer read-only in this box");
  assert.strictEqual(box.resRowEls({ id: "sh-1", exited: true, guard_dropped: ["CLAUDE.md"] }).length, 0);
  // File names stay text.
  const holder = doc.createElement("div");
  holder.append(...box.resRowEls({ id: "sh-1", guard_dropped: ["<img src=x onerror=alert(1)>"] }));
  assert.strictEqual(holder.querySelector("img"), null);
});

test("resRowEls guardOnly (the phone row): only the guard warning, never the CPU and memory line, even when the poll has one", async () => {
  const { box } = await started();
  assert.strictEqual(box.resRowEls({ id: "sh-1" }).length >= 1, true, "the poll has a line for sh-1");
  const els = box.resRowEls({ id: "sh-1", guard_dropped: ["a.json", "b.json"] }, { guardOnly: true });
  assert.strictEqual(els.length, 1);
  assert.strictEqual(els[0].dataset.res, "guard");
  assert.strictEqual(els[0].textContent, "a.json, b.json are no longer read-only in this box");
  assert.strictEqual(box.resRowEls({ id: "sh-1" }, { guardOnly: true }).length, 0);
  assert.strictEqual(box.resRowEls({ id: "sh-1", exited: true, guard_dropped: ["a.json"] }, { guardOnly: true }).length, 0);
});

test("resRowEls: a box that has no network says so under the line, on the phone too, as text, until it is over (#491)", async () => {
  const { box, doc } = await started();
  const said = "This box has no network: its connection to CuliBox could not be opened (no space left on device). CuliBox tries again by itself.";
  const els = box.resRowEls({ id: "sh-1", box: BOX, box_network: said });
  assert.strictEqual(els.length, 2);
  assert.strictEqual(els[1].className, "hl-cap");
  assert.strictEqual(els[1].getAttribute("role"), "status");
  assert.strictEqual(els[1].dataset.res, "net");
  assert.strictEqual(els[1].textContent, said);
  assert.strictEqual(els[1].querySelector("button"), null, "nothing to press: CuliBox tries again by itself");
  const phone = box.resRowEls({ id: "sh-1", box: BOX, box_network: said, guard_dropped: ["a.json"] }, { guardOnly: true });
  assert.strictEqual(phone.map((e) => e.dataset.res).join("|"), "guard|net");
  assert.strictEqual(box.resRowEls({ id: "sh-9", box_network: said }).map((e) => e.dataset.res).join("|"), "net", "a session the poll does not know");
  assert.strictEqual(box.resRowEls({ id: "sh-1", exited: true, box_network: said }).length, 0);
  assert.strictEqual(box.resRowEls({ id: "sh-1", box: BOX }).length, 1, "gone once it is over");
  assert.strictEqual(box.resRowEls({ id: "sh-1", box_network: 7 }).length, 1, "only text");
  const holder = doc.createElement("div");
  holder.append(...box.resRowEls({ id: "sh-1", box_network: "<img src=x onerror=alert(1)>" }));
  assert.strictEqual(holder.querySelector("img"), null);
  // The row is rebuilt when it comes, changes and goes.
  const sig = (n) => box.resRowSig("sh-1", { id: "sh-1", box_network: n });
  assert.notStrictEqual(sig("a"), sig("b"));
  assert.notStrictEqual(sig("a"), sig(undefined));
  assert.notStrictEqual(box.resRowSig("sh-9", { id: "sh-9", box_network: "a" }), "");
});

test("boxSessionsOf: the live sessions of the same box, as {id, name}; none without a box name (#425)", async () => {
  const { box } = await started();
  const list = [
    { id: "a", name: "one", box: BOX }, { id: "b", name: "", box: BOX }, { id: "c", name: "other", box: "ab-box-other" },
    { id: "d", name: "host" }, { id: "e", name: "gone", box: BOX, exited: true }, null,
  ];
  const of = (s, l) => JSON.parse(JSON.stringify(box.boxSessionsOf(s, l))); // the vm's arrays are another realm's
  assert.deepStrictEqual(of({ id: "a", box: BOX }, list), [{ id: "a", name: "one" }, { id: "b", name: "b" }]);
  assert.deepStrictEqual(of({ id: "d" }, list), [], "a Host session has no box");
  assert.deepStrictEqual(of({ id: "d", box: "" }, list), []);
  assert.deepStrictEqual(of(null, list), []);
  assert.deepStrictEqual(of({ box: BOX }, undefined), []);
});

test("resRowEls: the guard warning of a boxed session carries End this box's sessions…; a Host session gets none (#425)", async () => {
  const { box } = await started();
  const calls = [];
  box.endBoxSessions = (s) => calls.push(s);
  const g = box.resRowEls({ id: "sh-1", box: BOX, guard_dropped: ["CLAUDE.md"] })[1];
  const btn = g.querySelector("button");
  assert.ok(btn, "a button in the warning");
  assert.strictEqual(btn.textContent, "End this box's sessions…");
  assert.strictEqual(btn.getAttribute("type"), "button");
  assert.deepStrictEqual(btn.className.split(/\s+/).sort(), ["btn", "btn-sm", "hl-end-box"]);
  assert.strictEqual(g.children[1].textContent, "CLAUDE.md is no longer read-only in this box", "the sentence is its own span");
  btn.onclick({});
  assert.deepStrictEqual(calls, [BOX], "the page's confirm and end flow gets the box name");
  assert.strictEqual(box.resRowEls({ id: "sh-1", guard_dropped: ["CLAUDE.md"] })[1].querySelector("button"), null, "no box name, no button");
  assert.strictEqual(box.resRowEls({ id: "sh-1", box: "", guard_dropped: ["CLAUDE.md"] })[1].querySelector("button"), null);
  // The phone row (guardOnly) has it too, and a session the poll does not know still gets it.
  assert.ok(box.resRowEls({ id: "sh-1", box: BOX, guard_dropped: ["a.json"] }, { guardOnly: true })[0].querySelector("button"));
  assert.ok(box.resRowEls({ id: "sh-9", box: BOX, guard_dropped: ["a.json"] })[0].querySelector("button"));
  // The press does not open the row: it stops the click there.
  let stopped = 0;
  btn.onclick({ stopPropagation: () => stopped++ });
  assert.strictEqual(stopped, 1);
});

test("resRowSig: a box name appearing or going moves the signature (the button comes or goes) (#425)", async () => {
  const { box } = await started();
  const a = box.resRowSig("sh-1", { id: "sh-1", guard_dropped: ["CLAUDE.md"] });
  const b = box.resRowSig("sh-1", { id: "sh-1", box: BOX, guard_dropped: ["CLAUDE.md"] });
  assert.notStrictEqual(a, b);
  assert.strictEqual(b, box.resRowSig("sh-1", { id: "sh-1", box: "ab-box-another", guard_dropped: ["CLAUDE.md"] }), "only whether there is a box matters, not which");
});

test("resRowEls: the guard warning is not rewritten by a poll answer, and stays with the cap warning (#400)", async () => {
  const p = await started(RES({ boxes: [bx({ at_cap: true })], box_top: [{ box: BOX, comm: "chromium", rss: 4.5 * GiB }] }));
  const els = p.box.resRowEls({ id: "sh-1", guard_dropped: ["CLAUDE.md"] });
  assert.strictEqual(els.map((e) => e.dataset.res || "line").join(","), "line,guard,cap");
  const ul = p.doc.getElementById("sessions");
  ul.append(...els);
  p.box.next = RES({ boxes: [bx({ at_cap: true })], box_top: [{ box: BOX, comm: "chromium", rss: 4.6 * GiB }] });
  await refetch(p);
  assert.strictEqual(els[1].textContent, "CLAUDE.md is no longer read-only in this box");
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
  assert.strictEqual(holder.querySelector(".hl-cap").textContent, "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + evil + PDI + " 4.5 GB");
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
const withNumbers = (rss, cpu, over) => RES(Object.assign({ sessions: [{ id: "sh-1", box: BOX, rss, cpu_percent: cpu, shared: false },
  { id: "sh-2", rss: 640 * MiB, cpu_percent: 12, procs: 6, shared: false }] }, over));

test("resRowSig: only what the row is made of, not the numbers or the time", async () => {
  const p = await started();
  const { box } = p;
  const s0 = box.resRowSig("sh-1");
  assert.notStrictEqual(s0, "");
  box.next = RES({ at: "2026-12-01T10:00:30Z", boxes: [bx({ at: "2026-12-01T10:00:30Z" })] });
  await refetch(p);
  assert.strictEqual(box.resRowSig("sh-1"), s0, "only new times");
  box.next = withNumbers(1.3 * GiB, 80);
  await refetch(p);
  assert.strictEqual(box.resRowSig("sh-1"), s0, "only new numbers");
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true })] });
  await refetch(p);
  const s1 = box.resRowSig("sh-1");
  assert.notStrictEqual(s1, s0, "the cap warning appearing moves it");
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true, mem_bytes: 5.65 * GiB })], box_top: [{ box: BOX, comm: "chromium", rss: 4.6 * GiB }] });
  await refetch(p);
  const s2 = box.resRowSig("sh-1");
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true })], box_top: [{ box: BOX, comm: "chromium", rss: 4.7 * GiB }] });
  await refetch(p);
  assert.strictEqual(box.resRowSig("sh-1"), s2, "the biggest process growing is a number");
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true, oom_kills: 1, oom_rose: true })] });
  await refetch(p);
  const s3 = box.resRowSig("sh-1");
  assert.notStrictEqual(s3, s2, "an OOM line appearing moves it");
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true, oom_kills: 1, oom_rose: false })] });
  await refetch(p);
  assert.notStrictEqual(box.resRowSig("sh-1"), s3, "is-new going off moves it");
  assert.strictEqual(box.resRowSig("sh-9"), "");
});

test("resRowSig: moves when guard_dropped changes, and says something even for a session the poll does not know (#400)", async () => {
  const { box } = await started();
  const none = box.resRowSig("sh-1", { id: "sh-1" });
  assert.strictEqual(none, box.resRowSig("sh-1"), "no session record is the same as no guard");
  const one = box.resRowSig("sh-1", { id: "sh-1", guard_dropped: ["CLAUDE.md"] });
  const two = box.resRowSig("sh-1", { id: "sh-1", guard_dropped: ["CLAUDE.md", ".mcp.json"] });
  assert.notStrictEqual(one, none);
  assert.notStrictEqual(two, one);
  assert.notStrictEqual(box.resRowSig("sh-1", { id: "sh-1", guard_dropped: [".mcp.json"] }), one, "another file moves it");
  assert.strictEqual(box.resRowSig("sh-9"), "");
  assert.notStrictEqual(box.resRowSig("sh-9", { id: "sh-9", guard_dropped: ["CLAUDE.md"] }), "");
});

test("in place: a numbers-only answer rewrites the painted line, cap and OOM text without a new row", async () => {
  const p = await started(withNumbers(1.2 * GiB, 34, { boxes: [bx({ at_cap: true, oom_kills: 1 })], box_top: [{ box: BOX, comm: "chromium", rss: 4.5 * GiB }] }));
  const { box, sessions } = p;
  paintList(p, ["sh-1", "sh-2"]);
  const li = sessions.children[0];
  const line = li.querySelector(".hl-res");
  const caps = li.querySelectorAll(".hl-cap");
  assert.strictEqual(caps.length, 2);
  box.next = withNumbers(1.3 * GiB, 80, { boxes: [bx({ at_cap: true, oom_kills: 2 })], box_top: [{ box: BOX, comm: "chromium", rss: 4.7 * GiB }] });
  await refetch(p);
  assert.strictEqual(sessions.children[0], li, "same row");
  assert.strictEqual(li.querySelector(".hl-res"), line, "same button");
  assert.strictEqual(line.querySelector(".hl-res-t").textContent, "1.3 / 5.7 GB · 80 % of 2 CPUs");
  assert.strictEqual(line.getAttribute("aria-label"), "1.3 / 5.7 GB · 80 % of 2 CPUs. Show processes");
  assert.match(line.title, /^The box's memory against its cap/);
  assert.strictEqual(caps[0].textContent, "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + "chromium" + PDI + " 4.7 GB");
  assert.strictEqual(caps[1].textContent, "2 processes in this box were killed for memory since it started");
  paintList(p, ["sh-1", "sh-2"]);
  assert.strictEqual(sessions.children[0], li, "the list's next paint keeps the row");
});

test("focus: a focused line button, or a focused ⋯, survives a numbers-only answer and the next paint", async () => {
  const p = await started();
  const { box, doc, sessions } = p;
  paintList(p, ["sh-1", "sh-2"]);
  const line = sessions.children[0].querySelector(".hl-res");
  line.focus();
  box.next = withNumbers(1.3 * GiB, 80);
  await refetch(p);
  paintList(p, ["sh-1", "sh-2"]);
  assert.strictEqual(doc.activeElement, line);
  assert.ok(sessions.contains(line), "still in the list");
  const kb = sessions.children[1].querySelector(".kbtn");
  kb.focus();
  box.next = withNumbers(1.4 * GiB, 81, { sessions: [{ id: "sh-1", box: BOX, rss: 1.4 * GiB, cpu_percent: 81 }, { id: "sh-2", rss: 700 * MiB, cpu_percent: 20 }] });
  await refetch(p);
  paintList(p, ["sh-1", "sh-2"]);
  assert.ok(sessions.contains(kb), "the ⋯ is still in the list");
  assert.strictEqual(sessions.children[1].querySelector(".hl-res-t").textContent, "700 MB · 20 % of host");
});

test("resStart: fetches at once, then every 30 s; one timer at a time", async () => {
  const p = page();
  p.box.resStart();
  await flush();
  assert.deepStrictEqual(p.box.fetched, ["/api/resources"]);
  assert.deepStrictEqual(delays(p.timers), [30000]);
  await refetch(p);
  assert.strictEqual(p.box.fetched.length, 2);
  assert.deepStrictEqual(delays(p.timers), [30000]);
});

test("resStart: a measuring answer asks again after 5 s until it stops measuring", async () => {
  const p = await started(RES({ measuring: true, sessions: [], boxes: [] }));
  assert.deepStrictEqual(delays(p.timers), [5000]);
  await refetch(p);
  assert.strictEqual(p.box.fetched.length, 2);
  assert.deepStrictEqual(delays(p.timers), [5000], "still measuring");
  p.box.next = RES();
  await refetch(p);
  assert.strictEqual(p.box.fetched.length, 3);
  assert.deepStrictEqual(delays(p.timers), [30000], "back to 30 s");
});

test("resStart: hidden stops the poll (no timer, no fetch); visible again fetches at once", async () => {
  const p = await started();
  p.visible(true);
  assert.strictEqual(p.timers.size, 0);
  p.tick();
  await flush();
  assert.strictEqual(p.box.fetched.length, 1, "nothing while hidden");
  p.visible(false);
  await flush();
  assert.strictEqual(p.box.fetched.length, 2, "at once when visible again");
  assert.deepStrictEqual(delays(p.timers), [30000]);
  p.visible(false); // a second visible event: still one timer
  await flush();
  assert.strictEqual(p.timers.size, 1);
});

test("resStart: one poller; the phone fetches nothing until the window crosses into desktop width", async () => {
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
  assert.strictEqual(q.timers.size, 0);
  q.box.phone = false;
  q.crossed();
  await flush();
  assert.deepStrictEqual(q.box.fetched, ["/api/resources"]);
  assert.strictEqual(q.timers.size, 1);
});

test("resStart: an answer older than the one applied is ignored", async () => {
  const p = page();
  p.box.held = [];
  p.box.resStart(); // request 1
  p.visible(false); // request 2
  assert.strictEqual(p.box.held.length, 2);
  p.box.held[1].resolve(withNumbers(2 * GiB, 50));
  await flush();
  p.box.held[0].resolve(withNumbers(1 * GiB, 10));
  await flush();
  assert.strictEqual(p.box.resRowEls({ id: "sh-1" })[0].children[0].textContent, "2 / 5.7 GB · 50 % of 2 CPUs");
  p.box.held = [];
  p.visible(false); // request 3 fails, request 4 answers, then 3's failure lands
  p.visible(false);
  p.box.held[1].resolve(withNumbers(3 * GiB, 60));
  await flush();
  p.box.held[0].reject(new Error("500"));
  await flush();
  assert.strictEqual(p.box.resRowEls({ id: "sh-1" })[0].children[0].textContent, "3 / 5.7 GB · 60 % of 2 CPUs");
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
  assert.match(app, /res: typeof resRowSig === "function" \? resRowSig\(s\.id, s\) : "",/);
  const paint = app.slice(app.indexOf("function paintCompactRow("), app.indexOf("\nfunction renderDesktopEntry("));
  assert.match(paint, /if \(typeof resRowEls === "function"\) grow\.append\(\.\.\.\(phone \? resRowEls\(s, \{ guardOnly: true \}\) : resRowEls\(s\)\)\);/);
  assert.ok(paint.indexOf("resRowEls(s)") > paint.indexOf("grow.appendChild(d);"), "after the sub-line");
  assert.match(app, /phone: mobileActive\(window\.innerWidth\),/, "rowLocal says which flavour the row is");
  assert.match(read("reconcile.js"), /l\.res \|\| ""/);
  assert.match(read("reconcile.js"), /!!l\.phone/);
});
