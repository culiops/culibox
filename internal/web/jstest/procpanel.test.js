"use strict";
// procpanel.js: a session's live process panel beside the sidebar (#130 Part C), against the shared fake DOM, with the
// page's real healthmodel.js and resline.js beside it (the line button opens it; the cap warning comes from resline's
// answer). api, the timers, document.hidden, its listeners, lastSessions and the layout boxes are the test's own.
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
const HOST_LIST = {
  at: "2026-12-01T10:00:00Z", id: "sh-2", boxed: false, shared: false, measuring: false, truncated: 0,
  procs: [
    { pid: 4182, ppid: 1, comm: "abduco", state: "S", rss: 2 * MiB, cpu_percent: 0, age_sec: 10800, depth: 0 },
    { pid: 4183, ppid: 4182, comm: "claude", state: "S", rss: 342 * MiB, cpu_percent: 6, age_sec: 10800, depth: 1 },
    { pid: 5160, ppid: 4183, comm: "terraform-provi", state: "D", rss: 296 * MiB, cpu_percent: 1, age_sec: 70, depth: 4 },
  ],
};
const BOX_LIST = {
  at: "2026-12-01T10:00:00Z", id: "sh-1", boxed: true, shared: true, measuring: false, truncated: 0,
  procs: [{ pid: 91844, ppid: 1, comm: "chromium", state: "D", rss: 4.5 * GiB, cpu_percent: 31, age_sec: 360, depth: 0 }],
};

