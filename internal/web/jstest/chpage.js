"use strict";
// chpage.js: the Came home page for a test: index.html's own <dialog id="camehome-page"> parsed into fakedom, and the page scripts it
// needs run as the browser runs them (classic scripts, one scope), with stand-ins for what app.js owns. A focused node that leaves the
// document leaves the focus on <body>, as in a browser: the page's focus handling depends on it.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Text, EvNode } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const HTML = read("index.html");

class PNode extends EvNode {
  get children() { return this.kids || []; }
  set children(v) { this.kids = v; }
  set innerHTML(v) { throw new Error("innerHTML must not be used: " + v); }
  get childNodes() { return this.children; }
  // Selector lists, and one trailing :not([attr="v"]).
  querySelectorAll(sel) {
    const out = new Set();
    for (const one of sel.split(/,\s*/)) {
      const m = /^(.*?):not\((.*)\)$/.exec(one);
      const no = m ? new Set(this.all("*" === m[2] ? "" : m[2], [])) : new Set();
      for (const n of this.all(m ? m[1] : one, [])) if (!no.has(n)) out.add(n);
    }
    return [...out];
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  getClientRects() { return [1]; }
  before(c) { this.parent.insertBefore(c, this); }
  replaceWith(c) { this.parent.insertBefore(c, this); this.remove(); }
  // The browser moves the focus to <body>: a click on empty space.
  blurAway() {
    this.doc.focused = null;
    this.dispatchEvent({ type: "focusout", bubbles: true, relatedTarget: null });
  }
  scrollIntoView(o) { this.scrolled = o; }
  focus(o) {
    if (this.disabled || !this.doc.body.contains(this)) return;
    const was = this.doc.activeElement;
    super.focus(o);
    if (was !== this) {
      if (was && was !== this.doc.body) was.dispatchEvent({ type: "focusout", bubbles: true, relatedTarget: this });
      const e = { type: "focusin", bubbles: true, relatedTarget: was };
      this.dispatchEvent(e);
      for (const fn of this.doc.ev.focusin || []) fn(e);
    }
  }
  // A click runs the document's listeners first (the page's click-away one is a capture listener), then the element's.
  click() {
    if (this.disabled) return undefined;
    for (const fn of this.doc.ev.click || []) fn({ target: this });
    let r;
    for (const fn of this.ev.click || []) r = fn({ target: this, stopPropagation() {} });
    return this.onclick ? this.onclick({ target: this, stopPropagation() {} }) : r;
  }
  show() { this.open = true; }
  showModal() { throw new Error("a page is never opened as a modal"); }
  close() { if (!this.open) return; this.open = false; this.dispatchEvent({ type: "close" }); }
}

const VOID = new Set(["input", "br", "img", "path"]);
function parse(doc, html) {
  const root = new PNode("div", doc);
  const stack = [root];
  for (const m of html.matchAll(/<(\/?)([a-z][\w-]*)((?:\s+[\w-]+(?:="[^"]*")?)*)\s*>|([^<]+)/gi)) {
    const top = stack[stack.length - 1];
    if (m[4] !== undefined) { if (m[4].trim()) { const t = new Text(m[4].trim()); t.parent = null; top.appendChild(t); } continue; }
    if (m[1]) { stack.pop(); continue; }
    const n = new PNode(m[2], doc);
    for (const a of m[3].matchAll(/([\w-]+)(?:="([^"]*)")?/g)) {
      n.setAttribute(a[1], a[2] || "");
      if (a[1] === "id") n.id = a[2];
      if (a[1] === "hidden") n.hidden = true;
    }
    if (m[2] === "input" || m[2] === "select") n.value = "";
    top.appendChild(n);
    if (!VOID.has(m[2])) stack.push(n);
  }
  return root.children[0];
}

// chPage(o): o.api answers a request ((url, opts) => value or a throw); o.profiles; o.width. Everything the page asked for is recorded.
function chPage(o) {
  const opt = o || {};
  const doc = {
    ev: {}, hidden: false, focused: null,
    get activeElement() { return doc.focused && doc.body.contains(doc.focused) && !doc.focused.disabled ? doc.focused : doc.body; },
    set activeElement(n) { doc.focused = n; },
    createElement: (t) => new PNode(t, doc),
    createTextNode: (t) => new Text(t),
    createComment: (t) => new PNode("#comment", doc),
    addEventListener: (k, fn) => { (doc.ev[k] = doc.ev[k] || []).push(fn); },
    getElementById: (id) => find(doc.body, (n) => n.id === id)[0] || null,
    querySelectorAll: (s) => doc.body.querySelectorAll(s),
    querySelector: (s) => doc.body.querySelector(s),
  };
  doc.body = new PNode("body", doc);
  const at = HTML.indexOf('<dialog id="camehome-page"');
  const dlg = parse(doc, HTML.slice(at, HTML.indexOf("</dialog>", at) + 9));
  const mk = (tag, id, hidden) => { const n = new PNode(tag, doc); n.id = id; n.hidden = !!hidden; return n; };
  doc.body.append(mk("div", "side-notices", true), mk("div", "page-host", true), dlg, mk("dialog", "handback-modal"), mk("dialog", "ask-modal"));
  const timers = [];
  const box = {
    document: doc, console, Promise, JSON, Math, Set, Map, WeakMap,
    timers, asked: [], calls: [], posts: [], toasts: [], opened: [], copied: [], quiet: 0,
    profiles: opt.profiles || [{ name: "p", clone_of: "/r" }, { name: "q" }],
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; }, clearTimeout: (i) => { if (i) timers[i - 1].off = true; },
    setInterval: (fn, ms) => { timers.push({ fn, ms, every: true }); return timers.length; },
    requestAnimationFrame: () => 0,
    api: async (url, op) => {
      const post = op && op.method === "POST";
      if (post) box.posts.push([url, op.body ? JSON.parse(op.body) : null]);
      else box.calls.push(url);
      const got = await box.answer(url, op);
      return got === undefined ? {} : JSON.parse(JSON.stringify(got));
    },
    answer: opt.api || (() => ({})),
    showToast: (m, x) => box.toasts.push([m, x && x.error ? "error" : "", x && x.link]),
    copyText: (t, done) => { box.copied.push(t); done(true); },
    openHandback: (s) => { box.opened.push(JSON.parse(JSON.stringify(s))); },
    askChoice: async (q) => { box.asked.push(q); return box.reply === undefined ? "confirm" : typeof box.reply === "function" ? box.reply() : box.reply; },
    askConfirm: async (q) => (await box.askChoice(q)) === "confirm",
    refreshProfilesQuiet: async () => { box.quiet++; if (box.onQuiet) box.onQuiet(); if (typeof box.chProfiles === "function") box.chProfiles(); },
    withPending: async (el, label, fn) => { el.disabled = true; try { return await fn(); } finally { el.disabled = false; } },
    mobileActive: (w) => w <= 700, mobileMediaQuery: () => "(max-width: 700px)",
  };
  Object.assign(box, iconStubs(() => new PNode("svg", doc)));
  box.media = [];
  box.window = box;
  Object.assign(box, { innerWidth: opt.width || 1280, innerHeight: 900, matchMedia: () => ({ addEventListener: (_, fn) => box.media.push(fn) }), ev: {}, addEventListener: (k, fn) => { (box.ev[k] = box.ev[k] || []).push(fn); } });
  box.Date = opt.Date || Date;
  const ctx = vm.createContext(box);
  // Top-level const and let are not properties of the context: a test reads them with run().
  for (const f of ["kitmenu.js", "handbackmodel.js", "workhome.js", "camehome.js", "keptview.js", "camehomepage.js", "pagehost.js", "sidenotices.js", "safetyhome.js", "linktrust.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  const run = (code) => new vm.Script(code).runInContext(ctx);
  const t = {
    box, doc, dlg, run, timers,
    el: (id) => doc.getElementById(id),
    body: () => doc.getElementById("camehome-body"),
    cls: (c, root) => (root || t.body()).querySelectorAll("." + c),
    rows: () => t.cls("ch-row").filter((r) => t.cls("ch-name", r).length),
    row: (branch) => t.rows().find((r) => t.cls("ch-name", r)[0].textContent === "box/" + branch),
    names: () => t.rows().map((r) => t.cls("ch-name", r)[0].textContent),
    btns: (root) => (root || t.body()).querySelectorAll("button"),
    btn: (label, root) => t.btns(root).find((b) => b.textContent === label),
    ctl: (name, root) => t.btns(root).find((b) => b.dataset.ctl === name),
    menu: () => doc.body.children.find((n) => n.className === "menu ch-menu") || null,
    items: () => (t.menu() ? t.menu().querySelectorAll(".menu-item") : []),
    item: (label) => t.items().find((i) => i.textContent === label),
    openMenu: (branch) => { t.ctl("more", t.row(branch)).click(); return t.items(); },
    key: (node, key) => { const e = { type: "keydown", key, bubbles: true }; node.dispatchEvent(e); return e; },
    type: (text) => { const q = t.el("camehome-q"); q.value = text; q.dispatchEvent({ type: "input" }); },
    timer: () => { const i = timers.findIndex((x) => !x.off && !x.every && !x.done); if (i < 0) return null; timers[i].done = true; return timers[i]; },
    open: async (name, at) => { const r = await box.openCameHome(name, at); await settle(); return r; },
    settle,
  };
  return t;
}
const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setImmediate(r)); };
function find(root, pred, out) {
  const got = out || [];
  for (const c of root.children || []) if (c instanceof PNode) { if (pred(c)) got.push(c); find(c, pred, got); }
  return got;
}

module.exports = { chPage, settle, PNode, parse, find };
