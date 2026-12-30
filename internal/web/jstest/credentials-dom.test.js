"use strict";
// credentials.js on the desktop page: the table-mode delete confirm and the width
// that picks tables over cards, against a minimal fake DOM (the repo has no jsdom,
// see activitytab.test.js). The pure decisions live in credentials.test.js; this
// covers what only the DOM can show: where a confirmation is put, and what is left
// behind when it is cancelled.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");

// "tag", ".cls" or "tag.cls", or a comma list of them (matched in document order): every selector credentials.js asks this DOM for.
function matcher(sel) {
  const one = (part) => {
    const m = /^([a-z0-9]*)(?:\.([\w-]+))?$/i.exec(part.trim());
    assert.ok(m, "the fake DOM does not support the selector " + sel);
    return (n) => (!m[1] || n.tag === m[1]) && (!m[2] || n.className.split(/\s+/).includes(m[2]));
  };
  const alts = sel.split(",").map(one);
  return (n) => alts.some((f) => f(n));
}

class Text { constructor(t) { this.text = t; this.parent = null; } get textContent() { return this.text; } }
class Node {
  constructor(tag) {
    this.tag = tag; this.children = []; this.parent = null; this.own = "";
    this.className = ""; this.attrs = {}; this.dataset = {}; this.disabled = false; this.colSpan = 1; this.handlers = {};
    const self = this;
    this.classList = {
      contains: (c) => self.className.split(/\s+/).includes(c),
      add: (c) => { if (!self.className.split(/\s+/).includes(c)) self.className = (self.className + " " + c).trim(); },
      remove: (c) => { self.className = self.className.split(/\s+/).filter((x) => x && x !== c).join(" "); },
      toggle: (c, on) => { const has = self.className.split(/\s+/).includes(c); if (on === undefined ? !has : on) self.classList.add(c); else if (has) self.classList.remove(c); },
    };
  }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = String(v); }
  get parentElement() { return this.parent; }
  get firstChild() { return this.children[0] || null; }
  get lastChild() { return this.children[this.children.length - 1] || null; }
  get firstElementChild() { return this.children.find((c) => c instanceof Node) || null; }
  // A table's rows; a textarea's `rows` is a plain number the form sets.
  get rows() { return this._rows !== undefined ? this._rows : this.children.filter((c) => c.tag === "tr"); }
  set rows(v) { this._rows = v; }
  get cells() { return this.children.filter((c) => c.tag === "td" || c.tag === "th"); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  // Listeners are kept, so a test can fire the keydown the menu wrapper listens to (`fire`).
  addEventListener(t, f) { (this.handlers[t] = this.handlers[t] || []).push(f); }
  fire(t, ev) { for (const f of this.handlers[t] || []) f(ev); }
  contains(n) { for (let x = n; x; x = x.parent) if (x === this) return true; return false; }
  focus() { Node.active = this; }
  insertBefore(c, ref) {
    if (c.parent) c.parent.children.splice(c.parent.children.indexOf(c), 1);
    c.parent = this;
    const at = ref ? this.children.indexOf(ref) : -1;
    if (at < 0) this.children.push(c); else this.children.splice(at, 0, c);
    return c;
  }
  appendChild(c) { if (c.parent) c.parent.children.splice(c.parent.children.indexOf(c), 1); c.parent = this; this.children.push(c); return c; }
  append(...cs) { cs.forEach((c) => this.appendChild(typeof c === "string" ? new Text(c) : c)); } // the DOM wraps a string in a text node
  // A browser drops focus to <body> when the focused element leaves the document, and when it stops being rendered (hidden): here,
  // activeElement becomes null.
  get hidden() { return !!this._hidden; }
  set hidden(v) { this._hidden = v; if (v) this.dropFocusIn(this); }
  dropFocusIn(n) { if (Node.active && n instanceof Node && n.contains(Node.active)) Node.active = null; }
  replaceChildren(...cs) { this.children.forEach((c) => { this.dropFocusIn(c); c.parent = null; }); this.children = []; this.own = ""; cs.forEach((c) => this.appendChild(c)); }
  remove() { if (this.parent) { this.dropFocusIn(this); this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; } }
  closest(sel) { const hit = matcher(sel); for (let n = this; n; n = n.parent) if (n instanceof Node && hit(n)) return n; return null; }
  querySelectorAll(sel) {
    const hit = matcher(sel), out = [];
    const walk = (n) => { for (const c of n.children) { if (!(c instanceof Node)) continue; if (hit(c)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

// The Credentials tab's own footers and buttons, by id (index.html:584-598). Left out of a page unless
// `tab` is set: most tests here never touch them, and a missing id is what the code treats as "no footer".
const TAB_FOOT_IDS = ["foot-creds", "foot-creds-add", "foot-creds-form"];
const TAB_BUTTON_IDS = ["aws-check-all", "aws-cancel", "aws-save", "cred-form-cancel", "cred-form-save"];

// One page. `width` is what #creds-body measures; `asPage` is the desktop Settings page.
function page({ asPage = true, width = 800, tab = false } = {}) {
  const calls = [];
  const byId = {
    "settings-modal": Object.assign(new Node("dialog"), { className: asPage ? "as-page" : "" }),
    "creds-body": Object.assign(new Node("div"), { clientWidth: width }),
  };
  if (tab) {
    for (const id of TAB_FOOT_IDS) byId[id] = Object.assign(new Node("div"), { hidden: id !== "foot-creds" });
    for (const id of TAB_BUTTON_IDS) byId[id] = new Node("button");
    byId["aws-foot-note"] = new Node("span");
    byId["creds-err"] = new Node("div");
  }
  // `listeners` are the document's own (a click elsewhere closes the header menu); `activeElement` is whatever last took focus.
  const listeners = {};
  Node.active = null;
  const doc = {
    createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t), createTextNode: (t) => new Text(t),
    getElementById: (id) => byId[id] || null,
    addEventListener: (t, f) => { (listeners[t] = listeners[t] || []).push(f); },
    get activeElement() { return Node.active; },
  };
  const box = {
    document: doc, console, Promise, JSON, Date, setTimeout, clearTimeout, reloaded: 0,
    // `reply(path, opt)` answers a call; the default is an empty object.
    api: async (p, opt) => {
      const call = { path: p, method: (opt && opt.method) || "GET" };
      if (opt && opt.body) call.body = JSON.parse(opt.body);
      calls.push(call);
      if (box.apiFail) throw box.apiFail;
      return box.reply ? box.reply(p, opt) : {};
    },
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  // kitmenu.js loads before credentials.js on the page (index.html): the header menu is built from its rows. The glyph set,
  // its maps and the builder (icons.js, iconmap.js, svgicon.js) load before kitmenu.js, as there.
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "pending.js", "store.js", "kitmenu.js", "sessionrow.js", "accessmodel.js", "keephosts.js", "credentials.js"]) {
    new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  }
  // The reload every action ends in repaints the whole screen; here it only counts.
  box.realLoadCredentials = box.loadCredentials;
  box.loadCredentials = () => { box.reloaded++; };
  return { box, doc, calls, byId, listeners };
}

const tok = (name, over) => ({ kind: "token", name, provider: "sentry", label: "", description: "", prod: false, env: ["SENTRY_AUTH_TOKEN"], hosts: ["sentry.io"], value_kind: "store", source: "web", status: "ok", used_by: [], ...over });
const group = (entries) => ({ key: "token:sentry", title: "Sentry", entries });

// A token table as the page builds it, and the Delete button of its first entry.
function tokenTable(p, entries) {
  const table = p.box.credTable(group(entries || [tok("sentry-prod")]));
  const tb = table.querySelectorAll("tbody")[0];
  const del = tb.querySelectorAll("button").find((b) => b.textContent === "Delete");
  return { table, tb, del };
}

test("table mode: a Delete button's confirmation goes in a full-width row under its entry", () => {
  const p = page();
  const { tb, del } = tokenTable(p);
  del.onclick();
  const x = tb.querySelector("tr.ctab-x");
  assert.ok(x, "a ctab-x row is added to the entry's tbody");
  assert.strictEqual(tb.rows[0].cells.length, 5, "the entry row has five cells");
  assert.strictEqual(x.cells[0].colSpan, 5, "the row spans the real columns, not a larger number");
  assert.ok(x.querySelector(".confirm"), "the confirm box is in that row");
  assert.match(x.querySelector(".confirm").textContent, /^Delete the token sentry-prod\?/);
});

test("table mode: pressing Delete twice does not stack a second confirmation", () => {
  const p = page();
  const { tb, del } = tokenTable(p);
  del.onclick();
  del.onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 1);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1);
});

test("table mode: Cancel removes the confirm box and the row that held it", () => {
  const p = page();
  const { tb, del } = tokenTable(p);
  del.onclick();
  const cancel = tb.querySelectorAll("button").find((b) => b.textContent === "Cancel");
  cancel.onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 0);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 0, "no empty tr.ctab-x is left behind");
  assert.strictEqual(tb.rows.length, 1, "the tbody is back to its one entry row");
  assert.strictEqual(p.calls.length, 0, "Cancel sends nothing");
});

test("table mode: after Cancel the confirmation can be opened again", () => {
  const p = page();
  const { tb, del } = tokenTable(p);
  del.onclick();
  tb.querySelectorAll("button").find((b) => b.textContent === "Cancel").onclick();
  del.onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 1);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1);
});

test("table mode: Cancel keeps a row that still holds the entry's error", () => {
  const p = page();
  const { tb, del } = tokenTable(p, [tok("sentry-prod", { status: "missing", error: "could not read the store" })]);
  assert.ok(tb.querySelector("tr.ctab-x"), "a broken entry has its error row from the start");
  del.onclick();
  tb.querySelectorAll("button").find((b) => b.textContent === "Cancel").onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 0);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1, "the error row stays");
  assert.match(tb.querySelector("tr.ctab-x").textContent, /could not read the store/);
});

test("table mode: Delete sends DELETE for that token, then reloads", async () => {
  const p = page();
  const { tb, del } = tokenTable(p, [tok("sentry prod/1")]);
  del.onclick();
  const go = tb.querySelectorAll("button").find((b) => b.textContent === "Delete" && b !== del);
  go.onclick();
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(p.calls, [{ path: "/api/credentials/tokens/sentry%20prod%2F1", method: "DELETE" }]);
  assert.strictEqual(p.box.reloaded, 1);
  assert.strictEqual(go.disabled, true, "the button stays disabled while the table repaints");
});

test("table mode: a refused Delete keeps the confirmation, shows why, and re-enables the button", async () => {
  const p = page();
  const { tb, del } = tokenTable(p);
  p.box.apiFail = Object.assign(new Error("in use"), { code: "in_use", body: { used_by: ["ops"] } });
  del.onclick();
  const go = tb.querySelectorAll("button").find((b) => b.textContent === "Delete" && b !== del);
  go.onclick();
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(go.disabled, false);
  assert.match(tb.querySelector(".confirm").querySelector(".ent-err").textContent, /Used by project ops/);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1, "the row stays while the confirmation is open");
});

test("card mode: the card is its own host, and Cancel removes only the box", () => {
  const p = page({ asPage: false });
  const card = p.box.credTokenCard(tok("sentry-prod"));
  const del = card.querySelectorAll("button").find((b) => b.textContent === "Delete");
  del.onclick();
  assert.strictEqual(card.querySelectorAll(".confirm").length, 1);
  assert.strictEqual(card.querySelectorAll("tr").length, 0, "no table row in card mode");
  card.querySelectorAll("button").find((b) => b.textContent === "Cancel").onclick();
  assert.strictEqual(card.querySelectorAll(".confirm").length, 0);
});

test("credEntryHost: a card button gives its card; a button outside any entry gives null", () => {
  const p = page();
  const card = new Node("article"); card.className = "ent";
  const b = new Node("button"); card.appendChild(b);
  assert.strictEqual(p.box.credEntryHost(b), card);
  assert.strictEqual(p.box.credEntryHost(new Node("button")), null);
  assert.strictEqual(p.box.credEntryHost(null), null);
});

test("credEntryHost: one extra row per entry, reused while it exists", () => {
  const p = page();
  const { tb } = tokenTable(p);
  const btn = tb.querySelectorAll("button")[0];
  const a = p.box.credEntryHost(btn);
  assert.strictEqual(a.className, "ctab-ex");
  assert.strictEqual(p.box.credEntryHost(btn), a);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1);
});

test("table headers: the empty actions column has a visually hidden label", () => {
  const p = page();
  const { table } = tokenTable(p);
  const ths = table.querySelectorAll("th");
  const last = ths[ths.length - 1];
  assert.strictEqual(last.textContent, "Actions");
  assert.ok(last.querySelector(".sr-only"), "the label is hidden from sight, not from a screen reader");
  assert.strictEqual(ths.filter((t) => t.textContent === "").length, 0, "no header cell is left without a name");
});

// --- AWS connections and GitHub Apps: the same confirm, their own paths ------------

const aws = (name, over) => ({ kind: "aws", name, account_id: "123456789012", role_arn: "arn:aws:iam::123456789012:role/agentbox-agent", mode: "assume", status: "ok", source: "web", prod: false, used_by: [], base: { state: "none_found" }, elevate: null, ...over });
const ghApp = (name, over) => ({ kind: "github", name, client_id: "Iv23liAbCdEf0123", key_ref_kind: "store", status: "ok", source: "web", used_by: [], ...over });

// A table of `entries` for `key` ("aws" or "github"), the tbody of the one named `name`,
// and the Delete button on its row.
function entryTable(p, key, entries, name) {
  const table = p.box.credTable({ key, title: key, entries });
  const tb = table.querySelectorAll("tbody").find((t) => t.rows[0].cells[0].textContent.startsWith(name));
  assert.ok(tb, "no row for " + name);
  const del = tb.rows[0].querySelectorAll("button").find((b) => b.textContent === "Delete");
  return { table, tb, del };
}
const press = (tb, label, not) => tb.querySelectorAll("button").find((b) => b.textContent === label && b !== not);
const settle = () => new Promise((r) => setImmediate(r));

test("AWS table: Delete puts the confirmation in a row under the entry, naming the connection", () => {
  const p = page();
  const { tb, del } = entryTable(p, "aws", [aws("sandbox-agent")], "sandbox-agent");
  del.onclick();
  const x = tb.querySelector("tr.ctab-x");
  assert.ok(x && x.querySelector(".confirm"));
  assert.strictEqual(x.cells[0].colSpan, tb.rows[0].cells.length);
  assert.match(x.querySelector(".confirm").textContent, /^Delete the connection sandbox-agent\?/);
});

// Running without a sign-in (unattended.js draws the line; here is only where it stands).
test("an AWS connection has its line on running without a sign-in under its row, in its card, and on the phone; another kind has none", async () => {
  const view = { store: { initialized: true, locked: false, platform: "linux" }, aws: [aws("sandbox-agent")], github_apps: [], tokens: [tok("sentry-prod")], values: [], legacy_secrets: [], invalid: [] };
  for (const o of [{ width: 1200 }, { width: 500 }, { asPage: false, width: 390 }]) {
    const p = page(o);
    const asked = [];
    const mk = (cls) => { const n = new Node("div"); n.className = cls; return n; };
    p.box.unattRowNode = (name) => { asked.push(name); return mk("unatt-row"); };
    p.box.unattSetupsNode = () => mk("unatt-setups");
    p.box.renderCredentials(view);
    const host = p.byId["creds-body"];
    assert.strictEqual(host.querySelectorAll(".unatt-row").length, 1, JSON.stringify(o));
    assert.ok(asked.every((n) => n === "sandbox-agent"), "asked for the AWS connection only");
    // The setups that no connection shows come right after the AWS connections.
    const at = host.children.findIndex((n) => n.className === "unatt-setups");
    assert.strictEqual(host.children[at - 1].dataset.group, "aws", JSON.stringify(o));
    // With no AWS connection left they are still there.
    p.box.renderCredentials(Object.assign({}, view, { aws: [] }));
    assert.strictEqual(host.querySelectorAll(".unatt-setups").length, 1);
  }
});

test("reading Credentials asks how its AWS connections stand", async () => {
  const p = page({ tab: true });
  const got = [];
  p.box.unattLoadCreds = (list) => got.push(list.map((e) => e.name));
  p.box.reply = () => ({ store: { initialized: true, locked: false, platform: "linux" }, aws: [aws("sandbox-agent")], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] });
  await p.box.realLoadCredentials();
  assert.deepStrictEqual(got, [["sandbox-agent"]]);
});

test("AWS table: Cancel removes the confirm box and the row that held it", () => {
  const p = page();
  const { tb, del } = entryTable(p, "aws", [aws("sandbox-agent")], "sandbox-agent");
  del.onclick();
  press(tb, "Cancel").onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 0);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 0, "no empty tr.ctab-x is left behind");
  assert.strictEqual(tb.rows.length, 1);
  assert.strictEqual(p.calls.length, 0, "Cancel sends nothing");
  del.onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 1, "and it can be opened again");
});

test("AWS table: Cancel keeps the write warning that shares the row", () => {
  const p = page();
  const writes = aws("prod-writer", { base: { state: "writes", actions: ["s3:PutObject"] } });
  const { tb, del } = entryTable(p, "aws", [writes], "prod-writer");
  assert.match(tb.querySelector("tr.ctab-x").textContent, /Allowed here: s3:PutObject/);
  del.onclick();
  press(tb, "Cancel").onclick();
  assert.strictEqual(tb.querySelectorAll(".confirm").length, 0);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1, "the warning's row stays");
  assert.match(tb.querySelector("tr.ctab-x").textContent, /Allowed here: s3:PutObject/);
});

test("AWS table: Delete sends DELETE to that connection's path, then reloads", async () => {
  const p = page();
  const { tb, del } = entryTable(p, "aws", [aws("other-one"), aws("sandbox agent/1")], "sandbox agent/1");
  del.onclick();
  const go = press(tb, "Delete", del);
  go.onclick();
  await settle();
  assert.deepStrictEqual(p.calls, [{ path: "/api/credentials/aws/sandbox%20agent%2F1", method: "DELETE" }]);
  assert.strictEqual(p.box.reloaded, 1);
  assert.strictEqual(go.disabled, true);
});

test("AWS table: a refused Delete keeps the confirmation, shows why, and re-enables the button", async () => {
  const p = page();
  const { tb, del } = entryTable(p, "aws", [aws("sandbox-agent")], "sandbox-agent");
  p.box.apiFail = Object.assign(new Error("in use"), { code: "in_use", body: { used_by: ["ops"] } });
  del.onclick();
  const go = press(tb, "Delete", del);
  go.onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(go.disabled, false);
  assert.match(tb.querySelector(".confirm").querySelector(".ent-err").textContent, /Used by project ops/);
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 1);
});

test("GitHub App table: Delete sends DELETE to the GitHub Apps path, not the tokens one", async () => {
  const p = page();
  const { tb, del } = entryTable(p, "github", [ghApp("release-bot"), ghApp("culibox agents")], "culibox agents");
  del.onclick();
  assert.match(tb.querySelector(".confirm").textContent, /^Delete the GitHub App culibox agents\?/);
  press(tb, "Delete", del).onclick();
  await settle();
  assert.deepStrictEqual(p.calls, [{ path: "/api/credentials/github-apps/culibox%20agents", method: "DELETE" }]);
  assert.strictEqual(p.box.reloaded, 1);
});

test("GitHub App table: Cancel removes the box and its row, and sends nothing", () => {
  const p = page();
  const { tb, del } = entryTable(p, "github", [ghApp("release-bot")], "release-bot");
  del.onclick();
  press(tb, "Cancel").onclick();
  assert.strictEqual(tb.querySelectorAll("tr.ctab-x").length, 0);
  assert.strictEqual(p.calls.length, 0);
});

test("a token's Delete goes to the tokens path (each kind has its own)", async () => {
  const p = page();
  const { tb, del } = tokenTable(p, [tok("sentry-prod")]);
  del.onclick();
  press(tb, "Delete", del).onclick();
  await settle();
  assert.deepStrictEqual(p.calls, [{ path: "/api/credentials/tokens/sentry-prod", method: "DELETE" }]);
});

// --- tables or cards -----------------------------------------------------------

test("credTableMode: the page draws tables once #creds-body is wide enough, cards below", () => {
  const { CRED_TABLE_MIN_WIDTH } = require("../static/credentials.js");
  assert.ok(CRED_TABLE_MIN_WIDTH > 0);
  assert.strictEqual(page({ width: CRED_TABLE_MIN_WIDTH }).box.credTableMode(), true);
  assert.strictEqual(page({ width: CRED_TABLE_MIN_WIDTH - 1 }).box.credTableMode(), false);
});

test("credTableMode: a modal (not the page) keeps cards at any width", () => {
  assert.strictEqual(page({ asPage: false, width: 2000 }).box.credTableMode(), false);
});

test("credTableMode: an unmeasured body (0 wide: the tab is hidden) keeps tables, as before", () => {
  assert.strictEqual(page({ width: 0 }).box.credTableMode(), true);
});

test("a narrow page paints cards, a wide page paints tables, from the same view", () => {
  const view = { store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [tok("sentry-prod")], values: [], legacy_secrets: [], invalid: [] };
  const paint = (width) => {
    const p = page({ width });
    const body = p.byId["creds-body"];
    p.box.renderCredentials(view);
    return body;
  };
  const wide = paint(900), narrow = paint(500);
  assert.strictEqual(wide.querySelectorAll("table").length > 0, true);
  assert.strictEqual(wide.querySelectorAll(".ent").length, 0);
  assert.strictEqual(narrow.querySelectorAll("table").length, 0);
  assert.strictEqual(narrow.querySelectorAll(".ent").length > 0, true);
  assert.strictEqual(narrow.querySelectorAll(".cstrip").length, 1, "the store strip is the page's quiet one in both");
  assert.strictEqual(wide.querySelectorAll(".cstrip").length, 1);
});

// F11 (#171): Close and secondary actions are never primary, and a primary is never restyled as a
// secondary by CSS. The tables have no add button at all (UI plan 4: the page head's "Add credential"
// menu is the one add, frame M2.3); the cards keep the AWS add as the primary.
test("the AWS add is the primary in the phone's cards and absent from the page, in tables and in cards", () => {
  const view = { store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] };
  const add = (width, asPage = true) => {
    const p = page({ width, asPage });
    p.box.renderCredentials(view);
    return p.byId["creds-body"].querySelectorAll("button").find((b) => b.textContent === "Add AWS accounts");
  };
  assert.strictEqual(add(900), undefined, "tables: the header menu adds");
  // Final review I4: a narrow desktop window draws cards, and its head already has "Add credential ▾": no second add, no primary.
  assert.strictEqual(add(500), undefined, "the page's cards: the header menu adds here too");
  assert.strictEqual(add(500, false).className, "btn pri", "the phone's cards keep the primary");
  assert.strictEqual(add(900, false).className, "btn pri", "and the phone's modal at any width");
});

test("a modal keeps its own amber strip", () => {
  const p = page({ asPage: false, width: 900 });
  p.box.renderCredentials({ store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [tok("sentry-prod")], values: [], legacy_secrets: [], invalid: [] });
  assert.strictEqual(p.byId["creds-body"].querySelectorAll(".cstrip").length, 0);
  assert.strictEqual(p.byId["creds-body"].querySelectorAll(".strip").length, 1);
});

// --- the store strip on macOS: a Keychain failure shows its fix, never an unlock form (#65) ---

const kcStore = (over) => ({ initialized: true, locked: false, platform: "darwin", passphrase_mode: false, ...over });
const unavailable = (kind) => ({ kind, reason: "The Keychain would not give the key.", fix: "Open Keychain Access and allow CuliBox." });
const stripOf = (p, store) => p.box.credStrip({ store });
const btnTexts = (n) => n.querySelectorAll("button").map((b) => b.textContent);

test("strip, darwin store unavailable: Keychain chip, the server's reason and fix, no unlock form, no Lock now", () => {
  for (const kind of ["access", "key_lost", "store_unreadable"]) {
    const p = page();
    const wrap = stripOf(p, kcStore({ unavailable: unavailable(kind) }));
    const strip = wrap.querySelector(".strip");
    const chip = strip.querySelector(".st");
    assert.strictEqual(chip.textContent, "Keychain", kind);
    assert.ok(chip.className.split(/\s+/).includes("locked"), kind + ": amber chip class");
    assert.ok(strip.className.split(/\s+/).includes("need"), kind + ": the strip asks for attention");
    assert.match(strip.textContent, /The Keychain would not give the key\. Open Keychain Access and allow CuliBox\./, kind);
    assert.ok(strip.textContent.includes(p.box.storeUnavailableLabel(kind)), kind + ": the kind label");
    assert.strictEqual(wrap.querySelectorAll(".storeslot").length, 0, kind + ": no unlock slot");
    assert.strictEqual(wrap.querySelectorAll("input").length, 0, kind + ": no passphrase field");
    assert.deepEqual(btnTexts(wrap), [], kind + ": no Lock now, no Unlock, no Create");
  }
});

test("strip, darwin store unavailable and not initialized: still no Create button (never offer to overwrite)", () => {
  const p = page();
  const wrap = stripOf(p, kcStore({ initialized: false, unavailable: unavailable("key_lost") }));
  assert.deepEqual(btnTexts(wrap), []);
  assert.match(wrap.textContent, /Open Keychain Access/);
});

test("strip, healthy darwin Keychain: the page says it once (dot, name, Keychain), no Lock now", () => {
  const p = page();
  const wrap = stripOf(p, kcStore());
  const strip = wrap.querySelector(".strip");
  assert.strictEqual(strip.querySelectorAll(".st").length, 0, "no Unlocked/Keychain chip on top of the line below");
  assert.strictEqual(strip.querySelector("b").textContent, "Encrypted store");
  assert.strictEqual(strip.querySelector("span.muted").textContent, "Keychain (macOS)");
  assert.deepEqual(btnTexts(wrap), []);
  // The phone's modal keeps the chip and its sentence.
  const phone = stripOf(page({ asPage: false }), kcStore());
  assert.strictEqual(phone.querySelector(".st").textContent, "Keychain");
  assert.ok(phone.querySelector(".st").className.split(/\s+/).includes("ready"));
  assert.match(phone.textContent, /Keychain \(macOS\)/);
});

test("strip, Linux: locked shows the unlock form, unlocked shows Lock now, not set up offers Create (unchanged states)", () => {
  const p = page();
  const locked = stripOf(p, { initialized: true, locked: true, platform: "linux", passphrase_mode: true });
  assert.strictEqual(locked.querySelector(".st").textContent, "Locked");
  assert.strictEqual(locked.querySelectorAll(".storeslot").length, 1);
  assert.deepEqual(btnTexts(locked), ["Unlock"]);
  const open = stripOf(p, { initialized: true, locked: false, platform: "linux", passphrase_mode: true });
  assert.deepEqual(btnTexts(open), ["Lock now"]);
  const none = stripOf(p, { initialized: false, locked: false, platform: "linux" });
  assert.deepEqual(btnTexts(none), ["Create the encrypted store"]);
  // The phone's modal keeps the chip.
  const phoneOpen = stripOf(page({ asPage: false }), { initialized: true, locked: false, platform: "linux", passphrase_mode: true });
  assert.strictEqual(phoneOpen.querySelector(".st").textContent, "Unlocked");
});

// --- #27: a live window crossing the table/card width repaints ---------------------

const liveView = { store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [tok("sentry-prod")], values: [], legacy_secrets: [], invalid: [] };

// A page whose ResizeObserver is fake: `resizeTo` moves #creds-body and delivers the entry.
function livePage(width, opts) {
  const p = page({ width, ...(opts || {}) });
  const observers = [];
  p.box.ResizeObserver = class {
    constructor(cb) { this.cb = cb; this.targets = []; observers.push(this); }
    observe(t) { this.targets.push(t); }
    disconnect() {}
  };
  p.observers = observers;
  // The repaint waits for the next frame (see credWatchWidth); `frame()` is that frame.
  const frames = [];
  p.box.requestAnimationFrame = (f) => { frames.push(f); return frames.length; };
  p.frame = () => { while (frames.length) frames.shift()(); };
  p.queued = () => frames.length;
  p.deliver = (w, entryWidth) => {
    p.byId["creds-body"].clientWidth = w;
    for (const o of observers) o.cb([{ contentRect: { width: entryWidth === undefined ? w : entryWidth } }]);
  };
  p.resizeTo = (w, entryWidth) => { p.deliver(w, entryWidth); p.frame(); };
  p.shape = () => ({ tables: p.byId["creds-body"].querySelectorAll("table").length, cards: p.byId["creds-body"].querySelectorAll(".ent").length });
  return p;
}

test("the resize observer is wired once, to #creds-body, however often it paints", () => {
  const p = livePage(900);
  p.box.renderCredentials(liveView);
  p.box.renderCredentials(liveView);
  p.box.renderCredentials(liveView);
  assert.strictEqual(p.observers.length, 1);
  assert.deepStrictEqual(p.observers[0].targets, [p.byId["creds-body"]]);
});

test("narrowing a live page repaints the cards; widening it again brings the tables back", () => {
  const p = livePage(900);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "opened wide: tables");
  p.resizeTo(500);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "narrowed: cards, no table left to clip Edit and Delete");
  p.resizeTo(900);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "widened: tables again");
});

test("the repaint is not made inside the observer callback (that raises the ResizeObserver loop error)", () => {
  const p = livePage(900);
  p.box.renderCredentials(liveView);
  p.deliver(500);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "still the old paint while the callback runs");
  assert.strictEqual(p.queued(), 1);
  p.frame();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "painted on the frame");
});

test("a burst of observer callbacks costs one repaint per frame, and the last width wins", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  p.deliver(650); p.deliver(500); p.deliver(450);
  assert.strictEqual(p.queued(), 1, "one frame requested, not three");
  p.frame();
  assert.ok(p.shape().cards > 0);
  p.deliver(900); p.deliver(699); p.deliver(900); // ends where it started: nothing to change
  p.frame();
  assert.ok(p.shape().tables > 0, "ended wide: tables");
  assert.ok(body.children.length > 0);
});

test("without requestAnimationFrame (a test, an old shell) the repaint still happens, on a timer", async () => {
  const p = livePage(900);
  p.box.requestAnimationFrame = undefined;
  p.box.renderCredentials(liveView);
  p.deliver(500);
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0);
});

test("the threshold is the painter's: 699 is cards, 700 is tables", () => {
  const p = livePage(900);
  p.box.renderCredentials(liveView);
  p.resizeTo(699);
  assert.strictEqual(p.shape().tables, 0);
  p.resizeTo(700);
  assert.ok(p.shape().tables > 0);
});

test("a resize that stays on one side of the threshold repaints nothing", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const first = body.children.slice();
  for (const w of [901, 950, 1200, 705, 700]) p.resizeTo(w);
  assert.strictEqual(body.children.length, first.length);
  assert.ok(body.children.every((c, i) => c === first[i]), "the same nodes, not repainted");
  p.resizeTo(400);
  const cards = body.children.slice();
  for (const w of [399, 300, 650, 699]) p.resizeTo(w);
  assert.ok(body.children.every((c, i) => c === cards[i]), "cards stay as they were");
});

test("an unmeasurable entry (width 0: the tab is hidden) changes nothing", () => {
  const p = livePage(500);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const first = body.children.slice();
  p.resizeTo(0);
  assert.ok(body.children.every((c, i) => c === first[i]));
  assert.strictEqual(p.shape().tables, 0, "and not turned into tables by the 0");
});

test("a modal never repaints into tables, however wide it is dragged", () => {
  const p = livePage(500, { asPage: false });
  p.box.renderCredentials(liveView);
  const first = p.byId["creds-body"].children.slice();
  p.resizeTo(2000);
  assert.ok(p.byId["creds-body"].children.every((c, i) => c === first[i]));
  assert.strictEqual(p.shape().tables, 0);
});

test("with the Add / Edit view open, crossing the width does not replace it; leaving it paints the right mode", () => {
  const vm = require("node:vm");
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const form = p.box.credEl("form", "add-token");
  body.replaceChildren(form); // what the open view looks like: it owns the body
  vm.runInContext('credForm = { kind: "token" }', p.box);
  p.resizeTo(500);
  assert.deepStrictEqual(body.children, [form], "the form is still the only thing there");
  p.resizeTo(900);
  p.resizeTo(500);
  assert.deepStrictEqual(body.children, [form]);
  vm.runInContext("credForm = null", p.box);
  p.box.renderCredentials(liveView); // closing the form repaints from the cached view
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "closed at 500 wide: cards");
});