function page() {
  const doc = { activeElement: null, hidden: false, ev: [] };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn, capture) => { doc.ev.push({ type, fn, capture: !!capture }); };
  doc.body = doc.createElement("body");
  doc.documentElement = null;
  const sidebar = doc.createElement("aside");
  sidebar.rect = { left: 0, top: 0, right: 290, width: 290, height: 900 };
  const sessions = doc.createElement("ul");
  sidebar.appendChild(sessions);
  const main = doc.createElement("main");
  doc.body.append(sidebar, main);
  const timers = new Map();
  let nextTimer = 1;
  const media = [];
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, console, Date, Math, JSON, Promise, Number, String,
    window: { innerWidth: 1280, innerHeight: 900, matchMedia: () => ({ addEventListener: (type, fn) => media.push(fn) }) },
    mobileMediaQuery: () => "(max-width: 700px)",
    phone: false,
    mobileActive: () => box.phone,
    isNestedShell: () => false,
    lastSessions: [{ id: "sh-1", name: "e2e playwright run" }, { id: "sh-2", name: "terraform plan staging" }],
    fetched: [],
    resources: RES(),
    lists: { "sh-1": BOX_LIST, "sh-2": HOST_LIST },
    held: null, // an array: procs requests wait here as {resolve, reject} until the test settles them
    api: (p) => {
      box.fetched.push(p);
      if (p === "/api/resources") return Promise.resolve(box.resources);
      if (box.held) return new Promise((resolve, reject) => box.held.push({ resolve, reject }));
      const id = decodeURIComponent(p.replace(/^\/api\/sessions\//, "").replace(/\/procs$/, ""));
      const l = box.lists[id];
      return l instanceof Error ? Promise.reject(l) : Promise.resolve(l);
    },
    setTimeout: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { timers.delete(id); },
  };
  box.window.innerWidth = 1280;
  doc.getElementById = (id) => {
    if (id === "sidebar") return sidebar;
    if (id === "sessions") return sessions;
    const walk = (n) => {
      for (const c of n.children || []) {
        if (c.id === id) return c;
        const f = walk(c);
        if (f) return f;
      }
      return null;
    };
    return walk(doc.body);
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["healthmodel.js", "resline.js", "procpanel.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const procTimers = () => [...timers.entries()].filter(([, t]) => t.ms === 5000);
  // tick: every pending 5 s poll fires, as if its time had passed.
  const tick = () => { for (const [id, t] of procTimers()) { timers.delete(id); t.fn(); } };
  const fire = (type, e) => { for (const l of doc.ev) if (l.type === type) l.fn(e); };
  const key = (k, target) => {
    const e = { key: k, target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
    fire("keydown", e);
    return e;
  };
  const visible = (hidden) => { doc.hidden = hidden; fire("visibilitychange", {}); };
  const crossed = () => { for (const fn of media) fn({}); };
  return { box, doc, timers, procTimers, tick, fire, key, visible, crossed, sessions, sidebar, main };
}
const flush = () => new Promise((r) => setImmediate(r));

// rows: the desktop list with each session's line under its name, as app.js's paintCompactRow lays it out.
function rows(p, ids) {
  const { box, doc, sessions } = p;
  sessions.replaceChildren();
  ids.forEach((id, i) => {
    const li = doc.createElement("li");
    li.className = "srow drow";
    li.dataset.sid = id;
    li.rect = { left: 8, top: 120 + i * 140, right: 282, width: 274, height: 70 };
    const grow = doc.createElement("div");
    grow.className = "grow";
    grow.append(...box.resRowEls({ id }));
    li.appendChild(grow);
    sessions.appendChild(li);
  });
}
const line = (p, id) => p.sessions.querySelectorAll(".hl-res").find((b) => b.dataset.sid === id);
const pop = (p) => p.doc.getElementById("hl-pop");

async function opened(id, over) {
  const p = page();
  if (over) over(p);
  p.box.resStart();
  await flush();
  rows(p, ["sh-1", "sh-2"]);
  line(p, id).click();
  await flush();
  return p;
}

test("the line opens one dialog beside the sidebar: head, table, note, the line pressed", async () => {
  const p = await opened("sh-2");
  const d = pop(p);
  assert.ok(d, "a #hl-pop");
  assert.strictEqual(d.parent, p.doc.body);
  assert.strictEqual(d.getAttribute("role"), "dialog");
  assert.strictEqual(d.getAttribute("aria-modal"), "false");
  assert.strictEqual(d.getAttribute("aria-labelledby"), "hl-pop-t");
  assert.strictEqual(d.style.left, "296px");
  assert.strictEqual(d.style.top, "252px", "level with the row, 8 px above it");
  assert.strictEqual(d.style.maxWidth, "976px", "never past the window's right edge");
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "true");
  assert.strictEqual(line(p, "sh-1").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.box.procPanelIsOpen("sh-2"), true);
  assert.strictEqual(p.box.procPanelIsOpen("sh-1"), false);
  assert.ok(p.box.fetched.includes("/api/sessions/sh-2/procs"));

  const head = d.querySelector(".hl-pop-head");
  assert.strictEqual(head.querySelector(".hl-pop-ttl .hl-pop-sess").textContent, "terraform plan staging");
  const t = head.querySelector(".hl-pop-ttl .hl-pop-t");
  assert.strictEqual(t.getAttribute("id"), "hl-pop-t");
  assert.strictEqual(t.textContent, "Processes");
  assert.strictEqual(head.querySelector(".hl-pop-sub").textContent, "3 · 640 MB");
  const x = head.querySelector("button.hl-pop-x");
  assert.strictEqual(x.className, "btn btn-ghost btn-icon btn-sm hl-pop-x");
  assert.strictEqual(x.getAttribute("type"), "button");
  assert.strictEqual(x.getAttribute("aria-label"), "Close (Esc)");
  assert.strictEqual(x.title, "Close (Esc)");
  assert.strictEqual(x.children[0].getAttribute("data-icon"), "x");
  assert.strictEqual(p.doc.activeElement, x, "the keyboard moves into the panel");

  assert.strictEqual(d.querySelector(".hl-dcap"), null, "a host session has no cap warning");
  const wrap = d.querySelector(".hl-dwrap");
  assert.deepStrictEqual(wrap.querySelectorAll("thead th").map((th) => th.textContent), ["Name", "PID", "State", "Mem", "CPU", "Age"]);
  assert.strictEqual(wrap.querySelectorAll("thead th")[2].className, "hl-dst");
  const trs = wrap.querySelectorAll("tbody tr");
  assert.strictEqual(trs.length, 3);
  const cells = (tr) => tr.children.map((td) => td.textContent);
  assert.deepStrictEqual(cells(trs[0]), [FSI + "abduco" + PDI, "4182", "sleeping", "2 MB", "0 %", "3 h"]);
  assert.deepStrictEqual(trs[0].children.map((td) => td.className), ["hl-dn", "hl-dpid", "hl-dst", "", "", "hl-dage"]);
  assert.deepStrictEqual(cells(trs[1]), ["└ " + FSI + "claude" + PDI, "4183", "sleeping", "342 MB", "6 %", "3 h"]);
  assert.strictEqual(trs[1].querySelector(".hl-tr").textContent, "└ ");
  assert.strictEqual(trs[1].querySelector(".hl-tr").style.paddingLeft, "0px");
  assert.strictEqual(trs[2].querySelector(".hl-tr").style.paddingLeft, "30px");
  assert.strictEqual(trs[0].querySelector(".hl-tr"), null);
  assert.strictEqual(trs[1].children[0].title, FSI + "claude" + PDI);
  assert.strictEqual(trs[2].className, "is-d");
  assert.strictEqual(trs[2].children[2].textContent, "waiting (D)");
  assert.strictEqual(trs[2].children[2].title, "waiting on disk or memory");
  assert.strictEqual(trs[0].className, "");
  const note = d.querySelector("p.hl-pop-note");
  assert.strictEqual(note.textContent, "Refreshes every 5 s while open. Names are what each process calls itself, not proof of what ran.");
  assert.deepStrictEqual(d.children.map((c) => c.className), ["hl-pop-head", "hl-dwrap", "hl-pop-note"]);
});

test("a boxed session at its cap: the box title, all sessions when shared, the cap warning under the head", async () => {
  const p = await opened("sh-1", (q) => {
    q.box.resources = RES({ boxes: [bx({ mem_bytes: 5.6 * GiB, at_cap: true })], box_top: [{ box: BOX, comm: "chromium", rss: 4.5 * GiB }] });
  });
  const d = pop(p);
  assert.strictEqual(d.querySelector(".hl-pop-sess").textContent, "e2e playwright run");
  assert.strictEqual(d.querySelector(".hl-pop-t").textContent, "Processes in this box · all sessions");
  assert.deepStrictEqual(d.children.map((c) => c.className), ["hl-pop-head", "hl-dcap", "hl-dwrap", "hl-pop-note"]);
  const cap = d.querySelector(".hl-dcap");
  assert.strictEqual(cap.getAttribute("role"), "status");
  assert.strictEqual(cap.children[0].getAttribute("data-icon"), "triangle-alert");
  assert.strictEqual(cap.textContent, "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + "chromium" + PDI + " 4.5 GB");
  p.box.lists["sh-1"] = Object.assign({}, BOX_LIST, { shared: false });
  p.tick();
  await flush();
  assert.strictEqual(d.querySelector(".hl-pop-t").textContent, "Processes in this box", "not shared: no 'all sessions'");
});

test("every cell is text: a process name that is markup appears literally (Review Focus 1)", async () => {
  const evil = "<b>x</b><img src=x onerror=alert(1)>";
  const p = await opened("sh-2", (q) => {
    q.box.lists["sh-2"] = Object.assign({}, HOST_LIST, { procs: [Object.assign({}, HOST_LIST.procs[1], { comm: evil })] });
    q.box.lastSessions = [{ id: "sh-1", name: "a" }, { id: "sh-2", name: "<i>name</i>" }];
  });
  const d = pop(p);
  assert.strictEqual(d.querySelector("b"), null);
  assert.strictEqual(d.querySelector("img"), null);
  assert.strictEqual(d.querySelector("i"), null);
  assert.strictEqual(d.querySelector("td.hl-dn").textContent, "└ " + FSI + evil + PDI);
  assert.strictEqual(d.querySelector("td.hl-dn").title, FSI + evil + PDI);
  assert.strictEqual(d.querySelector(".hl-pop-sess").textContent, "<i>name</i>");
  assert.doesNotMatch(read("procpanel.js"), /innerHTML|insertAdjacentHTML|outerHTML/);
});

test("memory not measured is a dash with a tooltip; CPU while measuring is a dash", async () => {
  const p = await opened("sh-2", (q) => {
    q.box.lists["sh-2"] = { id: "sh-2", measuring: true, procs: [{ pid: 7, ppid: 1, comm: "bash", state: "S", age_sec: 4, depth: 0 }] };
  });
  const tds = pop(p).querySelector("tbody tr").children;
  assert.strictEqual(tds[3].textContent, "—");
  assert.strictEqual(tds[3].title, "not measured");
  assert.strictEqual(tds[4].textContent, "—");
  assert.strictEqual(tds[4].title, "measuring");
});

test("measuring with no rows is one row 'measuring…'; unavailable is the reason line", async () => {
  const p = await opened("sh-2", (q) => { q.box.lists["sh-2"] = { id: "sh-2", measuring: true, procs: [] }; });
  const msg = () => pop(p).querySelectorAll("tbody tr");
  assert.strictEqual(msg().length, 1);
  assert.strictEqual(msg()[0].children[0].className, "hl-dmsg");
  assert.strictEqual(msg()[0].children[0].getAttribute("colspan"), "6");
  assert.strictEqual(msg()[0].textContent, "measuring…");
  assert.strictEqual(pop(p).querySelector(".hl-pop-sub").textContent, "");
  p.box.lists["sh-2"] = { id: "sh-2", boxed: true, measuring: false, procs: [], unavailable: "box processes not read" };
  p.tick();
  await flush();
  assert.strictEqual(msg().length, 1);
  assert.strictEqual(msg()[0].textContent, "unavailable: box processes not read");
});

test("a truncated list says +N not shown (F12)", async () => {
  const p = await opened("sh-2", (q) => { q.box.lists["sh-2"] = Object.assign({}, HOST_LIST, { truncated: 12 }); });
  const sub = pop(p).querySelector(".hl-pop-sub");
  assert.strictEqual(sub.textContent, "3 · 640 MB shown · +12 not shown");
  assert.strictEqual(sub.title, "3 processes shown, 640 MB of memory between them; 12 more not shown");
});

test("Esc closes and returns focus to the line; so do the × and the same line again", async () => {
  const p = await opened("sh-2");
  const e = p.key("Escape", p.doc.activeElement);
  assert.strictEqual(e.defaultPrevented, true, "the press is used (a maximised dock stays)");
  assert.strictEqual(pop(p), null);
  assert.strictEqual(p.box.procPanelIsOpen("sh-2"), false);
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.doc.activeElement, line(p, "sh-2"));

  line(p, "sh-2").click();
  await flush();
  pop(p).querySelector(".hl-pop-x").click();
  assert.strictEqual(pop(p), null);
  assert.strictEqual(p.doc.activeElement, line(p, "sh-2"));

  line(p, "sh-2").click();
  await flush();
  p.fire("pointerdown", { target: line(p, "sh-2").children[1] }); // the press on the tile is not "outside"
  assert.ok(pop(p));
  line(p, "sh-2").click();
  assert.strictEqual(pop(p), null, "the same line again closes it");
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.doc.activeElement, line(p, "sh-2"));
});

test("Esc in the terminal or the dock is theirs; other keys do nothing", async () => {
  const p = await opened("sh-2");
  const term = p.doc.createElement("textarea");
  p.main.appendChild(term);
  assert.strictEqual(p.key("Escape", term).defaultPrevented, false);
  assert.ok(pop(p));
  p.key("Enter", pop(p).querySelector(".hl-pop-x"));
  assert.ok(pop(p));
  p.key("Escape", p.doc.body);
  assert.strictEqual(pop(p), null, "with focus on the page itself it closes");
});

test("a click outside closes it; a click inside does not", async () => {
  const p = await opened("sh-2");
  p.fire("pointerdown", { target: pop(p).querySelector("td.hl-dn") });
  assert.ok(pop(p), "inside");
  assert.ok(p.doc.ev.some((l) => l.type === "pointerdown" && l.capture), "seen before anything under it handles the press");
  p.fire("pointerdown", { target: p.main });
  assert.strictEqual(pop(p), null);
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.doc.activeElement, line(p, "sh-2"), "focus was in the panel: back to the line");

  line(p, "sh-2").click();
  await flush();
  const term = p.doc.createElement("textarea");
  p.main.appendChild(term);
  term.focus();
  p.fire("pointerdown", { target: term });
  assert.strictEqual(pop(p), null);
  assert.strictEqual(p.doc.activeElement, term, "focus already elsewhere stays there");
});

