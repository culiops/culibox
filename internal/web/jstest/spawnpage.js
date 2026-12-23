"use strict";
// spawnpage.js: the New session dialog for a test, whole: index.html's own <dialog id="spawn-modal"> in fakedom, every script of the page
// in one scope in the page's order, and app.js's own top-level declarations and form listeners (its boot calls are left out). api is a
// stand-in that records what is asked.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Text } = require("./fakedom.js");
const { PNode, parse, find, settle } = require("./chpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const HTML = read("index.html");
const APP = read("app.js");
const SCRIPTS = [...HTML.matchAll(/<script src="\/([\w-]+\.js)"/g)].map((m) => m[1]).filter((f) => f !== "app.js");
const cut = (from, to) => { const at = HTML.indexOf(from); return HTML.slice(at, HTML.indexOf(to, at) + to.length); };

// app.js's top-level statements: each starts at column 0 and ends before the next one.
const chunks = [];
for (const line of APP.split("\n")) {
  if (/^[\w$("]/.test(line)) chunks.push(line);
  else if (chunks.length && !/^\/\//.test(line)) chunks[chunks.length - 1] += "\n" + line;
}
const DECLS = chunks.filter((c) => /^(async function|function|const|let|class) /.test(c));
const LISTENERS = ['$("agent").addEventListener("change"', '$("spawn").addEventListener("submit"'].map((s) => chunks.find((c) => c.startsWith(s)));

// What the dialog asks of a node beyond chpage.js's: #id in a selector, a comma list with it, and the id as a property.
class DNode extends PNode {
  get id() { return this.attrs.id || ""; }
  set id(v) { this.attrs.id = String(v); }
  get options() { return this.querySelectorAll("option"); }
  querySelectorAll(sel) { return super.querySelectorAll(sel.replace(/#([\w-]+)/g, '[id="$1"]').replace(/:not\(\[hidden\]\)/g, "")); }
  closest(sel) { for (let n = this; n; n = n.parent) if (n instanceof DNode && n.is(sel.replace(/#([\w-]+)/g, '[id="$1"]'))) return n; return null; }
  append(...cs) { super.append(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); }
  prepend(...cs) { const at = this.firstChild; for (const c of cs) this.insertBefore(typeof c === "string" ? new Text(c) : c, at); }
  replaceChildren(...cs) { super.replaceChildren(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); }
  hasAttribute(k) { return k in this.attrs; }
  toggleAttribute(k, on) { if (on) this.attrs[k] = ""; else delete this.attrs[k]; }
  get firstElementChild() { return this.children.find((c) => c instanceof DNode) || null; }
  showModal() { this.open = true; }
  requestSubmit() { this.dispatchEvent({ type: "submit" }); }
  select() {}
  setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; }
  blur() {}
}
// A select as the browser keeps one: a value no option has picks nothing, and a change of the list picks its first option again.
class SelNode extends DNode {
  get value() {
    const list = this.options;
    if (this.none && this.none.length === list.length && this.none.every((o, i) => o === list[i])) return "";
    const on = list.includes(this.on) ? this.on : list.find((o) => o.selected) || list[0];
    return on ? on.value : "";
  }
  set value(v) { this.on = this.options.find((o) => o.value === String(v)); this.none = this.on ? null : this.options; }
}
class OptNode extends DNode {
  get value() { return this.val === undefined ? this.textContent : this.val; }
  set value(v) { this.val = String(v); }
}
const KIND = { select: SelNode, option: OptNode };
// The parsed nodes are PNodes: each becomes the kind the page would have.
function adopt(n) {
  if (!(n instanceof PNode)) return n;
  const own = Object.assign({}, n);
  delete n.id;
  if (own.tag === "select") delete n.value;
  if (own.tag === "textarea") n.value = "";
  Object.setPrototypeOf(n, (KIND[n.tag] || DNode).prototype);
  if (own.id) n.id = own.id;
  for (const c of n.children) adopt(c);
  return n;
}

// spawnPage({profiles, accounts, meta, api(url, body, method), width}): opt.api answers first; undefined falls to the default answers.
function spawnPage(o) {
  const opt = o || {};
  const doc = {
    ev: {}, hidden: false, focused: null, readyState: "loading", visibilityState: "visible", title: "",
    get activeElement() { return doc.focused && doc.body.contains(doc.focused) && !doc.focused.disabled ? doc.focused : doc.body; },
    set activeElement(n) { doc.focused = n; },
    createElement: (t) => new (KIND[t] || DNode)(t, doc), createElementNS: (_, t) => new DNode(t, doc),
    createTextNode: (t) => new Text(t), createComment: () => new DNode("#comment", doc), createDocumentFragment: () => new DNode("#fragment", doc),
    addEventListener: (k, fn) => { (doc.ev[k] = doc.ev[k] || []).push(fn); }, removeEventListener() {},
    getElementById: (id) => find(doc.body, (n) => n.id === id)[0] || null,
    querySelectorAll: (s) => doc.body.querySelectorAll(s), querySelector: (s) => doc.body.querySelector(s),
  };
  doc.body = new DNode("body", doc);
  doc.documentElement = new DNode("html", doc);
  const mk = (tag, id) => { const n = new DNode(tag, doc); n.id = id; return n; };
  const host = mk("div", "page-host");
  host.hidden = true;
  doc.body.append(mk("button", "spawn-go"), mk("button", "side-new"), adopt(parse(doc, cut('<button id="side-past"', "</button>"))), host,
    adopt(parse(doc, cut('<dialog id="past-page"', "</dialog>"))), adopt(parse(doc, cut('<dialog id="spawn-modal"', "</dialog>"))),
    adopt(parse(doc, cut('<dialog id="saved-modal"', "</dialog>"))));
  const store = {}, session = {};
  const storage = (s) => ({ getItem: (k) => (k in s ? s[k] : null), setItem: (k, v) => { s[k] = String(v); }, removeItem: (k) => { delete s[k]; } });
  const answer = (url, method) => {
    if (url === "/api/profiles") return box.offered;
    if (url === "/api/accounts") return box.accounts;
    if (url === "/api/meta") return box.meta;
    if (url.startsWith("/api/workspaces/check")) return Object.assign({ path: box.realm("getCwd()"), would_add: false, refused: "", git_repo: "", vm_visible: true }, box.check);
    if (method === "POST" && /^\/api\/(sessions|past-sessions\/resume)$/.test(url)) return { id: "new-1", name: "new" };
    if (/^\/api\/(sessions|workspaces|ratelimits)/.test(url)) return [];
    return {};
  };
  const media = [];
  const box = {
    document: doc, console, URL, URLSearchParams, AbortController, AbortSignal, TextEncoder, TextDecoder, structuredClone, Event: class { constructor(type, x) { Object.assign(this, x, { type }); } },
    innerWidth: opt.width || 1280, innerHeight: 900, devicePixelRatio: 1, location: { href: "http://127.0.0.1/", origin: "http://127.0.0.1", pathname: "/", search: "", hash: "" },
    navigator: { platform: "Linux", userAgent: "test", clipboard: {} }, history: { replaceState() {} },
    localStorage: storage(store), sessionStorage: storage(session),
    matchMedia: () => ({ matches: false, addEventListener: (_, fn) => media.push(fn), addListener() {} }), getComputedStyle: () => ({ getPropertyValue: () => "" }),
    requestAnimationFrame: (fn) => { setImmediate(fn); return 1; }, cancelAnimationFrame() {}, addEventListener() {}, removeEventListener() {},
    performance: { now: () => performance.now() }, setTimeout: (fn, ms) => { if (!ms || ms <= 300) setImmediate(fn); return 1; }, clearTimeout() {}, setInterval: () => 1, clearInterval() {},
    ResizeObserver: class { observe() {} disconnect() {} }, MutationObserver: class { observe() {} disconnect() {} }, CSS: { escape: (s) => s },
    HOME_DIR: "/home/user",
    offered: opt.profiles || [], accounts: opt.accounts || [], check: opt.check || {}, meta: Object.assign({ box_runtime: "runc" }, opt.meta),
    asked: [], posts: [], toasts: [], opened: [], store, session, media,
  };
  box.window = box;
  const ctx = vm.createContext(box);
  const run = (code, name) => new vm.Script(code, { filename: name || "test" }).runInContext(ctx);
  box.realm = run;
  const quiet = (code, name) => { try { run(code, name); } catch (e) { if (!/is not defined|null|undefined|not a function/.test(e.message)) throw e; } };
  for (const f of SCRIPTS) quiet(read(f), f);
  for (const c of DECLS) quiet(c, "app.js: " + c.slice(0, 40));
  // What app.js owns and the dialog only calls.
  Object.assign(box, {
    api: async (url, op) => {
      const method = (op && op.method) || "GET", body = op && op.body ? JSON.parse(op.body) : null;
      if (method === "GET") box.asked.push(url); else box.posts.push([url, body]);
      let got = opt.api ? await opt.api(url, body, method) : undefined;
      if (got === undefined) got = answer(url, method);
      return got === undefined ? undefined : JSON.parse(JSON.stringify(got));
    },
    showToast: (m, x) => { box.toasts.push([m, !!(x && x.error)]); }, openTerminal: (id) => { box.opened.push(id); }, refreshSessions: async () => {},
    renderProfileList() {}, refreshEmptyState() {}, notHomeToasts() {}, refreshStore() {}, openSettings: (tab) => { box.opened.push("settings " + tab); }, openVMFoldersAdd() {},
  });
  run("metaLoaded = true; boxRuntime = " + JSON.stringify(box.meta.box_runtime) + "; accountsCache = " + JSON.stringify(box.accounts) + ";");
  for (const c of LISTENERS) run(c, "app.js listener");
  run("initSpawnControl(); initSpawnWsPicker();");
  const el = (id) => doc.getElementById(id);
  const ev = (type, more) => Object.assign({ type, bubbles: true, preventDefault() { this.defaultPrevented = true; } }, more);
  const t = {
    box, doc, el, run, settle, media,
    dlg: el("spawn-modal"),
    open: async (agent, prefill) => { box.arg = [agent, prefill]; const r = await run("openSpawnDialog(arg[0], arg[1])"); await settle(); return r; },
    go: () => el("spawn").querySelector('button[type="submit"]'),
    submit: async () => { t.go().focus(); if (!t.go().disabled) el("spawn").dispatchEvent(ev("submit")); await settle(); },
    key: (n, key, more) => { const e = ev("keydown", Object.assign({ key, timeStamp: performance.now() }, more)); n.dispatchEvent(e); return e; },
    // The person changes a control; pick() is a select's.
    type: (n, text) => { n.value = text; n.dispatchEvent(ev("input")); },
    pick: async (n, value) => { n.value = value; n.dispatchEvent(ev("input")); n.dispatchEvent(ev("change")); await settle(); },
    ctrl: (key) => el("spawn").querySelector('[data-key="' + key + '"]'),
    shown: (n) => { for (let x = n; x && x !== doc.body; x = x.parent) if (x.hidden || (x.style && x.style.display === "none")) return false; return true; },
    list: () => el("spawn-plist").querySelectorAll(".sp-item"),
    cards: () => el("tierpick").querySelectorAll(".tp"),
    posts: (re) => box.posts.filter(([u]) => (re || /^\/api\/(sessions|past-sessions)/).test(u)),
    err: () => el("spawn-err").textContent,
  };
  return t;
}

module.exports = { spawnPage, settle };