test("a held repaint (unlock field focused) is not forced by a resize, and still lands after", () => {
  const vm = require("node:vm");
  const p = livePage(900);
  p.box.storeUnlockFocused = () => true;
  p.box.renderCredentials(liveView);
  assert.strictEqual(p.shape().tables, 0, "nothing painted yet: the repaint is held");
  p.box.storeUnlockFocused = () => false;
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0);
  p.box.storeUnlockFocused = () => true;
  p.resizeTo(500);
  assert.ok(p.shape().tables > 0, "held: the table the user is typing beside stays");
  p.box.storeUnlockFocused = () => false;
  p.resizeTo(480);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "released: the next resize paints the right mode");
});

test("no ResizeObserver (an old browser): painting still works and nothing throws", () => {
  const p = page({ width: 900 });
  p.box.renderCredentials(liveView);
  assert.ok(p.byId["creds-body"].querySelectorAll("table").length > 0);
});

// --- #123: a width change never repaints away what the user is in the middle of ------

const deleteBtn = (p) => p.byId["creds-body"].querySelectorAll("button").find((b) => b.textContent === "Delete");
const cancelBtn = (p) => p.byId["creds-body"].querySelectorAll("button").find((b) => b.textContent === "Cancel");
const sameNodes = (a, b) => a.length === b.length && a.every((c, i) => c === b[i]);

test("an open Delete confirmation survives a resize across the threshold; Cancel then paints the right mode", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  deleteBtn(p).onclick();
  assert.strictEqual(body.querySelectorAll(".confirm").length, 1);
  const kept = body.children.slice();
  p.resizeTo(500);
  assert.ok(sameNodes(body.children, kept), "the body was not replaced");
  assert.strictEqual(body.querySelectorAll(".confirm").length, 1, "the confirmation is still there to answer");
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "still the table it was opened in");
  cancelBtn(p).onclick();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "Cancel lets the held repaint through: cards at 500");
  assert.strictEqual(body.querySelectorAll(".confirm").length, 0);
});

test("a confirmation opened in a card survives widening to tables the same way", () => {
  const p = livePage(500);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  deleteBtn(p).onclick();
  p.resizeTo(900);
  assert.strictEqual(body.querySelectorAll(".confirm").length, 1);
  assert.ok(p.shape().cards > 0 && p.shape().tables === 0);
  cancelBtn(p).onclick();
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "after Cancel: tables at 900");
});

test("a held repaint that is no longer needed is not made when the confirmation is cancelled", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  deleteBtn(p).onclick();
  p.resizeTo(500);
  p.resizeTo(900); // back where it was painted
  const kept = body.children.slice();
  cancelBtn(p).onclick();
  assert.ok(sameNodes(body.children, kept), "same mode as the paint: nothing to redo");
});

test("a part-typed store passphrase survives a resize; emptied, the next focus change paints the right mode", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials({ ...liveView, store: { initialized: false, locked: false, platform: "linux", passphrase_mode: true } });
  body.querySelectorAll("button").find((b) => b.id === "store-create").onclick();
  const typed = body.querySelectorAll(".storepass")[0];
  assert.ok(typed, "the create form's passphrase fields are marked");
  typed.value = "part-typed";
  p.resizeTo(500);
  assert.ok(p.shape().tables > 0, "not repainted while a passphrase is typed (the field need not have focus)");
  assert.strictEqual(body.querySelectorAll(".storepass")[0], typed);
  assert.strictEqual(typed.value, "part-typed");
  typed.value = "";
  p.box.credFocusLeft(); // what the body's focusout does
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "nothing left to lose: the right mode is painted");
});

test("a focus change with nothing held repaints nothing", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const kept = body.children.slice();
  p.box.credFocusLeft();
  assert.ok(sameNodes(body.children, kept));
});

test("a frame that finds the body unmeasurable (the tab was hidden after the observer fired) repaints nothing", () => {
  const p = livePage(500); // painted as cards
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const kept = body.children.slice();
  p.deliver(520); // a measurable entry: a frame is queued
  body.clientWidth = 0; // the tab is hidden before the frame
  p.frame();
  assert.ok(sameNodes(body.children, kept), "0 wide reads as tables, and must not flip a hidden tab");
  assert.strictEqual(p.shape().tables, 0);
});

// A repaint held for the unlock field is made when focus leaves it, but not over what was
// typed there: clicking Unlock moves focus first (mousedown), and the repaint, running
// before the click, wiped the passphrase and the button along with it.
test("a repaint held for the unlock field does not wipe a passphrase typed while it was held", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials({ ...liveView, store: { initialized: true, locked: true, platform: "linux", passphrase_mode: true } });
  const field = body.querySelectorAll(".storepass")[0];
  assert.ok(field, "the unlock form is painted");
  p.box.storeUnlockFocused = () => true; // the user clicked into the field
  p.resizeTo(500); // dragged the window across the threshold: the repaint is held
  assert.ok(p.shape().tables > 0, "held");
  field.value = "typed-passphrase";
  p.box.storeUnlockFocused = () => false; // mousedown on Unlock: focus has left the field
  const kept = body.children.slice();
  p.box.credFocusLeft(); // the body's focusout, a tick later
  assert.ok(sameNodes(body.children, kept), "the form and its Unlock button are still the ones on screen");
  assert.strictEqual(field.value, "typed-passphrase");
  field.value = ""; // submitted (the field is cleared on every attempt), or the user cleared it
  p.box.credFocusLeft();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "nothing left to lose: the held repaint is made");
});

test("a repaint held for the unlock field is still made when nothing was typed", () => {
  const p = livePage(900);
  p.box.renderCredentials({ ...liveView, store: { initialized: true, locked: true, platform: "linux", passphrase_mode: true } });
  p.box.storeUnlockFocused = () => true;
  p.resizeTo(500);
  assert.ok(p.shape().tables > 0, "held");
  p.box.storeUnlockFocused = () => false;
  p.box.credFocusLeft();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "focus left an empty field: repainted");
});

// A repaint held for a DATA change (the unlock request was in flight) while a Delete
// confirmation was open: Cancel must let it through even though the width did not change.
test("Cancel on a Delete confirmation makes a repaint held for new data, not only one for a new width", () => {
  const p = livePage(900);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  deleteBtn(p).onclick();
  p.box.storeUnlockFocused = () => true; // an unlock is in flight: the body holds its repaint
  p.box.renderCredentials({ ...liveView, tokens: [tok("sentry-prod"), tok("sentry-added")] });
  assert.ok(!/sentry-added/.test(body.textContent), "held: the old body is still on screen");
  p.box.storeUnlockFocused = () => false;
  cancelBtn(p).onclick();
  assert.ok(/sentry-added/.test(body.textContent), "the new data is painted once the confirmation is gone");
  assert.strictEqual(body.querySelectorAll(".confirm").length, 0);
});

// --- #27: a table is drawn only when it fits, measured from its content ---------------
//
// The browser knows what the fake DOM cannot: how wide a table section's content is. A
// section here reports it the way a browser does: `clientWidth` is its box (the body's
// width), `scrollWidth` is the larger of that and what `p.need()` says the content needs.
// `paints` counts how often the body is replaced.

function fitPage(width, need, opts) {
  const p = livePage(width, opts);
  const body = p.byId["creds-body"];
  p.need = typeof need === "function" ? need : () => need;
  const make = p.doc.createElement;
  p.doc.createElement = (t) => {
    const n = make(t);
    if (t === "section") {
      Object.defineProperty(n, "clientWidth", { get: () => body.clientWidth });
      Object.defineProperty(n, "scrollWidth", { get: () => Math.max(body.clientWidth, p.need(body.clientWidth)) });
    }
    return n;
  };
  p.paints = 0;
  const replace = body.replaceChildren.bind(body);
  body.replaceChildren = (...a) => { p.paints++; return replace(...a); };
  p.needW = () => vm.runInContext("credNeedW", p.box);
  return p;
}

test("a table paint that overflows its section ends in cards, and remembers how much room the table needs", () => {
  const p = fitPage(800, 823);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "cards: the table did not fit");
  assert.strictEqual(p.needW(), 800 + 23 + 2, "the body's width, plus the overflow, plus 2px to spare");
  assert.ok(p.paints <= 2, "at most one extra paint, not a loop: " + p.paints);
  assert.strictEqual(p.paints, 2);
});

test("a table that fits stays a table and learns nothing", () => {
  const p = fitPage(800, 725);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0);
  assert.strictEqual(p.needW(), 0);
  assert.strictEqual(p.paints, 1);
});

test("a width repaint from the cached view uses the need it learned: tables from it up, cards below, no measuring", () => {
  const p = fitPage(800, 823);
  p.box.renderCredentials(liveView);
  p.paints = 0;
  p.resizeTo(824);
  assert.strictEqual(p.shape().tables, 0, "824 is below the learned 825: still cards, nothing repainted");
  assert.strictEqual(p.paints, 0);
  p.resizeTo(825);
  assert.ok(p.shape().tables > 0, "825 draws tables again");
  assert.strictEqual(p.paints, 1, "one paint: it fits, so there is nothing to measure twice");
  p.resizeTo(1400);
  assert.ok(p.shape().tables > 0);
  p.resizeTo(700);
  assert.strictEqual(p.shape().tables, 0, "and cards below it again, as the floor says");
  assert.strictEqual(p.needW(), 825, "the need was kept across the width repaints");
});

test("new data (a new view object) forgets the need, so tables are tried again at the current width", () => {
  const p = fitPage(800, 823);
  p.box.renderCredentials(liveView);
  assert.strictEqual(p.needW(), 825);
  p.need = () => 700; // the long row is gone from the new data
  p.paints = 0;
  p.box.renderCredentials({ ...liveView });
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "tables again: the cache of what did not fit is not kept for other data");
  assert.strictEqual(p.needW(), 0);
  assert.strictEqual(p.paints, 1);
});

test("repainting the same view object keeps the need (a width repaint is not new data)", () => {
  const p = fitPage(800, 823);
  p.box.renderCredentials(liveView);
  p.paints = 0;
  p.box.renderCredentials(liveView);
  assert.strictEqual(p.needW(), 825);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0);
  assert.strictEqual(p.paints, 1, "cards straight away, no table to measure first");
});

test("content that overflows at every width costs one extra paint per call, never a loop", () => {
  const p = fitPage(900, (w) => w + 50);
  for (const w of [900, 1400, 5000, 701]) {
    p.byId["creds-body"].clientWidth = w;
    p.paints = 0;
    p.box.renderCredentials({ ...liveView }); // new data each time: a fresh try
    assert.strictEqual(p.paints, 2, "table, then cards, at " + w);
    assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "cards at " + w);
    assert.strictEqual(p.needW(), w + 52);
  }
  // The last paint learned 753. Dragging back and forth: one try at 900 (a table, then cards,
  // which raises the need to 952), and every later flip is decided by what it learned.
  p.paints = 0;
  for (const w of [900, 400, 900, 400, 900]) p.resizeTo(w);
  assert.strictEqual(p.paints, 2, "one table-then-cards try, then no repaint at all");
  assert.strictEqual(p.needW(), 952);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0);
});

test("a hidden tab (0 wide) is not measured and keeps tables, as before", () => {
  const p = fitPage(0, (w) => w + 50);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0);
  assert.strictEqual(p.needW(), 0, "an overflow read against a 0 wide body means nothing");
  assert.strictEqual(p.paints, 1);
});

test("a modal draws cards without measuring anything", () => {
  const p = fitPage(2000, (w) => w + 50, { asPage: false });
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0);
  assert.strictEqual(p.needW(), 0);
  assert.strictEqual(p.paints, 1);
});

// A window dragged narrower after a table was drawn: the body stays above the 700 floor,
// so the rule alone still says "tables", yet the content no longer fits. Measured in a
// browser (2026-11-06): opened at 1440 and dragged to 1225, the AWS section stuck out 23px
// with Delete 6px past it. The frame that follows a resize measures a table it keeps.

test("a live drag below what a drawn table needs (but above the floor) turns it into cards", () => {
  const p = fitPage(900, 725);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0 && p.needW() === 0, "fits at 900: a table, nothing learned");
  p.paints = 0;
  p.resizeTo(720);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "720 is above the floor but under the 725 the table needs");
  assert.strictEqual(p.needW(), 720 + 5 + 2);
  assert.strictEqual(p.paints, 1, "cards painted straight away, the table is not drawn again to be measured");
  p.resizeTo(726);
  assert.strictEqual(p.shape().tables, 0, "726 is under the learned 727");
  assert.strictEqual(p.paints, 1, "no repaint inside the band");
  p.resizeTo(727);
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "tables again once the body has the room");
  assert.strictEqual(p.paints, 2);
});

test("a live drag that still leaves the table room repaints nothing and learns nothing", () => {
  const p = fitPage(900, 725);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  const kept = body.children.slice();
  p.paints = 0;
  for (const w of [880, 800, 730, 725, 1000]) p.resizeTo(w);
  assert.strictEqual(p.paints, 0);
  assert.ok(sameNodes(body.children, kept), "the same nodes");
  assert.strictEqual(p.needW(), 0);
});

test("a table that no longer fits while a Delete confirmation is open is replaced after Cancel, not before", () => {
  const p = fitPage(900, 725);
  const body = p.byId["creds-body"];
  p.box.renderCredentials(liveView);
  deleteBtn(p).onclick();
  const kept = body.children.slice();
  p.paints = 0;
  p.resizeTo(720);
  assert.ok(sameNodes(body.children, kept), "the question is not wiped");
  assert.strictEqual(body.querySelectorAll(".confirm").length, 1);
  assert.strictEqual(p.paints, 0);
  cancelBtn(p).onclick();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "cards once the question is answered");
  assert.strictEqual(p.needW(), 727);
});

test("a hidden tab is not measured on a resize either", () => {
  const p = fitPage(900, 725);
  p.box.renderCredentials(liveView);
  p.paints = 0;
  p.resizeTo(0, 500); // the body reads 0 wide when the frame runs
  assert.strictEqual(p.paints, 0);
  assert.strictEqual(p.needW(), 0, "an overflow against a 0 wide body means nothing");
  assert.ok(p.shape().tables > 0);
});

test("a modal that is resized is never measured", () => {
  const p = fitPage(500, (w) => w + 50, { asPage: false });
  p.box.renderCredentials(liveView);
  p.paints = 0;
  p.resizeTo(2000);
  p.resizeTo(300);
  assert.strictEqual(p.paints, 0);
  assert.strictEqual(p.needW(), 0);
});

// A repaint held for the unlock field means the NEW data is waiting; credNeedW was
// already forgotten for it. A resize meanwhile must not measure the OLD table on screen
// and hand its need to the new view.
test("a resize while a repaint is held does not learn the old table's width for the new data", () => {
  const p = fitPage(900, 725);
  p.box.renderCredentials(liveView);
  p.box.storeUnlockFocused = () => true; // new data arrives while the unlock field has focus: held
  p.box.renderCredentials({ ...liveView });
  p.paints = 0;
  p.resizeTo(720); // the old table needs 725: it would overflow here
  assert.strictEqual(p.needW(), 0, "nothing learned from the table that is about to be replaced");
  assert.strictEqual(p.paints, 0, "and nothing painted while the field holds");
  p.need = () => 700; // the new data's table is narrower
  p.box.storeUnlockFocused = () => false;
  p.box.credFocusLeft(); // the hold ends: the new view is painted and measured
  assert.ok(p.shape().tables > 0 && p.shape().cards === 0, "the new data fits at 720: tables");
  assert.strictEqual(p.needW(), 0);
});

// font-display: swap (desktop.css): the first table may be drawn in the fallback font and
// Inter then widens it, which no resize reports. The fonts promise asks for one more look.
function fontsPage(width, need) {
  const p = fitPage(width, need);
  const thens = [];
  p.doc.fonts = { ready: { then: (f) => { thens.push(f); } } };
  p.fontsReady = () => thens.slice();
  return p;
}

test("the web font loading re-checks a table that was drawn before it (wired once)", () => {
  const p = fontsPage(750, 725);
  p.box.renderCredentials(liveView);
  p.box.renderCredentials(liveView);
  p.box.renderCredentials({ ...liveView });
  assert.strictEqual(p.fontsReady().length, 1, "asked once, however often it paints");
  assert.ok(p.shape().tables > 0, "fits in the fallback font");
  p.need = () => 760; // Inter is wider
  p.paints = 0;
  p.fontsReady()[0]();
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "the table no longer fits: cards");
  assert.strictEqual(p.needW(), 750 + 10 + 2);
  assert.strictEqual(p.paints, 1);
});

test("the web font loading repaints nothing when the table still fits", () => {
  const p = fontsPage(750, 725);
  p.box.renderCredentials(liveView);
  p.paints = 0;
  p.fontsReady()[0]();
  assert.strictEqual(p.paints, 0);
  assert.strictEqual(p.needW(), 0);
});

test("no document.fonts (an old browser, the fake DOM): painting still works", () => {
  const p = fitPage(750, 725);
  assert.strictEqual(p.doc.fonts, undefined);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0);
});

test("painted while hidden (0 wide, unmeasured), then shown narrower than the table needs: cards", () => {
  const p = fitPage(0, 725);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0 && p.needW() === 0, "hidden: tables, nothing learned");
  p.resizeTo(720);
  assert.ok(p.shape().tables === 0 && p.shape().cards > 0, "shown at 720: the table does not fit");
  assert.strictEqual(p.needW(), 727);
});

// --- the add flows in any host (spec 5.7) ---------------------------------------------------
//
// credTokenAdd, credAppForm, credGitHubChoose and awsOpenAdd take `opts = { host, foot, onCreated,
// onClose }`: they draw into opts.host and opts.foot, never touch the Credentials tab (its body, its
// footers, loadCredentials), and report what they created once, on the way out.

const vmEval = (p, expr) => require("node:vm").runInContext(expr, p.box);
const btnIn = (root, label) => root.querySelectorAll("button").find((b) => b.textContent === label);
const fieldIn = (root, id) => [...root.querySelectorAll("input"), ...root.querySelectorAll("textarea")].find((i) => i.id === id);

// A host and a foot the flow was not born with, and what it reports through them.
function hostOpts() {
  const events = [];
  const opts = {
    host: new Node("div"), foot: new Node("div"),
    onCreated: (names, kind) => events.push(["created", [...names], kind]),
    onClose: () => events.push(["close"]),
  };
  return { opts, events };
}

// What the Credentials tab shows for the footers: unchanged by a flow that is not in the tab.
const tabFooters = (p) => TAB_FOOT_IDS.map((id) => p.byId[id].hidden);

const storeOK = { initialized: true, locked: false, platform: "linux" };
const sentryTpl = { id: "sentry", provider: "sentry", label: "Sentry", group: "tokens", values: ["Auth token"], fields: [{ key: "region", label: "Region", kind: "select", options: [{ value: "us", label: "US" }, { value: "eu", label: "EU" }] }] };
const ghPatTpl = { id: "github-pat", provider: "github", label: "GitHub personal access token", group: "github", values: ["Personal access token"], fields: [] };

// The server as the token and App flows meet it.
function credReply({ store = storeOK, names = ["sentry-eu-prod"], templates = [sentryTpl] } = {}) {
  return (path) => {
    if (path === "/api/credentials") return { store, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] };
    if (path === "/api/credentials/templates") return { templates };
    if (path === "/api/credentials/tokens/from-template") return { names };
    return {};
  };
}

test("token add calls onCreated with the server's names", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply({ names: ["sentry-eu-prod", "sentry-eu-prod-2"] });
  const before = tabFooters(p);
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.deepStrictEqual(p.calls.map((c) => c.path), ["/api/credentials", "/api/credentials/templates"], "credView is primed first (the store state, the taken names), then the providers");
  assert.ok(opts.host.textContent.includes("Add service token"), "the flow drew itself into opts.host");
  assert.strictEqual(p.byId["creds-body"].children.length, 0, "and left the Credentials tab's body alone");
  assert.deepStrictEqual(opts.foot.querySelectorAll("button").map((b) => b.textContent), ["Cancel", "Save"], "its buttons are in opts.foot");
  fieldIn(opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const post = p.calls.find((c) => c.method === "POST");
  assert.strictEqual(post.path, "/api/credentials/tokens/from-template");
  assert.strictEqual(post.body.name, "sentry-prod");
  assert.deepStrictEqual(events, [["created", ["sentry-eu-prod", "sentry-eu-prod-2"], "token"], ["close"]], "the server's names, not the typed one, then close");
  assert.strictEqual(p.box.reloaded, 0, "no loadCredentials from a flow outside the tab");
  assert.deepStrictEqual(tabFooters(p), before, "the tab footers were not touched");
  assert.strictEqual(p.box.credState().form, null, "the singleton is reset");
});

test("token add from a Library entry: opens on its form with no tiles, and saves with entry and no template", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply({ names: ["sentry-2"] });
  // The entry's token_form: a tile-shaped form with no tile id of its own.
  const form = { id: "", provider: "x", label: "Sentry", group: "tokens", values: ["Auth token"], fields: [
    { key: "region", label: "Region", kind: "select", options: [{ value: "us", label: "US" }, { value: "self", label: "Self-hosted" }] },
    { key: "url", label: "Self-hosted URL", kind: "url", when: { key: "region", values: ["self"] } },
  ] };
  opts.entry = { name: "sentry", form };
  await p.box.credTokenAdd(null, undefined, opts);
  assert.deepStrictEqual(p.calls.map((c) => c.path), ["/api/credentials"], "the providers are not loaded: the entry has the form");
  assert.ok(opts.host.textContent.includes("Sentry token"), "the form is the entry's");
  assert.ok(!opts.host.textContent.includes("Provider"), "no tiles to choose from");
  assert.strictEqual(fieldIn(opts.host, "ct-sentry-name").value, "sentry", "the name starts from the entry's");
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const post = p.calls.find((c) => c.method === "POST");
  assert.strictEqual(post.path, "/api/credentials/tokens/from-template");
  assert.strictEqual(post.body.entry, "sentry");
  assert.ok(!("template" in post.body));
  assert.deepStrictEqual(post.body.fields, { region: "us" }, "the url waits for Self-hosted");
  assert.deepStrictEqual(events, [["created", ["sentry-2"], "token"], ["close"]]);
});

test("token add: Cancel closes without reporting, and the singleton is reset", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  btnIn(opts.foot, "Cancel").onclick();
  await settle();
  assert.deepStrictEqual(events, [["close"]]);
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(p.box.credState().form, null);
  assert.deepStrictEqual(p.calls.filter((c) => c.method === "POST"), []);
});

test("token add: a refused save keeps the flow open and reports nothing", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  fieldIn(opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  p.box.apiFail = Object.assign(new Error("that name is reserved"), { status: 400 });
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(events, []);
  assert.ok(opts.host.textContent.includes("that name is reserved"), "the refusal shows in the host");
  assert.strictEqual(btnIn(opts.foot, "Save").disabled, false, "and Save can be pressed again");
  assert.notStrictEqual(p.box.credState().form, null);
});

test("token add with no store: the host shows today's create-the-store step, and Save says why it cannot", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  let made = false;
  const store = () => ({ initialized: made, locked: false, platform: "darwin", passphrase_mode: false });
  const base = credReply();
  p.box.reply = (path) => {
    if (path === "/api/store/init") { made = true; return {}; }
    if (path === "/api/credentials") return { ...base(path), store: store() };
    return base(path);
  };
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.ok(opts.host.querySelector(".storecreate"), "the inline store step is in opts.host");
  assert.strictEqual(fieldIn(opts.host, "ct-sentry-v0"), undefined, "no value field before the store exists");
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.ok(opts.host.textContent.includes("Create the encrypted store first. The value is stored in it."));
  assert.deepStrictEqual(events, []);
  btnIn(opts.host, "Create the encrypted store").onclick();
  await settle();
  assert.ok(p.calls.some((c) => c.path === "/api/store/init" && c.method === "POST"));
  assert.ok(fieldIn(opts.host, "ct-sentry-v0"), "once it exists the value field takes its place");
  assert.strictEqual(opts.host.querySelector(".storecreate"), null);
});

test("token add with a locked store does not stop to unlock it", async () => {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = credReply({ store: { initialized: true, locked: true, platform: "linux" } });
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.ok(fieldIn(opts.host, "ct-sentry-v0"), "the value field is there while the store is locked");
  assert.strictEqual(opts.host.querySelector(".storecreate"), null);
});

test("token add: providers that cannot load are said in the host, not in the tab's error line", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = (path) => { if (path === "/api/credentials/templates") throw new Error("boom"); return credReply()(path); };
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.ok(opts.host.textContent.includes("Could not load the token providers"));
  assert.strictEqual(p.byId["creds-err"].textContent, "");
  assert.deepStrictEqual(events, []);
  assert.strictEqual(p.box.credState().form, null);
});

test("GitHub App add calls onCreated with the typed name", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  const before = tabFooters(p);
  await p.box.credAppForm(null, opts);
  assert.ok(p.calls.some((c) => c.path === "/api/credentials"), "credView is primed before the form paints");
  assert.ok(opts.host.textContent.includes("Add GitHub App"));
  assert.strictEqual(p.byId["creds-body"].children.length, 0);
  fieldIn(opts.host, "cga-name").value = "  my-bot ";
  fieldIn(opts.host, "cga-cid").value = "Iv1.abc";
  fieldIn(opts.host, "cga-key").value = "-----BEGIN PRIVATE KEY-----";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const post = p.calls.find((c) => c.method === "POST");
  assert.strictEqual(post.path, "/api/credentials/github-apps");
  assert.strictEqual(post.body.app.name, "my-bot");
  assert.deepStrictEqual(events, [["created", ["my-bot"], "app"], ["close"]], "the trimmed typed name");
  assert.strictEqual(p.box.reloaded, 0);
  assert.deepStrictEqual(tabFooters(p), before);
  assert.strictEqual(p.box.credState().form, null);
});

test("GitHub App add with no store shows the store step in the host", async () => {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = credReply({ store: { initialized: false, locked: false, platform: "darwin", passphrase_mode: false } });
  await p.box.credAppForm(null, opts);
  assert.ok(opts.host.querySelector(".storecreate"));
  assert.strictEqual(fieldIn(opts.host, "cga-key"), undefined);
});

test("GitHub choose passes opts to the route picked: a token reports the server's names, an App the typed name", async () => {
  for (const route of ["token", "app"]) {
    const p = page({ tab: true });
    const { opts, events } = hostOpts();
    p.box.reply = credReply({ names: ["gh-pat"], templates: [sentryTpl, ghPatTpl] });
    p.box.credGitHubChoose(opts);
    assert.ok(opts.host.textContent.includes("How should the agent reach GitHub?"), "the choice is drawn in opts.host");
    assert.strictEqual(btnIn(opts.foot, "Save").disabled, true, "nothing to save until a route is chosen");
    const tiles = opts.host.querySelectorAll("button.tile");
    assert.strictEqual(tiles.length, 2);
    const tile = tiles.find((t) => (route === "token" ? /token/i : /App/).test(t.textContent));
    assert.ok(tile, "a tile for the " + route + " route");
    tile.onclick();
    await settle();
    assert.strictEqual(btnIn(opts.foot, "Save").disabled, false, "the form's own Save is live again");
    if (route === "token") {
      fieldIn(opts.host, "ct-github-pat-name").value = "gh-pat";
      fieldIn(opts.host, "ct-github-pat-v0").value = "ghp_abc";
    } else {
      fieldIn(opts.host, "cga-name").value = "my-bot";
      fieldIn(opts.host, "cga-cid").value = "Iv1.abc";
      fieldIn(opts.host, "cga-key").value = "-----BEGIN PRIVATE KEY-----";
    }
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.deepStrictEqual(events, [["created", route === "token" ? ["gh-pat"] : ["my-bot"], route], ["close"]], route);
    assert.strictEqual(p.box.reloaded, 0);
  }
});

// AWS: two host profiles that carry their own role, so a row needs only a Check.
const awsHostProfiles = [
  { name: "acme-dev", kind: "assume-role", role_arn: "arn:aws:iam::111111111111:role/agentbox-dev", source_profile: "base", region: "eu-west-1", selectable: true },
  { name: "acme-ops", kind: "assume-role", role_arn: "arn:aws:iam::222222222222:role/agentbox-ops", source_profile: "base", region: "eu-west-1", selectable: true },
];
function awsReply(post) {
  return (path, opt) => {
    if (path === "/api/credentials/aws/host-profiles") return { profiles: awsHostProfiles };
    if (path === "/api/credentials/aws/check") return { assume: "ok", verdict: "read_only" };
    if (path === "/api/credentials/aws" && post) return post(JSON.parse(opt.body).connection);
    return {};
  };
}
// Opens the add view in `opts` and ticks the named host profiles.
async function awsTick(p, opts, ...names) {
  p.box.awsOpenAdd(opts);
  await settle();
  const ticks = opts.host.querySelectorAll("input").filter((i) => i.type === "checkbox");
  awsHostProfiles.forEach((hp, i) => { if (names.includes(hp.name)) { ticks[i].checked = true; ticks[i].onchange(); } });
}
// ... and checks them all.
async function awsReady(p, opts, ...names) {
  await awsTick(p, opts, ...names);
  btnIn(opts.foot, "Check all").onclick();
  await settle();
}

test("AWS add in a custom host calls onCreated with every saved connection name", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = awsReply();
  const before = tabFooters(p);
  await awsReady(p, opts, "acme-dev", "acme-ops");
  assert.ok(opts.host.textContent.includes("Add AWS accounts"), "the flow drew itself into opts.host");
  assert.strictEqual(p.byId["creds-body"].children.length, 0, "and left the Credentials tab's body alone");
  assert.deepStrictEqual(opts.foot.querySelectorAll("button").map((b) => b.textContent), ["Check all", "Cancel", "Save all"], "its buttons are in opts.foot");
  assert.deepStrictEqual(tabFooters(p), before, "the tab footers are not shown for it");
  assert.strictEqual(btnIn(opts.foot, "Save all").disabled, false, "both rows passed the check");
  assert.ok(opts.foot.textContent.includes("2 of 2 ready to save."), "the footer note is in opts.foot");
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.deepStrictEqual(p.calls.filter((c) => c.path === "/api/credentials/aws").map((c) => c.body.connection.name), ["acme-dev", "acme-ops"]);
  assert.deepStrictEqual(events, [["created", ["acme-dev", "acme-ops"], "aws"], ["close"]], "every saved name, once, then close");
  assert.strictEqual(p.box.reloaded, 0, "no loadCredentials from a flow outside the tab");
  assert.deepStrictEqual(tabFooters(p), before);
  assert.strictEqual(vmEval(p, "awsFlow"), null, "the singleton is reset");
});

test("AWS add: Cancel or the crumb after a partial save reports what was saved, once", async () => {
  for (const how of ["Cancel", "crumb"]) {
    const p = page({ tab: true });
    const { opts, events } = hostOpts();
    p.box.reply = awsReply((conn) => { if (conn.name === "acme-ops") throw Object.assign(new Error("A connection with this name already exists."), { status: 409, code: "exists" }); return {}; });
    await awsReady(p, opts, "acme-dev", "acme-ops");
    btnIn(opts.foot, "Save all").onclick();
    await settle();
    assert.deepStrictEqual(events, [], how + ": still open while a row needs attention");
    assert.ok(opts.host.textContent.includes("Saved 1 connection. The rest need attention."));
    if (how === "Cancel") btnIn(opts.foot, "Cancel").onclick(); else opts.host.querySelector("a.lnk").onclick();
    await settle();
    assert.deepStrictEqual(events, [["created", ["acme-dev"], "aws"], ["close"]], how);
    assert.strictEqual(p.box.reloaded, 0);
    assert.strictEqual(vmEval(p, "awsFlow"), null);
  }
});