test("opening another session's line replaces the panel", async () => {
  const p = await opened("sh-2");
  p.fire("pointerdown", { target: line(p, "sh-1") });
  line(p, "sh-1").click();
  await flush();
  assert.strictEqual(p.doc.body.querySelectorAll(".hl-pop-head").length, 1, "one panel at a time");
  assert.strictEqual(pop(p).querySelector(".hl-pop-sess").textContent, "e2e playwright run");
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "false");
  assert.strictEqual(line(p, "sh-1").getAttribute("aria-expanded"), "true");
  assert.strictEqual(p.procTimers().length, 1, "one poll");
  p.box.procPanelOpen("sh-2", line(p, "sh-2")); // directly, without the outside press
  await flush();
  assert.strictEqual(p.doc.body.querySelectorAll(".hl-pop-head").length, 1);
  assert.strictEqual(line(p, "sh-1").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.procTimers().length, 1);
});

test("a row rebuilt while open comes back pressed, and focus returns to the new line", async () => {
  const p = await opened("sh-2");
  rows(p, ["sh-1", "sh-2"]); // the list's next paint rebuilt the rows
  assert.strictEqual(line(p, "sh-2").getAttribute("aria-expanded"), "true");
  p.key("Escape", pop(p).querySelector(".hl-pop-x"));
  assert.strictEqual(p.doc.activeElement, line(p, "sh-2"));
});

