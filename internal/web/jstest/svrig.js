"use strict";
// svrig.js: the panes the typing tests of saved items run on (savedtype.test.js, savedmenu.test.js). insertpage.js's page, so the panes,
// docks, tabs, maximize and views are the REAL tabs.js. Real too: the vendored xterm.js (its modes, its screen and its paste) and
// terminal-tab.js's way from xterm to the socket, so what is checked is the bytes a program would read. Cut out of app.js: starting and
// showing a shell, and leaving Full mode. Not a test itself.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { page } = require("./insertpage.js");
const real = require("../static/terminal-tab.js").TerminalTab.prototype;

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
function fnSource(file, name) {
  const text = src(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  return text.slice(m.index, text.indexOf("\n}\n", m.index) + 2);
}

global.WebSocket = { OPEN: 1 };
global.enc = new TextEncoder();

// The vendored xterm.js without a screen: its parser, modes, buffers and paste need none.
const XTerm = (() => {
  const gl = { createLinearGradient: () => ({}), fillRect() {}, clearRect() {}, getImageData: () => ({ data: [0, 0, 0, 255] }) };
  const g = { console, setTimeout, clearTimeout, setInterval, clearInterval, queueMicrotask, performance, URL,
    navigator: { userAgent: "node", platform: "Linux", language: "en" }, addEventListener() {}, removeEventListener() {},
    document: { createElement: () => ({ getContext: () => gl, style: {} }), addEventListener() {} } };
  g.window = g; g.self = g;
  const ctx = vm.createContext(g);
  new vm.Script(src("xterm/xterm.js"), { filename: "xterm.js" }).runInContext(ctx);
  return ctx.Terminal;
})();

const ON = "\x1b[?2004h", OFF = "\x1b[?2004l", ALT = "\x1b[?1049h";
const block = (text) => "\x1b[200~" + text.replace(/\n/g, "\r") + "\x1b[201~";
const plain = (v) => JSON.parse(JSON.stringify(v));

const PROMPT = { id: "p1", kind: "prompt", name: "Review", project: "", text: "Review my changes\nand say what is risky", rev: 1 };
const COMMAND = { id: "c1", kind: "command", name: "Status", project: "", text: "git status -s", rev: 1 };

const agent = (id, name, o) => Object.assign({ id, name, agent: "proj", activity: "idle", need: "", exited: false, agent_prompt: true }, o);
const shell = (id, parent, o) => Object.assign({ id, name: "work", agent: "sh", parent_id: parent, activity: "idle", need: "", exited: false, shell_prompt: true }, o);

// Agents a (alpha) and b (beta) in two panes, the keyboard in b. o.shells: shells of a, docked with it. o.newShell(tab): what a shell
// that is started shows, at once (default: a prompt).
function rig(o) {
  o = o || {};
  const clock = { now: 1000, timers: [] };
  const lis = []; // the window's listeners
  const toasts = [], copied = [], posts = [];
  const r = { clock, toasts, copied, posts, lis, rows: [agent("a", "alpha", o.a), agent("b", "beta")].concat(o.shells || []) };
  const p = page({
    window: { innerWidth: 1280, shellProfile: "bash",
      addEventListener: (type, fn, opt) => { if (type !== "pagehide") lis.push({ type, fn, capture: opt === true || !!(opt && opt.capture) }); },
      removeEventListener: (type, fn) => { const i = lis.findIndex((l) => l.type === type && l.fn === fn); if (i >= 0) lis.splice(i, 1); } },
    Date: class extends Date { static now() { return clock.now; } },
    performance: { now: () => clock.now },
    setTimeout: (fn, ms) => { const t = { fn, at: clock.now + (ms || 0) }; clock.timers.push(t); return t; },
    clearTimeout: (t) => { const i = clock.timers.indexOf(t); if (i >= 0) clock.timers.splice(i, 1); },
    showToast: (msg, opt) => { toasts.push({ msg, opt: Object.assign({}, opt) }); return toasts.length; },
    dismissToast: (h) => { if (toasts[h - 1]) toasts[h - 1].gone = true; },
    resolveToast: (h, msg, opt) => { toasts.push({ msg, opt: Object.assign({}, opt), instead: h }); return h; },
    copyText: (t, done) => { copied.push(t); if (done) done(true); },
    refreshSessions: async () => { await null; p.ctx.lastSessions = r.rows.slice(); },
    dialogsOpen: () => r.dialogs || 0,
  });
  r.p = p;
  // An event as the browser gives it: the window's capture listeners first; a key nobody stopped then reaches the terminal that has
  // the keyboard, and xterm sends \r for Enter.
  r.event = (type, e) => {
    let stopped = false;
    const ev = Object.assign({ type, repeat: false, timeStamp: clock.now, target: p.doc.activeElement, preventDefault() {}, stopPropagation() {}, stopImmediatePropagation() { stopped = true; } }, e);
    for (const l of lis.slice()) if (l.type === type && !stopped) l.fn(ev);
    if (stopped || type !== "keydown") return;
    for (const id of ["a", "b", ...r.rows.map((s) => s.id)]) {
      const t = r.tab(id);
      if (t && t.el === p.doc.activeElement) { t.term.input(e.key === "Enter" ? "\r" : e.key, true); return; }
    }
  };
  // The keyboard goes to `el` as in a browser: the element that had it gets a blur, which window's capture listeners see too, with
  // that element as its target. Only when the whole window loses the keyboard is the target the window itself.
  r.moveFocus = (el) => {
    const was = p.doc.activeElement;
    if (was === el) return;
    p.doc.activeElement = p.doc.body;
    if (was && was !== p.doc.body) r.event("blur", { target: was });
    p.doc.activeElement = el;
    r.event("focus", { target: el });
  };
  p.st.sent = {};
  p.ctx.lastSessions = r.rows.slice();
  p.ctx.__wire = (tab) => {
    const x = new XTerm({ allowProposedApi: true, cols: 80, rows: 24 });
    x._core.textarea = { value: "" };
    x.focus = () => { p.st.focused.push(tab.id); r.moveFocus(tab.el); };
    real.watchPasteMode.call(tab, x);
    Object.assign(tab, { term: x, replay: { hold: 0, old: 0, ring: 0 }, onInput: real.onInput, sendInput: real.sendInput, replaying: real.replaying, replayingOld: real.replayingOld });
    tab.grabFocus = () => x.focus();
    tab.onShow = () => x.focus();
    tab.ws = { readyState: 1, send: (b) => { p.st.sent[tab.id] = (p.st.sent[tab.id] || "") + new TextDecoder().decode(b); } };
    x.onData((d) => tab.onInput(d));
    tab.shows = (s) => x._core.writeSync(s);
    const row = r.rows.find((s) => s.id === tab.id);
    if (row && row.shell_prompt && row.fresh) (o.newShell || ((t) => t.shows(ON)))(tab);
    else if (!row || !row.plain) tab.shows(row && row.shell_prompt ? ON : ON + ALT);
  };
  p.run("TerminalTab = class extends TerminalTab { constructor(...a) { super(...a); __wire(this); } };");
  // Full mode, as reviewbar.test.js has it: the real way out of it, and a stand-in for what closing the dock does.
  for (const id of ["drawer-max", "drawer-max-label"]) { const n = new p.DNode("span"); n.id = id; p.els[id] = n; p.doc.body.appendChild(n); }
  p.ctx.$ = (id) => p.els[id] || null;
  Object.assign(p.ctx, { positionDrawer() {}, dockRefit() {}, drawerHasUnsaved: () => !!r.unsaved, encodeURIComponent, WeakSet });
  p.run('let drawerState = { open: null, sessionId: "b", pinned: false };');
  p.ctx.applyDrawer = (next, op) => { p.drawer.hidden = true; p.run("paintDrawerMax(false, false)"); if (op && op.after) op.after(); };
  for (const n of ["paintDrawerMax", "setDrawerMax", "dockShowTerminal", "drawerDesktop", "revealShell", "spawnShellIn", "spawnShellRun", "keysHeld", "keysBack", "resolveCellNeighbour"]) p.run(fnSource("app.js", n));
  p.run(fnSource("tier.js", "shellSpawnPlan"));
  p.run("var shellSpawning = new WeakSet(); var ACTION_SLOW_TIMEOUT_MS = 1; var keysSeq = 0;");
  Object.assign(p.ctx, {
    currentShellProfile: async () => p.ctx.window.shellProfile, pendingToast: () => () => {}, openSpawnDialog: () => { r.form = true; },
    toastFailText: (what, e) => ({ text: "Could not " + what + ": " + e.message, detail: "" }), spawnRefusedLocked: () => false,
    api: async (url) => {
      if (url === "/api/sessions") return r.rows.map((s) => Object.assign({ cwd: "/w" }, s));
      posts.push(url);
      if (o.post) await o.post(r);
      const s = shell("new" + posts.length, decodeURIComponent(url.split("/")[3]), { fresh: true });
      if (o.answer) Object.assign(s, o.answer);
      if (!o.neverLists) r.rows.push(s);
      return s;
    },
  });
  for (const f of ["attention.js", "deskshell.js", "notesmodel.js", "reviewmodel.js", "savedmodel.js", "editorselbar.js", "savedtype.js"]) p.run(src(f));
  p.run('deskDot = () => ({ cls: "", title: "" });'); // a maximized pane's strip: only looks
  p.run("cap = 4;");
  r.ta = p.term("a", "alpha");
  r.ca = p.pane(r.ta);
  for (const s of o.shells || []) if (!o.undocked) r.ca.dockShell(s.id, s.name, "a");
  r.tb = p.term("b", "beta");
  r.cb = p.pane(r.tb);
  r.quiet = () => { p.st.focused.length = 0; };
  r.focusOn = (cell) => { p.focus(cell); cell.activeTab.grabFocus(); };
  r.focusOn(r.cb);
  r.quiet();
  r.sent = () => plain(p.st.sent);
  r.msgs = () => toasts.map((t) => t.msg);
  r.tab = (id) => p.run("terminalTabFor(" + JSON.stringify(id) + ")");
  r.keyboard = () => { const t = p.run("focusedTerminal()"); return t && t.id; };
  r.set = (id, over) => { r.rows = r.rows.map((s) => (s.id === id ? Object.assign({}, s, over) : s)); p.ctx.lastSessions = r.rows.slice(); };
  r.drop = (id) => { r.rows = r.rows.filter((s) => s.id !== id); p.ctx.lastSessions = r.rows.slice(); };
  r.prompt = (sid, item) => p.ctx.svTypePrompt(sid, item || PROMPT);
  r.command = (sid, item) => { const w = { done: false }; w.p = p.ctx.svTypeCommand(sid, item || COMMAND).then((v) => { w.done = true; w.v = v; return v; }); return w; };
  // Time passes: every timer due by then runs in its order, with the promises between them.
  r.pass = async (ms) => {
    const to = clock.now + ms;
    await new Promise(setImmediate);
    for (;;) {
      const t = clock.timers.filter((x) => x.at <= to).sort((x, y) => x.at - y.at)[0];
      if (!t) break;
      clock.timers.splice(clock.timers.indexOf(t), 1);
      clock.now = Math.max(clock.now, t.at);
      t.fn();
      await new Promise(setImmediate);
    }
    clock.now = to;
  };
  r.press = (cell) => { r.event("pointerdown", { target: cell.el }); r.focusOn(cell); };
  return r;
}

module.exports = { ON, OFF, ALT, block, plain, PROMPT, COMMAND, agent, shell, rig, src, fnSource };