test("AWS add: Cancel with nothing saved only closes", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = awsReply();
  await awsReady(p, opts, "acme-dev");
  btnIn(opts.foot, "Cancel").onclick();
  await settle();
  assert.deepStrictEqual(events, [["close"]]);
  assert.deepStrictEqual(p.calls.filter((c) => c.path === "/api/credentials/aws"), []);
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(vmEval(p, "awsFlow"), null);
});

test("AWS add: leaving while a save is in flight waits for it, so the name is not lost", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  let release;
  p.box.reply = awsReply(() => new Promise((r) => { release = () => r({}); }));
  await awsReady(p, opts, "acme-dev");
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.strictEqual(btnIn(opts.foot, "Cancel").disabled, true, "Cancel is off while it saves");
  opts.host.querySelector("a.lnk").onclick();
  await settle();
  assert.deepStrictEqual(events, [], "the crumb does not leave mid-save");
  release();
  await settle();
  assert.deepStrictEqual(events, [["created", ["acme-dev"], "aws"], ["close"]]);
});

test("token add in a host: leaving while the save is in flight waits for it, and the crumb and Cancel are held", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  let release;
  const base = credReply();
  p.box.reply = (path) => (path === "/api/credentials/tokens/from-template" ? new Promise((r) => { release = () => r({ names: ["sentry-prod"] }); }) : base(path));
  await p.box.credTokenAdd(null, "sentry", opts);
  fieldIn(opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(btnIn(opts.foot, "Cancel").disabled, true, "Cancel is off while it saves");
  btnIn(opts.foot, "Cancel").onclick();
  opts.host.querySelector("a.lnk").onclick();
  await settle();
  assert.deepStrictEqual(events, [], "neither way out leaves mid-save");
  release();
  await settle();
  assert.deepStrictEqual(events, [["created", ["sentry-prod"], "token"], ["close"]]);
});

test("a host that goes away mid-save (credFlowDrop) hears nothing, and a newer flow is not closed by the late answer", async () => {
  const p = page({ tab: true });
  const first = hostOpts(), second = hostOpts();
  let release;
  const base = credReply();
  p.box.reply = (path) => (path === "/api/credentials/tokens/from-template" ? new Promise((r) => { release = () => r({ names: ["sentry-prod"] }); }) : base(path));
  await p.box.credTokenAdd(null, "sentry", first.opts);
  fieldIn(first.opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(first.opts.host, "ct-sentry-v0").value = "tok-123";
  btnIn(first.opts.foot, "Save").onclick();
  await settle();
  p.box.credFlowDrop();
  p.box.reply = base;
  await p.box.credAppForm(null, second.opts);
  release();
  await settle();
  assert.deepStrictEqual(first.events, []);
  assert.deepStrictEqual(second.events, [], "the second flow was not told, or closed");
  assert.notStrictEqual(p.box.credState().form, null, "the second flow is still open");
  assert.ok(second.opts.host.textContent.includes("Add GitHub App"));
});

test("a flow that was still waiting for the server when its host went away opens nothing", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  let release;
  p.box.reply = (path) => (path === "/api/credentials" ? new Promise((r) => { release = () => r({ store: storeOK }); }) : credReply()(path));
  const started = p.box.credTokenAdd(null, "sentry", opts);
  await settle();
  p.box.credFlowDrop();
  release();
  await started;
  assert.strictEqual(opts.host.children.length, 0, "nothing was drawn into the closed host");
  assert.strictEqual(p.box.credState().form, null);
  assert.deepStrictEqual(events, []);
});

test("loadCredentials re-shows the tab's Add / Edit footer for a view in the tab, and leaves a view in a host alone", async () => {
  const view = { store: storeOK, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] };
  const p = page({ tab: true });
  p.box.reply = (path) => (path === "/api/credentials" ? view : awsReply()(path));
  const { opts } = hostOpts();
  await awsReady(p, opts, "acme-dev");
  const before = tabFooters(p);
  await p.box.realLoadCredentials();
  assert.deepStrictEqual(tabFooters(p), before, "a drawer's view does not turn the tab's AWS footer on");
  p.box.credFlowDrop();
  p.box.awsOpenAdd();
  await settle();
  p.byId["foot-creds-add"].hidden = true; // selecting the tab hides every footer
  p.byId["foot-creds"].hidden = false;
  await p.box.realLoadCredentials();
  assert.strictEqual(p.byId["foot-creds-add"].hidden, false, "a view in the tab gets its footer back");
});

test("a flow in a host drops a tab flow left open, so the two never share one set of footers", async () => {
  const p = page({ tab: true });
  p.box.reply = awsReply();
  p.box.awsOpenAdd();
  await settle();
  assert.strictEqual(p.byId["foot-creds-add"].hidden, false, "the tab's AWS footer is up");
  const { opts } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.strictEqual(vmEval(p, "awsFlow"), null);
  // Its Add footer is gone. The list footer is not put on show: this ran on another tab (the Profiles page), and
  // selecting Credentials again shows it and reloads the list.
  assert.deepStrictEqual(tabFooters(p), [true, true, true]);
  assert.ok(opts.host.textContent.includes("Add service token"), "and the flow went on in its host");
});

test("credFlowDrop forgets a flow in a host without reporting anything (the drawer closed itself)", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = awsReply();
  await awsReady(p, opts, "acme-dev");
  p.box.credFlowDrop();
  assert.strictEqual(vmEval(p, "awsFlow"), null);
  assert.deepStrictEqual(events, []);
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.deepStrictEqual(p.calls.filter((c) => c.path === "/api/credentials/aws"), [], "a stale button does nothing");
  p.box.reply = credReply();
  await p.box.credAppForm(null, opts);
  p.box.credFlowDrop();
  assert.strictEqual(p.box.credState().form, null);
  assert.deepStrictEqual(events, []);
});

test("a flow open in a host does not stop the Credentials tab painting its list", async () => {
  const p = livePage(900, { tab: true });
  const { opts } = hostOpts();
  p.box.reply = awsReply();
  await awsReady(p, opts, "acme-dev");
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0, "the tab painted its list beside the AWS view in the host");
  p.box.credFlowDrop();
  p.byId["creds-body"].replaceChildren();
  p.box.reply = credReply();
  await p.box.credAppForm(null, hostOpts().opts);
  p.box.renderCredentials(liveView);
  assert.ok(p.shape().tables > 0, "an App form in a host does not hold it either");
  // A view open in the tab still does (the existing rule).
  p.box.credFlowDrop();
  p.byId["creds-body"].replaceChildren();
  p.box.reply = credReply();
  await p.box.credAppForm(null);
  const form = p.byId["creds-body"].children.slice();
  p.box.renderCredentials(liveView);
  assert.deepStrictEqual(p.byId["creds-body"].children, form, "the tab's own form keeps the body");
});

// Without opts the flows are what they were: the tab's body, the tab's footers, loadCredentials on the way out.
test("without opts the Credentials tab behaves as before: AWS add", async () => {
  const p = page({ tab: true });
  p.box.reply = awsReply();
  p.box.awsOpenAdd();
  await settle();
  assert.ok(p.byId["creds-body"].textContent.includes("Add AWS accounts"));
  assert.deepStrictEqual(tabFooters(p), [true, false, true], "the AWS footer replaces the list footer");
  assert.strictEqual(p.byId["aws-save"].textContent, "Save all");
  // On the desktop layout (this page has no mobileActive, the phone's switch) a button that cannot act yet is
  // aria-disabled with its reason as the title, not disabled (disabled-reason.test.js has the rest, and the phone).
  assert.strictEqual(p.byId["aws-save"].getAttribute("aria-disabled"), "true");
  assert.strictEqual(p.byId["aws-save"].getAttribute("title"), "Nothing ready to save yet");
  assert.strictEqual(p.byId["aws-save"].disabled, false);
  assert.ok(p.byId["aws-foot-note"].textContent === "" || /ready to save/.test(p.byId["aws-foot-note"].textContent));
  p.byId["aws-cancel"].onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 1, "leaving reloads the list");
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
  assert.strictEqual(vmEval(p, "awsFlow"), null);
});

test("without opts the Credentials tab behaves as before: token add", async () => {
  const p = page({ tab: true });
  p.box.reply = credReply();
  vmEval(p, "credView = " + JSON.stringify({ store: storeOK, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] })); // what loadCredentials left behind
  await p.box.credTokenAdd(null, "sentry");
  assert.ok(p.byId["creds-body"].textContent.includes("Add service token"));
  assert.deepStrictEqual(tabFooters(p), [true, true, false], "the form footer replaces the list footer");
  assert.strictEqual(p.byId["cred-form-save"].textContent, "Save");
  fieldIn(p.byId["creds-body"], "ct-sentry-name").value = "sentry-prod";
  fieldIn(p.byId["creds-body"], "ct-sentry-v0").value = "tok-123";
  p.byId["cred-form-save"].onclick();
  await settle();
  assert.strictEqual(p.calls.filter((c) => c.method === "POST").length, 1);
  assert.strictEqual(p.box.reloaded, 1, "a saved token reloads the list");
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
  assert.strictEqual(p.box.credState().form, null);
});

test("without opts the Credentials tab behaves as before: GitHub choose, then an App", async () => {
  const p = page({ tab: true });
  p.box.reply = credReply();
  vmEval(p, "credView = " + JSON.stringify({ store: storeOK, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] })); // what loadCredentials left behind
  p.box.credGitHubChoose();
  assert.ok(p.byId["creds-body"].textContent.includes("How should the agent reach GitHub?"));
  assert.strictEqual(p.byId["cred-form-save"].disabled, true);
  p.byId["creds-body"].querySelectorAll("button.tile").find((t) => /App/.test(t.textContent)).onclick();
  assert.strictEqual(p.byId["cred-form-save"].disabled, false);
  fieldIn(p.byId["creds-body"], "cga-name").value = "my-bot";
  fieldIn(p.byId["creds-body"], "cga-cid").value = "Iv1.abc";
  fieldIn(p.byId["creds-body"], "cga-key").value = "-----BEGIN PRIVATE KEY-----";
  p.byId["cred-form-save"].onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 1);
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
});

test("without opts the Cancel button and the crumb leave a token form for the list", async () => {
  const p = page({ tab: true });
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry");
  p.byId["cred-form-cancel"].onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 1);
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
});

// --- fix round 1: the tab stays as it was, host controls end their own flow only ----------------

// A token save that waits for the test to answer it: { p, opts, events, release, openForm() }.
async function pendingTokenSave(p, opts) {
  let release;
  const base = credReply();
  p.box.reply = (path) => (path === "/api/credentials/tokens/from-template" ? new Promise((r) => { release = () => r({ names: ["sentry-prod"] }); }) : base(path));
  await p.box.credTokenAdd(null, "sentry", opts);
  fieldIn(opts ? opts.host : p.byId["creds-body"], "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts ? opts.host : p.byId["creds-body"], "ct-sentry-v0").value = "tok-123";
  return () => release();
}

test("tab: Cancel pressed while a token saves reloads, and the save finishing reloads again (the new item shows)", async () => {
  const p = page({ tab: true });
  vmEval(p, "credView = " + JSON.stringify({ store: storeOK, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] }));
  const release = await pendingTokenSave(p, null);
  p.byId["cred-form-save"].onclick();
  await settle();
  p.byId["cred-form-cancel"].onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 1, "Cancel left for the list");
  release();
  await settle();
  assert.strictEqual(p.box.reloaded, 2, "and the save finishing reloads the list once more, so it holds the new token");
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
});

test("a host's Cancel, Save and crumb left over after its flow was dropped do nothing", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  fieldIn(opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  const cancel = btnIn(opts.foot, "Cancel"), save = btnIn(opts.foot, "Save"), crumb = opts.host.querySelector("a.lnk");
  p.box.credFlowDrop();
  cancel.onclick(); save.onclick(); crumb.onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 0, "no tab exit, no loadCredentials");
  assert.deepStrictEqual(events, []);
  assert.deepStrictEqual(p.calls.filter((c) => c.method === "POST"), [], "and nothing is saved");
  assert.deepStrictEqual(tabFooters(p), [false, true, true]);
  // ... nor do they end a newer flow that is open by now
  const second = hostOpts();
  await p.box.credAppForm(null, second.opts);
  cancel.onclick(); save.onclick(); crumb.onclick();
  await settle();
  assert.deepStrictEqual(second.events, []);
  assert.notStrictEqual(p.box.credState().form, null, "the newer flow is still open");
  assert.strictEqual(p.box.reloaded, 0);
});

test("a host's Cancel left over after a normal exit does nothing more", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  const cancel = btnIn(opts.foot, "Cancel");
  cancel.onclick();
  await settle();
  cancel.onclick();
  await settle();
  assert.deepStrictEqual(events, [["close"]], "closed once");
  assert.strictEqual(p.box.reloaded, 0);
});

test("an AWS host's Cancel, Check all, Save all and crumb left over after a drop do nothing, to it or to a newer flow", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = awsReply();
  await awsReady(p, opts, "acme-dev");
  const old = ["Cancel", "Check all", "Save all"].map((l) => btnIn(opts.foot, l)).concat(opts.host.querySelector("a.lnk"));
  p.box.credFlowDrop();
  const before = p.calls.length;
  old.forEach((b) => b.onclick());
  await settle();
  assert.strictEqual(p.calls.length, before, "no request");
  assert.strictEqual(p.box.reloaded, 0);
  assert.deepStrictEqual(events, []);
  const second = hostOpts();
  await awsTick(p, second.opts, "acme-ops"); // ticked, not yet checked: a stray Check all would show
  const calls = p.calls.length;
  old.forEach((b) => b.onclick());
  await settle();
  assert.strictEqual(p.calls.length, calls, "the newer flow was not checked, saved or closed by them");
  assert.deepStrictEqual(second.events, []);
  assert.notStrictEqual(vmEval(p, "awsFlow"), null);
  assert.strictEqual(p.box.reloaded, 0);
});

test("the Cancel of a host's start error closes once, and a second click does nothing", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = (path) => { if (path === "/api/credentials/templates") throw new Error("boom"); return credReply()(path); };
  await p.box.credTokenAdd(null, "sentry", opts);
  const cancel = btnIn(opts.foot, "Cancel");
  cancel.onclick();
  cancel.onclick();
  assert.deepStrictEqual(events, [["close"]]);
});

test("onClose runs even when onCreated throws, and the error still surfaces (token and AWS)", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  opts.onCreated = () => { throw new Error("consumer broke"); };
  const release = await pendingTokenSave(p, opts);
  const run = btnIn(opts.foot, "Save").onclick();
  await settle();
  release();
  await assert.rejects(run, /consumer broke/);
  assert.deepStrictEqual(events, [["close"]], "closed all the same");
  assert.strictEqual(p.box.credState().form, null, "and the flow was reset");
  assert.strictEqual(p.box.reloaded, 0);

  const q = page({ tab: true });
  const a = hostOpts();
  a.opts.onCreated = () => { throw new Error("consumer broke"); };
  q.box.reply = awsReply();
  await awsReady(q, a.opts, "acme-dev");
  const saved = btnIn(a.opts.foot, "Save all").onclick();
  await assert.rejects(saved, /consumer broke/);
  assert.deepStrictEqual(a.events, [["close"]]);
  assert.strictEqual(vmEval(q, "awsFlow"), null);
});

test("a host flow whose credentials read failed says so, instead of offering to create a store that may exist", async () => {
  for (const start of ["token", "app"]) {
    const p = page({ tab: true });
    const { opts, events } = hostOpts();
    p.box.reply = (path) => { if (path === "/api/credentials") throw new Error("down"); return credReply()(path); };
    if (start === "token") await p.box.credTokenAdd(null, "sentry", opts); else await p.box.credAppForm(null, opts);
    assert.ok(opts.host.textContent.includes("Could not read the credentials"), start + ": the sentence is in the host");
    assert.strictEqual(opts.host.querySelector(".storecreate"), null, start + ": no create-the-store step");
    assert.strictEqual(p.box.credState().form, null, start + ": no form opened");
    assert.deepStrictEqual(btnLabels(opts.foot), ["Cancel"]);
    btnIn(opts.foot, "Cancel").onclick();
    assert.deepStrictEqual(events, [["close"]], start);
  }
});

const btnLabels = (root) => root.querySelectorAll("button").map((b) => b.textContent);

test("credRefreshView answers whether the read worked, and keeps the last view when it did not", async () => {
  const p = page();
  p.box.reply = credReply();
  assert.strictEqual(await p.box.credRefreshView(), true);
  const view = p.box.credState().view;
  assert.ok(view);
  p.box.apiFail = new Error("down");
  assert.strictEqual(await p.box.credRefreshView(), false);
  assert.strictEqual(p.box.credState().view, view);
});

test("credFlowBusy is true while a flow in a host saves, and only then", async () => {
  const p = page({ tab: true });
  assert.strictEqual(p.box.credFlowBusy(), false, "nothing open");
  // an AWS visit
  const { opts } = hostOpts();
  let release;
  p.box.reply = awsReply(() => new Promise((r) => { release = () => r({}); }));
  await awsReady(p, opts, "acme-dev");
  assert.strictEqual(p.box.credFlowBusy(), false, "open, not saving");
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.strictEqual(p.box.credFlowBusy(), true, "saving");
  release();
  await settle();
  assert.strictEqual(p.box.credFlowBusy(), false, "closed");
  // a form in a host
  const second = hostOpts();
  const answer = await pendingTokenSave(p, second.opts);
  assert.strictEqual(p.box.credFlowBusy(), false);
  btnIn(second.opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(p.box.credFlowBusy(), true);
  answer();
  await settle();
  assert.strictEqual(p.box.credFlowBusy(), false);
  // a form in the tab is not the host's business
  p.box.credFlowDrop();
  vmEval(p, "credView = " + JSON.stringify({ store: storeOK, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] }));
  const tabAnswer = await pendingTokenSave(p, null);
  p.byId["cred-form-save"].onclick();
  await settle();
  assert.strictEqual(p.box.credFlowBusy(), false, "a save in the tab does not count");
  tabAnswer();
  await settle();
});

// --- Task 15: what the drawer needs from the flows: a label for the primary button, and a way to end the open flow ---------

test("opts.saveLabel names the primary button of a flow in a host; without it the labels are as before", async () => {
  // AWS: the label survives every repaint of the footer (ticking a row repaints it).
  const p = page({ tab: true });
  const a = hostOpts();
  a.opts.saveLabel = "Save all and add";
  p.box.reply = awsReply();
  await awsTick(p, a.opts, "acme-dev");
  assert.deepStrictEqual(btnLabels(a.opts.foot), ["Check all", "Cancel", "Save all and add"]);
  btnIn(a.opts.foot, "Check all").onclick();
  await settle();
  assert.deepStrictEqual(btnLabels(a.opts.foot), ["Check all", "Cancel", "Save all and add"], "still, after a check");
  p.box.credFlowDrop();
  const plain = hostOpts();
  await awsTick(p, plain.opts, "acme-dev");
  assert.deepStrictEqual(btnLabels(plain.opts.foot), ["Check all", "Cancel", "Save all"], "no label given: the tab's own");
  p.box.credFlowDrop();
  // A form: the token form, the GitHub choice and the App form.
  const tokenHost = hostOpts();
  tokenHost.opts.saveLabel = "Save and add";
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", tokenHost.opts);
  assert.deepStrictEqual(btnLabels(tokenHost.opts.foot), ["Cancel", "Save and add"]);
  p.box.credFlowDrop();
  const gh = hostOpts();
  gh.opts.saveLabel = "Save and add";
  p.box.credGitHubChoose(gh.opts);
  assert.deepStrictEqual(btnLabels(gh.opts.foot), ["Cancel", "Save and add"], "the choice");
  gh.opts.host.querySelectorAll("button").find((b) => /GitHub App/.test(b.textContent)).onclick();
  await settle();
  assert.ok(gh.opts.host.textContent.includes("Add GitHub App"));
  assert.deepStrictEqual(btnLabels(gh.opts.foot), ["Cancel", "Save and add"], "the route it moved on to keeps the label");
  p.box.credFlowDrop();
  const none = hostOpts();
  await p.box.credTokenAdd(null, "sentry", none.opts);
  assert.deepStrictEqual(btnLabels(none.opts.foot), ["Cancel", "Save"], "no label given: today's");
});

test("credFlowCancel ends the open flow in a host the way its Cancel does: names saved so far are reported, then it closes", async () => {
  const p = page({ tab: true });
  assert.strictEqual(p.box.credFlowCancel({}), false, "nothing is open");
  const { opts, events } = hostOpts();
  p.box.reply = awsReply((conn) => { if (conn.name === "acme-ops") throw Object.assign(new Error("A connection with this name already exists."), { status: 409, code: "exists" }); return {}; });
  await awsReady(p, opts, "acme-dev", "acme-ops");
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.deepStrictEqual(events, [], "still open: one row needs attention");
  const other = hostOpts();
  assert.strictEqual(p.box.credFlowCancel(other.opts), false, "another host's flow is not ended by this one's close");
  assert.deepStrictEqual(events, []);
  await p.box.credFlowCancel(opts);
  assert.deepStrictEqual(events, [["created", ["acme-dev"], "aws"], ["close"]], "one visit, saved 1 of 2: reported, then closed");
  assert.strictEqual(vmEval(p, "awsFlow"), null);
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(p.box.credFlowCancel(opts), false, "and nothing is left to end");
});

test("credFlowCancel on a form: closes without reporting, and the GitHub choice and its route are one flow", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.ok(p.box.credFlowCancel(opts));
  assert.deepStrictEqual(events, [["close"]]);
  assert.strictEqual(p.box.credState().form, null);
  const gh = hostOpts();
  p.box.credGitHubChoose(gh.opts);
  gh.opts.host.querySelectorAll("button").find((b) => /GitHub App/.test(b.textContent)).onclick();
  await settle();
  assert.ok(p.box.credFlowCancel(gh.opts));
  assert.deepStrictEqual(gh.events, [["close"]], "closed once, from the route it had moved on to");
  assert.strictEqual(p.box.credState().form, null);
});

test("credFlowCancel refuses while a flow in a host saves, so the name being saved is reported when the answer is in", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  let release;
  p.box.reply = awsReply(() => new Promise((r) => { release = () => r({}); }));
  await awsReady(p, opts, "acme-dev");
  btnIn(opts.foot, "Save all").onclick();
  await settle();
  assert.strictEqual(p.box.credFlowCancel(opts), false, "busy: it did not end the flow");
  assert.deepStrictEqual(events, []);
  release();
  await settle();
  assert.deepStrictEqual(events, [["created", ["acme-dev"], "aws"], ["close"]], "the save ended it by itself, and reported");
});

// --- Task 15 gate fix (R67): a framed host (opts.head) draws the drawer's header band, form, and foot the way the mockup does ----

// A host with a header of its own as well: the crumb and the intro go in `head`, the form in `host`, and a refused Save is said in `foot`.
function framedOpts() {
  const events = [];
  const opts = {
    head: new Node("div"), host: new Node("div"), foot: new Node("div"),
    onCreated: (names, kind) => events.push(["created", [...names], kind]),
    onClose: () => events.push(["close"]),
    onIdle: () => events.push(["idle"]),
  };
  return { opts, events };
}
const TOKEN_INTRO = "The agent can read this token. It is long-lived and is not revoked when the session ends.";
const crumbParts = (head) => head.querySelector("div.crumb").children.map((c) => c.textContent);
const checkReply = (path, opt) => (path === "/api/credentials/aws/check" ? { assume: "ok", verdict: "none_found", actions: [] } : awsReply()(path, opt));

test("framed AWS add: the crumb and intro are the header, the form stays in the host, and the tick line says the rows join the profile", async () => {
  const p = page({ tab: true });
  const { opts } = framedOpts();
  p.box.reply = awsReply();
  p.box.awsOpenAdd(opts);
  await settle();
  assert.deepStrictEqual(crumbParts(opts.head), ["Credentials", " › AWS", "Add AWS accounts"]);
  assert.strictEqual(opts.head.querySelector("p.intro").textContent, "The agent never gets these profiles. It gets 15-minute credentials for the role you choose below.");
  assert.strictEqual(opts.host.querySelector("div.crumb"), null, "not in the body that scrolls");
  assert.strictEqual(opts.host.querySelector("p.intro"), null);
  const tick = opts.host.querySelectorAll("p.hint").find((h) => h.textContent.startsWith("Tick several"));
  assert.ok(tick, "the mockup's line");
  assert.strictEqual(tick.textContent, "Tick several to create several. Each one you save joins this project as an unsaved row.");
  assert.strictEqual(tick.hidden, true, "with no row there is the flow's own 'Tick a profile above' line instead");
  const ticks = opts.host.querySelectorAll("input").filter((i) => i.type === "checkbox");
  ticks[0].checked = true; ticks[0].onchange();
  assert.strictEqual(tick.hidden, false);
  ticks[0].checked = false; ticks[0].onchange();
  assert.strictEqual(tick.hidden, true, "and it goes again with the last row");
});

test("framed AWS add: a passed Check is one line, 'Assume worked. No broad write access found'; the tab keeps its two", async () => {
  const framed = page({ tab: true });
  const f = framedOpts();
  framed.box.reply = checkReply;
  await awsReady(framed, f.opts, "acme-dev");
  const lines = f.opts.host.querySelectorAll("div.l").filter((l) => /Assume worked/.test(l.textContent));
  assert.strictEqual(lines.length, 1);
  assert.strictEqual(lines[0].textContent, "✓Assume worked. No broad write access found");
  assert.strictEqual(f.opts.host.querySelector("div.verdict"), null, "no second verdict line");
  // The Credentials tab, same answers: the flow's own two lines.
  const tab = page({ tab: true });
  tab.box.reply = checkReply;
  tab.box.awsOpenAdd();
  await settle();
  const body = tab.byId["creds-body"];
  const tticks = body.querySelectorAll("input").filter((i) => i.type === "checkbox");
  tticks[0].checked = true; tticks[0].onchange();
  btnIn(body, "Check").onclick();
  await settle();
  const tl = body.querySelectorAll("div.l").map((l) => l.textContent);
  assert.ok(tl.includes("✓Assume worked."), "the tab: " + JSON.stringify(tl));
  assert.ok(body.querySelector("div.verdict"), "and its verdict line");
});

test("framed AWS add: a row with an elevate role says the check covered the base role only; a row without one stays as it was", async () => {
  const framed = page({ tab: true });
  const f = framedOpts();
  framed.box.reply = checkReply;
  await awsTick(framed, f.opts, "acme-dev", "acme-ops");
  const elev = f.opts.host.querySelectorAll("input").filter((i) => i.placeholder === "arn:aws:iam::<account>:role/<write role>");
  assert.strictEqual(elev.length, 2, "one elevate role field per ticked row");
  elev[0].value = "arn:aws:iam::123456789012:role/agentbox-write";
  elev[0].oninput();
  btnIn(f.opts.foot, "Check all").onclick();
  await settle();
  const lines = () => f.opts.host.querySelectorAll("div.l").filter((l) => /Assume worked/.test(l.textContent)).map((l) => l.textContent);
  assert.deepStrictEqual(lines(), ["✓Assume worked. No broad write access found base role only", "✓Assume worked. No broad write access found"]);
  const when = f.opts.host.querySelectorAll("span.when");
  assert.deepStrictEqual(when.map((w) => w.textContent), [" base role only"], "set apart from the verdict the way the tab sets it");
  assert.strictEqual(f.opts.host.querySelector("div.verdict"), null, "still one line, no second verdict line");
  // Typing the role after the check, or taking it away, moves the qualifier with it.
  elev[1].value = "arn:aws:iam::123456789012:role/agentbox-write";
  elev[1].oninput();
  assert.deepStrictEqual(lines(), ["✓Assume worked. No broad write access found base role only", "✓Assume worked. No broad write access found base role only"]);
  elev[0].value = "";
  elev[0].oninput();
  assert.deepStrictEqual(lines(), ["✓Assume worked. No broad write access found", "✓Assume worked. No broad write access found base role only"]);
});

test("the Credentials tab's verdict line is the same with or without an elevate role in the row", async () => {
  const tab = page({ tab: true });
  tab.box.reply = checkReply;
  tab.box.awsOpenAdd();
  await settle();
  const body = tab.byId["creds-body"];
  const ticks = body.querySelectorAll("input").filter((i) => i.type === "checkbox");
  ticks[0].checked = true; ticks[0].onchange();
  const elev = body.querySelectorAll("input").find((i) => i.placeholder === "arn:aws:iam::<account>:role/<write role>");
  elev.value = "arn:aws:iam::123456789012:role/agentbox-write";
  elev.oninput();
  btnIn(body, "Check").onclick();
  await settle();
  assert.deepStrictEqual(body.querySelectorAll("div.l").filter((l) => /Assume worked/.test(l.textContent)).map((l) => l.textContent), ["✓Assume worked."]);
  assert.deepStrictEqual(body.querySelectorAll("div.verdict").map((v) => v.textContent), ["✓No broad write access found base role only"]);
});

test("framed token add: the crumb says Tokens, the intro is in the header, no trailing sentence, and a refused Save is said in the foot", async () => {
  const p = page({ tab: true });
  const { opts } = framedOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.deepStrictEqual(crumbParts(opts.head), ["Credentials", " › Tokens", "Add service token"]);
  assert.strictEqual(opts.head.querySelector("p.intro").textContent, TOKEN_INTRO);
  assert.strictEqual(opts.host.querySelector("p.honest"), null, "the sentence moved to the header");
  assert.strictEqual(opts.host.querySelector("div.crumb"), null);
  assert.strictEqual(opts.host.querySelector("div.ent-err"), null, "no error line under the form");
  const msg = opts.foot.querySelector("span.ent-err");
  assert.ok(msg, "the foot has the line, left of Cancel");
  assert.strictEqual(msg.attrs.role, "alert");
  assert.deepStrictEqual(opts.foot.children.map((c) => c.tag), ["span", "button", "button"]);
  assert.strictEqual(opts.foot.children[0], msg);
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(msg.textContent, "Paste the value to store.", "the refusal is in the foot");
  assert.strictEqual(opts.host.textContent.includes("Paste the value to store."), false);
});

// F11 (#171): one primary per view. A host with its own foot (the profile page's drawer) has Save
// there as the primary, so the store step's Create is a secondary in it; the tab (the phone's path
// too) keeps Create primary.
test("the store step's Create is a secondary beside a host's Save, the primary in the tab", async () => {
  const noStore = { initialized: false, locked: false, platform: "linux", passphrase_mode: true };
  const p = page({ tab: true });
  const { opts } = framedOpts();
  const base = credReply();
  p.box.reply = (path) => (path === "/api/credentials" ? { ...base(path), store: noStore } : base(path));
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.strictEqual(btnIn(opts.host, "Create the encrypted store").className, "btn", "token add in the drawer");
  assert.strictEqual(btnIn(opts.foot, "Save").className, "btn pri", "the foot's Save is the view's primary");
  const a = page({ tab: true });
  const app = hostOpts();
  a.box.reply = credReply({ store: { initialized: false, locked: false, platform: "darwin", passphrase_mode: false } });
  await a.box.credAppForm(null, app.opts);
  assert.strictEqual(btnIn(app.opts.host, "Create the encrypted store").className, "btn", "GitHub App add in a host");
  const q = page({ tab: true });
  q.box.reply = credReply({ store: noStore });
  await q.box.credTokenAdd(null, "sentry");
  assert.strictEqual(btnIn(q.byId["creds-body"], "Create the encrypted store").className, "btn pri", "the tab");
});

test("framed token add with no store: the card opens with the lead, and Save's refusal is the same sentence in the foot", async () => {
  const p = page({ tab: true });
  const { opts } = framedOpts();
  const base = credReply();
  p.box.reply = (path) => (path === "/api/credentials" ? { ...base(path), store: { initialized: false, locked: false, platform: "linux", passphrase_mode: true } } : base(path));
  await p.box.credTokenAdd(null, "sentry", opts);
  const card = opts.host.querySelector("div.storecreate");
  assert.ok(card);
  assert.strictEqual(card.children[0].tag, "p");
  assert.strictEqual(card.children[0].className, "lead");
  assert.strictEqual(card.children[0].textContent, "Create the encrypted store first. The value is stored in it.");
  assert.strictEqual(card.children[1].className, "hint", "then the hint");
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(opts.foot.querySelector("span.ent-err").textContent, "Create the encrypted store first. The value is stored in it.");
});