test("polls every 5 s while open; stops on close", async () => {
  const p = await opened("sh-2");
  const n = () => p.box.fetched.filter((f) => f.endsWith("/procs")).length;
  assert.strictEqual(n(), 1);
  assert.strictEqual(p.procTimers().length, 1);
  p.box.lists["sh-2"] = Object.assign({}, HOST_LIST, { procs: HOST_LIST.procs.slice(0, 1) });
  p.tick();
  await flush();
  assert.strictEqual(n(), 2);
  assert.strictEqual(pop(p).querySelectorAll("tbody tr").length, 1, "the rows follow the answer");
  assert.strictEqual(pop(p).querySelector(".hl-pop-sub").textContent, "1 · 2 MB");
  p.key("Escape", p.doc.body);
  assert.strictEqual(p.procTimers().length, 0);
  p.tick();
  await flush();
  assert.strictEqual(n(), 2);
});

test("a hidden tab stops the poll; visible again fetches at once", async () => {
  const p = await opened("sh-2");
  const n = () => p.box.fetched.filter((f) => f.endsWith("/procs")).length;
  p.visible(true);
  assert.strictEqual(p.procTimers().length, 0);
  p.tick();
  await flush();
  assert.strictEqual(n(), 1);
  p.visible(false);
  await flush();
  assert.strictEqual(n(), 2);
  assert.strictEqual(p.procTimers().length, 1);
  p.key("Escape", p.doc.body);
  p.visible(true);
  p.visible(false);
  await flush();
  assert.strictEqual(n(), 2, "closed: visible again fetches nothing");
});

