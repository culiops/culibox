"use strict";
// phoneeditor.js: the phone's Settings › Projects editor (index.html #manage .ped and #foot-manage, app.js's fillForm / readForm /
// saveProfile) run for real (#414). The editor's markup is read from index.html into the shared fake DOM (fakedom.js),
// the static scripts it reads are loaded as the page loads them (no require), and app.js's editor functions are cut out by name. What
// the editor does not reach here (the account select, the env rows, the workspace picker, the imports row) is a stand-in. Used by
// settings-page, profile-save-refill and workmode-wiring; not a test file itself.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Text, EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");
const HTML = read("index.html");

// fnSource: `function name(...) {...}` of app.js, by brace matching (async included).
function fnSource(name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(APP);
  assert.ok(m, name + " not found in app.js");
  const open = APP.indexOf("{", APP.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return APP.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// El: fakedom's EvNode with what the editor's own code reads: `type`, `id` and `value` from the markup, closest(), and a
// querySelectorAll that takes a selector list, an unquoted attribute value (`.fld, input[type=checkbox]`) and a trailing :checked.
class El extends EvNode {
  get type() { return this.attrs.type || ""; }
  set type(v) { this.attrs.type = String(v); }
  get id() { return this.attrs.id || ""; }
  set id(v) { this.attrs.id = String(v); }
  get firstElementChild() { return this.children.find((c) => c instanceof El) || null; }
  closest(sel) { for (let n = this; n instanceof El; n = n.parent) if (n.is(sel)) return n; return null; }
  scrollIntoView() {}
  select() {}
  querySelectorAll(sel) {
    const out = [];
    for (const one of String(sel).split(",")) {
      const checked = /:checked$/.test(one.trim());
      const s = one.trim().replace(/:checked$/, "").replace(/\[([\w-]+)=([^"\]]+)\]/g, '[$1="$2"]');
      for (const n of super.querySelectorAll(s)) if (!out.includes(n) && (!checked || n.checked)) out.push(n);
    }
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

const ENT = { lt: "<", gt: ">", amp: "&", quot: '"', apos: "'", nbsp: " ", mdash: "—", rsaquo: "›", middot: "·" };
const decode = (s) => String(s).replace(/&(#\d+|[a-z]+);/g, (m, e) => (e[0] === "#" ? String.fromCharCode(Number(e.slice(1))) : ENT[e] !== undefined ? ENT[e] : m));
const VOID = new Set(["input", "br", "img", "hr", "meta", "link", "source", "wbr", "col"]);

// parseInto: well-formed markup (the editor's) into `parent`. Attributes become what the browser reflects: class, id, hidden,
// disabled, checked, value and type; the rest stay attributes. Comments and whitespace-only text are dropped.
function parseInto(doc, parent, html) {
  const re = /<!--[\s\S]*?-->|<\/([a-zA-Z][\w-]*)\s*>|<([a-zA-Z][\w-]*)((?:\s+[^\s=>/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|([^<]+)/g;
  let cur = parent;
  let m;
  while ((m = re.exec(html))) {
    if (m[0].startsWith("<!--")) continue;
    if (m[1]) {
      let n = cur;
      while (n && n !== parent && n.tag !== m[1].toLowerCase()) n = n.parent;
      if (n && n !== parent) cur = n.parent;
      continue;
    }
    if (m[2]) {
      const tag = m[2].toLowerCase();
      const el = doc.createElement(tag);
      for (const a of m[3].matchAll(/([^\s=>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g)) {
        const k = a[1];
        const v = decode(a[2] !== undefined ? a[2] : a[3] !== undefined ? a[3] : a[4] !== undefined ? a[4] : "");
        if (k === "class") el.className = v;
        else if (k === "hidden" || k === "disabled" || k === "checked") el[k] = true;
        else if (k === "value") { el.value = v; el.attrs.value = v; }
        else el.setAttribute(k, v);
      }
      cur.appendChild(el);
      if (!VOID.has(tag) && m[4] !== "/") cur = el;
      continue;
    }
    if (m[5].trim()) cur.appendChild(doc.createTextNode(decode(m[5])));
  }
}

// slice: index.html from the line that starts `start` up to (not including) `end`.
function slice(start, end) {
  const a = HTML.indexOf(start);
  const b = HTML.indexOf(end, a);
  assert.ok(a >= 0 && b > a, "index.html: " + start);
  return HTML.slice(a, b);
}

// The static scripts the editor reads, in page order. They run with no module system, as the page runs them.
const SCRIPTS = ["fsops.js", "profileview.js", "accounts.js", "envrows.js", "workhome.js", "handbackmodel.js", "workmode.js", "importsmodel.js", "tier.js", "spawnpreview.js", "spawnform.js",
  "profileform.js", "libraryfolders.js", "librarytools.js", "accessmodel.js", "keephosts.js", "desk.js", "librarymodel.js", "appsmodel.js", "appsgithub.js"];
// app.js's editor, cut out by name.
const APP_FNS = ["buildSeg", "renderPfRuntime", "syncPfHostLock", "selectedProfileName", "renderProfileList", "renderGhOwners", "readGhRows", "renderGhPerms", "paintPfGhApps", "pfGhAppsToggle",
  "readGhPerms", "syncGhWriteWarn", "renderStPicker", "readStTicked", "renderAwscPicker", "readAwscTicked", "paintPfAws", "closePfAwsConfirm",
  "syncPfAwsAck", "fillForm", "syncEditorActions", "pfMode", "syncPfMode", "pfDeskLock", "paintPfMerge", "readForm", "pfKeepsOnHost", "pfSaveError", "pfMovedNote", "saveProfile",
  "pfKeepAsk", "optCustomBlock", "paintPfKeep", "pfContextVMSync", "pfFormSig", "pfFormIsDirty", "pfPhoneAddFolder", "pfPhoneOpenLibrary", "ghField", "renderLibPicker", "drawLibPicker", "libPhoneRefresh", "drawLibRow", "pfLibBase", "drawLibTokens", "syncLibBlock", "syncPfLibHost"];

// editorPage: the editor over a fake page. o.profiles: the /api/profiles rows; o.stored: name -> the GET /api/profiles/<name> doc;
// o.keep: the keep-hosts reply (or a function of the body it was asked with); o.awsc: /api/meta's aws_connections. Every request is
// logged in `sent` as [method, path, body].
function editorPage(o) {
  const opts = o || {};
  const doc = { activeElement: null };
  doc.createElement = (t) => new El(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const root = doc.createElement("div");
  root.id = "settings-modal";
  parseInto(doc, root, slice('<div class="dbd split" id="manage"', "<!-- The Credentials drawer"));
  parseInto(doc, root, slice('<div class="dft" id="foot-manage">', '<div class="dft" id="foot-settings"'));
  doc.querySelector = (s) => root.querySelector(s);
  doc.querySelectorAll = (s) => root.querySelectorAll(s);
  const byId = (id) => root.querySelectorAll("[id]").find((n) => n.id === id) || null;
  doc.getElementById = byId;
  const sent = [];
  const said = [];
  const stored = Object.assign({}, opts.stored || {});
  const box = {
    console, JSON, Object, Array, Set, Map, Promise, Error, Number, String, RegExp, Date,
    setTimeout, clearTimeout, encodeURIComponent,
    document: doc, window: { HOME_DIR: "/home/u", innerWidth: 390 }, globalThis: null,
    $: (id) => byId(id),
    profiles: opts.profiles || [], selectedProfile: "", metaLoaded: true, boxRuntime: "runc", cloneUnavailable: "",
    awscEntries: opts.awsc || [], stEntries: [], ghApps: [], optionDefs: [],
    pfStoredRuntime: "", pfLoaded: null, pfInlineAws: null, pfAwsRemoved: false, pfAwsBusy: false, pfAwsDone: "", pfLoadedGh: null, pfGhAppsOff: false,
    pfEnvRows: [], pfLibPicks: [], pfLibHad: new Set(), pfLibRows: [], pfLibSeq: 0, pfLibLoading: false, pfSavedMode: "folder", pfSavedCopyDir: "", pfMergeAckRepo: "", pfFormSnapshot: null, pfKeep: null, pfKeepSig: "", ghRowSeq: 0,
    PF_LOCK_TEXT: JSON.parse(/const PF_LOCK_TEXT = ("[^"]*");/.exec(APP)[1]),
    accountsCache: [], repliesEnabled: false, pfSchema: { get: () => "s1" },
    setDialogError: (id, msg) => { said.push(msg || ""); },
    askConfirm: async (a) => { box.asked.push(a.title); return true; }, asked: [],
    withPending: (el, label, fn) => fn(),
    loadProfiles: async () => true,
    showPfStale() {},
    cdSendProfile: async (p, method, body) => { sent.push([method, p, JSON.parse(JSON.stringify(body))]); return { rev: "r2" }; },
    api: async (p, op) => {
      const method = (op && op.method) || "GET";
      const body = op && op.body ? JSON.parse(op.body) : null;
      sent.push([method, p, body]);
      if (/\/keep-hosts$/.test(p)) {
        if (opts.keep instanceof Error) throw opts.keep;
        return typeof opts.keep === "function" ? opts.keep(body) : opts.keep;
      }
      const name = decodeURIComponent(p.replace(/^\/api\/profiles\//, ""));
      if (method === "GET" && stored[name]) return JSON.parse(JSON.stringify(stored[name]));
      throw new Error("no answer for " + method + " " + p);
    },
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of SCRIPTS) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  // Stand-ins for what this editor does not reach here (after the scripts, which define some of the same names).
  Object.assign(box, {
    renderPfAccount: (v) => { byId("pf-account").value = v || ""; }, renderEnvRows() {}, renderPfWorkspaceOptions() {}, renderPfNotHome() {},
    renderPfOptions() {}, refreshPfImports() {}, syncPfReplyable() {}, paintPfImports() {}, syncPfAccountWarn() {}, dkPaint() {},
  });
  new vm.Script(APP_FNS.map(fnSource).join("\n"), { filename: "app.js (editor)" }).runInContext(ctx);
  const run = (code) => vm.runInContext(code, ctx);
  // open: the editor on a saved project, as editProfile fills it.
  const open = (name) => {
    box.selectedProfile = name;
    run("fillForm(" + JSON.stringify(stored[name]) + ")");
  };
  // tick: an AWS connection's checkbox, as the user ticks it.
  const tick = (conn) => {
    const cb = byId("pf-awsc-list").querySelectorAll("input[data-awsc]").find((x) => x.dataset.awsc === conn);
    assert.ok(cb, "no checkbox for " + conn);
    cb.checked = true;
    cb.dispatchEvent({ type: "change" });
  };
  const flush = () => new Promise((r) => setImmediate(r));
  return { box, ctx, run, $: byId, root, sent, said, open, tick, flush, stored };
}

module.exports = { editorPage, El, parseInto, fnSource };