test("framed GitHub choice and App form: the crumb is the link and the title, the form is in the host, the refusal in the foot", async () => {
  const p = page({ tab: true });
  const { opts } = framedOpts();
  p.box.reply = credReply();
  p.box.credGitHubChoose(opts);
  assert.deepStrictEqual(crumbParts(opts.head), ["Credentials", "Add GitHub"], "the mockup draws no GitHub crumb, so there is no tail");
  assert.strictEqual(opts.head.querySelector("p.intro"), null);
  opts.host.querySelectorAll("button").find((b) => /GitHub App/.test(b.textContent)).onclick();
  await settle();
  assert.deepStrictEqual(crumbParts(opts.head), ["Credentials", "Add GitHub App"]);
  assert.strictEqual(opts.host.querySelector("div.crumb"), null);
  fieldIn(opts.host, "cga-name").value = "not a name!";
  fieldIn(opts.host, "cga-cid").value = "";
  fieldIn(opts.host, "cga-key").value = "";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(opts.foot.querySelector("span.ent-err").textContent, "The name may use letters, digits, . _ and -, up to 64 characters.");
});

test("framed: a start error empties the header, and the error is said in the host", async () => {
  const p = page({ tab: true });
  const { opts } = framedOpts();
  opts.head.append(new Node("div"));
  p.box.reply = (path) => { if (path === "/api/credentials/templates") throw new Error("boom"); return credReply()(path); };
  await p.box.credTokenAdd(null, "sentry", opts);
  assert.strictEqual(opts.head.children.length, 0);
  assert.ok(opts.host.textContent.includes("Could not load the token providers"));
});