test("an answer for a closed or replaced panel is dropped; an older answer never overwrites a newer", async () => {
  const p = await opened("sh-2", (q) => { q.box.held = []; });
  const held = p.box.held;
  p.visible(true);
  p.visible(false); // request 2
  held[1].resolve(Object.assign({}, HOST_LIST, { procs: HOST_LIST.procs.slice(0, 2) }));
  await flush();
  held[0].resolve(HOST_LIST);
  await flush();
  assert.strictEqual(pop(p).querySelectorAll("tbody tr").length, 2);
  p.tick(); // request 3
  p.key("Escape", p.doc.body);
  line(p, "sh-1").click(); // request 4, for sh-1
  held[2].resolve(HOST_LIST);
  await flush();
  assert.strictEqual(pop(p).querySelector("tbody tr").textContent, "measuring…", "sh-2's answer does not land in sh-1's panel");
});

test("the session leaving the list, ending, or the server not knowing it closes the panel", async () => {
  const p = await opened("sh-2");
  p.box.lastSessions = [{ id: "sh-1", name: "e2e playwright run" }];
  p.tick();
  await flush();
  assert.strictEqual(pop(p), null);
  assert.strictEqual(p.procTimers().length, 0);

  const q = await opened("sh-2");
  q.box.lastSessions = [{ id: "sh-1" }, { id: "sh-2", exited: true }];
  q.tick();
  await flush();
  assert.strictEqual(pop(q), null);

  const r = await opened("sh-2");
  const gone = new Error("unknown session");
  gone.status = 404;
  r.box.lists["sh-2"] = gone;
  r.tick();
  await flush();
  assert.strictEqual(pop(r), null);
  assert.strictEqual(r.procTimers().length, 0);
});

