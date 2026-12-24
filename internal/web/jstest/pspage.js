"use strict";
// pspage.js: the Past sessions page for a test, in the shape of chpage.js: index.html's own <dialog id="past-page"> and sidebar row in
// fakedom, the page's scripts run as classic scripts in one scope, and app.js's own spawnSession, with stand-ins for the rest of app.js.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { PNode, parse, find, settle } = require("./chpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const HTML = read("index.html");
const cut = (from, to) => { const at = HTML.indexOf(from); return HTML.slice(at, HTML.indexOf(to, at) + to.length); };
const APP = read("app.js");
const SPAWN = APP.slice(APP.indexOf("async function spawnSession("), APP.indexOf("\n}\n", APP.indexOf("async function spawnSession(")) + 3);

// err: what api() throws for a refusal.
const err = (status, code, error, more) => Object.assign(new Error(error), { status, code, body: Object.assign({ error, code }, more) });

// psPage({api(url, body), width, sessions, profiles}): api answers a request (a value, a promise, or a throw).
function psPage(o) {
  const doc = {
    ev: {}, hidden: false, focused: null,
    get activeElement() { return doc.focused && doc.body.contains(doc.focused) && !doc.focused.disabled ? doc.focused : doc.body; },
    set activeElement(n) { doc.focused = n; },
    createElement: (t) => new PNode(t, doc), createTextNode: (t) => new Text(t), createComment: () => new PNode("#comment", doc),
    addEventListener: (k, fn) => { (doc.ev[k] = doc.ev[k] || []).push(fn); },
    getElementById: (id) => find(doc.body, (n) => n.id === id)[0] || null,
    querySelectorAll: (s) => doc.body.querySelectorAll(s), querySelector: (s) => doc.body.querySelector(s),
  };
  doc.body = new PNode("body", doc);
  const host = new PNode("div", doc);
  host.id = "page-host";
  host.hidden = true;
  doc.body.append(parse(doc, cut('<button id="side-past"', "</button>")), host, parse(doc, cut('<dialog id="past-page"', "</dialog>")));
  const box = {
    document: doc, console, Promise, JSON, Math, Set, Map, WeakMap, Object, Array, Error, Infinity,
    calls: [], posts: [], toasts: [], opened: [], dialogs: [], copied: [], pending: [], timers: [], media: [], refreshed: 0,
    now: o.now || Date.now(),
    profiles: o.profiles || [{ name: "culipulse" }], lastSessions: o.sessions || [], HOME_DIR: "/home/user", innerWidth: o.width || 1280,
    setTimeout: (fn, ms) => { box.timers.push({ fn, ms }); return box.timers.length; }, clearTimeout: (i) => { if (i) box.timers[i - 1].off = true; },
    requestAnimationFrame: () => 0, addEventListener() {}, matchMedia: () => ({ addEventListener: (_, fn) => box.media.push(fn) }),
    mobileActive: (w) => w <= 700, mobileMediaQuery: () => "(max-width: 700px)",
    api: async (url, op) => {
      const body = op && op.method === "POST" ? JSON.parse(op.body) : null;
      if (body) box.posts.push([url, body]);
      else box.calls.push(url);
      const got = await o.api(url, body);
      return got === undefined ? {} : JSON.parse(JSON.stringify(got));
    },
    showToast: (m, x) => { box.toasts.push([m, !!(x && x.error)]); }, copyText: (t, done) => { box.copied.push(t); done(true); },
    pendingToast: (t) => { box.pending.push(t); return () => box.pending.push("done"); },
    openSpawnDialog: async (...a) => { box.dialogs.push(JSON.parse(JSON.stringify(a))); },
    refreshSessions: async () => { box.refreshed++; }, killSession() {}, cloneLevel: () => "", markHostNotHomeSeen() {},
    toastDropsSuffix: () => "", toastCloneSuffix: () => "", toastReturnSuffix: () => "", toastHostReturnSuffix: () => "", toastKeptSuffix: () => "",
  };
  box.openTerminal = (id, name) => { box.closePage(); box.opened.push([id, name]); }; // the real one closes the page too
  box.window = box;
  box.Date = class extends Date { constructor(...a) { if (a.length) super(...a); else super(box.now); } static now() { return box.now; } };
  Object.assign(box, iconStubs(() => new PNode("svg", doc)));
  const ctx = vm.createContext(box);
  for (const f of ["fsops.js", "spawnform.js", "camehome.js", "camehomepage.js", "pastmodel.js", "pastpage.js", "pagehost.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  new vm.Script(SPAWN, { filename: "app.js spawnSession" }).runInContext(ctx);
  const el = (id) => doc.getElementById(id);
  const body = () => el("past-body");
  const t = {
    box, doc, el, body, settle, run: (code) => new vm.Script(code).runInContext(ctx),
    cls: (c, root) => (root || body()).querySelectorAll("." + c),
    text: (c, root) => t.cls(c, root).map((n) => n.textContent),
    row: (title) => t.cls("ps-row").find((r) => t.text("ps-title", r)[0] === title),
    fold: (title) => t.row(title).querySelector('[data-ctl="fold"]'),
    act: (title) => t.row(title).querySelector('[data-ctl="act"]'),
    btn: (label, root) => (root || body()).querySelectorAll("button").find((b) => b.textContent === label),
    // The timer of this many ms that was set last, unless it was cleared.
    fire: async (ms) => { const x = box.timers.filter((i) => i.ms === ms && !i.off && !i.done).pop(); if (!x) return false; x.done = true; x.fn(); await settle(); return true; },
    type: (text) => { el("past-q").value = text; el("past-q").dispatchEvent({ type: "input" }); },
    open: async (opts) => { const r = await box.openPastSessions(opts); await settle(); return r; },
    poll: async (sessions) => { if (sessions) box.lastSessions = sessions; box.psOnSessions(); await settle(); },
  };
  return t;
}

module.exports = { psPage, err, settle };