test("onIdle: a save that answered and left the flow open says so; one that ended the flow only closes", async () => {
  // AWS: 1 of 2 saved, the other refused: the flow stays open and tells the host the save is over.
  const p = page({ tab: true });
  const { opts, events } = framedOpts();
  p.box.reply = awsReply((conn) => { if (conn.name === "acme-ops") throw Object.assign(new Error("A connection with this name already exists."), { status: 409, code: "exists" }); return {}; });
  await awsReady(p, opts, "acme-dev", "acme-ops");
  btnIn(opts.foot, "Save all").onclick();
  assert.deepStrictEqual(events, [], "not while it saves");
  await settle();
  assert.deepStrictEqual(events, [["idle"]], "once, when the answer is in");
  btnIn(opts.foot, "Cancel").onclick();
  await settle();
  assert.deepStrictEqual(events, [["idle"], ["created", ["acme-dev"], "aws"], ["close"]]);
  // AWS, everything saved: the flow closes, nothing to say.
  const q = page({ tab: true });
  const all = framedOpts();
  q.box.reply = awsReply();
  await awsReady(q, all.opts, "acme-dev");
  btnIn(all.opts.foot, "Save all").onclick();
  await settle();
  assert.deepStrictEqual(all.events, [["created", ["acme-dev"], "aws"], ["close"]]);
  // A form: a refused Save is idle, a made one closes.
  const r = page({ tab: true });
  const form = framedOpts();
  r.box.reply = credReply();
  await r.box.credTokenAdd(null, "sentry", form.opts);
  btnIn(form.opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(form.events, [["idle"]], "the refusal for a missing value");
  fieldIn(form.opts.host, "ct-sentry-v0").value = "tok-1";
  btnIn(form.opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(form.events, [["idle"], ["created", ["sentry-eu-prod"], "token"], ["close"]], "idle after the first refusal only; the made token closes");
});

test("the Credentials tab still renders the old DOM: ' / ' crumb, the error under the form, the sentence at the foot of the form, no lead, two check lines", async () => {
  const p = page({ tab: true });
  p.box.reply = credReply({ store: { initialized: false, locked: false, platform: "linux", passphrase_mode: true } });
  await p.box.credTokenAdd(null, "sentry");
  const body = p.byId["creds-body"];
  assert.deepStrictEqual(body.firstElementChild.children.map((c) => c.textContent), ["Credentials", " / ", "Add service token"], "the crumb");
  assert.ok(body.querySelector("p.honest"), "the sentence is the trailing one");
  assert.strictEqual(body.querySelector("p.honest").textContent, TOKEN_INTRO);
  assert.strictEqual(body.lastChild.className, "ent-err", "the error line is the last thing in the body");
  assert.strictEqual(body.querySelector("p.intro"), null);
  const card = body.querySelector("div.storecreate");
  assert.ok(card);
  assert.strictEqual(card.querySelector("p.lead"), null, "no lead in the tab's card");
  assert.strictEqual(card.children[0].className, "hint");
  // AWS in the tab: the crumb and the intro are in the body, with the flow's own empty-state line only.
  const q = page({ tab: true });
  q.box.reply = awsReply();
  q.box.awsOpenAdd();
  await settle();
  const qb = q.byId["creds-body"];
  assert.deepStrictEqual(qb.firstElementChild.children.map((c) => c.textContent), ["Credentials", " / ", "Add AWS accounts"]);
  assert.strictEqual(qb.querySelectorAll("p.hint").some((h) => h.textContent.startsWith("Tick several")), false, "no tick line in the tab");
  // A host with no header (Task 14's) keeps its crumb in the host and the error under the form.
  const h = page({ tab: true });
  const { opts } = hostOpts();
  h.box.reply = credReply();
  await h.box.credTokenAdd(null, "sentry", opts);
  assert.deepStrictEqual(opts.host.firstElementChild.children.map((c) => c.textContent), ["Credentials", " / ", "Add service token"]);
  assert.strictEqual(opts.host.lastChild.className, "ent-err");
  assert.ok(opts.host.querySelector("p.honest"));
});

// Fix wave (#171, VERIFY-A section 7): a host that does not fit its column broke inside a label
// ("artifactory.acme.example.co" / "m"). The mono sub-line puts a <wbr> after each dot, so where it
// must wrap it wraps after a dot; its text, what is read and copied, is unchanged.
test("a host sub-line breaks after a dot, never inside a label", () => {
  const p = page({ width: 900 });
  const table = p.box.credTable(group([tok("artifactory", { hosts: ["artifactory.acme.example.com", "cdn.example.io"] })]));
  const sub = table.querySelectorAll(".c-sub")[0];
  assert.ok(sub.classList.contains("mono"));
  assert.strictEqual(sub.textContent, "artifactory.acme.example.com, cdn.example.io");
  const kinds = sub.children.map((c) => (c instanceof Node ? c.tag : JSON.stringify(c.textContent)));
  assert.deepStrictEqual(kinds, ['"artifactory."', "wbr", '"acme."', "wbr", '"example."', "wbr", '"com, cdn."', "wbr", '"example."', "wbr", '"io"']);
});

// --- the Credentials page as frame M2.3 draws it (UI plan 4, #174, Task 5; digest-design §A6, §B4) ----------------------------
//
// One strip that says the store once, one header menu that adds, counts in chips, "Missing" a neutral chip, Stored values a
// chevron disclosure, ghost Edit and danger Delete. The page is table mode (desktop, room for tables); the phone's modal and a
// narrow desktop page are card mode and keep their markup.

const m23View = (over) => ({
  store: { initialized: true, locked: false, platform: "linux", expires_at: new Date(Date.now() + ((10 * 60 + 20) * 60 + 30) * 1000).toISOString() },
  aws: [aws("culipulse-prod", { prod: true, mode: "sso_direct" })],
  github_apps: [ghApp("test-app")],
  tokens: [tok("sentry-staging")],
  values: [{ id: "ANTHROPIC_KEY", updated: "2026-11-01T10:00:00Z", referenced_by: [] }, { id: "SENTRY_KEY", updated: "2026-11-02T10:00:00Z", referenced_by: ["static_tokens/sentry-staging"] }],
  legacy_secrets: [{ name: "ANTHROPIC_API_KEY", status: "missing" }, { name: "CLAUDE_CODE_OAUTH_TOKEN", status: "ok" }],
  invalid: [],
  ...over,
});
const paintPage = (view, opts) => {
  const p = page({ width: 900, ...opts });
  p.box.renderCredentials(view || m23View());
  return { p, body: p.byId["creds-body"] };
};
const sectionOf = (body, group) => body.querySelectorAll("section").find((s) => s.dataset.group === group);
const classesOf = (n) => n.className.split(/\s+/);

test("table mode: section headers carry a count chip and no add button", () => {
  const { body } = paintPage();
  const heads = body.querySelectorAll("div.sec-h");
  // UI simplify slice E: config.json's secrets (and Stored values) are folds with their own head, not .sec-h sections.
  assert.deepStrictEqual(heads.map((h) => h.querySelector("h2").textContent), ["AWS", "GitHub Apps", "Sentry"]);
  assert.deepStrictEqual(heads.map((h) => h.querySelector("span.chip").textContent), ["1", "1", "1"]);
  for (const h of heads) {
    assert.ok(classesOf(h).includes("card-head"), "the kit's .card-head (frame: 12px gap, 12/16 padding, a hairline under it)");
    assert.ok(classesOf(h.querySelector("span.chip")).includes("tnum"), "the count is `chip tnum`");
    assert.strictEqual(h.querySelectorAll("button").length, 0, h.textContent + ": no button in the header");
    assert.strictEqual(h.querySelectorAll("span.count").length, 0, "the count is a chip, not a glued span");
  }
  const labels = body.querySelectorAll("button").map((b) => b.textContent);
  for (const l of ["Add AWS accounts", "Add GitHub", "Add service token"]) assert.ok(!labels.includes(l), l + " is the header menu's now");
  assert.ok(classesOf(sectionOf(body, "aws")).includes("ctab-sec"), "a section is the page's card (.ctab-sec: the kit's panel fill and radius are desktop.css's, not the phone's .card)");
});

// UI simplify slice E: an empty kind is one line with Add under "Not set up yet", not a section with a 0 chip.
test("table mode: with no token, Tokens is a line under Not set up yet, with its help and Add", () => {
  const { body } = paintPage(m23View({ tokens: [] }));
  const row = body.querySelectorAll("div.cred-unset-row");
  assert.strictEqual(row.length, 1);
  assert.strictEqual(row[0].dataset.group, "tokens");
  assert.match(row[0].textContent, /^TokensSentry, Grafana/);
  assert.deepStrictEqual(row[0].querySelectorAll("button").map((b) => b.textContent), ["Add"]);
  assert.doesNotMatch(body.textContent, /No tokens yet\./);
});

test("card mode: the phone keeps its add buttons and count spans; a narrow desktop page keeps the counts and Set a value only (final review I4)", () => {
  for (const [name, opts, adds] of [
    ["the phone's modal", { asPage: false, width: 900 }, [["Add AWS accounts"], ["Add GitHub"], ["Add service token"], ["Set a value"], []]],
    // The page's head menu offers all three adds (My call 6), so its cards draw none of their own, and no primary: only "Set a value"
    // (an add inside a block, F10) stays.
    // UI simplify slice E: Stored values and config.json's secrets are folds there, so only the three kinds keep a card head.
    ["a narrow desktop page", { width: 500 }, [[], [], []]],
  ]) {
    const { body } = paintPage(m23View(), opts);
    const heads = body.querySelectorAll("div.sec-h");
    assert.deepStrictEqual(heads.map((h) => h.querySelector("span.grow").textContent), ["AWS 1", "GitHub Apps 1", "Sentry 1", "Stored values 2", "Legacy secrets 2"].slice(0, adds.length), name);
    assert.deepStrictEqual(heads.map((h) => h.querySelectorAll("button").map((b) => b.textContent)), adds, name);
    assert.strictEqual(heads.reduce((n, h) => n + h.querySelectorAll("span.chip").length, 0), 0, name + ": no chip in a card head (the folds' counts are their own)");
    assert.strictEqual(body.querySelectorAll("h2").length, 0, name + ": the header is the span it always was");
    assert.strictEqual(body.querySelectorAll("div.leg").length, 2, name + ": legacy secrets are rows, not a table");
  }
});

test("a narrow desktop page has no primary on Credentials; the phone's card mode keeps its one (final review I4)", () => {
  const primaries = (body) => body.querySelectorAll("button").filter((b) => classesOf(b).includes("pri") || classesOf(b).includes("btn-primary"));
  for (const [name, view] of [["with entries", m23View()], ["empty", m23View({ aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [] })]]) {
    const narrow = paintPage(view, { width: 500 }).body;
    assert.deepStrictEqual(primaries(narrow).map((b) => b.textContent), [], name + ": the page's card mode draws no primary beside the head's Add credential ▾");
    // An empty kind's line has a quiet "Add" (UI simplify slice E); no section draws a second "Add <kind>" button.
    assert.deepStrictEqual(narrow.querySelectorAll("section").map((s) => s.querySelectorAll("button").map((b) => b.textContent).filter((t) => /^Add /.test(t))), narrow.querySelectorAll("section").map(() => []), name + ": and no section add button at all");
    const phone = paintPage(view, { asPage: false, width: 500 }).body;
    assert.deepStrictEqual(primaries(phone).map((b) => b.textContent), ["Add AWS accounts"], name + ": the phone's modal is unchanged: its AWS add is the primary");
    const adds = phone.querySelectorAll("button").map((b) => b.textContent).filter((t) => /^Add /.test(t));
    assert.deepStrictEqual(adds, ["Add AWS accounts", "Add GitHub", "Add service token"], name + ": and keeps all its adds");
  }
  // No token on the page's cards: the Not set up yet line, its Add not a primary.
  const empty = paintPage(m23View({ tokens: [] }), { width: 500 }).body;
  assert.deepStrictEqual(empty.querySelectorAll("div.cred-unset-row").map((r) => r.dataset.group), ["tokens"]);
});

// ---- the phone's flash after crossing 700px (final review M5): `.card` is the phone's amber session card (app.css) ----
test("nothing the page builds carries the phone's .card class: a reopened phone modal cannot paint stale page nodes amber (final review M5)", () => {
  for (const [name, opts] of [["tables", { width: 900 }], ["cards", { width: 500 }]]) {
    const { body } = paintPage(m23View({ tokens: [] }), opts);
    assert.deepStrictEqual(body.querySelectorAll(".card").map((n) => n.tag + "." + n.className), [], name + ": no element of the page is .card");
    assert.ok(body.querySelectorAll(".cstrip").length === 1, name + ": the strip is still the page's own class");
  }
  const { body } = paintPage(m23View({ tokens: [] }));
  assert.ok(classesOf(sectionOf(body, "aws")).includes("ctab-sec"), "a table section keeps its page-only class");
  assert.strictEqual(body.querySelectorAll("div.cred-unset-row").length, 1, "the empty Tokens line is the page's own class too");
  const locked = paintPage(m23View({ store: { initialized: true, locked: true, platform: "linux" } })).body;
  assert.ok(classesOf(locked.querySelectorAll(".cstrip")[0]).includes("need"), "the amber strip is still told apart");
  assert.deepStrictEqual(locked.querySelectorAll(".card").length, 0);
});

// A page head the way settingshead.js paints it: the trigger, a divider, then Esc ✕ (all in `.page-actions`).
function headWithTrigger(p) {
  const actions = new Node("div");
  actions.className = "page-actions";
  const btn = new Node("button");
  btn.id = "set-act-creds";
  btn.className = "btn";
  btn.setAttribute("aria-haspopup", "menu");
  btn.setAttribute("aria-expanded", "false");
  const sep = new Node("span");
  sep.className = "set-sep";
  actions.append(btn, sep);
  p.box.credAddMenuAttach(btn);
  const wrap = btn.parent;
  return { actions, btn, sep, wrap, pop: wrap.querySelector("div.menu") };
}
const menuRows = (pop) => pop.querySelectorAll("button");
// kitMenuKeys asks for `.menu-item:not([aria-disabled="true"]), .mi`, which the fake DOM's selectors cannot read.
function teachMenuKeys(pop) {
  const plain = pop.querySelectorAll.bind(pop);
  pop.querySelectorAll = (sel) => (sel.startsWith(".menu-item") ? plain("button").filter((n) => n.getAttribute("aria-disabled") !== "true") : plain(sel));
}
const keyEv = (key) => { const ev = { key, defaultPrevented: false, preventDefault() { ev.defaultPrevented = true; } }; return ev; };

test("the header menu says service token, never a bare Add token", () => {
  const labels = Array.from(page().box.credAddItems(), (i) => i.label);
  assert.ok(labels.includes("Add service token") && !labels.includes("Add token"), labels.join(" | "));
});

test("the header menu offers today's three adds", () => {
  const p = page();
  assert.deepStrictEqual(Array.from(p.box.credAddItems(), (i) => [i.label, i.kind]), [["Add AWS accounts", "aws"], ["Add GitHub", "github"], ["Add service token", "token"]]);
  assert.strictEqual(typeof p.box.credAddMenuAttach, "function", "settingshead.js finds it on the global object");
  const { actions, sep, wrap, pop } = headWithTrigger(p);
  assert.strictEqual(wrap.className, "cred-add");
  assert.deepStrictEqual(actions.children, [wrap, sep], "the wrapper takes the trigger's place in the head");
  assert.strictEqual(pop.getAttribute("role"), "menu");
  assert.strictEqual(pop.hidden, true, "closed until pressed");
  const rows = menuRows(pop);
  assert.deepStrictEqual(rows.map((r) => r.querySelector("span.menu-text").textContent), ["Add AWS accounts", "Add GitHub", "Add service token"]);
  for (const r of rows) {
    assert.ok(classesOf(r).includes("menu-item"), "a kitMenuButton row");
    assert.strictEqual(r.getAttribute("role"), "menuitem");
    assert.ok(r.querySelector("span.menu-icon"), "with the kit's icon slot");
  }
});

test("the menu opens on the trigger, walks with the arrows, closes on Esc and click-away, and each row runs its add with its group", () => {
  const p = page();
  const seen = [];
  const handlers = vmEval(p, "credActionHandlers");
  for (const kind of ["aws", "github", "token"]) handlers[kind] = { add: (g, reload) => seen.push([kind, g.key, reload === p.box.loadCredentials]) };
  p.box.renderCredentials(m23View({ tokens: [tok("sentry-staging"), tok("dd", { provider: "datadog" })] }));
  const { btn, wrap, pop } = headWithTrigger(p);
  teachMenuKeys(pop);
  const rows = menuRows(pop);

  btn.onclick();
  assert.strictEqual(pop.hidden, false);
  assert.strictEqual(btn.getAttribute("aria-expanded"), "true");
  assert.strictEqual(p.doc.activeElement, rows[0], "opening puts focus on the first row");
  const down = keyEv("ArrowDown");
  wrap.fire("keydown", down);
  assert.strictEqual(p.doc.activeElement, rows[1], "ArrowDown walks the rows");
  assert.strictEqual(down.defaultPrevented, true);
  const esc = keyEv("Escape");
  wrap.fire("keydown", esc);
  assert.strictEqual(pop.hidden, true, "Esc closes");
  assert.strictEqual(btn.getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.doc.activeElement, btn, "and gives focus back to the trigger");
  assert.strictEqual(esc.defaultPrevented, true, "so the page itself does not close on that Esc");
  wrap.fire("keydown", keyEv("Escape"));
  assert.strictEqual(p.doc.activeElement, btn, "Esc on a closed menu does nothing");

  btn.onclick();
  btn.onclick();
  assert.strictEqual(pop.hidden, true, "a second press closes");
  btn.onclick();
  p.listeners.click[0]({ target: rows[2] });
  assert.strictEqual(pop.hidden, false, "a click inside the menu is not a click away");
  p.listeners.click[0]({ target: new Node("div") });
  assert.strictEqual(pop.hidden, true, "a click elsewhere closes");

  btn.onclick();
  rows[0].onclick();
  assert.strictEqual(pop.hidden, true, "a row closes the menu first");
  assert.strictEqual(p.doc.activeElement, btn);
  rows[1].onclick();
  rows[2].onclick();
  assert.deepStrictEqual(seen, [["aws", "aws", true], ["github", "github", true], ["token", "token:datadog", true]], "each add gets its group and the reload; the token one is the first token group");
});

test("the token add starts from { key: \"token:\" } when there is no token group yet", () => {
  const p = page();
  const seen = [];
  vmEval(p, "credActionHandlers").token = { add: (g) => seen.push(g.key) };
  p.box.renderCredentials(m23View({ tokens: [] }));
  const { pop } = headWithTrigger(p);
  menuRows(pop)[2].onclick();
  assert.deepStrictEqual(seen, ["token:"]);
});

test("attaching again never doubles the menu or its listeners; a repaint's new trigger drops the old open menu", () => {
  const p = page();
  const first = headWithTrigger(p);
  p.box.credAddMenuAttach(first.btn);
  assert.strictEqual(first.actions.querySelectorAll("div.menu").length, 1, "the same trigger gets one menu");
  assert.strictEqual(first.actions.querySelectorAll("div.cred-add").length, 1);
  first.btn.onclick();
  assert.strictEqual(first.pop.hidden, false);
  const second = headWithTrigger(p);
  assert.strictEqual(second.actions.querySelectorAll("div.menu").length, 1);
  assert.strictEqual(first.pop.hidden, true, "a menu the last paint left open is closed with its button");
  assert.strictEqual(p.listeners.click.length, 1, "one click-away listener on the document, however often the head is painted");
  second.btn.onclick();
  assert.strictEqual(second.pop.hidden, false, "the new menu works");
});

test("an Add / Edit view open in the tab hides the trigger; closing it brings it back", () => {
  const p = page();
  const { btn, wrap, sep, pop } = headWithTrigger(p);
  btn.onclick();
  vmEval(p, "awsFlow = { mode: 'add', opts: null }");
  p.box.credAddMenuSync();
  assert.strictEqual(wrap.hidden, true, "no second add on top of the open one");
  assert.strictEqual(sep.hidden, true, "and no divider left with nothing before it");
  assert.strictEqual(pop.hidden, true, "an open menu is closed with it");
  vmEval(p, "awsFlow = null");
  p.box.credAddMenuSync();
  assert.strictEqual(wrap.hidden, false);
  assert.strictEqual(sep.hidden, false);
});

// ---- keyboard focus around the head menu's adds (final review I3) -----------------------------------------------------------
// Choosing an item closes the menu (its focused row goes with it) and the chosen flow draws over the list, which hides the trigger
// (credAddMenuSync): without more, focus is on <body> the moment the flow opens, and again when it closes. The flow's first control
// takes focus once the flow has drawn; the trigger takes it back when the flow is gone and the list is drawn again.

// The Credentials page with a head menu, the list painted and loadCredentials real (so a closed flow repaints the list, as it does).
async function menuPageForFocus({ reply, view } = {}) {
  const p = page({ tab: true, width: 900 });
  p.box.reply = reply || credReply({ templates: [sentryTpl, ghPatTpl] });
  p.box.loadCredentials = p.box.realLoadCredentials;
  const v = view || m23View({ tokens: [], aws: [], github_apps: [] });
  const base = p.box.reply;
  p.box.reply = (path, opt) => (path === "/api/credentials" ? v : base(path, opt));
  p.box.renderCredentials(v);
  const head = headWithTrigger(p);
  return { p, ...head, rows: menuRows(head.pop), body: p.byId["creds-body"] };
}
const opens = (m, i) => { m.btn.onclick(); m.rows[i].onclick(); };
const insideBody = (m, n) => !!n && m.body.contains(n);

test("Add service token: focus moves into the flow once it has drawn, its first control after the crumb, not <body> (final review I3)", async () => {
  const m = await menuPageForFocus();
  opens(m, 2);
  await settle();
  assert.strictEqual(m.wrap.hidden, true, "the trigger is hidden while the flow is open");
  const at = m.p.doc.activeElement;
  assert.ok(insideBody(m, at), "focus is inside #creds-body, not on the hidden trigger and not nowhere");
  assert.strictEqual(at.tag, "button", "the first control of the flow: the provider tiles come first");
  assert.ok(classesOf(at).includes("tile"));
  assert.strictEqual(at.querySelector("span.n").textContent, "Sentry");
  assert.strictEqual(m.body.querySelector("a.lnk").tag, "a", "fixture: the crumb link is there, and is not what took focus");
  assert.notStrictEqual(at, m.body.querySelector("a.lnk"));
});

test("Add GitHub: focus is on the first route tile once the choice has drawn (final review I3)", async () => {
  const m = await menuPageForFocus();
  opens(m, 1);
  await settle();
  const at = m.p.doc.activeElement;
  assert.ok(insideBody(m, at));
  assert.ok(classesOf(at).includes("tile"));
  assert.strictEqual(at, m.body.querySelectorAll("button.tile")[0]);
});

test("Add AWS accounts: the add is async, so focus follows its profile list: the first profile's tick box (final review I3)", async () => {
  const m = await menuPageForFocus({ reply: awsReply() });
  opens(m, 0);
  await settle();
  const at = m.p.doc.activeElement;
  assert.ok(insideBody(m, at), "focus is in the flow, once its profiles are drawn");
  assert.strictEqual(at.tag, "input");
  assert.strictEqual(at.type, "checkbox");
  assert.strictEqual(at, m.body.querySelectorAll("input").find((i) => i.type === "checkbox"), "the first tick box");
  // A host with no profile to tick: the crumb is the flow's only control, and takes focus.
  const none = await menuPageForFocus({ reply: (path) => (path === "/api/credentials/aws/host-profiles" ? { profiles: [] } : {}) });
  opens(none, 0);
  await settle();
  assert.strictEqual(none.p.doc.activeElement, none.body.querySelector("a.lnk"), "never <body>");
});

test("an add that does not open leaves focus on the trigger, which is still shown (final review I3)", async () => {
  const m = await menuPageForFocus();
  m.p.box.apiFail = Object.assign(new Error("no route"), { status: 500 });
  opens(m, 2);
  await settle();
  assert.strictEqual(m.wrap.hidden, false, "no flow opened, so the trigger stays");
  assert.strictEqual(m.p.doc.activeElement, m.btn, "and focus is on it, not on the menu row that closed");
});

test("Cancel returns focus to the trigger once the list is drawn again, from a tab flow of every kind (final review I3)", async () => {
  for (const [name, row, reply, cancel] of [
    ["token", 2, undefined, (m) => m.p.byId["cred-form-cancel"].onclick()],
    ["GitHub", 1, undefined, (m) => m.p.byId["cred-form-cancel"].onclick()],
    ["AWS", 0, awsReply(), (m) => m.p.byId["aws-cancel"].onclick()],
    ["the crumb", 2, undefined, (m) => m.body.querySelector("a.lnk").onclick()],
  ]) {
    const m = await menuPageForFocus({ reply });
    opens(m, row);
    await settle();
    assert.ok(insideBody(m, m.p.doc.activeElement), name + ": fixture: focus is in the flow");
    cancel(m);
    await settle();
    await settle();
    assert.strictEqual(m.wrap.hidden, false, name + ": the trigger is back");
    assert.strictEqual(m.body.querySelectorAll("a.lnk").length, 0, name + ": the flow is gone, the list is drawn");
    assert.strictEqual(m.p.doc.activeElement, m.btn, name + ": focus is on the trigger, not on <body>");
  }
});

test("Save returns focus to the trigger too (final review I3)", async () => {
  const m = await menuPageForFocus();
  opens(m, 2);
  await settle();
  fieldIn(m.body, "ct-sentry-name").value = "sentry-prod";
  fieldIn(m.body, "ct-sentry-v0").value = "tok-123";
  m.p.byId["cred-form-save"].onclick();
  await settle();
  await settle();
  assert.strictEqual(m.wrap.hidden, false);
  assert.strictEqual(m.body.querySelectorAll("a.lnk").length, 0, "the list is drawn again");
  assert.strictEqual(m.p.doc.activeElement, m.btn, "focus is on the trigger after a save");
});

test("an async flow does not take focus the user moved while it was drawing (final review I3)", async () => {
  const m = await menuPageForFocus({ reply: awsReply() });
  opens(m, 0);
  const elsewhere = new Node("button");
  elsewhere.focus();
  await settle();
  assert.strictEqual(m.p.doc.activeElement, elsewhere, "the profiles arrived, the flow drew, and focus stayed where the user put it");
});

test("closing a flow does not take focus the user has already put somewhere else (final review I3)", async () => {
  const m = await menuPageForFocus();
  opens(m, 2);
  await settle();
  const elsewhere = new Node("button");
  elsewhere.focus();
  m.p.byId["cred-form-cancel"].onclick();
  await settle();
  await settle();
  assert.strictEqual(m.p.doc.activeElement, elsewhere, "focus was not on <body>, so it is not moved");
  // And a repaint with no flow behind it never moves focus to the trigger on its own account.
  Node.active = null;
  m.p.box.renderCredentials(m23View());
  assert.strictEqual(m.p.doc.activeElement, null);
});

test("the menu item's comment says what the code does now: focus into the flow, back to the trigger on close", () => {
  const src = fs.readFileSync(path.join(STATIC, "credentials.js"), "utf8");
  assert.doesNotMatch(src, /a cancelled one hands focus to the page/, "the old comment claimed Cancel hands focus to the page");
  assert.match(src, /credFlowFocus\(\)/, "the flow's first control takes focus once drawn");
  assert.match(src, /credAddMenuRefocus\(\)/, "the trigger takes it back when the flow is gone");
});

test("the strip says it once on the page: dot, Encrypted store, muted unlocked · locks in …, Lock now, then the honest note once", () => {
  const p = page();
  const wrap = stripOf(p, m23View().store);
  const strip = wrap.querySelector(".cstrip");
  assert.deepStrictEqual(strip.children.map((c) => c.tag), ["span", "b", "span", "button"]);
  const [dot, name, when, lock] = strip.children;
  assert.deepStrictEqual(classesOf(dot).slice(0, 2), ["dot", "dot-run"], "the kit's green dot");
  assert.strictEqual(dot.getAttribute("aria-hidden"), "true");
  assert.strictEqual(name.textContent, "Encrypted store");
  assert.ok(classesOf(when).includes("muted"));
  assert.strictEqual(when.textContent, p.box.storeExpiryText(m23View().store, Date.now()), "the words are storeExpiryText's");
  assert.match(when.textContent, /^unlocked · locks in 10 h 2\d m$/);
  assert.strictEqual(lock.textContent, "Lock now");
  assert.strictEqual(lock.className, "btn btn-sm");
  assert.strictEqual(lock.id, "store-lock");
  assert.ok(!wrap.textContent.includes("Values you add here are encrypted at rest."), "the sentence the strip used to add is not drawn");
  assert.ok(!strip.textContent.includes("Unlocked"), "no chip repeating what the muted line says");
  const honest = vmEval(p, "STORE_HONEST_STATEMENT");
  assert.match(honest, /^Values are encrypted at rest, against disk snapshots and backups\./);
  const note = wrap.querySelectorAll("p").filter((n) => n.textContent === honest);
  assert.strictEqual(note.length, 1, "the honest statement follows once");
  assert.strictEqual(wrap.textContent.split(honest).length - 1, 1);
  assert.ok(classesOf(wrap).includes("cstrip-wrap"));
});

test("the phone's strip keeps its chip, its sentence and its plain Lock now", () => {
  const p = page({ asPage: false });
  const wrap = stripOf(p, m23View().store);
  const strip = wrap.querySelector(".strip");
  assert.strictEqual(strip.querySelector(".st").textContent, "Unlocked");
  assert.match(strip.textContent, /Encrypted store: unlocked · locks in 10 h 2\d m\. Values you add here are encrypted at rest\./);
  assert.strictEqual(strip.querySelector("button").className, "btn");
});

test("the strip's states that need the user keep their words and stay marked `need` (amber) on the page", () => {
  const p = page();
  const locked = stripOf(p, { initialized: true, locked: true, platform: "linux" }).querySelector(".cstrip");
  assert.ok(classesOf(locked).includes("need"));
  assert.strictEqual(locked.querySelector(".st").textContent, "Locked");
  assert.match(locked.textContent, /Encrypted store: locked\. You can add and replace values while it is locked\. Unlock it so new sessions can use them\./);
  const none = stripOf(p, { initialized: false, locked: false, platform: "linux" }).querySelector(".cstrip");
  assert.ok(classesOf(none).includes("need"));
  assert.strictEqual(none.querySelector(".st").textContent, "Not set up");
  assert.match(none.textContent, /There is no encrypted store yet\./);
  const bad = stripOf(p, kcStore({ unavailable: unavailable("key_lost") })).querySelector(".cstrip");
  assert.ok(classesOf(bad).includes("need"));
  assert.strictEqual(bad.querySelector(".st").textContent, "Keychain");
});

test("Missing is a neutral chip and Ready is green text, in the tables and in Legacy secrets", () => {
  const { body } = paintPage(m23View({ tokens: [tok("fine"), tok("gone", { status: "missing" })] }));
  const rows = sectionOf(body, "token:sentry").querySelectorAll("tbody");
  const status = (tb) => tb.rows[0].cells[2].querySelector("span");
  assert.strictEqual(status(rows[0]).textContent, "Ready");
  assert.deepStrictEqual(classesOf(status(rows[0])), ["st", "ready"], "Ready is the green text (.st.ready), no chip");
  assert.strictEqual(status(rows[1]).textContent, "Missing");
  assert.deepStrictEqual(classesOf(status(rows[1])), ["chip"], "Missing is a plain neutral chip: not .st (amber), not red");
  const legacy = sectionOf(body, "legacy").querySelectorAll("tr");
  assert.deepStrictEqual(legacy.map((r) => r.cells[1].querySelector("span").textContent), ["Missing", "Ready"]);
  assert.deepStrictEqual(classesOf(legacy[0].cells[1].querySelector("span")), ["chip"]);
  assert.deepStrictEqual(classesOf(legacy[1].cells[1].querySelector("span")), ["st", "ready"]);
});

// The stylesheet half: read off desktop.css like settings-shell.test.js does (a browser draws it, a test cannot).
const stripCss = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const DESK = stripCss(fs.readFileSync(path.join(STATIC, "kit.css"), "utf8") + "\n" + fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8"));
function parseCss(src) {
  const rules = [];
  const stack = [];
  let buf = "", paren = 0, quote = null;
  const flush = () => {
    const d = buf.trim();
    buf = "";
    if (!d || !stack.length) return;
    const i = d.indexOf(":");
    if (i > 0) stack[stack.length - 1].decls.set(d.slice(0, i).trim().toLowerCase(), d.slice(i + 1).replace(/\s+/g, " ").trim());
  };
  for (const ch of src) {
    if (quote) { buf += ch; if (ch === quote) quote = null; continue; }
    if (ch === '"' || ch === "'") { quote = ch; buf += ch; continue; }
    if (ch === "(") paren++;
    else if (ch === ")") paren--;
    if (paren === 0 && ch === "{") { stack.push({ selector: buf.trim().replace(/\s+/g, " "), decls: new Map() }); buf = ""; }
    else if (paren === 0 && ch === ";") flush();
    else if (paren === 0 && ch === "}") { flush(); const done = stack.pop(); if (done && !done.selector.startsWith("@")) rules.push(done); }
    else buf += ch;
  }
  return rules;
}
function splitSel(list) {
  const out = [];
  let depth = 0, cur = "";
  for (const ch of list) {
    if (ch === "(" || ch === "[") depth++;
    else if (ch === ")" || ch === "]") depth--;
    if (ch === "," && depth === 0) { out.push(cur.trim()); cur = ""; } else cur += ch;
  }
  if (cur.trim()) out.push(cur.trim());
  return out;
}
const CSS_RULES = parseCss(DESK);
const cssDecls = (sel) => {
  const out = new Map();
  for (const r of CSS_RULES) if (splitSel(r.selector).includes(sel)) for (const [k, v] of r.decls) out.set(k, v);
  return out;
};
const PG = "#page-host > #settings-modal.as-page";
const CR = PG + " :is(#creds, #cred-drawer)";
const rulesNaming = (re) => CSS_RULES.filter((r) => splitSel(r.selector).some((s) => re.test(s)));
const asText = (r) => [...r.decls].map(([k, v]) => k + ": " + v).join("; ");

test("CSS: Missing and not-set are not amber; locked and the needy strip are; Ready is green; a chip is neutral", () => {
  const missing = rulesNaming(/\.st\.(missing|notset)(?![\w-])/).filter((r) => !splitSel(r.selector).every((s) => /\.cstrip/.test(s)));
  assert.ok(missing.length, "a rule says what a missing status looks like on the page");
  for (const r of missing) assert.doesNotMatch(asText(r), /--amber|--warn/, r.selector);
  assert.strictEqual(cssDecls(CR + " .st.missing").get("color"), "var(--muted)");
  assert.strictEqual(cssDecls(CR + " .st.locked").get("color"), "var(--amber)", "a locked store blocks spawns: it needs you");
  assert.strictEqual(cssDecls(CR + " .cstrip .st.notset").get("color"), "var(--amber)", "'Not set up' (no store at all) needs you too");
  const need = cssDecls(CR + " .cstrip.need");
  assert.match(need.get("border"), /var\(--warn\)/);
  assert.strictEqual(need.get("background"), "var(--warn-bg)");
  assert.strictEqual(cssDecls(CR + " .cstrip.need .txt b").get("color"), "var(--amber)");
  assert.strictEqual(cssDecls(CR + " .st.ready").get("color"), "var(--ok)");
  const chip = cssDecls(".chip");
  assert.strictEqual(chip.get("background"), "var(--raise)");
  assert.strictEqual(chip.get("color"), "var(--muted)");
  for (const r of rulesNaming(/#creds[^ ]* .*\.chip(?![\w-])/)) assert.doesNotMatch(asText(r), /--amber|--warn|--red/, "nothing on the page recolours the neutral chip: " + r.selector);
});

test("Stored values is a chevron disclosure: a ghost button with aria-expanded, the chevron, the name, a count chip and the muted line", () => {
  const { p, body } = paintPage();
  const fold = sectionOf(body, "values");
  assert.strictEqual(fold.querySelectorAll("details").length, 0, "no native details");
  assert.strictEqual(fold.querySelectorAll("summary").length, 0);
  const row = fold.querySelector("div.vfold-h");
  const toggle = row.querySelector("button");
  assert.deepStrictEqual(classesOf(toggle).slice(0, 3), ["btn", "btn-ghost", "btn-sm"]);
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "false", "drawn closed");
  // §B4: the chevron is the text glyph › (U+203A) in a span[aria-hidden], not an icon; the name is what is left of the button's text.
  assert.strictEqual(toggle.querySelectorAll("svg").length, 0, "no svg");
  const chev = toggle.querySelector("span");
  assert.strictEqual(chev.textContent, "\u203a");
  assert.strictEqual(chev.getAttribute("aria-hidden"), "true");
  assert.ok(classesOf(chev).includes("vfold-chev"));
  const named = toggle.children.filter((c) => !(c instanceof Node && c.getAttribute("aria-hidden") === "true"));
  assert.strictEqual(named.map((c) => c.textContent).join(""), "Stored values", "the accessible name is the text after the chevron");
  const panelId = fold.querySelector("div.vfold-b").id;
  assert.ok(panelId, "the list has an id");
  assert.strictEqual(toggle.getAttribute("aria-controls"), panelId, "and the toggle says it controls it");
  assert.strictEqual(row.querySelector("span.chip").textContent, "2");
  assert.ok(classesOf(row.querySelector("span.chip")).includes("tnum"));
  const note = row.querySelectorAll("span").find((s) => classesOf(s).includes("muted"));
  assert.strictEqual(note.textContent, "Write-only: Replace or Delete");
  const panel = fold.querySelector("div.vfold-b");
  assert.strictEqual(panel.hidden, true, "closed hides the body");
  toggle.onclick();
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "true");
  assert.strictEqual(panel.hidden, false);
  const set = btnIn(panel, "Set a value");
  assert.strictEqual(set.className, "link link-add", "Set a value is the accent + link inside the block");
  assert.deepStrictEqual(panel.querySelectorAll("button").map((b) => b.textContent), ["Set a value", "Replace", "Delete", "Replace", "Delete"]);
  // A repaint (Replace and Delete both reload) keeps it open.
  p.box.renderCredentials(m23View());
  const again = sectionOf(p.byId["creds-body"], "values");
  assert.strictEqual(again.querySelector("button").getAttribute("aria-expanded"), "true");
  assert.strictEqual(again.querySelector("div.vfold-b").hidden, false);
  // Closing it again is remembered the same way.
  again.querySelector("button").onclick();
  p.box.renderCredentials(m23View());
  assert.strictEqual(sectionOf(p.byId["creds-body"], "values").querySelector("div.vfold-b").hidden, true);
});

test("CSS: the Stored values disclosure draws no ▸/▾ and sizes and turns its glyph chevron", () => {
  assert.deepStrictEqual(CSS_RULES.filter((r) => /#creds|#cred-drawer/.test(r.selector) && /[▸▾]/.test(asText(r))).map((r) => r.selector), [], "no triangle glyph on the Credentials page");
  assert.deepStrictEqual(rulesNaming(/vfold/).filter((r) => r.decls.has("content")).map((r) => r.selector), [], "no pseudo-content on the disclosure");
  const chev = cssDecls(CR + " .vfold-chev");
  assert.strictEqual(chev.get("font-size"), "var(--t-lg)", "the size of the other folds' arrows (UI simplify E)");
  assert.strictEqual(chev.get("display"), "inline-block", "a transform does not apply to an inline box");
  assert.strictEqual(chev.get("color"), undefined, "it takes the label's colour");
  assert.strictEqual(cssDecls(CR + ' .vfold-t[aria-expanded="true"] .vfold-chev').get("transform"), "rotate(90deg)");
  assert.deepStrictEqual(rulesNaming(/\.vfold-t[^ ]* svg/).map((r) => r.selector), [], "no svg rule is left");
  assert.strictEqual(cssDecls(CR + " .vfold-b[hidden]").get("display"), "none", "the body's own display would otherwise show through [hidden]");
});

test("row actions: ghost Edit, danger Delete, each named for its row", () => {
  const p = page();
  const { tb } = tokenTable(p);
  const [edit, del] = tb.rows[0].querySelectorAll("button");
  assert.deepStrictEqual([edit.textContent, edit.className], ["Edit", "btn btn-ghost btn-sm"]);
  assert.deepStrictEqual([del.textContent, del.className], ["Delete", "btn btn-danger btn-sm"]);
  assert.strictEqual(edit.getAttribute("aria-label"), "Edit sentry-prod");
  assert.strictEqual(del.getAttribute("aria-label"), "Delete sentry-prod");
  // The cards (the phone) keep today's buttons.
  const card = p.box.credTokenCard(tok("sentry-prod"));
  assert.deepStrictEqual(card.querySelectorAll("button").map((b) => [b.textContent, b.className]), [["Edit", "btn"], ["Delete", "btn dgr"]]);
});

test("CSS: the kit's ghost, danger and small buttons get their values back from the page's `.btn` rules", () => {
  const legacy = cssDecls(CR + " .btn");
  assert.strictEqual(legacy.get("padding"), "5px 11px", "the rule being undone is still there (credentials.test.js, settings-shell.test.js pin it)");
  const sm = cssDecls(CR + " .btn.btn-sm");
  assert.strictEqual(sm.get("padding"), "0 8px");
  assert.strictEqual(sm.get("border-radius"), "var(--r-chip)");
  assert.strictEqual(sm.get("font-size"), "var(--t-sm)");
  const ghost = cssDecls(CR + " .btn.btn-ghost:where(:not(.pri))");
  assert.strictEqual(ghost.get("background"), "transparent");
  assert.strictEqual(ghost.get("color"), "var(--muted)");
  assert.strictEqual(ghost.get("border-color"), "transparent");
  // The hovers skip a disabled button (a Delete that is still referenced must not light up).
  const ghostHover = cssDecls(CR + " .btn.btn-ghost:where(:not(.pri)):where(:not(:disabled)):hover");
  assert.strictEqual(ghostHover.get("background"), "var(--hover)");
  assert.strictEqual(ghostHover.get("color"), "var(--fg)");
  const danger = cssDecls(CR + " .btn.btn-danger:where(:not(.pri))");
  assert.strictEqual(danger.get("background"), "transparent");
  assert.strictEqual(danger.get("color"), "var(--red)");
  assert.strictEqual(danger.get("border-color"), "rgba(240,106,106,.45)", "§B4: the Delete ring");
  const dangerHover = cssDecls(CR + " .btn.btn-danger:where(:not(.pri)):where(:not(:disabled)):hover");
  assert.strictEqual(dangerHover.get("background"), "var(--red-tint)");
  assert.strictEqual(dangerHover.get("border-color"), "var(--red)");
  const at = (sel) => DESK.indexOf(sel + " {");
  assert.ok(at(CR + " .btn.btn-danger:where(:not(.pri))") > at(CR + " .btn.dgr:hover"), "after the page's own button rules, or they would win");
  assert.ok(at(CR + " .btn.btn-ghost:where(:not(.pri))") > at(CR + " .btn:where(:not(.pri))"));
});

test("legacy ENV names are mono, in a two-column table with no header row", () => {
  const { body } = paintPage();
  const sec = sectionOf(body, "legacy");
  const table = sec.querySelector("table");
  assert.ok(table, "a table in table mode");
  assert.strictEqual(table.querySelectorAll("th").length, 0, "no header row (§A6)");
  assert.strictEqual(table.querySelector("colgroup").children.length, 2);
  const names = table.querySelectorAll("tr").map((r) => r.cells[0]);
  assert.deepStrictEqual(names.map((c) => c.textContent), ["ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"]);
  for (const c of names) assert.ok(classesOf(c.querySelector("span")).includes("mono"), c.textContent + " is mono");
  const note = sec.querySelector("p.ctab-note-top");
  assert.strictEqual(note.textContent, "Defined in config.json. Edit the file to change them, or move the value into the store.");
  assert.ok(note.parent.children.indexOf(note) < note.parent.children.indexOf(table), "the note sits above the table");
  // The phone's rows are as they were: the name is a <b>.
  const phone = paintPage(m23View(), { asPage: false }).body;
  assert.deepStrictEqual(phone.querySelectorAll("div.leg").map((r) => r.querySelector("b").textContent), ["ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"]);
});

test("names are mono, 'nothing' is muted, PROD and the seed mark are chips (§A6 rows)", () => {
  const { body } = paintPage(m23View({
    aws: [aws("culipulse-prod", { prod: true, mode: "sso_direct", used_by: ["gate-test-profile"] }), aws("from-file", { source: "config" })],
    github_apps: [ghApp("test-app")],
  }));
  const awsRows = sectionOf(body, "aws").querySelectorAll("tbody");
  const first = awsRows[0].rows[0].cells[0];
  assert.ok(classesOf(first.querySelector("div.c-main")).includes("mono"), "the connection name is mono");
  assert.deepStrictEqual(first.querySelectorAll("span").map((s) => [s.textContent, s.className]).filter((x) => x[1].includes("chip")), [["PROD", "chip chip-prod"]]);
  assert.strictEqual(first.querySelector("div.c-sub").textContent, "no elevation", "the sub-line is plain muted, not mono");
  assert.ok(awsRows[1].rows[0].cells[0].querySelectorAll("span").some((s) => s.className === "chip" && s.textContent === "from config.json"), "the seed mark is a neutral chip");
  const gh = sectionOf(body, "github").querySelector("tbody").rows[0];
  assert.ok(classesOf(gh.cells[0].querySelector("div.c-main")).includes("mono"));
  // Used by: muted exactly when it says "nothing" (§A6: the AWS row's profile name is plain, the GitHub App's "nothing" is muted).
  const usedBy = [awsRows[0].rows[0].cells[4], awsRows[1].rows[0].cells[4], gh.cells[3]];
  // The cell's own text is its .c-main; an ok AWS row also holds the Use in project button (read apart, below).
  assert.deepStrictEqual(usedBy.map((c) => c.querySelector("div.c-main").textContent), ["gate-test-profile", "nothing", "nothing"]);
  assert.deepStrictEqual(usedBy.map((c) => classesOf(c).includes("muted")), [false, true, true]);
  for (const c of [usedBy[0], usedBy[1]]) {
    const acts = c.querySelectorAll("button.c-act");
    assert.deepStrictEqual(acts.map((b) => b.textContent), ["Use in project\u2026"], "an ok AWS row's Used by cell holds one Use in project button");
  }
  assert.strictEqual(gh.cells[3].querySelectorAll("button").length, 0, "a GitHub App row has none");
});

test("table head and body share one colgroup (G16), and the head cells are the kit's .tbl ones", () => {
  const p = page();
  for (const [key, cols] of [["aws", 6], ["github", 5], ["token:sentry", 5]]) {
    const table = p.box.credTable({ key, title: key, entries: [] });
    assert.ok(classesOf(table).includes("tbl"), key + ": the kit's .tbl");
    assert.strictEqual(table.children[0].tag, "colgroup", key + ": the colgroup comes first");
    assert.strictEqual(table.children[0].children.length, cols);
    assert.strictEqual(table.querySelectorAll("th").length, cols, key + ": one column for each head cell");
  }
});

test("CSS: one set of column shares on the colgroup, the frame's head cells (12/500 muted, sentence case) and 7px rows", () => {
  const shares = [1, 2, 3, 4, 5].map((n) => cssDecls(CR + ' .ctab-sec:not([data-group="aws"]) .ctab col:nth-child(' + n + ")").get("width"));
  for (const w of shares) assert.match(w, /^\d+(\.\d+)?%$/);
  // Token 19.5, Env 26, Status 14.5, Used by 23, Actions 17 (fix round 1: Actions 16 -> 17 for Edit and Delete, taken from Token and Used by).
  assert.deepStrictEqual(shares, ["19.5%", "26%", "14.5%", "23%", "17%"]);
  assert.strictEqual(Math.round(shares.reduce((a, w) => a + parseFloat(w), 0) * 10) / 10, 100, "the five shares of the one colgroup are the whole table");
  assert.deepStrictEqual(rulesNaming(/\.ctab(?:-sec[^ ]*)?(?: \.ctab)? th:nth-child/).map((r) => r.selector), [], "no second set of shares on the head cells");
  const th = cssDecls(CR + " .ctab th");
  for (const k of ["text-transform", "letter-spacing", "font-size", "font-weight", "color"]) assert.strictEqual(th.get(k), undefined, "the kit's .tbl th stands: " + k);
  assert.strictEqual(cssDecls(".tbl th").get("font-size"), "var(--t-sm)");
  assert.strictEqual(cssDecls(".tbl th").get("font-weight"), "var(--w-medium)");
  assert.strictEqual(cssDecls(".tbl th").get("color"), "var(--muted)");
  const td = cssDecls(CR + " .ctab td");
  assert.strictEqual(td.get("padding-top"), "7px", "§B4: 7px rows");
  assert.strictEqual(td.get("padding-bottom"), "7px");
  assert.strictEqual(cssDecls(CR + " .ctab td:first-child").get("padding-left"), "16px");
  assert.strictEqual(cssDecls(CR + " .ctab td:last-child").get("padding-right"), "12px");
  const legacy = [1, 2].map((n) => cssDecls(CR + ' .ctab-sec[data-group="legacy"] .ctab col:nth-child(' + n + ")").get("width"));
  // C5 (ruling: the approved render wins): the canvas source says 45 / 55 but its colgroup style is lost in the render and in the approved PNG, which
  // draws 50 / 50 (410 + 410 of the 820px table).
  assert.deepStrictEqual(legacy, ["50%", "50%"], "§B4 as rendered in the approved frame M2.3: the legacy table's two halves");
  assert.strictEqual(legacy.reduce((a, w) => a + parseFloat(w), 0), 100);
});

// Plan 4 gate fix wave, Credentials (DIFF.md §3 C1 / C2 / C3).
test("CSS: machine text in a table is 12/18 (the frame's .mono.t-sm), and a chip inside it keeps the UI face, not the mono one (C1, C2)", () => {
  const mono = cssDecls(CR + " .ctab .c-main.mono");
  assert.strictEqual(mono.get("font-size"), "var(--t-sm)");
  assert.strictEqual(mono.get("line-height"), "var(--lh-sm)", "18px, not the 20px .c-main inherits");
  assert.strictEqual(cssDecls(":root").get("--lh-sm"), "18px");
  // The PROD chip sits inside a mono line (the connection name, the env name): the kit's .chip face is Inter (42.67px wide, not the mono 38.5px).
  assert.strictEqual(cssDecls(CR + " .ctab .c-main .chip").get("font-family"), "var(--font-ui)");
  assert.strictEqual(cssDecls(CR + " .ctab .c-main > * + .chip").get("margin-left"), "6px", "its 6px gap is untouched");
});

test("CSS: Lock now in the strip is the kit .btn's transparent border, not a --line ring (C3)", () => {
  const lock = cssDecls(CR + " .cstrip > #store-lock");
  assert.strictEqual(lock.get("border-color"), "transparent");
  assert.strictEqual(lock.get("margin-left"), "auto", "still at the right");
  assert.strictEqual(cssDecls(CR + " .btn:where(:not(.pri))").get("border-color"), "var(--line)", "the page's other secondary buttons keep their ring");
  assert.strictEqual(cssDecls(CR + " .btn:where(:not(.pri))").get("background"), "var(--raise)", "and Lock now keeps the --raise fill");
});

// A <p> has the UA's 1em margin (12px at 12px type), which the frame does not draw: §B4 puts a note flush against its table and
// the line of an empty section 12px under the head and 12px above the card's edge, not 12 above the text and 24 below (measured).
test("CSS: a note or an empty section's line has no outer margin (the p's UA margin would add 12px)", () => {
  assert.strictEqual(cssDecls(CR + " .ctab-sec > .hint").get("margin"), "0");
  assert.strictEqual(cssDecls(CR + " .ctab-sec > .ctab-note-top").get("margin"), "0", "Legacy secrets' note is flush above its table");
  assert.strictEqual(cssDecls(CR + " .cstrip-wrap > .hint").get("margin"), "-4px 0 0", "the honest note: 4px up under the strip, nothing below");
  assert.strictEqual(cssDecls(CR + " .vfold-b .hint").get("margin"), "0", "the Stored values panel's lines");
});

test("CSS: the strip, the section head and the section are the frame's (§B4)", () => {
  const strip = cssDecls(CR + " .cstrip");
  assert.strictEqual(strip.get("padding"), "8px 8px 8px 14px");
  assert.strictEqual(strip.get("gap"), "8px");
  assert.strictEqual(strip.get("border"), "0");
  assert.strictEqual(strip.get("background"), "var(--panel)", "the app.css .strip is amber: the page sets its own surface");
  assert.strictEqual(cssDecls(CR + " .cstrip > #store-lock").get("margin-left"), "auto", "Lock now sits at the right (the frame's spacer)");
  const head = cssDecls(CR + " .ctab-sec > .sec-h");
  assert.strictEqual(head.get("padding"), "12px 16px");
  assert.strictEqual(head.get("gap"), "12px");
  assert.strictEqual(head.get("border-bottom"), "1px solid var(--line)");
  assert.strictEqual(head.get("text-transform"), "none");
  assert.strictEqual(cssDecls(PG + " #creds-body").get("gap"), "10px", "§B4 `.m2-body-tight`");
  const under = cssDecls(CR + " .cstrip-wrap > .hint");
  assert.strictEqual(under.get("margin"), "-4px 0 0");
  assert.strictEqual(under.get("padding"), "0 2px");
});

test("CSS: the header menu is positioned under its trigger, above the page, and the trigger shows pressed while it is open", () => {
  const wrap = cssDecls(CR + " .cred-add");
  assert.strictEqual(wrap.get("position"), "relative");
  const pop = cssDecls(CR + " .cred-add > .menu");
  assert.strictEqual(pop.get("position"), "absolute");
  assert.strictEqual(pop.get("right"), "0");
  assert.strictEqual(pop.get("top"), "calc(100% + var(--sp-1))");
  assert.ok(Number(pop.get("z-index")) >= 30);
  assert.strictEqual(cssDecls(CR + ' .cred-add > .btn:where(:not(.pri))[aria-expanded="true"]').get("background"), "var(--raise)");
});

// --- #341 P1 hints: what a field does, in the Credentials forms ---------------------------------------------------

const hintOf = (root, startsWith) => root.querySelectorAll("p.hint").find((h) => h.textContent.startsWith(startsWith));

test("Set a value: the Id hint sends an agent's token to Add service token and no longer names a profile secret", () => {
  const p = page({ tab: true });
  const body = p.byId["creds-body"];
  vmEval(p, 'credValueForm("")');
  const hint = hintOf(body, "Letters, digits");
  assert.ok(hint, "the Id hint is drawn");
  assert.ok(hint.textContent.includes("Add service token"), hint.textContent);
  assert.ok(!hint.textContent.includes("profile secret"), hint.textContent);
  vmEval(p, 'credValueForm("MY_ID")');
  assert.ok(!hintOf(body, "Letters, digits"), "a replace has a fixed id and no hint");
});

test("AWS Advanced: extra hosts say they add to the defaults, the S3 field says other reads are denied, and SSO direct hides the S3 one", async () => {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = awsReply();
  await awsTick(p, opts, "acme-dev");
  const hosts = hintOf(opts.host, "Added to the websites");
  assert.ok(opts.host.textContent.includes("Extra websites the agent may reach") && !/Extra hosts/.test(opts.host.textContent), "the field's label says websites (spec §6)");
  assert.ok(hosts, "the extra-hosts hint is drawn");
  assert.ok(/on top of the built-in list/.test(hosts.textContent) && !/allowed hosts/.test(hosts.textContent) && hosts.textContent.includes("Anthropic"), hosts.textContent);
  const s3 = hintOf(opts.host, "The agent may read objects only");
  assert.ok(s3, "the S3 hint is drawn");
  assert.ok(/other S3 object reads are denied/i.test(s3.textContent), s3.textContent);
  assert.ok(/except in the box buckets an elevate window may use \(set in the config file\)/.test(s3.textContent), "the elevate box_bucket_prefix exception is named: " + s3.textContent);
  const col = (h) => h.closest("div.fcol");
  assert.strictEqual(col(s3).hidden, false);
  vmEval(p, 'awsSetMode(awsFlow.rows[0], "sso_direct")');
  assert.strictEqual(col(s3).hidden, true, "the S3 field and its hint stay hidden in SSO direct mode");
  assert.strictEqual(col(hosts).hidden, false, "extra hosts still apply there");
});

test("GitHub App Key file: the hint names the owner, symlink and 600 rules, in add and in edit", async () => {
  for (const entry of [null, { name: "my-bot", client_id: "Iv1.abc" }]) {
    const p = page({ tab: true });
    const { opts } = hostOpts();
    p.box.reply = credReply();
    await p.box.credAppForm(entry, opts);
    opts.host.querySelectorAll("a").find((a) => a.textContent === "Advanced: use a file instead").onclick();
    const hint = hintOf(opts.host, "An absolute path");
    assert.ok(hint, (entry ? "edit" : "add") + ": the Key file hint is drawn");
    for (const w of ["owned by", "symlink", "600", "restart"]) assert.ok(hint.textContent.includes(w), w + ": " + hint.textContent);
  }
});

// AWS edit: the source profile and region fields suggest what the host already has (datalists), free text kept.
const editEntry = { name: "web-conn", source_profile: "base", role_arn: "arn:aws:iam::111111111111:role/agentbox-dev", region: "eu-west-1", mode: "assume" };
const hostProfilesReply = (profiles) => (path) => {
  if (path === "/api/credentials/aws/host-profiles") return { profiles };
  if (path === "/api/credentials/aws/check") return { assume: "ok", verdict: "read_only" };
  return {};
};
const listOptions = (root, key) => {
  const input = root.querySelectorAll("input").find((i) => i.id && i.id.endsWith("-" + key));
  const dl = root.querySelectorAll("datalist").find((d) => d.id === input.attrs.list);
  return { input, values: dl ? dl.children.map((o) => o.value) : null };
};
const editPuts = (p) => p.calls.filter((c) => c.method === "PUT");

test("AWS edit fetches host profiles once and suggests them; typed free text is what saves", async () => {
  const p = page({ tab: true });
  p.box.reply = hostProfilesReply([
    { name: "sandbox", kind: "sso", region: "ap-southeast-1", selectable: true },
    { name: "second", kind: "assume-role", region: "", selectable: true },
    { name: "locked", kind: "sso", region: "us-west-2", selectable: false, note: "no SSO session" },
  ]);
  p.box.awsOpenEdit(editEntry);
  await settle();
  assert.strictEqual(p.calls.filter((c) => c.path === "/api/credentials/aws/host-profiles").length, 1, "once per open");
  const body = p.byId["creds-body"];
  const sp = listOptions(body, "source_profile");
  assert.deepStrictEqual(sp.values, ["sandbox", "second"], "selectable profiles only");
  const rg = listOptions(body, "region");
  assert.deepStrictEqual(rg.values.slice(0, 2), ["ap-southeast-1", "us-west-2"], "regions the host's profiles name come first");
  assert.strictEqual(rg.values.filter((r) => r === "us-east-1").length, 1, "then the built-in list, each once");
  assert.ok(!sp.input.readOnly, "an edit's source profile is editable");
  sp.input.value = "my-custom";
  sp.input.oninput();
  await p.box.awsCheckAll();
  await p.box.awsSaveAll();
  assert.strictEqual(editPuts(p)[0].body.connection.source_profile, "my-custom");
});

test("AWS edit: a profile list that fails or is empty leaves plain free-text inputs that still save", async () => {
  for (const how of ["500", "empty"]) {
    const p = page({ tab: true });
    p.box.reply = how === "500"
      ? (path) => { if (path === "/api/credentials/aws/host-profiles") throw Object.assign(new Error("boom"), { status: 500 }); return path.endsWith("/check") ? { assume: "ok", verdict: "read_only" } : {}; }
      : hostProfilesReply([]);
    p.box.awsOpenEdit(editEntry);
    await settle();
    const body = p.byId["creds-body"];
    assert.deepStrictEqual(listOptions(body, "source_profile").values, [], how + ": no profile suggestions");
    assert.ok(listOptions(body, "region").values.includes("us-east-1"), how + ": the built-in regions still suggest");
    assert.ok(!/Could not read/.test(body.textContent), how + ": no error text on the form");
    const rg = listOptions(body, "region");
    rg.input.value = "eu-north-9";
    rg.input.oninput();
    await p.box.awsCheckAll();
    await p.box.awsSaveAll();
    assert.strictEqual(editPuts(p)[0].body.connection.region, "eu-north-9", how);
  }
});

test("AWS add: the source profile stays read-only with no list, and region suggests from the host's profiles", async () => {
  const p = page({ tab: true });
  p.box.reply = awsReply();
  const opts = hostOpts().opts;
  await awsTick(p, opts, "acme-dev");
  const sp = listOptions(opts.host, "source_profile");
  assert.strictEqual(sp.input.readOnly, true);
  assert.strictEqual(sp.values, null, "no list on a read-only field");
  const rg = listOptions(opts.host, "region");
  assert.strictEqual(rg.values[0], "eu-west-1");
  assert.strictEqual(rg.values.filter((r) => r === "eu-west-1").length, 1);
});

// --- #168 G1: kind glyphs on the Add credential menu, the section heads and the edit heading ----------------------------------
const glyphsIn = (root) => root.querySelectorAll("svg").map((n) => n.getAttribute("data-icon"));
const tokenGroup = (entries) => ({ key: "token:x", title: "X", entries });

test("Add credential menu: the three rows carry cloud, si:github and key-round, each hidden from assistive tech", () => {
  const p = page();
  const { pop } = headWithTrigger(p);
  const rows = menuRows(pop);
  assert.deepStrictEqual(rows.map((r) => glyphsIn(r)), [["cloud"], ["si:github"], ["key-round"]]);
  for (const r of rows) {
    const slot = r.querySelector("span.menu-icon");
    assert.strictEqual(slot.getAttribute("aria-hidden"), "true");
    assert.strictEqual(slot.querySelector("svg").getAttribute("width"), "14");
  }
});

test("section glyph from template: the table head draws it at 16 px before the title, the count chip stays last", () => {
  const p = page({ width: 1200 });
  const sec = p.box.credSection(tokenGroup([{ ...tok("s", {}), template: "sentry" }]));
  assert.ok(classesOf(sec).includes("ctab-sec"), "table mode");
  const h2 = sec.querySelector("h2");
  assert.deepStrictEqual(glyphsIn(sec.querySelector("div.sec-h")), ["si:sentry"]);
  assert.strictEqual(h2.children[0].getAttribute("data-icon"), "si:sentry", "first in the heading, before its text");
  assert.strictEqual(h2.children[0].getAttribute("width"), "16");
  assert.strictEqual(h2.textContent, "X", "the glyph adds no text");
  assert.strictEqual(sec.querySelector("span.chip").textContent, "1");
});

test("section glyph from template: free-text provider, mixed templates and a missing template draw key-round", () => {
  const p = page({ width: 1200 });
  for (const entries of [[{ ...tok("a", {}), provider: "sentry" }], [{ ...tok("a", {}), template: "sentry" }, { ...tok("b", {}), template: "other" }], [{ ...tok("a", {}), template: "constructor" }]]) {
    assert.deepStrictEqual(glyphsIn(p.box.credSection(tokenGroup(entries)).querySelector("div.sec-h")), ["key-round"]);
  }
});

test("section glyph: AWS and GitHub Apps draw their kind, Stored values and Legacy secrets none", () => {
  const p = page({ width: 1200 });
  const head = (g) => {
    const sec = p.box.credSection(g);
    return glyphsIn(sec.querySelector("div.sec-h") || sec);
  };
  assert.deepStrictEqual(head({ key: "aws", title: "AWS", entries: [] }), ["cloud"]);
  assert.deepStrictEqual(head({ key: "github", title: "GitHub Apps", entries: [] }), ["si:github"]);
  assert.deepStrictEqual(glyphsIn(p.box.credSection({ key: "values", title: "Stored values", entries: [] })), []);
  assert.deepStrictEqual(glyphsIn(p.box.credSection({ key: "legacy", title: "Legacy secrets", entries: [{ name: "l", status: "ok", kind: "legacy" }] })), []);
});

test("section glyph: the card layout (a phone's modal, or a narrow window) gains no glyph", () => {
  for (const q of [page({ asPage: false, width: 1200 }), page({ width: 300 })]) {
    for (const g of [{ key: "aws", title: "AWS", entries: [] }, { key: "github", title: "GitHub Apps", entries: [] }, tokenGroup([{ ...tok("s", {}), template: "sentry" }])]) {
      assert.deepStrictEqual(glyphsIn(q.box.credSection(g)), [], g.key);
    }
  }
});

test("edit heading: a GitHub App edit carries si:github at 16 px before the name, an Add has none, a phone's modal has none", async () => {
  const p = page({ tab: true });
  p.box.reply = credReply();
  await p.box.credAppForm({ name: "test-app", client_id: "Iv1.x", key_ref_kind: "store" });
  const title = p.byId["creds-body"].querySelector("span.grow");
  assert.strictEqual(title.textContent, "test-app", "no text from the glyph");
  assert.strictEqual(title.children[0].getAttribute("data-icon"), "si:github");
  assert.strictEqual(title.children[0].getAttribute("width"), "16");

  const add = page({ tab: true });
  add.box.reply = credReply();
  await add.box.credAppForm(null);
  assert.deepStrictEqual(glyphsIn(add.byId["creds-body"].querySelector("span.grow")), [], "the Add heading says GitHub App in words");

  const phone = page({ tab: true, asPage: false });
  phone.box.reply = credReply();
  await phone.box.credAppForm({ name: "test-app", client_id: "Iv1.x", key_ref_kind: "store" });
  assert.deepStrictEqual(glyphsIn(phone.byId["creds-body"].querySelector("span.grow")), [], "phone frozen");
});

// #374: the acknowledgement box on an sso_direct row whose permission set is not read-only.
const ACK_TEXT = "I understand: the agent gets everything this permission set allows, now or later, for the whole session, with no read-only default and no write window. CuliBox lists what it found above.";
const ackGate = (over) => ({ gate: { state: "not_read_only", reason: "", role_arn: "arn:aws:iam::123456789012:role/x", refused: [{ pattern: "iam:*", why: "writes" }], missing_perms: [] }, ack_eligible: true, expires: "", ...over });
const ackBoxOf = (root) => root.querySelectorAll("input").filter((i) => i.type === "checkbox").find((i) => i.parent && /I understand: the agent gets everything/.test(i.parent.textContent));

async function ackPage(checkRes, post) {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = (path, opt) => {
    if (path === "/api/credentials/aws/host-profiles") return { profiles: awsHostProfiles };
    if (path === "/api/credentials/aws/check") return typeof checkRes === "function" ? checkRes() : checkRes;
    if (path === "/api/credentials/aws" && post) return post(JSON.parse(opt.body));
    return {};
  };
  await awsTick(p, opts, "acme-dev");
  vmEval(p, 'awsSetMode(awsFlow.rows[0], "sso_direct")');
  await p.box.awsCheckAll();
  await settle();
  return { p, opts };
}

// Task 7: the write-role preselect, its note and the other new AWS add/edit pieces are drawn on the desktop page only (F9).
const ROLE_ACCT = "arn:aws:iam::210987654321:role/";
const pairRoles = ["agentbox-agent", "agentbox-agent-write"].map((n) => ({ name: n, arn: ROLE_ACCT + n }));
const ssoHostProfile = { name: "corp", kind: "sso", sso_account_id: "210987654321", sso_role_name: "AdministratorAccess", region: "eu-west-1", selectable: true };
function rolesReply(roles) {
  return (path) => {
    if (path === "/api/credentials/aws/host-profiles") return { profiles: [ssoHostProfile] };
    if (path === "/api/credentials/aws/roles") return { roles };
    return {};
  };
}
// An add flow with the SSO profile ticked and Find roles answered; returns the row.
async function findRolesPage(asPage, roles = pairRoles) {
  const p = page({ tab: true, asPage });
  const { opts } = hostOpts();
  p.box.reply = rolesReply(roles);
  p.box.awsOpenAdd(opts);
  await settle();
  const tick = opts.host.querySelectorAll("input").find((i) => i.type === "checkbox");
  tick.checked = true; tick.onchange();
  await vmEval(p, "awsFindRoles(awsFlow.rows[0])");
  await settle();
  return { p, opts, row: vmEval(p, "awsFlow.rows[0]") };
}

test("T7 desktop add: Find roles fills the write role as the elevate role, opens Advanced and shows the note", async () => {
  const { opts, row } = await findRolesPage(true);
  assert.strictEqual(row.role_arn, ROLE_ACCT + "agentbox-agent");
  assert.strictEqual(row.elevRole, ROLE_ACCT + "agentbox-agent-write");
  assert.strictEqual(row.elevInput.value, row.elevRole);
  assert.strictEqual(row.advDetails.open, true);
  assert.strictEqual(row.elevNoteEl.hidden, false);
  assert.ok(row.elevNoteEl.textContent.includes("Filled in from this account: agentbox-agent-write"), row.elevNoteEl.textContent);
  assert.ok(opts.host.querySelectorAll("span").some((b) => b.className.includes("rolebdg") && b.textContent === "write role"));
});

test("T7 phone add: the base is agentbox-agent, no write preselect, no write role badge, no command block", async () => {
  const { opts, row } = await findRolesPage(false);
  assert.strictEqual(row.role_arn, ROLE_ACCT + "agentbox-agent");
  assert.strictEqual(row.elevRole, "");
  assert.strictEqual(row.elevInput.value, "");
  assert.strictEqual(row.advDetails.open, false);
  assert.strictEqual(row.elevNoteEl.hidden, true);
  assert.ok(!opts.host.querySelectorAll("span").some((b) => b.textContent === "write role"));
  assert.strictEqual(opts.host.querySelectorAll("pre").length, 0);
});

test("T7 desktop and phone: an empty role list prints the terraform line on the desktop only", async () => {
  const d = await findRolesPage(true, []);
  const pre = d.opts.host.querySelectorAll("pre");
  assert.strictEqual(pre.length, 1);
  assert.ok(pre[0].textContent.includes("-var 'sso_permission_sets=[\"AdministratorAccess\"]'"), pre[0].textContent);
  assert.ok(d.opts.host.querySelectorAll("button").some((b) => b.textContent === "Copy"));
  const ph = await findRolesPage(false, []);
  assert.strictEqual(ph.opts.host.querySelectorAll("pre").length, 0);
  assert.ok(!ph.opts.host.querySelectorAll("button").some((b) => b.textContent === "Copy"));
  assert.ok(ph.opts.host.querySelectorAll("a").some((a) => a.textContent === "How to create the agent role"), "the guide link stays");
});

test("T7 edit: Find roles never fills the elevate role", async () => {
  const p = page({ tab: true });
  p.box.reply = rolesReply(pairRoles);
  p.box.awsOpenEdit({ name: "web-conn", source_profile: "corp", role_arn: "", region: "eu-west-1", mode: "assume" });
  await settle();
  await vmEval(p, "awsFindRoles(awsFlow.rows[0])");
  await settle();
  const row = vmEval(p, "awsFlow.rows[0]");
  assert.ok(row.roles && row.roles.length === 2, "the listing was read");
  assert.strictEqual(row.elevRole, "");
  assert.strictEqual(row.elevNoteEl.hidden, true);
});

test("T7 sso_direct: Find roles never fills the elevate role", async () => {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = rolesReply(pairRoles);
  p.box.awsOpenAdd(opts);
  await settle();
  const tick = opts.host.querySelectorAll("input").find((i) => i.type === "checkbox");
  tick.checked = true; tick.onchange();
  vmEval(p, 'awsSetMode(awsFlow.rows[0], "sso_direct")');
  await vmEval(p, "awsFindRoles(awsFlow.rows[0])");
  await settle();
  const row = vmEval(p, "awsFlow.rows[0]");
  assert.ok(row.roles && row.roles.length === 2, "the listing was read");
  assert.strictEqual(row.elevRole, "");
  assert.strictEqual(row.elevNoteEl.hidden, true);
});

test("T7 Trust missing: the desktop names the permission set and the principal; the phone keeps the general sentence", async () => {
  const help = (p) => vmEval(p, "CRED_TRUST_HELP");
  const d = await findRolesPage(true);
  d.row.assume = "denied";
  vmEval(d.p, "awsPaintRes(awsFlow.rows[0])");
  assert.ok(d.opts.host.textContent.includes('add "AdministratorAccess" to sso_permission_sets'), "desktop names the permission set");
  assert.ok(d.opts.host.textContent.includes("Trusted principal needed:"));
  assert.ok(d.opts.host.querySelectorAll("code").some((c) => c.textContent === "arn:aws:iam::210987654321:role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_AdministratorAccess_*"));
  const ph = await findRolesPage(false);
  ph.row.assume = "denied";
  vmEval(ph.p, "awsPaintRes(awsFlow.rows[0])");
  assert.ok(ph.opts.host.textContent.includes(help(ph.p)), "phone: today's sentence");
  assert.ok(!ph.opts.host.textContent.includes("Trusted principal needed"));
  assert.ok(!ph.opts.host.textContent.includes("sso_permission_sets"));
});

test("#425 Trust missing: both widths get Copy request for the admin, with the role ARN and the right principal", async () => {
  const REQ = (who) => "Please let " + who + " assume\nthe role " + ROLE_ACCT + "agentbox-agent for read-only use by CuliBox: its trust policy needs to allow sts:AssumeRole and\n" +
    "sts:SetSourceIdentity for that principal, and that principal needs permission to call sts:AssumeRole on the role. CuliBox does not need write access through this role.";
  const sso = "arn:aws:iam::210987654321:role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_AdministratorAccess_*";
  const SIGNER = "arn:aws:sts::210987654321:assumed-role/AWSReservedSSO_AdministratorAccess_0123456789abcdef/ana";
  const askBtn = (host) => host.querySelectorAll("button").filter((b) => b.textContent === "Copy request for the admin");
  for (const asPage of [true, false]) {
    const w = await findRolesPage(asPage);
    const copied = [];
    w.p.box.copyText = (t, done) => { copied.push(t); done(true); };
    w.row.assume = "denied";
    vmEval(w.p, "awsPaintRes(awsFlow.rows[0])");
    assert.strictEqual(askBtn(w.opts.host).length, 1, "one button, asPage=" + asPage);
    askBtn(w.opts.host)[0].onclick();
    assert.deepStrictEqual(copied, [REQ(asPage ? sso : "the identity of AWS profile corp")], "no signer_arn: pattern on the desktop, profile on the phone");
    w.row.signerArn = SIGNER;
    vmEval(w.p, "awsPaintRes(awsFlow.rows[0])");
    assert.strictEqual(askBtn(w.opts.host).length, 1);
    askBtn(w.opts.host)[0].onclick();
    assert.strictEqual(copied[1], REQ(sso), "the server's SSO session reads as the permission-set pattern, on both widths");
    if (!asPage) {
      assert.ok(w.opts.host.textContent.includes(vmEval(w.p, "CRED_TRUST_HELP")), "the phone keeps today's sentence");
      assert.ok(!w.opts.host.textContent.includes("sso_permission_sets"));
    } else {
      assert.ok(w.opts.host.textContent.includes('add "AdministratorAccess" to sso_permission_sets'), "the permission-set sentence stays");
    }
  }
});

test("#425 Trust missing: a copy that fails says Could not copy on the button", async () => {
  const w = await findRolesPage(true);
  w.p.box.copyText = (_t, done) => done(false);
  w.row.assume = "denied";
  vmEval(w.p, "awsPaintRes(awsFlow.rows[0])");
  const btn = () => w.opts.host.querySelectorAll("button").find((b) => b.textContent === "Copy request for the admin" || b.textContent === "Could not copy" || b.textContent === "Request copied");
  btn().onclick();
  assert.strictEqual(btn().textContent, "Could not copy");
  w.p.box.copyText = (_t, done) => done(true);
  btn().onclick();
  assert.strictEqual(btn().textContent, "Request copied");
});

test("#425 Trust missing: the check answer's signer_arn reaches the row; other verdicts draw no request button", async () => {
  const w = await findRolesPage(true);
  w.p.box.reply = (path) => (path === "/api/credentials/aws/check" ? { assume: "denied", reason: "assume_denied", signer_arn: "arn:aws:sts::210987654321:assumed-role/X/ana" } : {});
  await vmEval(w.p, "awsCheckRow(awsFlow.rows[0])");
  await settle();
  assert.strictEqual(vmEval(w.p, "awsFlow.rows[0].signerArn"), "arn:aws:sts::210987654321:assumed-role/X/ana");
  const n = () => w.opts.host.querySelectorAll("button").filter((b) => b.textContent === "Copy request for the admin").length;
  assert.strictEqual(n(), 1);
  w.p.box.reply = (path) => (path === "/api/credentials/aws/check" ? { assume: "ok", verdict: "none_found" } : {});
  await vmEval(w.p, "awsCheckRow(awsFlow.rows[0])");
  await settle();
  assert.strictEqual(vmEval(w.p, "awsFlow.rows[0].signerArn"), "", "a new answer clears the old signer");
  assert.strictEqual(n(), 0);
  w.row.assume = "sso_expired";
  vmEval(w.p, "awsPaintRes(awsFlow.rows[0])");
  assert.strictEqual(n(), 0);
});

test("the roles note's agent-role link carries the app's link class", async () => {
  const p = page({ tab: true });
  const { opts } = hostOpts();
  p.box.reply = (path) => {
    if (path === "/api/credentials/aws/host-profiles") return { profiles: awsHostProfiles };
    if (path === "/api/credentials/aws/roles") return { roles: [] };
    return {};
  };
  await awsTick(p, opts, "acme-dev");
  await vmEval(p, "awsFindRoles(awsFlow.rows[0])");
  await settle();
  const link = opts.host.querySelectorAll("a").find((a) => a.textContent === "How to create the agent role");
  assert.ok(link, "the roles note links the agent-role doc");
  assert.ok(link.classList.contains("lnk"), link.className);
});

test("sso_direct ack: an eligible gate draws an unticked checkbox with the coverage text and the agent-role link; Save waits for the tick", async () => {
  const { p, opts } = await ackPage(ackGate());
  const cb = ackBoxOf(opts.host);
  assert.ok(cb, "the acknowledge checkbox is drawn");
  assert.strictEqual(cb.checked, false);
  assert.ok(cb.parent.textContent.includes(ACK_TEXT), cb.parent.textContent);
  const link = opts.host.querySelectorAll("a").find((a) => a.textContent === "How to create the agent role");
  assert.ok(link, "the agent-role link");
  assert.strictEqual(link.href, vmEval(p, "AWS_AGENT_ROLE_DOC"));
  assert.ok(link.classList.contains("lnk"), "styled as the app's links, readable on the dark-red box: " + link.className);
  assert.ok(/The agent role is the recommended default\./.test(opts.host.textContent));
  await p.box.awsSaveAll();
  assert.strictEqual(p.calls.filter((c) => c.method === "POST" && c.path === "/api/credentials/aws").length, 0, "no save without the tick");
  cb.checked = true; cb.onchange();
  await p.box.awsSaveAll();
  const posts = p.calls.filter((c) => c.method === "POST" && c.path === "/api/credentials/aws");
  assert.strictEqual(posts.length, 1);
  assert.deepStrictEqual(posts[0].body.ack_full_access, { refused: ["iam:*"], missing_perms: [] });
});

test("sso_direct ack: a transient or ineligible gate draws no checkbox; a read-only one saves with no ack_full_access", async () => {
  for (const res of [ackGate({ gate: { state: "unverified", reason: "timeout", refused: [] }, ack_eligible: false }), ackGate({ ack_eligible: false }), ackGate({ ack_eligible: undefined })]) {
    const { opts } = await ackPage(res);
    assert.strictEqual(ackBoxOf(opts.host), undefined);
  }
  const { p } = await ackPage({ gate: { state: "read_only", refused: [] }, ack_eligible: false, expires: "" });
  await p.box.awsSaveAll();
  const post = p.calls.find((c) => c.method === "POST" && c.path === "/api/credentials/aws");
  assert.ok(post);
  assert.strictEqual("ack_full_access" in post.body, false);
});

test("sso_direct ack: a 409 ack_stale shows the new gate, the stale message and an unticked box", async () => {
  const fresh = ackGate({ gate: { state: "unverified", reason: "missing_permissions", refused: [], missing_perms: ["iam:GetPolicy"] } });
  const { p, opts } = await ackPage(ackGate(), () => {
    const e = new Error("conflict"); e.status = 409; e.code = "not_read_only";
    e.body = { code: "not_read_only", gate: fresh.gate, ack_eligible: true, ack_stale: true };
    throw e;
  });
  const cb = ackBoxOf(opts.host);
  cb.checked = true; cb.onchange();
  await p.box.awsSaveAll();
  await settle();
  const cb2 = ackBoxOf(opts.host);
  assert.ok(cb2, "the box is drawn again for the new gate");
  assert.strictEqual(cb2.checked, false);
  assert.ok(opts.host.textContent.includes("The permission set changed since you checked it; review and acknowledge again."));
  assert.ok(opts.host.textContent.includes("iam:GetPolicy"), "the new gate is shown");
});

test("sso_direct ack on an edit of a full-access connection: the note says it is acknowledged; an ack_stale 409 needs a new tick", async () => {
  const p = page({ tab: true });
  const fresh = ackGate();
  let n = 0;
  p.box.reply = (path, opt) => {
    if (path === "/api/credentials/aws/host-profiles") return { profiles: awsHostProfiles };
    if (path === "/api/credentials/aws/check") return ackGate();
    if (path.startsWith("/api/credentials/aws/") && opt && opt.method === "PUT") {
      if (++n === 1) { const e = new Error("conflict"); e.status = 409; e.code = "not_read_only"; e.body = { code: "not_read_only", gate: fresh.gate, ack_eligible: true, ack_stale: true }; throw e; }
      return {};
    }
    return {};
  };
  p.box.awsOpenEdit({ name: "sbx", source_profile: "acme-dev", region: "eu-west-1", mode: "sso_direct", full_access: true });
  await settle();
  await p.box.awsCheckAll();
  await settle();
  const root = p.byId["creds-body"];
  assert.ok(ackBoxOf(root), "the box is drawn");
  assert.strictEqual(ackBoxOf(root).checked, false);
  assert.ok(root.textContent.includes("Already acknowledged; tick again only to acknowledge a change."));
  await p.box.awsSaveAll();
  await settle();
  const puts = () => p.calls.filter((c) => c.method === "PUT");
  assert.strictEqual(puts().length, 1);
  assert.strictEqual("ack_full_access" in puts()[0].body, false, "stored ack covers the first save");
  assert.ok(root.textContent.includes("The permission set changed since you checked it"));
  assert.ok(!root.textContent.includes("Already acknowledged"), "a stale ack is not 'already acknowledged'");
  await p.box.awsSaveAll();
  assert.strictEqual(puts().length, 1, "blocked until the box is ticked again");
  const cb = ackBoxOf(root);
  assert.strictEqual(cb.checked, false);
  cb.checked = true; cb.onchange();
  await p.box.awsSaveAll();
  assert.strictEqual(puts().length, 2);
  assert.deepStrictEqual(puts()[1].body.ack_full_access, { refused: ["iam:*"], missing_perms: [] });
});

// --- "Use in project…": the desktop page adds a connection to a Box profile after naming the access ---------------------------

const USE_PROFILES = [
  { name: "p-host", editable: true, source: "runtime", runtime: "host" },
  { name: "p-box", editable: true, source: "runtime", runtime: "box", aws_connections: ["other"] },
  { name: "cfg", source: "config", runtime: "box" },
];
const USE_DOC = { name: "p-box", rev: "rev1", schema: "sch1", runtime: "box", bin: "claude", aws_connections: ["other"], github: { owners: [] } };

// A Host project's tokens reach the agent with no box: the empty Tokens card does not speak of one.
test("the empty Tokens card says the agent gets a token, on Box or Host", () => {
  const { box } = page();
  const text = box.credTokensEmpty().textContent;
  assert.match(text, /, and the agent gets it as an environment variable\.$/);
});

test("the line under Use in project offers no write window on a computer without boxes", () => {
  const entry = { name: "sandbox", account_id: "123456789012", role_arn: "arn:aws:iam::123456789012:role/reader", elevate: { role_arn: "arn:aws:iam::123456789012:role/writer" } };
  for (const [meta, runtime, offered] of [[true, "", false], [true, "runc", true], [false, "", true]]) {
    const { box } = page();
    const ctx = vm.createContext(box);
    for (const f of ["tier.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
    new vm.Script("var metaLoaded = " + meta + "; var boxRuntime = " + JSON.stringify(runtime) + ";").runInContext(ctx);
    assert.strictEqual(box.credUseLine(entry, "p1").includes("write windows on request"), offered, meta + " " + runtime);
  }
});

// A page with the profile page's globals the Use panel calls: the revision/schema helpers (profileform.js, the real ones), the
// page's schema pin, the save path (cdSendProfile goes through the page's api, so p.calls sees it) and the two list refreshes.
function usePage(opts, entries, replies) {
  const p = page({ width: 900, ...opts });
  for (const f of ["tier.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(vm.createContext(p.box));
  p.box.pfSchema = { get: () => "sch-page" };
  p.box.cdSendProfile = (pth, method, body) => p.box.api(pth, { method, headers: {}, body: JSON.stringify(body) });
  p.box.listsRefreshed = 0; p.box.quietRefreshed = 0;
  p.box.refreshCredLists = () => { p.box.listsRefreshed++; };
  p.box.refreshProfilesQuiet = () => { p.box.quietRefreshed++; };
  const r = Object.assign({ list: USE_PROFILES, doc: USE_DOC }, replies);
  p.box.reply = (pth, opt) => {
    if (pth === "/api/profiles") return typeof r.list === "function" ? r.list() : r.list;
    if (opt && opt.method === "PUT") { if (r.put) return r.put(JSON.parse(opt.body)); return { rev: "rev2" }; }
    return typeof r.doc === "function" ? r.doc() : r.doc;
  };
  p.box.renderCredentials(m23View({ aws: entries || [aws("sandbox", { used_by: [] })] }));
  return p;
}
const usePanel = (p) => p.byId["creds-body"].querySelector(".cred-use");
const useBtn = (p) => p.byId["creds-body"].querySelectorAll("button").find((b) => b.className.includes("c-act"));
const panelBtn = (p, label) => usePanel(p).querySelectorAll("button").find((b) => b.textContent === label);
const choose = (p, name) => { const sel = usePanel(p).querySelector("select"); sel.value = name; sel.onchange(); };
const writes = (p) => p.calls.filter((c) => c.method !== "GET");

test("Use in project: the button opens one panel that reads the profiles, lists the ineligible ones disabled with their reason, and picks nothing", async () => {
  const p = usePage();
  const b = useBtn(p);
  assert.strictEqual(b.getAttribute("aria-label"), "Use in project… sandbox");
  assert.ok(b.parent.parent.cells && b.parent.parent.cells.indexOf(b.parent) === 4, "in the Used by cell");
  b.onclick();
  assert.match(usePanel(p).textContent, /Loading projects/, "drawn at once, before the list answers");
  await settle();
  const panel = usePanel(p);
  assert.strictEqual(panel.querySelector("p").textContent, "Use sandbox in a project");
  const opts = panel.querySelectorAll("option");
  assert.deepStrictEqual(opts.map((o) => [o.textContent, !!o.disabled]), [
    ["Choose a project…", false],
    ["cfg — set in the config file", true],
    ["p-box", false],
    ["p-host", false],
  ]);
  assert.strictEqual(panel.querySelector("select").value, "", "nothing is preselected");
  assert.strictEqual(panelBtn(p, "Add to project").disabled, true, "Add waits for a choice");
  assert.ok(panel.textContent.includes("Running sessions keep what they have."));
  assert.strictEqual(Node.active, panel.querySelector("select"), "focus lands on the picker");
  assert.deepStrictEqual(p.calls, [{ path: "/api/profiles", method: "GET" }]);
});

test("Use in project: a choice names the access (role, write windows, full access, PROD) before anything is saved", async () => {
  const p = usePage({}, [aws("sandbox", { prod: true, elevate: { role_arn: "arn:aws:iam::123456789012:role/agentbox-agent-write", max_minutes: 60 } })]);
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  const line = usePanel(p).querySelectorAll("p").find((x) => x.className === "cred-use-line");
  assert.strictEqual(line.textContent, "Sessions of p-box started from now on can use sandbox (account 123456789012, agentbox-agent) · write windows on request (agentbox-agent-write) · PROD");
  assert.strictEqual(panelBtn(p, "Add to project").disabled, false);
  assert.deepStrictEqual(writes(p), [], "a choice writes nothing");
});

test("Use in project: Add reads the profile, saves it with the connection added, its revision and the page's schema, then reloads", async () => {
  const p = usePage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  assert.strictEqual(panelBtn(p, "Add to project").disabled, true, "busy: no second press");
  assert.strictEqual(panelBtn(p, "Cancel").disabled, true);
  await settle();
  assert.deepStrictEqual(p.calls.slice(1), [
    { path: "/api/profiles/p-box", method: "GET" },
    { path: "/api/profiles/p-box", method: "PUT", body: { name: "p-box", rev: "rev1", schema: "sch-page", runtime: "box", bin: "claude", aws_connections: ["other", "sandbox"], github: { owners: [] } } },
  ]);
  assert.strictEqual(p.box.reloaded, 1);
  assert.strictEqual(p.box.listsRefreshed, 1);
  assert.strictEqual(p.box.quietRefreshed, 1);
  const panel = usePanel(p);
  assert.ok(panel.textContent.includes("Added sandbox to p-box."), "the panel stays to say so");
  assert.strictEqual(panel.querySelectorAll("select").length, 0);
  assert.deepStrictEqual(panel.querySelectorAll("button").map((b) => b.textContent), ["Close"]);
  panelBtn(p, "Close").onclick();
  assert.strictEqual(usePanel(p), null);
});

test("Use in project: a profile edited elsewhere (409 profile_changed) says so, and the one save wrote nothing", async () => {
  const stale = Object.assign(new Error("the profile changed since you opened it"), { status: 409, code: "profile_changed", body: {} });
  const p = usePage({}, null, { put: () => { throw stale; } });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "p-box changed meanwhile. Try again.");
  assert.strictEqual(p.calls.filter((c) => c.method === "PUT").length, 1, "one attempt, no retry");
  assert.strictEqual(p.box.reloaded, 0);
  assert.strictEqual(panelBtn(p, "Add to project").disabled, false, "can try again");
  assert.strictEqual(usePanel(p).querySelector("select").value, "p-box", "the choice is kept");
});

test("Use in project: any other refusal shows the server's words and keeps the panel", async () => {
  const p = usePage({}, null, { put: () => { throw Object.assign(new Error("aws_connections: too many"), { status: 400 }); } });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "aws_connections: too many");
  assert.strictEqual(p.box.reloaded, 0);
});

test("Use in project: a profile that grew an old-style AWS setting since the list was read is not written", async () => {
  const p = usePage({}, null, { doc: { ...USE_DOC, aws: { source_profile: "x" } } });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "p-box has an old-style AWS setting; move it to a connection first.");
  assert.deepStrictEqual(writes(p), []);
});

test("Use in project: a profile that already uses it since the list was read is not written either", async () => {
  const p = usePage({}, null, { doc: { ...USE_DOC, aws_connections: ["other", "sandbox"] } });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "p-box already uses sandbox.");
  assert.deepStrictEqual(writes(p), []);
});

test("Use in project: with no profile that can take it the panel says where to make one, and Add stays off", async () => {
  const p = usePage({}, null, { list: [USE_PROFILES[2]] });
  useBtn(p).onclick();
  await settle();
  assert.ok(usePanel(p).textContent.includes("No project you can edit yet. Create one in Settings › Projects."));
  assert.strictEqual(panelBtn(p, "Add to project").disabled, true);
  const none = usePage({}, null, { list: [] });
  useBtn(none).onclick();
  await settle();
  assert.ok(usePanel(none).textContent.includes("No project you can edit yet."));
});

// --- #414 D9: the first credential asks which recent websites to keep, inside the drawer ---------------------------------------

const KEEP_PROFILES = USE_PROFILES.concat([{ name: "p-new", editable: true, source: "runtime", runtime: "box" }]);
const KEEP_DOC = { name: "p-new", rev: "rev1", schema: "sch1", runtime: "box", bin: "claude" };
const KEEP_REPLY = { hosts: [{ host: "pypi.org", count: 520 }, { host: "files.pythonhosted.org", count: 311 }, { host: "storage.googleapis.com", count: 9 }], history: true, truncated: false };
// An unbound project p-new: the page's keep-hosts answer is the test's own (r.keep).
function keepPage(over) {
  const r = Object.assign({ keep: KEEP_REPLY }, over);
  const p = usePage({}, null, { list: KEEP_PROFILES, doc: (pth) => (pth ? KEEP_DOC : KEEP_DOC), ...r.replies });
  const base = p.box.reply;
  p.box.reply = (pth, opt) => {
    if (/\/keep-hosts$/.test(pth)) { p.keepPosts = (p.keepPosts || []).concat([{ path: pth, body: JSON.parse(opt.body) }]); if (r.keepFail) throw r.keepFail; return r.keep; }
    if (pth === "/api/profiles/p-new" && !(opt && opt.method === "PUT")) return r.doc || KEEP_DOC;
    return base(pth, opt);
  };
  return p;
}
const keepIn = (p) => usePanel(p).querySelector(".keep-panel");

test("Use in project: picking an unbound project shows the panel inside the drawer, and its buttons replace Add to project", async () => {
  const p = keepPage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  assert.strictEqual(p.keepPosts.length, 1);
  assert.strictEqual(p.keepPosts[0].path, "/api/profiles/p-new/keep-hosts");
  assert.deepStrictEqual(p.keepPosts[0].body.aws_connections, ["sandbox"], "the draft: the project with the connection added");
  assert.strictEqual(p.keepPosts[0].body.rev, undefined);
  const panel = keepIn(p);
  assert.ok(panel, "the panel is in the drawer");
  assert.ok(usePanel(p).contains(panel));
  assert.deepStrictEqual(panel.querySelectorAll(".keep-host").map((n) => n.textContent), ["pypi.org", "files.pythonhosted.org", "storage.googleapis.com"]);
  assert.deepStrictEqual(panel.querySelectorAll("input").map((i) => i.checked), [true, true, false], "the shared file host starts unticked");
  assert.deepStrictEqual(usePanel(p).querySelectorAll("button").filter((b) => !b.hidden).map((b) => b.textContent), ["Save with 2 websites", "Save without them", "Cancel"]);
  assert.strictEqual(panelBtn(p, "Add to project"), undefined, "the panel's buttons replace it");
});

test("Use in project: 'Save with 2 websites' adds the connection and both hosts in one PUT", async () => {
  const p = keepPage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  panelBtn(p, "Save with 2 websites").onclick();
  await settle();
  const puts = p.calls.filter((c) => c.method === "PUT");
  assert.strictEqual(puts.length, 1);
  assert.deepStrictEqual(puts[0].body, { name: "p-new", rev: "rev1", schema: "sch-page", runtime: "box", bin: "claude", aws_connections: ["sandbox"], egress_allow: ["pypi.org", "files.pythonhosted.org"] });
  assert.ok(usePanel(p).textContent.includes("Added sandbox to p-new."));
  assert.strictEqual(keepIn(p), null, "the done state has no question");
});

test("Use in project: 'Save without them' adds only the connection", async () => {
  const p = keepPage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  panelBtn(p, "Save without them").onclick();
  await settle();
  const puts = p.calls.filter((c) => c.method === "PUT");
  assert.strictEqual(puts.length, 1);
  assert.deepStrictEqual(puts[0].body.aws_connections, ["sandbox"]);
  assert.strictEqual(puts[0].body.egress_allow, undefined);
});

test("Use in project: no box history says so, and Add to project stays", async () => {
  const p = keepPage({ keep: { hosts: [], history: false, truncated: false } });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  assert.ok(keepIn(p).querySelector(".keep-body").textContent.startsWith("This project has not run in a box yet"));
  assert.strictEqual(keepIn(p).querySelectorAll("button").length, 0);
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(p.calls.filter((c) => c.method === "PUT")[0].body.egress_allow, undefined);
});

test("Use in project: history with nothing to keep draws no panel; a bound project and an egress_open one never ask", async () => {
  const none = keepPage({ keep: { hosts: [], history: true, truncated: false } });
  useBtn(none).onclick();
  await settle();
  choose(none, "p-new");
  await settle();
  assert.strictEqual(none.keepPosts.length, 1);
  assert.strictEqual(keepIn(none), null);
  assert.strictEqual(panelBtn(none, "Add to project").disabled, false);
  const bound = keepPage();
  useBtn(bound).onclick();
  await settle();
  choose(bound, "p-box");
  await settle();
  assert.strictEqual((bound.keepPosts || []).length, 0, "p-box already holds a connection");
  assert.strictEqual(keepIn(bound), null);
  const open = keepPage({ doc: { ...KEEP_DOC, egress_open: true } });
  useBtn(open).onclick();
  await settle();
  choose(open, "p-new");
  await settle();
  assert.strictEqual((open.keepPosts || []).length, 0, "its network is not cut");
  assert.strictEqual(keepIn(open), null);
  assert.strictEqual(panelBtn(open, "Add to project").disabled, false);
});

test("Use in project: a failed keep-hosts call never blocks the add: no panel, one muted line, the plain Add", async () => {
  const p = keepPage({ keepFail: Object.assign(new Error("could not read the egress audit"), { status: 500 }) });
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  assert.strictEqual(keepIn(p), null);
  assert.deepStrictEqual(usePanel(p).querySelectorAll(".keep-note").map((n) => n.textContent), ["Could not check which websites this project's box reached, so this saves without keeping any."]);
  assert.strictEqual(panelBtn(p, "Add to project").disabled, false);
  panelBtn(p, "Add to project").onclick();
  await settle();
  const puts = p.calls.filter((c) => c.method === "PUT");
  assert.strictEqual(puts.length, 1);
  assert.strictEqual(puts[0].body.egress_allow, undefined);
});

test("Use in project: changing the pick drops the old question; Add waits while the answer is out", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const p = keepPage();
  const inner = p.box.reply;
  p.box.reply = (pth, opt) => (/keep-hosts$/.test(pth) ? gate.then(() => inner(pth, opt)) : inner(pth, opt));
  useBtn(p).onclick();
  await settle();
  choose(p, "p-new");
  await settle();
  assert.strictEqual(panelBtn(p, "Add to project").disabled, true, "waiting for the answer");
  choose(p, "p-box");
  await settle();
  release();
  await settle();
  assert.strictEqual(keepIn(p), null, "the late answer is for a pick that is gone");
  assert.strictEqual(panelBtn(p, "Add to project").disabled, false);
});

test("Use in project: a profile list that cannot be read is said, and Cancel closes the panel", async () => {
  const p = usePage({}, null, { list: () => { throw new Error("Failed to fetch"); } });
  useBtn(p).onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "Could not load the projects: Failed to fetch");
  assert.strictEqual(usePanel(p).querySelectorAll("select").length, 0);
  panelBtn(p, "Cancel").onclick();
  assert.strictEqual(usePanel(p), null);
});

test("Use in project: one panel at a time, kept through another repaint, text only", async () => {
  const p = usePage({}, [aws("sandbox"), aws("staging")]);
  const btns = () => p.byId["creds-body"].querySelectorAll("button").filter((b) => b.className.includes("c-act"));
  assert.strictEqual(btns().length, 2);
  btns()[0].onclick();
  await settle();
  choose(p, "p-box");
  // a repaint from elsewhere (a width change, a reload) keeps the panel; the choice is the state's
  p.box.renderCredentials(m23View({ aws: [aws("sandbox"), aws("staging")] }));
  assert.strictEqual(p.byId["creds-body"].querySelectorAll(".cred-use").length, 1);
  assert.strictEqual(usePanel(p).querySelector("select").value, "p-box");
  btns()[1].onclick();
  await settle();
  assert.strictEqual(p.byId["creds-body"].querySelectorAll(".cred-use").length, 1, "the first panel is replaced");
  assert.ok(usePanel(p).textContent.startsWith("Use staging in a project"));
  assert.strictEqual(usePanel(p).querySelector("select").value, "", "and the new one starts with no choice");
});

test("Use in project: a profile name is text, never markup", async () => {
  const p = usePage({}, null, { list: [{ name: "<img src=x onerror=alert(1)>", source: "runtime", runtime: "box" }] });
  useBtn(p).onclick();
  await settle();
  const o = usePanel(p).querySelectorAll("option")[1];
  assert.strictEqual(o.textContent, "<img src=x onerror=alert(1)>");
  assert.strictEqual(usePanel(p).querySelectorAll("img").length, 0);
});

test("Use in project: a panel for a connection that is gone is forgotten, and the page's close forgets it too", async () => {
  const p = usePage({}, [aws("sandbox"), aws("staging")]);
  useBtn(p).onclick();
  await settle();
  p.box.renderCredentials(m23View({ aws: [aws("staging")] }));
  assert.strictEqual(usePanel(p), null);
  p.box.renderCredentials(m23View({ aws: [aws("sandbox"), aws("staging")] }));
  assert.strictEqual(usePanel(p), null, "it does not come back");
  useBtn(p).onclick();
  await settle();
  assert.ok(usePanel(p));
  p.byId["settings-modal"].fire("close");
  p.box.renderCredentials(m23View({ aws: [aws("sandbox"), aws("staging")] }));
  assert.strictEqual(usePanel(p), null, "closing Settings forgets a half-made choice");
});

test("Use in project: a narrow desktop page draws it in the card; an invalid connection has none", async () => {
  const p = usePage({ width: 300 }, [aws("sandbox"), aws("broken", { status: "invalid", error: "bad" })]);
  const cards = sectionOf(p.byId["creds-body"], "aws").querySelectorAll("article");
  assert.strictEqual(cards.length, 2);
  assert.deepStrictEqual(cards.map((c) => c.querySelectorAll("button").filter((b) => b.className.includes("c-act")).length), [1, 0]);
  cards[0].querySelectorAll("button").find((b) => b.className.includes("c-act")).onclick();
  await settle();
  assert.ok(usePanel(p) && usePanel(p).closest("article"), "the panel is in the card's body");
});

test("Use in project: the phone has no button, and nothing opens from a call either", async () => {
  for (const width of [300, 900]) {
    const p = usePage({ asPage: false, width });
    assert.strictEqual(p.byId["creds-body"].querySelectorAll("button").filter((b) => b.className.includes("c-act") || b.textContent.includes("Use in project")).length, 0);
    p.box.credUseOpen(aws("sandbox"));
    await settle();
    assert.deepStrictEqual(p.calls, [], "no profile read");
    assert.strictEqual(usePanel(p), null);
  }
});

// --- Sign in from an AWS connection's row: the desktop page starts the host's device sign-in and shows it under the row -------

const SSO_URI = "https://device.sso.us-east-1.amazonaws.com/?user_code=ABCD-EFGH";
const ssoPending = { state: "pending", uri: SSO_URI, uri_trusted: true, code: "ABCD-EFGH" };
const ssoEntry = (name, profile, state, over) => aws(name, { source_profile: profile, signin: { state: state || "never" }, ...over });

// A page with a fake setInterval/clearInterval (a test fires a tick by hand) and a scripted sign-in route: `start` answers the POST,
// `poll` the GET (a function or a value; a { reject } value throws).
function signPage(opts, entries, script) {
  const p = page({ width: 900, ...opts });
  // elevation.js loads before credentials.js on the page and owns trustedSSOURL, the link rule; here it loads after, which is the same at call time.
  new vm.Script(fs.readFileSync(path.join(STATIC, "elevation.js"), "utf8"), { filename: "elevation.js" }).runInContext(vm.createContext(p.box));
  p.box.URL = URL; // trustedSSOURL parses the address
  const timers = new Map();
  let seq = 0;
  p.box.setInterval = (fn) => { timers.set(++seq, fn); return seq; };
  p.box.clearInterval = (id) => { timers.delete(id); };
  p.timers = timers;
  p.tick = async (id) => { const fn = id === undefined ? [...timers.values()][0] : timers.get(id); await fn(); await settle(); };
  const sc = Object.assign({ start: ssoPending, poll: ssoPending }, script);
  p.box.reply = (pth, opt) => {
    const post = opt && opt.method === "POST";
    const v = post ? sc.start : sc.poll;
    const out = typeof v === "function" ? v(pth, opt) : v;
    if (out && out.reject) return Promise.reject(out.reject);
    return out;
  };
  p.view = m23View({ aws: entries || [ssoEntry("sandbox", "corp")] });
  p.box.renderCredentials(p.view);
  return p;
}
const signBtns = (p) => p.byId["creds-body"].querySelectorAll("button").filter((b) => b.textContent === "Sign in");
const ssoHolders = (p) => p.byId["creds-body"].querySelectorAll(".cred-sso");
const ssoCalls = (p) => p.calls.filter((c) => c.path.startsWith("/api/credentials/aws/sso-login"));
const stErr = (status, body) => Object.assign(new Error("x"), { status, body });

test("Sign in: a connection that is not signed in has a Sign in button named for its row, in the sign-in cell; a signed-in one has none", () => {
  const p = signPage({}, [ssoEntry("sandbox", "corp"), ssoEntry("staging", "corp2", "expired"), ssoEntry("live", "corp3", "signed_in"), ssoEntry("bad", "", "never")]);
  const bs = signBtns(p);
  assert.deepStrictEqual(bs.map((b) => b.getAttribute("aria-label")), ["Sign in sandbox", "Sign in staging"]);
  assert.ok(bs[0].parent.parent.cells.indexOf(bs[0].parent) === 2, "in the third cell");
  assert.ok(!bs[0].parent.textContent.includes("Edit, then Check"), "the hint is replaced by the button");
  assert.strictEqual(p.calls.length, 0, "nothing starts on its own");
});

test("Sign in: the press starts the host's sign-in for the row's source profile and shows its address as a link and its code under the row", async () => {
  const p = signPage();
  signBtns(p)[0].onclick();
  assert.match(ssoHolders(p)[0].textContent, /Starting the sign-in/, "drawn at once, before the host answers");
  await settle();
  assert.deepStrictEqual(ssoCalls(p), [{ path: "/api/credentials/aws/sso-login", method: "POST", body: { source_profile: "corp" } }]);
  const h = ssoHolders(p);
  assert.strictEqual(h.length, 1);
  assert.ok(h[0].closest("tr.ctab-x"), "in the row's extra line");
  const a = h[0].querySelector("a");
  assert.strictEqual(a.href, SSO_URI);
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.ok(h[0].querySelector(".ssocode").textContent === "ABCD-EFGH");
  assert.strictEqual(p.timers.size, 1, "one watch");
});

test("Sign in: an address the page does not trust is text with a warning, never a link", async () => {
  const p = signPage({}, null, { start: { state: "pending", uri: "https://evil.example/x", uri_trusted: true, code: "C" } });
  signBtns(p)[0].onclick();
  await settle();
  assert.strictEqual(ssoHolders(p)[0].querySelectorAll("a").length, 0);
  assert.match(ssoHolders(p)[0].textContent, /evil\.example/);
  assert.match(ssoHolders(p)[0].textContent, /not on AWS's usual sign-in domains/);
});

test("Sign in: two connections on one profile share one start and one watch, both rows show it, and a second press is ignored", async () => {
  const p = signPage({}, [ssoEntry("sandbox", "corp"), ssoEntry("staging", "corp", "expired"), ssoEntry("other", "elsewhere")]);
  const bs = signBtns(p);
  bs[0].onclick();
  bs[1].onclick(); // while the start is out
  await settle();
  bs[1].onclick(); // while waiting
  await settle();
  assert.strictEqual(ssoCalls(p).length, 1, "one POST");
  assert.strictEqual(p.timers.size, 1);
  const h = ssoHolders(p);
  assert.strictEqual(h.length, 2, "the other profile's row has none");
  assert.deepStrictEqual(h.map((x) => x.dataset.ssoProfile), ["corp", "corp"]);
  await p.tick();
  assert.strictEqual(ssoCalls(p).length, 2, "one poll for both rows");
  assert.strictEqual(ssoCalls(p)[1].path, "/api/credentials/aws/sso-login?profile=corp");
});

test("Sign in: when the host says ok the rows are read again once, the watch stops, and the profile can be signed in again", async () => {
  const p = signPage({}, [ssoEntry("sandbox", "corp"), ssoEntry("staging", "corp", "expired")], { poll: { state: "ok" } });
  signBtns(p)[0].onclick();
  await settle();
  assert.strictEqual(p.box.reloaded, 0);
  await p.tick();
  assert.strictEqual(p.box.reloaded, 1, "loadCredentials ran once");
  assert.strictEqual(p.timers.size, 0, "the watch stopped");
  assert.match(ssoHolders(p)[0].textContent, /Signed in as corp/, "the line stays until the reload replaces the page");
  p.box.renderCredentials(p.view);
  assert.strictEqual(ssoHolders(p).length, 0, "the flow is dropped: a repaint draws no panel");
});

test("Sign in: a failed sign-in shows Try again, which starts another", async () => {
  const p = signPage({}, null, { poll: { state: "failed" } });
  signBtns(p)[0].onclick();
  await settle();
  await p.tick();
  assert.strictEqual(p.timers.size, 0);
  const retry = ssoHolders(p)[0].querySelectorAll("button").find((b) => b.textContent === "Try again");
  assert.ok(retry);
  retry.onclick();
  await settle();
  assert.strictEqual(ssoCalls(p).filter((c) => c.method === "POST").length, 2);
  assert.strictEqual(p.timers.size, 1);
});

test("Sign in: a 404 while waiting says no sign-in is in progress and leaves the row's Sign in to start another", async () => {
  const p = signPage({}, null, { poll: { reject: stErr(404) } });
  signBtns(p)[0].onclick();
  await settle();
  await p.tick();
  assert.strictEqual(p.timers.size, 0);
  assert.strictEqual(ssoHolders(p)[0].textContent, "No sign-in is in progress any more. Press Sign in to start another.");
  assert.strictEqual(signBtns(p).length, 1);
  signBtns(p)[0].onclick();
  await settle();
  assert.strictEqual(ssoCalls(p).filter((c) => c.method === "POST").length, 2);
});

test("Sign in: a start the page cannot make shows the host command, or the plain error, as text", async () => {
  const p = signPage({}, null, { start: () => ({ reject: stErr(502, { command: "aws sso login --profile corp" }) }) });
  signBtns(p)[0].onclick();
  await settle();
  assert.match(ssoHolders(p)[0].textContent, /Run this on the host/);
  assert.strictEqual(ssoHolders(p)[0].querySelector("code").textContent, "aws sso login --profile corp");
  assert.strictEqual(p.timers.size, 0, "no watch for a command");
  const q = signPage({}, null, { start: () => ({ reject: stErr(429, null) }) });
  signBtns(q)[0].onclick();
  await settle();
  assert.strictEqual(ssoHolders(q).length, 1);
  assert.ok(ssoHolders(q)[0].textContent.length > 0 && !ssoHolders(q)[0].textContent.includes("Starting"));
  assert.strictEqual(q.timers.size, 0);
});

test("Sign in: closing Settings stops the watch, and a start still out when it closed writes nothing", async () => {
  const p = signPage();
  signBtns(p)[0].onclick();
  await settle();
  assert.strictEqual(p.timers.size, 1);
  p.byId["settings-modal"].fire("close");
  assert.strictEqual(p.timers.size, 0, "the interval is cleared");
  p.box.renderCredentials(p.view);
  assert.strictEqual(ssoHolders(p).length, 0, "the flow is forgotten");
  // a start that answers after a close and a reopen
  let release;
  const q = signPage({}, null, { start: () => new Promise((r) => { release = r; }) });
  signBtns(q)[0].onclick();
  q.byId["settings-modal"].fire("close");
  release(ssoPending);
  await settle();
  assert.strictEqual(q.timers.size, 0, "no watch from the closed generation");
  q.box.renderCredentials(q.view);
  assert.strictEqual(ssoHolders(q).length, 0);
});

test("Sign in: a tick repaints only the profile's own panels, and leaves another row's open delete confirmation and its focus alone", async () => {
  const p = signPage({}, [ssoEntry("sandbox", "corp"), ssoEntry("live", "other", "signed_in")]);
  signBtns(p)[0].onclick();
  await settle();
  const live = p.byId["creds-body"].querySelectorAll("tbody").find((t) => t.textContent.includes("live"));
  live.querySelectorAll("button").find((b) => b.textContent === "Delete").onclick();
  const confirm = live.querySelector(".confirm");
  const cancel = confirm.querySelectorAll("button").find((b) => b.textContent === "Cancel");
  cancel.focus();
  assert.strictEqual(Node.active, cancel);
  const body = p.byId["creds-body"];
  const before = body.children.slice();
  const holder = ssoHolders(p)[0];
  p.box.reply = () => ({ state: "pending", uri: SSO_URI, uri_trusted: true, code: "NEW-CODE" });
  await p.tick();
  assert.strictEqual(ssoHolders(p)[0], holder, "the holder is the same node");
  assert.strictEqual(holder.querySelector(".ssocode").textContent, "NEW-CODE", "its content is new");
  assert.deepStrictEqual(body.children, before, "the page was not rebuilt");
  assert.strictEqual(live.querySelector(".confirm"), confirm, "the other row's confirmation is the same node");
  assert.strictEqual(Node.active, cancel, "focus did not move");
});

test("Sign in: on a narrow desktop page the card has the button and the panel; the phone has neither and a call starts nothing", async () => {
  const p = signPage({ width: 300 });
  const card = sectionOf(p.byId["creds-body"], "aws").querySelectorAll("article")[0];
  const b = card.querySelectorAll("button").find((x) => x.textContent === "Sign in");
  assert.ok(b);
  b.onclick();
  await settle();
  const again = sectionOf(p.byId["creds-body"], "aws").querySelectorAll("article")[0];
  assert.ok(again === card, "the press did not rebuild the page");
  assert.ok(again.querySelector(".cred-sso"), "the panel is in the card");
  for (const width of [300, 900]) {
    const q = signPage({ asPage: false, width });
    assert.strictEqual(signBtns(q).length, 0);
    await q.box.credRowSignIn("corp");
    assert.deepStrictEqual(q.calls, [], "no start");
    assert.strictEqual(q.timers.size, 0);
  }
});

test("Sign in: a source profile name the route would refuse (leading dash, a space) gets no button", () => {
  const p = signPage({}, [ssoEntry("a", "-x"), ssoEntry("b", "has space")]);
  assert.strictEqual(signBtns(p).length, 0, "a profile name the route would refuse has no button");
  assert.ok(p.byId["creds-body"].querySelectorAll("img").length === 0);
});

// The panel is refilled in place: nothing a state change does rebuilds the page (an open delete confirmation on another row, and
// where focus is, are the user's), as the sign-in panel's ticks do not either.
function useTwoRows(replies) {
  const p = usePage({}, [aws("sandbox"), aws("staging")], replies);
  const rows = p.byId["creds-body"].querySelectorAll("tbody").filter((t) => t.rows[0].cells.length > 4);
  const rowB = rows.find((t) => t.rows[0].cells[0].textContent.startsWith("staging"));
  const rowA = rows.find((t) => t.rows[0].cells[0].textContent.startsWith("sandbox"));
  rowB.rows[0].querySelectorAll("button").find((b) => b.textContent === "Delete").onclick();
  const confirm = rowB.querySelector(".confirm");
  assert.ok(confirm, "an open delete confirmation on the other row");
  return { p, rowA, rowB, confirm, openA: () => rowA.rows[0].querySelectorAll("button").find((b) => b.className.includes("c-act")).onclick() };
}

test("Use in project: opening it, the list arriving, a choice, a refused Add and Close leave another row's open delete confirmation in place", async () => {
  const { p, rowB, confirm, openA } = useTwoRows({ put: () => { throw Object.assign(new Error("refused"), { status: 400 }); } });
  const body = p.byId["creds-body"];
  const first = body.children.slice();
  const keep = confirm.querySelectorAll("button").find((b) => b.textContent === "Cancel");
  openA();
  assert.ok(rowB.querySelector(".confirm") === confirm, "after the open");
  keep.focus(); // the user moves on while the list is still out
  await settle(); // the list arrives
  assert.ok(rowB.querySelector(".confirm") === confirm, "after the list");
  assert.ok(usePanel(p), "the panel is there");
  assert.strictEqual(Node.active, keep, "the list arriving does not steal focus from where the user is");
  assert.deepStrictEqual(body.children, first, "the page's own nodes were never replaced");
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.strictEqual(usePanel(p).querySelector(".ent-err").textContent, "refused");
  assert.ok(rowB.querySelector(".confirm") === confirm, "after a refused Add");
  assert.strictEqual(Node.active, keep, "and focus is still the user's");
  assert.deepStrictEqual(body.children, first);
  panelBtn(p, "Cancel").onclick();
  assert.strictEqual(usePanel(p), null);
  assert.ok(rowB.querySelector(".confirm") === confirm, "after Close");
  assert.deepStrictEqual(body.children, first);
});

test("Use in project: focus moves into the panel on the user's own open, follows the picker once the list is in, and Close gives it back to the row's button", async () => {
  const { p, rowA, openA } = useTwoRows();
  const btn = rowA.rows[0].querySelectorAll("button").find((b) => b.className.includes("c-act"));
  openA();
  assert.strictEqual(Node.active, panelBtn(p, "Cancel"), "the list is not in yet: the one control there is");
  await settle();
  assert.strictEqual(Node.active, usePanel(p).querySelector("select"), "it was inside the panel, so it follows to the picker");
  panelBtn(p, "Cancel").onclick();
  assert.strictEqual(Node.active, btn, "back on Use in project…");
  assert.strictEqual(rowA.querySelectorAll("tr.ctab-x").length, 0, "the extra row it made is gone with it");
});

test("Use in project: it comes after the row's error and warning, last in the extra row, and closing keeps what else the row holds", async () => {
  const p = usePage({}, [aws("sandbox", { error: "could not read the role", base: { state: "writes", actions: ["s3:PutObject"] } })]);
  const tb = p.byId["creds-body"].querySelectorAll("tbody").find((t) => t.rows[0].cells.length > 4);
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className), ["ent-err", "warnbox"]);
  tb.rows[0].querySelectorAll("button").find((b) => b.className.includes("c-act")).onclick();
  await settle();
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className), ["ent-err", "warnbox", "cred-use"]);
  panelBtn(p, "Cancel").onclick();
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className), ["ent-err", "warnbox"], "the row keeps the problem lines");
});

