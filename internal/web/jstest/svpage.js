"use strict";
// svpage.js: the saved list for a test: index.html's own #saved-modal and #ask-modal in fakedom, and savedlist.js run with the real
// shell.js (askDialog, initDialogs: the page's own backdrop close and focus return), savedmodel.js and camehomepage.js in one scope.
// Dialogs behave as in a browser where it matters here: one modal over another, what is under a modal takes no focus, close() gives the
// focus back to what had it and fires `close` later, a capture listener runs before the others, and Esc asks `cancel` first (once per user action).
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { PNode, parse, find, settle } = require("./chpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const HTML = read("index.html");
const cut = (from, to) => { const at = HTML.indexOf(from); return HTML.slice(at, HTML.indexOf(to, at) + to.length); };
const FOCUSABLE = ["button", "input", "textarea", "select"];

class SNode extends PNode {
  addEventListener(type, fn, capture) {
    const list = (this.ev[type] = this.ev[type] || []);
    if (capture) list.unshift(fn); else list.push(fn);
  }
  // stopImmediatePropagation: the rest of this node's listeners do not run.
  dispatchEvent(e) {
    e.stopImmediatePropagation = () => { e.now = true; e.propagationStopped = true; };
    const was = this.ev[e.type] || [];
    this.ev[e.type] = was.map((fn) => (x) => (x.now ? undefined : fn(x)));
    try { return super.dispatchEvent(e); } finally { this.ev[e.type] = was; }
  }
  focus(o) {
    const top = this.doc.modals.at(-1);
    if (top && !top.contains(this)) return;
    for (let n = this; n; n = n.parent) if (n.hidden) return;
    super.focus(o);
  }
  // A click event with a target and a detail, as the browser's (PNode's own has neither).
  click(detail) { this.doc.acted = true; if (!this.disabled) this.dispatchEvent({ type: "click", bubbles: true, detail: detail || 1 }); }
  showModal() {
    if (this.open) return;
    this.back = this.doc.activeElement;
    this.open = true;
    this.doc.modals.push(this);
    const first = find(this, (n) => FOCUSABLE.includes(n.tag) && !n.disabled)[0];
    if (first) first.focus();
  }
  close(v) {
    if (!this.open) return;
    if (v !== undefined) this.returnValue = v;
    this.open = false;
    this.doc.modals.splice(this.doc.modals.indexOf(this), 1);
    this.doc.focused = null;
    if (this.back && this.back !== this.doc.body) this.back.focus();
    setImmediate(() => this.dispatchEvent({ type: "close" }));
  }
}
const own = (n) => { Object.setPrototypeOf(n, SNode.prototype); for (const c of n.children) if (c instanceof PNode) own(c); return n; };

// err: what api() throws for a refusal.
const err = (status, code, error, more) => Object.assign(new Error(error), { status, code, body: Object.assign({ error, code }, more) });
const IT = (id, more) => Object.assign({ id, kind: "prompt", name: "N" + id, project: "", text: "Text of " + id, rev: 1, starts: true, gone: false }, more);

// svPage({items, api(method, path, body), profiles, width}): items is what GET answers (a function is called; it may throw).
function svPage(o) {
  const opt = o || {};
  const doc = {
    ev: {}, hidden: false, focused: null, modals: [],
    get activeElement() { return doc.focused && doc.body.contains(doc.focused) && !doc.focused.disabled ? doc.focused : doc.body; },
    set activeElement(n) { doc.focused = n; },
    createElement: (t) => new SNode(t, doc), createTextNode: (t) => new Text(t), createComment: () => new SNode("#comment", doc),
    addEventListener: (k, fn) => { (doc.ev[k] = doc.ev[k] || []).push(fn); },
    getElementById: (id) => find(doc.body, (n) => n.id === id)[0] || null,
    querySelectorAll: (s) => (s.startsWith("dialog[open]") ? find(doc.body, (n) => n.tag === "dialog" && n.open) : doc.body.querySelectorAll(s)),
    querySelector: (s) => { const m = /^#([\w-]+) (.*)$/.exec(s); return m ? doc.getElementById(m[1]).querySelector(m[2]) : doc.querySelectorAll(s)[0] || null; },
  };
  doc.body = new SNode("body", doc);
  const mk = (tag, id) => { const n = new SNode(tag, doc); n.id = id; return n; };
  const dlg = (id) => own(parse(doc, cut('<dialog id="' + id + '"', "</dialog>")));
  doc.body.append(mk("div", "page"), mk("dialog", "spawn-modal"), dlg("saved-modal"), dlg("ask-modal"));
  const box = {
    document: doc, console, Promise, JSON, Math, Set, Map, WeakMap, Object, Array, Error,
    reqs: [], toasts: [], timers: [], asks: [], stolen: 0,
    profiles: opt.profiles || [{ name: "culipulse", accepts_prompt: true }, { name: "docs", accepts_prompt: true }], profilesLoaded: true, innerWidth: opt.width || 1440,
    mobileActive: (w) => w <= 700, addEventListener() {}, clearInterval() {}, setInterval() {},
    setTimeout: (fn, ms) => { box.timers.push({ fn, ms }); return box.timers.length; }, clearTimeout: (i) => { if (i) box.timers[i - 1].off = true; },
    focusedTerminal: () => ({ term: { focus: () => { box.stolen++; } } }),
    api: async (url, op) => {
      const method = (op && op.method) || "GET", body = op && op.body ? JSON.parse(op.body) : null;
      box.reqs.push([method, url, body]);
      const got = method === "GET" ? (typeof opt.items === "function" ? { items: await opt.items() } : { items: opt.items || [] }) : await opt.api(method, url, body);
      return got === undefined || got === null ? null : JSON.parse(JSON.stringify(got));
    },
    promptFieldVisible: (p) => !!(p && p.accepts_prompt),
    pfvDrawLabel: (b) => { const h = doc.createElement("h3"); h.textContent = b.label; return h; },
  };
  box.window = box;
  Object.assign(box, iconStubs(() => new SNode("svg", doc)));
  const ctx = vm.createContext(box);
  for (const f of ["shell.js", "shellnest.js", "shelldock.js", "camehome.js", "camehomepage.js", "reviewmodel.js", "savedmodel.js", "savedlist.js", "savedspawn.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  box.showToast = (m, x) => { box.toasts.push([m, x && x.error ? "error" : ""]); };
  box.initDialogs();
  // The start itself is savedspawn.test.js's: here it is what the row asked for. o.go() says whether it may go on.
  box.starts = [];
  box.svStart = (item, project, how) => new Promise((done) => { box.starts.push({ item, project, how, done }); });
  const el = (id) => doc.getElementById(id);
  const list = () => el("saved-list");
  const t = {
    box, doc, el, list, settle, run: (code) => new vm.Script(code).runInContext(ctx),
    modal: el("saved-modal"), ask: el("ask-modal"),
    heads: () => list().querySelectorAll(".svl-head").map((h) => h.textContent),
    rows: () => list().querySelectorAll(".svl-row"),
    texts: (c, root) => (root || list()).querySelectorAll("." + c).map((n) => n.textContent),
    row: (name) => t.rows().find((r) => t.texts("svl-name", r)[0] === name),
    btn: (label, root) => (root || el("saved-modal")).querySelectorAll("button").find((b) => b.textContent === label && !hiddenIn(b)),
    type: (id, v) => { el(id).value = v; el(id).dispatchEvent({ type: "input" }); },
    // A key at what has the focus, with what the browser does when nobody prevents it.
    key: async (key, more) => {
      const at = doc.activeElement;
      const e = Object.assign({ type: "keydown", key, bubbles: true }, more);
      at.dispatchEvent(e);
      for (const fn of doc.ev.keydown || []) fn(e);
      if (!e.defaultPrevented && key === "Enter" && at.tag === "button") at.click();
      const top = doc.modals.at(-1);
      if (key !== "Escape") doc.acted = true;
      else if (!e.defaultPrevented && top) {
        const may = doc.acted; // Chrome lets a page refuse one close per user action, and Esc is not one
        doc.acted = false;
        if (!may || top.dispatchEvent({ type: "cancel" })) top.close();
      }
      await settle();
      return e;
    },
    backdrop: async () => { const d = el("saved-modal"); d.dispatchEvent({ type: "mousedown" }); d.dispatchEvent({ type: "click" }); await settle(); },
    answer: async (id) => { el(id).click(); await settle(); },
    open: async (project, more) => { const r = box.svOpenList(project, more); await settle(); return r; },
    fire: async (ms) => { const x = box.timers.filter((i) => i.ms === ms && !i.off && !i.done).pop(); if (!x) return false; x.done = true; x.fn(); await settle(); return true; },
    sent: (method) => box.reqs.filter((r) => r[0] === method),
  };
  return t;
}
const hiddenIn = (n) => { for (let x = n; x; x = x.parent) if (x.hidden) return true; return false; };

module.exports = { svPage, err, IT, settle };