test("a failed fetch shows why instead of old rows, and keeps polling", async () => {
  const p = await opened("sh-2");
  p.box.lists["sh-2"] = new Error("Bad Gateway");
  p.tick();
  await flush();
  assert.strictEqual(pop(p).querySelector("tbody").textContent, "unavailable: Bad Gateway");
  assert.strictEqual(p.procTimers().length, 1);
});

test("the top stays in the window, 8 px from its edges", async () => {
  const p = await opened("sh-2");
  pop(p).rect = { left: 296, top: 0, width: 520, height: 700 };
  p.tick();
  await flush();
  assert.strictEqual(pop(p).style.top, "192px", "900 − 700 − 8");
  p.sessions.children[1].rect = { left: 8, top: 2, right: 282, width: 274, height: 70 };
  p.tick();
  await flush();
  assert.strictEqual(pop(p).style.top, "8px");
});

test("the phone: nothing opens; crossing into phone width closes an open panel", async () => {
  const p = await opened("sh-2");
  p.box.phone = true;
  p.crossed();
  assert.strictEqual(pop(p), null);
  assert.strictEqual(p.procTimers().length, 0);
  p.box.procPanelOpen("sh-2", line(p, "sh-2"));
  await flush();
  assert.strictEqual(pop(p), null);
});

test("wiring: a script tag before app.js; the line's click opens the panel", () => {
  const html = read("index.html");
  const order = [...html.matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  const at = (f) => order.indexOf(f);
  assert.ok(at("healthmodel.js") >= 0 && at("healthmodel.js") < at("procpanel.js") && at("procpanel.js") < at("app.js"));
  const css = read("desktop.css");
  assert.match(css, /#hl-pop \{ position: fixed;/);
  assert.doesNotMatch(css, /#dock-procs/, "the dock rules are not ported");
});

test("the name cell isolates its text for bidi (Review Focus 1): CSS unicode-bidi: isolate on .hl-dn", () => {
  const css = fs.readFileSync(path.join(__dirname, "..", "static", "desktop.css"), "utf8");
  const rule = css.split("\n").find((l) => l.includes("#hl-pop td.hl-dn {"));
  assert.ok(rule && /unicode-bidi:\s*isolate/.test(rule), "rule: " + rule);
});