test("Use in project: opening it on another connection takes the first panel and its row away, and a full repaint draws it again from the state", async () => {
  const { p, rowA, rowB, openA } = useTwoRows();
  openA();
  await settle();
  assert.strictEqual(rowA.querySelectorAll(".cred-use").length, 1);
  rowB.rows[0].querySelectorAll("button").find((b) => b.className.includes("c-act")).onclick();
  await settle();
  assert.strictEqual(p.byId["creds-body"].querySelectorAll(".cred-use").length, 1);
  assert.strictEqual(rowA.querySelectorAll("tr.ctab-x").length, 0, "A's extra row went with its panel");
  choose(p, "p-box");
  p.box.renderCredentials(m23View({ aws: [aws("sandbox"), aws("staging")] }));
  assert.strictEqual(usePanel(p).querySelector("select").value, "p-box", "the full paint (the reload after a save) keeps the choice");
});

test("Sign in: the first press puts the panel in place: the pressed button keeps focus, another row's open delete confirmation stays, and it sits before a Use panel", async () => {
  const p = signPage({}, [ssoEntry("sandbox", "corp"), ssoEntry("live", "other", "signed_in")]);
  const live = p.byId["creds-body"].querySelectorAll("tbody").find((t) => t.textContent.includes("live"));
  live.querySelectorAll("button").find((b) => b.textContent === "Delete").onclick();
  const confirm = live.querySelector(".confirm");
  const body = p.byId["creds-body"];
  const before = body.children.slice();
  const b = signBtns(p)[0];
  b.focus();
  b.onclick();
  assert.deepStrictEqual(body.children, before, "the page was not rebuilt");
  assert.strictEqual(live.querySelector(".confirm"), confirm, "the other row's confirmation is the same node");
  assert.strictEqual(Node.active, b, "focus is still on the pressed button");
  assert.match(ssoHolders(p)[0].textContent, /Starting the sign-in/);
  assert.strictEqual(ssoHolders(p)[0].getAttribute("aria-live"), "polite");
  await settle();
  assert.strictEqual(ssoHolders(p)[0].querySelector(".ssocode").textContent, "ABCD-EFGH");
  assert.deepStrictEqual(body.children, before);
  assert.strictEqual(Node.active, b);
  // F16: with the Use panel already open on the row, the sign-in panel goes before it.
  const q = signPage({}, [ssoEntry("sandbox", "corp")], null);
  const lst = [{ name: "p-box", source: "runtime", runtime: "box" }];
  const orig = q.box.reply;
  q.box.reply = (pth, opt) => (pth === "/api/profiles" ? lst : orig(pth, opt));
  q.box.pfSchema = { get: () => "s" };
  const tbq = q.byId["creds-body"].querySelectorAll("tbody").find((t) => t.rows[0].cells.length > 4);
  tbq.rows[0].querySelectorAll("button").find((x) => x.className.includes("c-act") && x.textContent.startsWith("Use")).onclick();
  await settle();
  signBtns(q)[0].onclick();
  await settle();
  assert.deepStrictEqual(tbq.querySelector(".ctab-ex").children.map((c) => c.className), ["cred-sso", "cred-use"]);
});

test("Sign in: a narrow desktop card shows the Sign in button in place of the sign-in hint; the phone card keeps the hint", () => {
  const p = signPage({ width: 300 });
  const card = sectionOf(p.byId["creds-body"], "aws").querySelectorAll("article")[0];
  assert.ok(!card.textContent.includes("Sign-in"), "no Sign-in line next to the button");
  const phone = signPage({ asPage: false, width: 300 });
  const pc = sectionOf(phone.byId["creds-body"], "aws").querySelectorAll("article")[0];
  assert.ok(pc.textContent.includes("Sign-in"), "the phone card is as it was");
});

test("Use in project: its done line is a polite live region", async () => {
  const p = usePage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  const done = usePanel(p).querySelectorAll("p").find((x) => x.textContent === "Added sandbox to p-box.");
  assert.strictEqual(done.getAttribute("aria-live"), "polite");
});

// --- A connection whose source profile this machine does not have: the fix line, and Change profile -------------------------

const goneEntry = (name, over) => aws(name, { source_profile: "gone-prof", signin: { state: "no_profile" }, ...over });
const FIX_WEB = "gone-prof is not in this machine's AWS config. Create it with: aws configure sso --profile gone-prof. Or use Change profile to pick one this machine has.";
const FIX_CFG = "gone-prof is not in this machine's AWS config. Create it with: aws configure sso --profile gone-prof. Or change source_profile in config.json to a profile this machine has.";
function gonePage(opts, entries, reply) {
  const p = page({ tab: true, width: 900, ...opts });
  p.box.reply = reply || (() => ({ profiles: [{ name: "sandbox", kind: "sso", region: "", selectable: true }] }));
  p.box.renderCredentials(m23View({ aws: entries || [goneEntry("sandbox")] }));
  return p;
}
const changeBtns = (p) => p.byId["creds-body"].querySelectorAll("button").filter((b) => b.textContent === "Change profile");

test("Missing profile: the table row says the two fixes under it and has a Change profile button named for it; a config.json row says the file fix and has no button", () => {
  const p = gonePage({}, [goneEntry("web-one"), goneEntry("seed-one", { source: "config" })]);
  const hints = p.byId["creds-body"].querySelectorAll("p.hint").filter((h) => h.closest("div.ctab-ex"));
  assert.deepStrictEqual(hints.map((h) => h.textContent), [FIX_WEB, FIX_CFG]);
  const bs = changeBtns(p);
  assert.deepStrictEqual(bs.map((b) => b.getAttribute("aria-label")), ["Change profile web-one"]);
  assert.ok(bs[0].parent.parent.cells.indexOf(bs[0].parent) === 2, "in the sign-in cell");
  assert.strictEqual(p.calls.length, 0, "nothing runs until it is pressed");
});

test("Missing profile: the fix line sits after the error and the write warning, and the Use panel opens after it", async () => {
  const p = usePage({}, [goneEntry("sandbox", { error: "boom", base: { state: "writes", actions: ["s3:PutObject"] } })]);
  const tb = p.byId["creds-body"].querySelectorAll("tbody").find((t) => t.rows[0].cells.length > 4);
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className.split(" ")[0]), ["ent-err", "warnbox", "hint"]);
  tb.rows[0].querySelectorAll("button").find((b) => b.className.includes("c-act") && b.textContent.startsWith("Use")).onclick();
  await settle();
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className.split(" ")[0]), ["ent-err", "warnbox", "hint", "cred-use"]);
  panelBtn(p, "Cancel").onclick();
  assert.deepStrictEqual(tb.querySelector(".ctab-ex").children.map((c) => c.className.split(" ")[0]), ["ent-err", "warnbox", "hint"], "closing keeps the fix line");
});

test("Missing profile: a narrow desktop page draws the line and the button in the card; the phone draws neither", () => {
  const n = gonePage({ width: 300 });
  const card = n.byId["creds-body"].querySelector("article");
  assert.ok(card.querySelectorAll("p.hint").some((h) => h.textContent === FIX_WEB));
  assert.strictEqual(card.querySelectorAll("button").filter((b) => b.textContent === "Change profile").length, 1);
  for (const width of [300, 900]) {
    const ph = gonePage({ asPage: false, width });
    assert.ok(!ph.byId["creds-body"].textContent.includes("aws configure sso"), "no fix line on the phone");
    assert.strictEqual(changeBtns(ph).length, 0, "no button on the phone");
  }
});

test("Missing profile: a connection that is not missing its profile has no line and no button", () => {
  const p = gonePage({}, [aws("fine", { source_profile: "corp", signin: { state: "signed_in" } }), goneEntry("bad", { status: "invalid", error: "x" })]);
  assert.ok(!p.byId["creds-body"].textContent.includes("aws configure sso"));
  assert.strictEqual(changeBtns(p).length, 0);
});

test("Missing profile: Change profile opens the edit view on the Source profile field, focused and selected, and its list fills from this machine's profiles", async () => {
  const p = gonePage();
  let selected = 0;
  const pending = p.byId["creds-body"].querySelectorAll("button").filter((b) => b.textContent === "Change profile")[0];
  const origCreate = p.doc.createElement;
  p.doc.createElement = (t) => { const n = origCreate(t); if (t === "input") n.select = () => { n.selectedBy = true; selected++; }; return n; };
  pending.onclick();
  const input = p.byId["creds-body"].querySelectorAll("input").find((i) => i.id && i.id.endsWith("-source_profile"));
  assert.ok(input, "the edit view is drawn at once");
  assert.strictEqual(p.doc.activeElement, input, "focus is on the field");
  assert.strictEqual(input.value, "gone-prof");
  assert.ok(input.selectedBy && selected === 1, "its text is selected");
  assert.ok(!input.readOnly, "editable");
  await settle();
  const dl = p.byId["creds-body"].querySelectorAll("datalist").find((d) => d.id === input.attrs.list);
  assert.deepStrictEqual(dl.children.map((o) => o.value), ["sandbox"]);
});

test("Missing profile: the ordinary Edit does not take focus", () => {
  const p = page({ tab: true });
  p.box.reply = () => ({ profiles: [] });
  Node.active = null;
  p.box.awsOpenEdit(editEntry);
  assert.strictEqual(p.doc.activeElement, null);
});

test("Sign in: in a narrow card the in-place panel goes where a full paint puts it, between the Sign in button and the Use button", async () => {
  const p = signPage({ width: 300 });
  p.box.pfSchema = { get: () => "s" };
  const orig = p.box.reply;
  p.box.reply = (pth, opt) => (pth === "/api/profiles" ? [{ name: "p-box", source: "runtime", runtime: "box" }] : orig(pth, opt));
  const card = () => sectionOf(p.byId["creds-body"], "aws").querySelectorAll("article")[0];
  const order = (c) => c.querySelector(".ent-body").children.map((n) => n.className.includes("cred-sso") ? "sso" : n.className.includes("cred-use") ? "use-panel" : n.tag === "button" ? n.textContent : "").filter(Boolean);
  card().querySelectorAll("button").find((b) => b.textContent.startsWith("Use in project")).onclick();
  await settle();
  card().querySelectorAll("button").find((b) => b.textContent === "Sign in").onclick();
  await settle();
  const inPlace = order(card());
  assert.deepStrictEqual(inPlace, ["Sign in", "sso", "Use in project…", "use-panel"]);
  p.box.renderCredentials(p.view);
  assert.deepStrictEqual(order(card()), inPlace, "a full paint draws the same order");
});

// --- a project saved as Host takes the connection and stays there; one that names no tier moves to Box in the same PUT (#414, changed) --

const HOST_DOC = { name: "p-host", rev: "rev1", schema: "sch1", runtime: "host", bin: "claude" };
// useAdd: pick p-host (its list row reads Host) and add sandbox to it; doc is what the server has stored for it.
async function useAdd(doc, keep, list) {
  const p = usePage({}, null, { list: list || USE_PROFILES, doc });
  const base = p.box.reply;
  p.keepAsks = 0;
  p.box.reply = (pth, opt) => {
    if (!/\/keep-hosts$/.test(pth)) return base(pth, opt);
    p.keepAsks++;
    return keep || { hosts: [], history: true, truncated: false };
  };
  useBtn(p).onclick();
  await settle();
  const opt = usePanel(p).querySelectorAll("option").find((o) => o.textContent === "p-host");
  assert.ok(opt && !opt.disabled, "p-host can be picked");
  choose(p, "p-host");
  await settle();
  const add = panelBtn(p, "Add to project");
  if (add && !add.disabled) { add.onclick(); await settle(); }
  return p;
}
const usePuts = (p) => p.calls.filter((c) => c.method === "PUT");

test("Use in project: a project saved as Host keeps it on Host: one PUT, no keep question, and the line says what Host means for it", async () => {
  const p = await useAdd(HOST_DOC, { hosts: [{ host: "pypi.org", count: 3 }], history: true, truncated: false });
  assert.strictEqual(p.keepAsks, 0, "Host has no list to cut");
  assert.strictEqual(usePuts(p).length, 1);
  assert.deepStrictEqual(usePuts(p)[0].body, { name: "p-host", rev: "rev1", schema: "sch-page", runtime: "host", bin: "claude", aws_connections: ["sandbox"] });
  assert.ok(usePanel(p).textContent.includes("Added sandbox to p-host. p-host opens on Host, where credentials are the default, not a limit."), usePanel(p).textContent);
  assert.ok(!/New session now opens on Box/.test(usePanel(p).textContent));
});

test("Use in project: a Host project New session opens on Box anyway is not said to open on Host", async () => {
  const p = await useAdd(HOST_DOC, null, USE_PROFILES.map((x) => (x.name === "p-host" ? Object.assign({}, x, { host_drops: ["DOCKER_HOST (box only)"] }) : x)));
  assert.strictEqual(usePuts(p)[0].body.runtime, "host");
  assert.ok(usePanel(p).textContent.includes("Added sandbox to p-host."));
  assert.ok(!/opens on Host/.test(usePanel(p).textContent));
});

test("Use in project: a Host project something keeps on Box is asked which websites to keep, and the ones kept are saved with Box", async () => {
  const drops = USE_PROFILES.map((x) => (x.name === "p-host" ? Object.assign({}, x, { host_drops: ["DOCKER_HOST (box only)"] }) : x));
  const keep = { hosts: [{ host: "pypi.org", count: 3 }], history: true, truncated: false };
  const p = await useAdd(HOST_DOC, keep, drops);
  assert.strictEqual(p.keepAsks, 1, "its box gets a list with this credential");
  assert.strictEqual(usePuts(p).length, 0);
  panelBtn(p, "Save with 1 website").onclick();
  await settle();
  assert.strictEqual(usePuts(p).length, 1);
  assert.deepStrictEqual([usePuts(p)[0].body.runtime, usePuts(p)[0].body.egress_allow], ["box", ["pypi.org"]]);
  assert.ok(usePanel(p).textContent.includes("Added sandbox to p-host."));
  assert.ok(!/New session now opens on Box/.test(usePanel(p).textContent), "it opened there before this save as well");
  const w = await useAdd(HOST_DOC, keep, drops);
  panelBtn(w, "Save without them").onclick();
  await settle();
  assert.deepStrictEqual([usePuts(w)[0].body.runtime, usePuts(w)[0].body.egress_allow], ["host", undefined]);
});

test("Use in project: a project that names no tier (its row reads Host) is saved with runtime box in that one PUT, and the line says why it moved", async () => {
  const bare = Object.assign({}, HOST_DOC);
  delete bare.runtime;
  const p = await useAdd(bare);
  const puts = usePuts(p);
  assert.strictEqual(p.keepAsks, 1, "its box is about to get a list, so its websites are asked about");
  assert.strictEqual(puts.length, 1);
  assert.deepStrictEqual(puts[0].body, { name: "p-host", rev: "rev1", schema: "sch-page", runtime: "box", bin: "claude", aws_connections: ["sandbox"] });
  assert.ok(!/opens on Host, where/.test(usePanel(p).textContent));
  assert.ok(usePanel(p).textContent.includes("Added sandbox to p-host. New session now opens on Box, because this project holds credentials. Host is still one click away."));
});

test("Use in project: a Box project's done line has no moved note", async () => {
  const p = usePage();
  useBtn(p).onclick();
  await settle();
  choose(p, "p-box");
  panelBtn(p, "Add to project").onclick();
  await settle();
  assert.ok(!/New session now opens on Box/.test(usePanel(p).textContent));
});

// --- #460 token kinds in the token form (Detect, progress, outcomes, warnings, kind change) -------------------------

const atlTpl = { id: "atlassian", provider: "atlassian", label: "Atlassian", group: "tokens", values: ["API token"], value_hint: "Create it at id.atlassian.com.", fields: [
  { key: "site", label: "Site", kind: "url", hint: "Like https://yourcompany.atlassian.net" },
  { key: "email", label: "Email", kind: "text" },
  { key: "kind", label: "Token kind", kind: "select", options: [{ value: "detect", label: "Detect" }, { value: "classic", label: "Classic" }, { value: "jira-scoped", label: "Jira scoped" }, { value: "confluence-scoped", label: "Confluence scoped" }] },
  { key: "cloud_id", label: "Cloud ID", kind: "text", hint: "From the site's tenant_info page.", when: { key: "kind", values: ["jira-scoped", "confluence-scoped"] } },
] };
const CHECKING = "Checking the token…";
const noChoice = (text) => text.includes("Choose the kind of token");

// A deferred answer, so a test can look at the form while the save is still running.
function later() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}
const refusal = (msg, status, body) => Object.assign(new Error(msg), { status, body });
const kindSelect = (root) => root.querySelectorAll("select")[0];
const posts = (p) => p.calls.filter((c) => c.method === "POST");

// An Atlassian form in a host, filled in; `post` answers the from-template POST.
async function atlForm(post, { entry, framed } = {}) {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  if (framed) opts.head = new Node("div"); // the drawer: its refused-Save line is in the foot
  const base = credReply({ names: ["atlassian"], templates: [atlTpl] });
  p.box.reply = (path, o) => (path === "/api/credentials/tokens/from-template" ? post(o) : base(path));
  if (entry) opts.entry = { name: "atlassian", form: atlTpl };
  await p.box.credTokenAdd(null, entry ? undefined : "atlassian", opts);
  fieldIn(opts.host, "ct-atlassian-site").value = "https://acme.atlassian.net";
  fieldIn(opts.host, "ct-atlassian-email").value = "me@acme.test";
  fieldIn(opts.host, "ct-atlassian-v0").value = "tok-1";
  return { p, opts, events };
}
const lineTexts = (root, cls) => root.querySelectorAll("p." + cls).filter((n) => !n.hidden).map((n) => n.textContent);

test("kinds: hints sit under their fields and under the value; the kind select starts on Detect and the cloud ID waits", async () => {
  const { opts } = await atlForm(() => ({ names: ["atlassian"] }));
  const text = opts.host.textContent;
  assert.ok(text.includes("Like https://yourcompany.atlassian.net"), "the site hint");
  assert.ok(text.includes("Create it at id.atlassian.com."), "the value hint");
  const site = fieldIn(opts.host, "ct-atlassian-site");
  assert.strictEqual(site.parent.querySelectorAll("p.hint")[0].textContent, "Like https://yourcompany.atlassian.net", "under the field it belongs to");
  const sel = kindSelect(opts.host);
  assert.strictEqual(sel.value, "detect");
  assert.deepStrictEqual(sel.children.map((o) => o.textContent), ["Detect", "Classic", "Jira scoped", "Confluence scoped"]);
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-cloud_id").parent.hidden, true, "the cloud ID is hidden while the kind is Detect");
  sel.value = "jira-scoped"; sel.onchange();
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-cloud_id").parent.hidden, false);
});

test("kinds: Save sends kind detect by default, shows Checking the token… with Save off until the reply, then clears it", async () => {
  const d = later();
  const { p, opts, events } = await atlForm(() => d.promise);
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(posts(p)[0].body.fields.kind, "detect");
  assert.ok(opts.host.textContent.includes(CHECKING), "the progress line is there");
  assert.deepStrictEqual(lineTexts(opts.host, "hint").filter((t) => t === CHECKING), [CHECKING], "and visible");
  assert.strictEqual(btnIn(opts.foot, "Save").disabled, true, "Save is off while it runs");
  btnIn(opts.foot, "Save").onclick(); await settle();
  assert.strictEqual(posts(p).length, 1, "a second press sends nothing");
  d.resolve({ names: ["atlassian"], kind: "classic" });
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
  assert.ok(!lineTexts(opts.host, "hint").includes(CHECKING), "the progress line is gone");
});

test("kinds: a network error or a refusal takes the progress line away and Save is on again", async () => {
  for (const err of [new Error("Failed to fetch"), refusal("that name is reserved", 400, { error: "that name is reserved" })]) {
    const { p, opts, events } = await atlForm(() => Promise.reject(err));
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.ok(!lineTexts(opts.host, "hint").includes(CHECKING), "no progress line left");
    assert.strictEqual(btnIn(opts.foot, "Save").disabled, false);
    assert.deepStrictEqual(events, []);
    assert.strictEqual(posts(p).length, 1);
  }
});

const noKind422 = () => Promise.reject(refusal("Atlassian refused this email and token on the site and on api.atlassian.com", 422, { error: "Atlassian refused this email and token on the site and on api.atlassian.com", detect: { outcomes: ["Atlassian refused this email and token on the site and on api.atlassian.com", "Could not read the cloud ID of acme.atlassian.net"], ask: ["cloud_id"] } }));

test("kinds: a 422 shows each outcome line, asks for the cloud ID, leaves the kind on no choice and refuses a Save with no choice", async () => {
  const { p, opts, events } = await atlForm(noKind422);
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const lines = lineTexts(opts.host, "warnline");
  assert.ok(lines.includes("Atlassian refused this email and token on the site and on api.atlassian.com"));
  assert.ok(lines.includes("Could not read the cloud ID of acme.atlassian.net"));
  assert.ok(lines.some(noChoice), "one line says to choose the kind");
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-cloud_id").parent.hidden, false, "the cloud ID is shown although the kind is not scoped");
  const sel = kindSelect(opts.host);
  assert.strictEqual(sel.value, "", "no kind is chosen");
  assert.ok(sel.children.some((o) => o.textContent === "Choose…" && o.value === ""), "the empty choice is an option");
  assert.strictEqual(btnIn(opts.foot, "Save").disabled, false);
  assert.deepStrictEqual(events, []);
  assert.ok(opts.host.textContent.includes("Could not find the token kind; see above."), "a pointer in the form's error line");
  assert.ok(!opts.host.textContent.includes("paste the token again"));
  // Save again without choosing: refused on the page, nothing is sent.
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-v0").value, "tok-1", "the pasted token is still in its input after a failed detection");
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(posts(p).length, 1, "no second request");
  assert.ok(opts.host.textContent.includes("Choose the kind of token first."), "the refusal is said");
});

test("kinds: in the drawer a 422 also writes the pointer in the footer message", async () => {
  const { opts } = await atlForm(noKind422, { framed: true });
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.ok(opts.foot.textContent.includes("Could not find the token kind; see above."));
});

test("kinds: after a 422 the user picks a scoped kind and the body carries kind and cloud_id", async () => {
  let n = 0;
  const { p, opts, events } = await atlForm(() => (++n === 1 ? noKind422() : { names: ["atlassian"], kind: "jira-scoped" }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const sel = kindSelect(opts.host);
  sel.value = "jira-scoped"; sel.onchange();
  fieldIn(opts.host, "ct-atlassian-cloud_id").value = " c-123 ";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(posts(p).length, 2);
  assert.strictEqual(posts(p)[1].body.fields.kind, "jira-scoped");
  assert.strictEqual(posts(p)[1].body.fields.cloud_id, "c-123");
  assert.deepStrictEqual(posts(p)[1].body.values, ["tok-1"], "the kept token is what is sent again");
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-v0").value, "", "and it is cleared after the success");
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
  assert.ok(!opts.host.textContent.includes("Atlassian refused"), "the old outcome lines went with the retry");
});

test("kinds: a classic choice after a 422 still sends the asked cloud ID, as the ruling says", async () => {
  let n = 0;
  const { p, opts } = await atlForm(() => (++n === 1 ? noKind422() : { names: ["atlassian"] }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const sel = kindSelect(opts.host);
  sel.value = "classic"; sel.onchange();
  fieldIn(opts.host, "ct-atlassian-cloud_id").value = "c-9";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual([posts(p)[1].body.fields.kind, posts(p)[1].body.fields.cloud_id], ["classic", "c-9"]);
});

test("kinds: a 201 with warnings keeps the form open with each warning line and a Done button; Done reports the names", async () => {
  const { opts, events } = await atlForm(() => ({ names: ["atlassian"], warnings: ["This is an organization token: it cannot read issues.", "Second line."], kind: "classic" }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(events, [], "nothing is reported yet: the form is still open");
  const lines = lineTexts(opts.host, "warnline");
  assert.deepStrictEqual(lines.filter((t) => t.startsWith("This is an") || t === "Second line."), ["This is an organization token: it cannot read issues.", "Second line."]);
  assert.ok(opts.host.textContent.includes("Saved atlassian."), "the token is said to be saved");
  assert.strictEqual(btnIn(opts.foot, "Save"), undefined, "Save is Done now");
  assert.strictEqual(btnIn(opts.foot, "Cancel"), undefined, "Cancel reads Close: nothing suggests the save can be undone");
  assert.ok(btnIn(opts.foot, "Close"));
  const inputs = [...opts.host.querySelectorAll("input"), ...opts.host.querySelectorAll("select"), ...opts.host.querySelectorAll("textarea")];
  assert.ok(inputs.length >= 5 && inputs.every((x) => x.disabled), "every field is locked while the form waits for Done");
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-v0").value, "", "the value is cleared");
  assert.ok(opts.host.querySelectorAll("button").filter((x) => x.className.split(" ").includes("tile")).every((x) => x.disabled), "the provider tiles are off while the form waits for Done");
  btnIn(opts.foot, "Done").onclick();
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
});

test("kinds: leaving a form held for its warnings still reports the saved name", async () => {
  const { opts, events } = await atlForm(() => ({ names: ["atlassian"], warnings: ["Careful."] }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  btnIn(opts.foot, "Close").onclick();
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
});

test("kinds: the pasted token stays in its input only after a failed detection; a 400, a 500, a network error and a 201 clear it, and no form state holds it", async () => {
  const cases = [
    ["400", () => Promise.reject(refusal("that name is reserved", 400, { error: "that name is reserved" })), false],
    ["500", () => Promise.reject(refusal("could not check the token kind", 500, { error: "could not check the token kind" })), false],
    ["network", () => Promise.reject(new Error("Failed to fetch")), false],
    ["422 without detect", () => Promise.reject(refusal("x", 422, { error: "x" })), false],
    ["201", () => ({ names: ["atlassian"] }), false],
    ["201 with warnings", () => ({ names: ["atlassian"], warnings: ["Careful."] }), false],
    ["422 with detect", noKind422, true],
  ];
  for (const [what, post, kept] of cases) {
    const { p, opts } = await atlForm(post);
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.strictEqual(fieldIn(opts.host, "ct-atlassian-v0") ? fieldIn(opts.host, "ct-atlassian-v0").value : "", kept ? "tok-1" : "", what);
    const state = JSON.stringify(p.box.credState());
    assert.ok(!state.includes("tok-1"), what + ": the form state never holds the token");
  }
});

test("kinds: a 201 with no warnings closes as before", async () => {
  const { opts, events } = await atlForm(() => ({ names: ["atlassian"], kind: "classic" }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
});

test("kinds: the Library entry's form does the same (progress, outcomes, ask field)", async () => {
  const d = later();
  const { p, opts } = await atlForm(() => d.promise, { entry: true });
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(posts(p)[0].body.entry, "atlassian");
  assert.strictEqual(posts(p)[0].body.fields.kind, "detect");
  assert.ok(lineTexts(opts.host, "hint").includes(CHECKING));
  assert.strictEqual(btnIn(opts.foot, "Save").disabled, true);
  d.reject(refusal("x", 422, { error: "x", detect: { outcomes: ["Atlassian refused this email and token."], ask: ["cloud_id"] } }));
  await settle();
  assert.ok(!lineTexts(opts.host, "hint").includes(CHECKING));
  assert.ok(opts.host.textContent.includes("Atlassian refused this email and token."));
  assert.strictEqual(fieldIn(opts.host, "ct-atlassian-cloud_id").parent.hidden, false);
  assert.strictEqual(kindSelect(opts.host).value, "");
});

test("kinds: server text is drawn as text, never as markup", async () => {
  const { opts } = await atlForm(() => Promise.reject(refusal("x", 422, { error: "x", detect: { outcomes: ["<img src=x onerror=alert(1)>"] } })));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.strictEqual(opts.host.querySelectorAll("img").length, 0);
  assert.ok(opts.host.textContent.includes("<img src=x onerror=alert(1)>"));
});

test("a form with no kinds keeps today's behaviour: no progress line, no kind in the body, closes on 201", async () => {
  const p = page({ tab: true });
  const { opts, events } = hostOpts();
  p.box.reply = credReply();
  await p.box.credTokenAdd(null, "sentry", opts);
  fieldIn(opts.host, "ct-sentry-name").value = "sentry-prod";
  fieldIn(opts.host, "ct-sentry-v0").value = "tok-123";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.ok(!("kind" in posts(p)[0].body.fields));
  assert.deepStrictEqual(events, [["created", ["sentry-eu-prod"], "token"], ["close"]]);
});

// The edit view: PUT with a replacement value.
function atlEdit(put) {
  const p = page({ tab: true });
  p.box.reply = (path, o) => (o && o.method === "PUT" ? put(o) : {});
  const entry = { kind: "token", name: "atl", provider: "atlassian", template: "atlassian", label: "", description: "", prod: false, env: ["JIRA_API_TOKEN"], hosts: ["acme.atlassian.net"], value_kind: "store", source: "web", status: "ok", used_by: [],
    entry: { name: "atl", provider: "atlassian", template: "atlassian", env: ["JIRA_API_TOKEN"], egress: ["acme.atlassian.net"] } };
  p.box.credTokenEdit(entry);
  const body = p.byId["creds-body"];
  fieldIn(body, "cte-value").value = "new-token";
  return { p, body };
}
const runSave = (p) => vmEval(p, "credFormRun()");

test("kinds edit: progress while the new value is checked, then the kind-changed line and a Done button", async () => {
  const d = later();
  const { p, body } = atlEdit(() => d.promise);
  const run = runSave(p);
  await settle();
  assert.ok(lineTexts(body, "hint").includes(CHECKING));
  assert.strictEqual(p.byId["cred-form-save"].disabled, true);
  d.resolve({ names: ["atl"], kind_changed: "Classic → Jira scoped", warnings: ["Careful."] });
  await run;
  assert.ok(!lineTexts(body, "hint").includes(CHECKING));
  assert.ok(body.textContent.includes("Token kind changed: Classic → Jira scoped"));
  assert.ok(body.textContent.includes("Careful."));
  assert.strictEqual(p.byId["cred-form-save"].textContent, "Done");
  assert.strictEqual(p.byId["cred-form-save"].disabled, false);
  assert.strictEqual(p.byId["cred-form-cancel"].textContent, "Close");
  const inputs = [...body.querySelectorAll("input"), ...body.querySelectorAll("textarea")];
  assert.ok(inputs.length >= 3 && inputs.every((x) => x.disabled), "the edit fields are locked while the form waits for Done");
  assert.strictEqual(fieldIn(body, "cte-value").value, "", "the value is cleared");
});

test("kinds edit: a 422 shows the outcome lines and the delete-and-add line, and never an ask input", async () => {
  const { p, body } = atlEdit(() => Promise.reject(refusal("x", 422, { error: "x", detect: { outcomes: ["Atlassian refused this email and token on the site and on api.atlassian.com"], ask: ["cloud_id"] } })));
  await runSave(p);
  assert.ok(!lineTexts(body, "hint").includes(CHECKING));
  const lines = lineTexts(body, "warnline");
  assert.ok(lines.includes("Atlassian refused this email and token on the site and on api.atlassian.com"));
  assert.ok(lines.includes("To use this token as a different kind on this site, delete it and add it again."));
  assert.strictEqual(fieldIn(body, "ct-atlassian-cloud_id"), undefined);
  assert.strictEqual(body.querySelectorAll("select").length, 0, "no kind choice on an edit");
  assert.ok(body.textContent.includes("Could not check the new token; see above."), "the pointer in the error line");
  assert.strictEqual(fieldIn(body, "cte-value").value, "", "an edit never keeps the value");
  assert.strictEqual(p.byId["cred-form-save"].disabled, false);
});

test("kinds edit: a 422 flagged other_kind advises delete and add, with no ask", async () => {
  const { p, body } = atlEdit(() => Promise.reject(refusal("x", 422, { error: "x", detect: { outcomes: ["Atlassian refused this email and token on acme.atlassian.net", "could not reach api.atlassian.com"], other_kind: true } })));
  await runSave(p);
  const lines = lineTexts(body, "warnline");
  assert.ok(lines.includes("could not reach api.atlassian.com"));
  assert.ok(lines.includes("To use this token as a different kind on this site, delete it and add it again."));
  assert.strictEqual(body.querySelectorAll("select").length, 0, "no kind choice on an edit");
});

test("kinds edit: a 422 that asked for no Cloud ID does not advise delete and add (the stored token still works)", async () => {
  for (const detect of [
    { outcomes: ["Atlassian refused this email and token on acme.atlassian.net"] },
    { outcomes: ["Atlassian refused this email and token on acme.atlassian.net"], ask: [] },
    { outcomes: ["the token is valid but lacks a read scope: add read:jira-work"], ask: [] },
  ]) {
    const { p, body } = atlEdit(() => Promise.reject(refusal("x", 422, { error: "x", detect })));
    await runSave(p);
    const lines = lineTexts(body, "warnline");
    assert.deepStrictEqual(lines, detect.outcomes, "only the server's outcome lines");
    assert.ok(!body.textContent.includes("delete it and add it again"));
    assert.ok(body.textContent.includes("Could not check the new token; see above."));
  }
});

// #460: the lines sit at the bottom of a tall form; the first one is brought into view once per reply.
async function withScrollLog(fn) {
  const log = [];
  Node.prototype.scrollIntoView = function (o) { log.push([this.className, this.textContent, JSON.parse(JSON.stringify(o))]); };
  try { await fn(log); } finally { delete Node.prototype.scrollIntoView; }
}

test("kinds: a 422 with detect scrolls its first outcome line into view, once", async () => {
  await withScrollLog(async (log) => {
    const { opts } = await atlForm(noKind422);
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.deepStrictEqual(log, [["hint warnline", "Atlassian refused this email and token on the site and on api.atlassian.com", { block: "center" }]]);
  });
});

test("kinds: a held save with a warning scrolls its first line into view, once", async () => {
  await withScrollLog(async (log) => {
    const { opts } = await atlForm(() => ({ names: ["atlassian"], warnings: ["Careful."] }));
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.deepStrictEqual(log, [["hint warnline", "Saved atlassian.", { block: "center" }]]);
  });
});

test("kinds edit: a 422 with detect and a held save each scroll their first line into view", async () => {
  await withScrollLog(async (log) => {
    const { p } = atlEdit(() => Promise.reject(refusal("x", 422, { error: "x", detect: { outcomes: ["Atlassian refused this email and token on acme.atlassian.net"], ask: [] } })));
    await runSave(p);
    assert.deepStrictEqual(log.map((x) => x[1]), ["Atlassian refused this email and token on acme.atlassian.net"]);
  });
  await withScrollLog(async (log) => {
    const { p } = atlEdit(() => ({ names: ["atl"], kind_changed: "Classic → Jira scoped" }));
    await runSave(p);
    assert.deepStrictEqual(log.map((x) => x[1]), ["Token kind changed: Classic → Jira scoped"]);
  });
});

test("kinds edit: a value saved without a check shows its lines, ignores non-strings and holds the form", async () => {
  const lines = ["Could not check the new value on acme.atlassian.net; it is saved as a Classic API token like before."];
  const { p, body } = atlEdit(() => ({ names: ["atl"], unchecked: [...lines, "", 7, null] }));
  await runSave(p);
  for (const l of lines) assert.ok(body.textContent.includes(l), l);
  assert.strictEqual(p.byId["cred-form-save"].textContent, "Done");
  assert.strictEqual(p.byId["cred-form-cancel"].textContent, "Close");
  const inputs = [...body.querySelectorAll("input"), ...body.querySelectorAll("textarea")];
  assert.ok(inputs.length >= 3 && inputs.every((x) => x.disabled), "the edit fields are locked while the form waits for Done");
  assert.strictEqual(fieldIn(body, "cte-value").value, "", "the value is cleared");
});

test("kinds: a plain successful save with no notices scrolls nothing, and neither does a form with no scrollIntoView", async () => {
  await withScrollLog(async (log) => {
    const { opts, events } = await atlForm(() => ({ names: ["atlassian"], kind: "classic" }));
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
    assert.deepStrictEqual(log, []);
  });
  const { opts } = await atlForm(noKind422); // the fake DOM has no scrollIntoView here: no throw
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.ok(lineTexts(opts.host, "warnline").length > 0);
});

test("kinds: a 201 saved as a kind other than the first says which, from the form's own labels, and holds the form", async () => {
  const { opts, events } = await atlForm(() => ({ names: ["atlassian"], kind: "jira-scoped" }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(events, [], "the form is still open");
  const lines = lineTexts(opts.host, "warnline");
  assert.deepStrictEqual(lines, ["Saved atlassian.", "Saved as Jira scoped."]);
  assert.ok(btnIn(opts.foot, "Done"));
  btnIn(opts.foot, "Done").onclick();
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
});

test("kinds: a 201 saved as the first kind, an unknown kind or none says nothing extra and closes", async () => {
  for (const kind of ["classic", "no-such-kind", "<b>x</b>", undefined]) {
    const { opts, events } = await atlForm(() => ({ names: ["atlassian"], kind }));
    btnIn(opts.foot, "Save").onclick();
    await settle();
    assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]], "kind " + kind);
  }
});

test("kinds: a kind the user chose by hand after a failed detection is not announced again", async () => {
  let n = 0;
  const { opts, events } = await atlForm(() => (++n === 1 ? noKind422() : { names: ["atlassian"], kind: "jira-scoped" }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  const sel = kindSelect(opts.host);
  sel.value = "jira-scoped"; sel.onchange();
  fieldIn(opts.host, "ct-atlassian-cloud_id").value = "c-123";
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(events, [["created", ["atlassian"], "token"], ["close"]]);
});

test("kinds: the kind line comes before the warnings, as text", async () => {
  const { opts } = await atlForm(() => ({ names: ["atlassian"], kind: "confluence-scoped", warnings: ["Careful."] }));
  btnIn(opts.foot, "Save").onclick();
  await settle();
  assert.deepStrictEqual(lineTexts(opts.host, "warnline"), ["Saved atlassian.", "Saved as Confluence scoped.", "Careful."]);
});

test("kinds edit: an edit with no new value shows no progress line", async () => {
  const d = later();
  const { p, body } = atlEdit(() => d.promise);
  fieldIn(body, "cte-value").value = "";
  const run = runSave(p);
  await settle();
  assert.ok(!lineTexts(body, "hint").includes(CHECKING));
  d.resolve({ names: ["atl"] });
  await run;
});

test("the sidebar's Store locked row is asked again when the page's unlock field comes or goes (the list, an Add / Edit view)", async () => {
  const p = page({ tab: true });
  let n = 0;
  p.box.paintSideStoreBanner = () => { n++; };
  const settled = async () => { await Promise.resolve(); await Promise.resolve(); const was = n; n = 0; return was; };
  p.box.renderCredentials({ store: { initialized: true, locked: true, platform: "linux" }, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] });
  assert.ok(await settled(), "the list was drawn");
  p.box.awsShowFoot(true);
  assert.ok(await settled(), "the AWS view");
  p.box.credFormFoot(true);
  assert.ok(await settled(), "a form view");
});

test("an unlock form in the sidebar does not hold the page's own paint; one on the page does", () => {
  const p = page({ tab: true });
  const body = p.byId["creds-body"];
  const view = { store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [] };
  const side = Object.assign(p.doc.createElement("input"), { className: "storepass", isConnected: true });
  Node.active = side;
  p.box.renderCredentials(view);
  assert.ok(body.children.length > 0, "the page is not left blank");
  const kept = body.children.slice();
  body.appendChild(side);
  Node.active = side;
  p.box.renderCredentials({ ...view });
  assert.ok(body.children.includes(kept[0]), "held while the page's own field has the focus");
  Node.active = null;
});
