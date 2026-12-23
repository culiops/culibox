"use strict";
// The desktop's tools: the Library tab's "Tools" table, the add of a download (step 1's fingerprint, the check that
// outlives its dialog, step 2) and the MCP server made from a tool. The page's scripts run in one vm context in index.html's order with
// NO require, as the browser runs them, and the dialog is shell.js' own askDialog, so ×, Esc, the backdrop and Cancel are the real
// ones. The fixtures use the field names Go sends (internal/web/library_api.go, internal/library/service_tool_check.go).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text, EvNode } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const SCRIPTS = [...read("index.html").matchAll(/<script src="\/([\w-]+\.js)"/g)].map((m) => m[1]);
const NEEDED = ["shellnest.js", "shell.js", "settingshead.js", "vmfolders.js", "libraryfolders.js", "librarytools.js", "librarypage.js",
  "libraryupdates.js", "libraryplugins.js", "libraryhost.js", "accessmodel.js", "librarymodel.js", "profileview.js"];

const MB = 1048576;
const FP = "9f2c41d07ab8" + "5e63".repeat(13);
const ADDR = "https://github.com/acme/ops-cli/releases/download/v2.4.0/ops-cli_2.4.0_linux_amd64.tar.gz";

function tool(name, over, entry) {
  const t = Object.assign({ version: "1.0.0", installer: "release", host: "github.com", programs: [name], hosts: [], recent: false, state: "not_installed" }, over);
  return Object.assign({ name, kind: "tool", origin: "shipped", description: "Does " + name + " things", source: { type: "release" }, version: {}, scripts: 0, extra: [], on_in: [], tool: t }, entry);
}
const added = (name, over, entry) => tool(name, over, Object.assign({ origin: "added", description: "" }, entry));

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const root = doc.createElement("div");
  const mk = (tag, id, parent, Cls) => { const n = Cls ? new Cls(tag, doc) : doc.createElement(tag); n.id = id; (parent || root).appendChild(n); return n; };
  mk("div", "library-body");
  mk("div", "library-err");
  const settings = mk("dialog", "settings-modal");
  settings.className = "as-page";
  const panel = mk("div", "library", settings);
  const head = doc.createElement("div"); head.className = "set-head"; panel.appendChild(head);

  // The ask dialog, as index.html has it, with a <dialog>'s own close: it keeps returnValue and fires "close".
  const modal = mk("dialog", "ask-modal", null, EvNode);
  modal.open = false; modal.returnValue = "";
  modal.showModal = () => { modal.open = true; };
  modal.close = (v) => { if (!modal.open) return; modal.open = false; if (v !== undefined) modal.returnValue = v; modal.dispatchEvent({ type: "close" }); };
  mk("h2", "ask-title", modal);
  mk("button", "ask-x", modal);
  const dlgBody = doc.createElement("div"); modal.appendChild(dlgBody);
  mk("p", "ask-body", dlgBody);
  mk("div", "ask-extra", dlgBody);
  mk("label", "ask-label", dlgBody);
  mk("input", "ask-input", dlgBody);
  for (const id of ["ask-hint", "ask-cancel", "ask-alt", "ask-ok"]) mk("button", id, dlgBody);

  const walk = (n, id) => { if (n.id === id) return n; for (const c of n.children || []) { const f = walk(c, id); if (f) return f; } return null; };
  doc.getElementById = (id) => walk(root, id);
  doc.querySelector = () => null;

  const timers = [];
  let timerId = 0;
  const box = Object.assign({
    asks: [], pendings: [], fetched: [], timers,
    setTimeout: (fn, ms) => { timers.push({ id: ++timerId, fn, ms }); return timerId; },
    clearTimeout: (id) => { const i = timers.findIndex((t) => t.id === id); if (i >= 0) timers.splice(i, 1); },
    withPending: (el, label, fn) => { box.pendings.push({ el, label }); return fn(); },
    fetch: async (url) => { box.fetched.push(url); return { ok: true, status: 200, text: async () => "line one\nline two\n", json: async () => ({}) }; },
    document: doc, window: { innerWidth: 1280 }, console, Promise, Number, Array, String, Object, Math, JSON, Date, Set, Map,
    pendingRegion: () => () => {},
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of SCRIPTS.filter((s) => NEEDED.includes(s))) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  // Every ask is recorded with the options the page gave askDialog.
  const real = vm.runInContext("askDialog", ctx);
  box.askDialog = (opts) => { if (!modal.open) box.asks.push(opts); return real(opts); };
  const el = (id) => doc.getElementById(id);
  return {
    box, doc, modal, ctx, el, head, body: el("library-body"),
    lex: (name) => vm.runInContext(name, ctx),
    run: (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx)),
  };
}

// An api double that records [path, method, body] and answers per "METHOD path" (an Error is thrown; a list is used one by one, its
// last answer from then on).
function libApi(answers, view) {
  const calls = [];
  const deadlines = [];
  const api = async (p, o) => {
    const method = (o && o.method) || "GET";
    deadlines.push([method + " " + p, o && o.timeoutMs]);
    calls.push([p, method, o && o.body ? JSON.parse(o.body) : undefined]);
    let a = answers && answers[method + " " + p];
    if (Array.isArray(a)) a = a.length > 1 ? a.shift() : a[0];
    if (a instanceof Error) throw a;
    if (a !== undefined) return a;
    if (p === "/api/library/add") return { added: [] };
    if (p === "/api/credentials/templates") return { templates: [] };
    if (method !== "GET") return null;
    if (p === "/api/library" && view) return Array.isArray(view) ? (view.length > 1 ? view.shift() : view[0]) : view;
    return { entries: [] };
  };
  return { api, calls, deadlines };
}
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status });
const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const tick = () => new Promise((r) => setImmediate(r));
const settle = async () => { for (let i = 0; i < 20; i++) await tick(); };
const plain = (v) => JSON.parse(JSON.stringify(v));
// fire: run the timers that are waiting now, once.
async function fire(p) { for (const t of p.box.timers.splice(0)) t.fn(); await settle(); }
async function asks(p, n) { for (let i = 0; i < 40 && p.box.asks.length < n; i++) await tick(); assert.strictEqual(p.box.asks.length, n, JSON.stringify(p.box.asks.map((a) => a.title))); await tick(); return p.box.asks[n - 1]; }

// The dialog's controls, as a person uses them.
const press = (p, id) => { const b = p.el(id); assert.ok(!b.disabled && !b.hidden, id + " can be pressed"); b.click(); };
const ok = (p) => press(p, "ask-ok");
const cancel = (p) => press(p, "ask-cancel");
const closeX = (p) => press(p, "ask-x");
const esc = (p) => p.modal.close(); // Esc and the backdrop: the dialog closes with no click
function type(input, value) { input.value = value; if (input.oninput) input.oninput(); }
const extra = (p) => p.el("ask-extra");
const inDialog = (p, sel) => p.modal.querySelector(sel);

const section = (p, key) => p.body.children.find((s) => s.getAttribute("data-group") === key);
const bodies = (p) => section(p, "tools").querySelectorAll("tbody.crow");
const cells = (tb) => tb.children[0].children;
const row = (p, name) => bodies(p).find((tb) => cells(tb)[0].querySelector("span.c-nm").textContent === name);
const chipOf = (tb) => { const c = cells(tb)[0].querySelector("div.c-main span.chip"); return c ? [c.textContent, classes(c).filter((x) => x !== "chip").join(" ")] : null; };
// The actions are the last cell: a table of CuliBox's own tools has no From column (UI simplify slice E).
const actCell = (tb) => cells(tb)[cells(tb).length - 1];
const actionsOf = (tb) => actCell(tb).querySelectorAll("button").map((b) => b.textContent);
const button = (tb, text) => actCell(tb).querySelectorAll("button").find((b) => b.textContent === text);
const longLines = (tb) => tb.children.length < 2 ? [] : tb.children[1].querySelectorAll("div").map((d) => [d.textContent, classes(d).includes("lib-warn") ? "amber" : ""]);
const headButton = (p) => p.el("set-act-library");
const deletes = (L) => L.calls.filter((c) => c[1] === "DELETE").map((c) => c[0]);
const gets = (L, p) => L.calls.filter((c) => c[1] === "GET" && c[0] === p).length;

async function loaded(entries, answers, over) {
  const L = libApi(answers, { entries });
  const p = page(Object.assign({ api: L.api }, over));
  p.lex("paintSettingsHead")("library");
  await p.lex("loadLibrary")();
  await settle();
  return { p, L };
}

// ---------------------------------------------------------------------------------------------------------------------------
// The table.

test("librarytools.js loads after libraryfolders.js and before librarypage.js, and the Tools table comes after Program folders", async () => {
  assert.ok(SCRIPTS.indexOf("libraryfolders.js") < SCRIPTS.indexOf("librarytools.js") && SCRIPTS.indexOf("librarytools.js") < SCRIPTS.indexOf("librarypage.js"));
  const app = { name: "1cost", kind: "app", origin: "shipped", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  const { p } = await loaded([tool("eksctl"), app]);
  // Skills, Plugins and Program folders are empty here: one line, after the tables (UI simplify slice E).
  assert.deepStrictEqual(p.body.children.map((s) => s.getAttribute("data-group")), ["mcp", "tools", "apps", "none"]);
  const sec = section(p, "tools");
  assert.strictEqual(sec.getAttribute("aria-label"), "Tools");
  assert.strictEqual(sec.children[0].children[0].children[0].getAttribute("data-icon"), "wrench");
  assert.strictEqual(sec.children[0].children[1].textContent, "1");
  assert.strictEqual(sec.children[0].children[2].textContent, "From CuliBox, updated with it", "every tool is CuliBox's: the head says it, no From column");
  assert.deepStrictEqual(sec.querySelectorAll("th").map((t) => t.own), ["Name", "Version", "On in", ""]);
});

test("each state of a shipped tool: its chip beside the name and its actions; no Rebuild, no MCP action", async () => {
  const { p } = await loaded([
    tool("a", { state: "not_installed" }), tool("b", { state: "installing" }), tool("c", { state: "ready", installed: "1.0.0" }),
    tool("d", { state: "failed", failed_code: "download", failed_text: "CuliBox could not download this file. Try again." }),
    tool("e", { state: "no_arch" }), tool("f", { state: "unknown", failed_text: "CuliBox cannot read which tools are installed. The full error is in the CuliBox log." }),
  ]);
  assert.deepStrictEqual(["a", "b", "c", "d", "e", "f"].map((n) => [chipOf(row(p, n)), actionsOf(row(p, n))]), [
    [["Not installed", ""], ["Install"]],
    [["Installing…", "chip-dot libt-installing"], ["Cancel"]],
    [["Ready", "chip-ok"], ["Uninstall…"]],
    [["Install failed", "chip-error"], ["Try again", "Show what happened"]],
    [null, []],
    [null, []],
  ]);
  assert.deepStrictEqual(longLines(row(p, "e")), [["Not available for this computer's processor.", "amber"]]);
  assert.deepStrictEqual(longLines(row(p, "f")), [["CuliBox cannot read which tools are installed. The full error is in the CuliBox log.", "amber"]]);
  assert.ok(!section(p, "tools").textContent.includes("Rebuild"));
  assert.ok(!section(p, "tools").textContent.includes("MCP"));
});

test("an added tool can be removed in every state, and a ready one can be an MCP server", async () => {
  const { p } = await loaded([
    added("a", { state: "not_installed" }), added("b", { state: "installing" }), added("c", { state: "ready", installed: "1.0.0" }),
    added("d", { state: "failed", failed_code: "disk" }), added("e", { state: "no_arch" }), added("f", { state: "unknown", failed_text: "x" }),
  ]);
  assert.deepStrictEqual(["a", "b", "c", "d", "e", "f"].map((n) => actionsOf(row(p, n))), [
    ["Install", "Remove…"], ["Cancel", "Remove…"], ["Remove…", "Use as an MCP server…"], ["Try again", "Show what happened", "Remove…"], ["Remove…"], ["Remove…"],
  ]);
  assert.strictEqual(button(row(p, "c"), "Remove…").getAttribute("aria-label"), "Remove c");
  assert.strictEqual(button(row(p, "c"), "Use as an MCP server…").getAttribute("aria-label"), "Use c as an MCP server");
  assert.ok(classes(button(row(p, "a"), "Install")).includes("btn") && !classes(button(row(p, "a"), "Install")).includes("btn-ghost"));
  assert.ok(classes(button(row(p, "c"), "Remove…")).includes("btn-danger"));
});

test("a cancelled install never reads Install failed", async () => {
  const { p } = await loaded([tool("a", { state: "failed", failed_code: "cancelled", failed_text: "The install was cancelled." })]);
  assert.deepStrictEqual(chipOf(row(p, "a")), ["Not installed", ""]);
  assert.deepStrictEqual(actionsOf(row(p, "a")), ["Install"]);
});

test("without a tool store a tool has no chip and only an added one has an action", async () => {
  const { p } = await loaded([tool("a", { state: undefined }), added("b", { state: undefined })]);
  assert.deepStrictEqual([chipOf(row(p, "a")), actionsOf(row(p, "a")), chipOf(row(p, "b")), actionsOf(row(p, "b"))], [null, [], null, ["Remove…"]]);
});

test("the sub-line is what a shipped tool does and where an added one is downloaded from; no line under a version", async () => {
  const { p } = await loaded([tool("eksctl", { version: "0.233.0" }, { description: "Create and manage EKS clusters", on_in: ["infra-prod"] }), added("ops-cli", { version: "2.3.1" })]);
  const a = cells(row(p, "eksctl")), b = cells(row(p, "ops-cli"));
  assert.strictEqual(a[0].querySelector("div.c-sub").textContent, "Create and manage EKS clusters");
  assert.strictEqual(b[0].querySelector("div.c-sub").textContent, "Download from github.com");
  // An added tool is here, so the From column stays for every row.
  assert.deepStrictEqual([a[1].textContent, a[2].textContent, a[3].textContent], ["CuliBox", "0.233.0", "infra-prod"]);
  assert.deepStrictEqual([b[1].textContent, b[2].textContent, b[3].textContent], ["Added by you", "2.3.1", "no project"]);
  assert.strictEqual(a[2].querySelector("div.c-sub"), null);
});

test("a tool installed before a CuliBox update shows both versions and offers Install", async () => {
  const L = libApi({}, { entries: [tool("eksctl", { state: "ready", version: "0.234.0", installed: "0.233.0" })] });
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  const tr = cells(row(p, "eksctl"));
  assert.strictEqual(tr[1].querySelector("span.c-nm").textContent, "0.233.0");
  assert.strictEqual(tr[1].querySelector("div.c-sub").textContent, "CuliBox has 0.234.0");
  assert.deepStrictEqual(chipOf(row(p, "eksctl")), ["Ready", "chip-ok"]);
  assert.deepStrictEqual(actionsOf(row(p, "eksctl")), ["Install", "Uninstall…"]);
});

test("long lines run across their own row: gcloud's two, and the websites a tool reaches", async () => {
  const { p } = await loaded([
    tool("gcloud", { notice: "no_signin" }), tool("opentofu", { hosts: ["registry.opentofu.org"] }),
    tool("terragrunt", { hosts: ["registry.terraform.io", "releases.hashicorp.com"] }), tool("sops"),
  ]);
  assert.deepStrictEqual(longLines(row(p, "gcloud")), [
    ["CuliBox cannot sign gcloud in to Google Cloud yet, and gives it no credential.", "amber"],
    ["It reaches Google Cloud at hosts ending in googleapis.com. Add the ones a command needs to the project's Websites.", ""],
  ]);
  assert.deepStrictEqual(longLines(row(p, "opentofu")), [["It reaches registry.opentofu.org. Add it to the project's Websites when it needs it.", ""]]);
  assert.deepStrictEqual(longLines(row(p, "terragrunt")), [["It reaches registry.terraform.io, releases.hashicorp.com. Add them to the project's Websites when it needs them.", ""]]);
  assert.strictEqual(row(p, "sops").children.length, 1);
  const long = row(p, "gcloud").children[1];
  assert.ok(classes(long).includes("libt-long"));
  assert.strictEqual(long.children.length, 1);
  assert.strictEqual(long.children[0].getAttribute("colspan"), "4", "no From column: four columns");
});

test("the Tools table's column widths, its stacked actions, and the 132 px label column of step 2", () => {
  const css = read("desktop.css");
  const sel = '#page-host > #settings-modal.as-page #library section[data-group="tools"]';
  assert.deepStrictEqual([1, 2, 3, 4, 5].map((n) => (css.split(sel + " .ctab col:nth-child(" + n + ") { width: ")[1] || "").split(";")[0]), ["27.6%", "15.3%", "20.8%", "12.1%", "24.2%"]);
  assert.ok(css.includes(sel + " .ctab td:nth-child(3) { white-space: normal; }"), "the version wraps");
  assert.ok(css.includes(sel + " .ent-act { flex-direction: column; align-items: flex-end; }"));
  assert.ok(css.includes("#ask-modal .lib-kvs.libt-kvs { grid-template-columns: 132px minmax(0, 1fr); }"));
});

// ---------------------------------------------------------------------------------------------------------------------------
// The row's actions.

test("Install, Try again and Cancel post to the tool and the list is read again", async () => {
  for (const [state, label, route] of [["not_installed", "Install", "install"], ["failed", "Try again", "install"], ["installing", "Cancel", "cancel"]]) {
    const { p, L } = await loaded([tool("eksctl", { state })]);
    button(row(p, "eksctl"), label).click();
    await settle();
    assert.deepStrictEqual(L.calls.filter((c) => c[1] === "POST").map((c) => c[0]), ["/api/library/entries/tool/eksctl/" + route], label);
    assert.strictEqual(gets(L, "/api/library"), 2, label);
    assert.strictEqual(p.el("library-err").textContent, "");
  }
});

// A cancelled install leaves a row with nothing to see, so it folds under a closed "N more": the focus goes to that button.
test("a cancel that folds its row under a closed N more puts the focus on N more", async () => {
  for (const drop of [false, true]) {
    const entries = (state) => ({ entries: [tool("a"), tool("b"), tool("c"), tool("d", { state }), tool("e")] });
    const L = libApi({ "POST /api/library/entries/tool/d/cancel": {} }, [entries("installing"), entries("not_installed")]);
    const p = page({ api: L.api });
    await p.lex("loadLibrary")();
    await settle();
    if (drop) dropsFocus(p);
    assert.ok(!row(p, "d").hidden, "an installing tool is never folded");
    const b = button(row(p, "d"), "Cancel");
    b.focus();
    b.click();
    await settle();
    assert.ok(row(p, "d").hidden, "cancelled: nothing to see, folded");
    const more = section(p, "tools").querySelector("button.lib-more-t");
    assert.strictEqual(more.getAttribute("aria-expanded"), "false");
    assert.strictEqual(p.doc.activeElement, more, drop ? "focus dropped by the disabled button" : "focus held");
  }
});

// Runner.Cancel does not wait for a working job: the first read after it may still say installing, and a later poll folds the row.
test("a cancel still installing at first puts the focus on N more when a later read folds the row", async () => {
  const entries = (state) => ({ entries: [tool("a"), tool("b"), tool("c"), tool("d", { state }), tool("e")] });
  for (const moved of [false, true]) {
    const L = libApi({ "POST /api/library/entries/tool/d/cancel": {} }, [entries("installing"), entries("installing"), entries("not_installed")]);
    const p = page({ api: L.api });
    await p.lex("loadLibrary")();
    await settle();
    dropsFocus(p);
    button(row(p, "d"), "Cancel").click();
    await settle();
    assert.ok(!row(p, "d").hidden, "still installing");
    const other = button(row(p, "a"), "Install");
    if (moved) other.focus();
    await p.lex("libtRefresh")();
    await settle();
    assert.ok(row(p, "d").hidden);
    if (moved) {
      assert.notStrictEqual(p.doc.activeElement, section(p, "tools").querySelector("button.lib-more-t"), "the user went elsewhere");
    } else {
      assert.strictEqual(p.doc.activeElement, section(p, "tools").querySelector("button.lib-more-t"));
    }
    assert.strictEqual(p.lex("libtCancelled.size"), 0, "forgotten once the row settled");
  }
});

// ---- A refused click: its reason is on the tool's own row (the page's foot is far below the table).

const NO_BOX = "Docker is not running. Start it, then try again.";
const noBox = () => refusal(NO_BOX, "box_unavailable", 422);
const refusedRow = (tb) => tb.querySelector("tr.libt-refused");
const reason = (tb) => (refusedRow(tb) ? refusedRow(tb).textContent : "");
const INSTALL = (name) => "POST /api/library/entries/tool/" + name + "/install";
// A browser drops the focus of a button that is disabled while its request is out (withPending).
const dropsFocus = (p) => { p.box.withPending = (el, label, fn) => { p.doc.activeElement = null; return fn(); }; };

test("a refused Install says why on the tool's row, announced once, not under the page, and the focus stays on the button", async () => {
  const { p, L } = await loaded([tool("eksctl"), tool("sops")], { [INSTALL("eksctl")]: noBox() });
  dropsFocus(p);
  const b = button(row(p, "eksctl"), "Install");
  b.click();
  await settle();
  assert.strictEqual(reason(row(p, "eksctl")), NO_BOX);
  const line = refusedRow(row(p, "eksctl")).querySelector("div");
  assert.deepStrictEqual([line.getAttribute("role"), classes(line).includes("lib-warn")], ["alert", true]);
  assert.strictEqual(refusedRow(row(p, "eksctl")).children[0].getAttribute("colspan"), "4");
  assert.strictEqual(reason(row(p, "sops")), "");
  assert.strictEqual(p.el("library-err").textContent, "");
  assert.strictEqual(p.doc.activeElement, b);
  assert.strictEqual(b.focusOpts, undefined, "after the user's own click the page may scroll to it");
  assert.strictEqual(gets(L, "/api/library"), 2);
});

test("a refusal's reason survives the list's redraw, which keeps the focus on the row's button, and two rows hold their own", async () => {
  const at = (sops) => ({ entries: [tool("eksctl"), tool("gcloud"), tool("sops", { state: sops })] });
  const { p } = await loaded(at("installing").entries, {
    "GET /api/library": [at("installing"), at("installing"), at("installing"), at("ready")],
    [INSTALL("eksctl")]: noBox(), [INSTALL("gcloud")]: refusal("Too many installs are waiting.", "busy", 429),
  });
  dropsFocus(p);
  button(row(p, "gcloud"), "Install").click();
  await settle();
  button(row(p, "eksctl"), "Install").click();
  await settle();
  const before = button(row(p, "eksctl"), "Install");
  p.doc.activeElement = before;
  await fire(p); // sops is ready: the table is drawn again
  const after = button(row(p, "eksctl"), "Install");
  assert.notStrictEqual(after, before);
  assert.strictEqual(p.doc.activeElement, after);
  assert.strictEqual(after.focusOpts && after.focusOpts.preventScroll, true, "a redraw does not move the page");
  assert.deepStrictEqual([reason(row(p, "eksctl")), reason(row(p, "gcloud"))], [NO_BOX, "Too many installs are waiting."]);
  assert.strictEqual(refusedRow(row(p, "eksctl")).querySelector("div").getAttribute("role"), null, "not announced again");
});

test("a refusal's reason goes with the next click on that row, before any answer", async () => {
  let release;
  const second = new Promise((r) => { release = r; });
  const { p } = await loaded([tool("eksctl"), tool("sops")], { [INSTALL("eksctl")]: [noBox(), second], [INSTALL("sops")]: noBox() });
  for (const name of ["eksctl", "sops", "eksctl"]) {
    button(row(p, name), "Install").click();
    await settle();
  }
  assert.deepStrictEqual([reason(row(p, "eksctl")), reason(row(p, "sops"))], ["", NO_BOX]);
  release(null);
  await settle();
  // Any button of the row is a next click.
  const added1 = added("ops", { state: "failed", failed_code: "download", failed_text: "It failed." });
  for (const label of ["Show what happened", "Remove…"]) {
    const q = (await loaded([added1], { [INSTALL("ops")]: noBox() })).p;
    button(row(q, "ops"), "Try again").click();
    await settle();
    assert.strictEqual(reason(row(q, "ops")), NO_BOX);
    button(row(q, "ops"), label).click();
    assert.strictEqual(reason(row(q, "ops")), "", label);
    await settle();
  }
});

test("a refusal's reason goes when the tool's state changes, and when the tab is left", async () => {
  const at = (state) => ({ entries: [tool("eksctl", { state }), tool("sops", { state: "installing" })] });
  const { p } = await loaded(at("not_installed").entries, {
    "GET /api/library": [at("not_installed"), at("not_installed"), at("installing")], [INSTALL("eksctl")]: noBox(),
  });
  button(row(p, "eksctl"), "Install").click();
  await settle();
  await fire(p);
  assert.strictEqual(reason(row(p, "eksctl")), "", "it installs now: the old refusal says nothing");

  const q = (await loaded([tool("eksctl")], { [INSTALL("eksctl")]: noBox() })).p;
  q.doc.querySelectorAll = () => [];
  button(row(q, "eksctl"), "Install").click();
  await settle();
  q.lex("selectSettingsTab")("creds");
  assert.strictEqual(reason(row(q, "eksctl")), "");
  await q.lex("loadLibrary")();
  assert.strictEqual(reason(row(q, "eksctl")), "", "and it does not come back");
});

test("a refusal of a tool that has no row any more is said under the page", async () => {
  const { p } = await loaded([tool("eksctl")], {
    "GET /api/library": [{ entries: [tool("eksctl")] }, { entries: [] }], [INSTALL("eksctl")]: refusal("There is no such tool.", "not_found", 404),
  });
  button(row(p, "eksctl"), "Install").click();
  await settle();
  assert.strictEqual(p.el("library-err").textContent, "There is no such tool.");
});

test("an installing row is asked about every 2 s, redrawn when it changes, and left alone once nothing installs", async () => {
  const view = [{ entries: [tool("eksctl", { state: "installing" })] }, { entries: [tool("eksctl", { state: "installing" })] }, { entries: [tool("eksctl", { state: "ready", installed: "1.0.0" })] }];
  const L = libApi({}, view);
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  const sec = section(p, "tools"), first = row(p, "eksctl"), other = section(p, "mcp");
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000]);
  await fire(p);
  assert.strictEqual(row(p, "eksctl"), first, "nothing changed: nothing is redrawn");
  assert.strictEqual(p.box.timers.length, 1);
  await fire(p);
  assert.deepStrictEqual(chipOf(row(p, "eksctl")), ["Ready", "chip-ok"]);
  assert.strictEqual(section(p, "tools"), sec, "only the table's inside changes");
  assert.strictEqual(section(p, "mcp"), other);
  assert.strictEqual(p.box.timers.length, 0);
  assert.strictEqual(gets(L, "/api/library"), 3);
});

test("a failed poll asks again, and a lost sign-in stops it", async () => {
  const L = libApi({ "GET /api/library": [{ entries: [tool("eksctl", { state: "installing" })] }, new Error("network"), refusal("no", "", 401)] });
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  await fire(p);
  assert.strictEqual(p.box.timers.length, 1);
  await fire(p);
  assert.strictEqual(p.box.timers.length, 0);
});

test("Uninstall… asks first, naming the projects, then posts and reads the list again", async () => {
  const { p, L } = await loaded([tool("eksctl", { state: "ready", installed: "1.0.0" }, { on_in: ["infra-prod", "notes"] })]);
  button(row(p, "eksctl"), "Uninstall…").click();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.title, "Uninstall eksctl?");
  assert.strictEqual(ask.body, "It is on in: infra-prod, notes. Those projects keep it ticked and show \"Not installed yet.\" until you install it again. Sessions that are running keep it.");
  assert.strictEqual(ask.confirmLabel, "Uninstall");
  assert.strictEqual(ask.danger, true);
  ok(p);
  await settle();
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "POST").map((c) => c[0]), ["/api/library/entries/tool/eksctl/uninstall"]);
  assert.strictEqual(gets(L, "/api/library"), 2);
});

test("an uninstall of a tool no project uses says so; Cancel posts nothing; a refusal says its words", async () => {
  const words = "eksctl is installing. Cancel the install first.";
  const { p, L } = await loaded([tool("eksctl", { state: "ready", installed: "1.0.0" })], { "POST /api/library/entries/tool/eksctl/uninstall": refusal(words, "installing", 409) });
  button(row(p, "eksctl"), "Uninstall…").click();
  assert.strictEqual((await asks(p, 1)).body, "No project uses it. Sessions that are running keep it.");
  cancel(p);
  await settle();
  assert.strictEqual(L.calls.filter((c) => c[1] === "POST").length, 0);
  button(row(p, "eksctl"), "Uninstall…").click();
  await asks(p, 2);
  ok(p);
  await settle();
  assert.strictEqual(reason(row(p, "eksctl")), words);
  assert.strictEqual(p.el("library-err").textContent, "");
  assert.strictEqual(gets(L, "/api/library"), 2);
});

test("Show what happened: why it failed in red, the log as plain text, and Back", async () => {
  const { p } = await loaded([tool("gitleaks", { state: "failed", failed_code: "download", failed_text: "CuliBox could not download this file. Try again." })]);
  button(row(p, "gitleaks"), "Show what happened").click();
  const ask = await asks(p, 1);
  assert.deepStrictEqual([ask.title, ask.info, ask.cls, ask.confirmLabel], ["gitleaks", true, "lib-file", "Back"]);
  assert.deepStrictEqual(p.box.fetched, ["/api/library/entries/tool/gitleaks/log"]);
  const [why, log] = extra(p).children;
  assert.deepStrictEqual([why.textContent, classes(why).includes("err")], ["CuliBox could not download this file. Try again.", true]);
  assert.deepStrictEqual([log.tag, log.textContent], ["pre", "line one\nline two\n"]);
});

test("a log that cannot be read says the server's words", async () => {
  const { p } = await loaded([tool("gitleaks", { state: "failed", failed_code: "disk" })], {}, {
    fetch: async () => ({ ok: false, status: 404, json: async () => ({ error: "There is no log of this tool yet." }) }),
  });
  button(row(p, "gitleaks"), "Show what happened").click();
  await asks(p, 1);
  assert.deepStrictEqual(extra(p).children.map((n) => n.textContent), ["There is no log of this tool yet."]);
});

// ---------------------------------------------------------------------------------------------------------------------------
// Step 1: the Fingerprint field.

const fpNodes = (p) => ({ label: inDialog(p, "label.libt-fp-label"), input: inDialog(p, "input.libt-fp") });
const fpShown = (p) => { const f = fpNodes(p); return !!f.input && !f.input.hidden && !f.label.hidden && !f.input.parent.children[f.input.parent.children.indexOf(f.input) + 1].hidden; };
const helpAfter = (n) => n.parent.children[n.parent.children.indexOf(n) + 1];
const addrHelp = (p) => helpAfter(p.el("ask-input"));
const fpHelp = (p) => helpAfter(fpNodes(p).input);
const HELP = "A git repository that holds skills or Claude Code plugins, the address of an MCP server, or a download of a program for Linux. Or the full path of a folder on this machine that holds your own programs.";
const FPHELP = "The publisher lists it next to the download, often in a file of checksums. Paste it, or the address of that file.";

test("step 1: the help names a download, and the Fingerprint field shows only for an address that looks like one, as it is typed", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  const ask = await asks(p, 1);
  assert.strictEqual(addrHelp(p).textContent, HELP);
  assert.ok(ask.placeholder.includes(".tar.gz"), ask.placeholder);
  assert.strictEqual(fpShown(p), false);
  for (const [a, want] of [["https://example.com/x.tar.gz", true], ["https://github.com/o/r", false], ["https://example.com/x.TGZ", true],
    ["https://example.com/x.tar.xz", true], ["https://example.com/x.zip", true], ["https://mcp.example.com/mcp", false],
    ["https://github.com/o/r/releases/download/v1/tool_linux_amd64", true], ["https://github.com/o/r/releases/tag/v1", false]]) {
    type(p.el("ask-input"), a);
    assert.strictEqual(fpShown(p), want, a);
  }
  type(p.el("ask-input"), ADDR);
  assert.strictEqual(fpNodes(p).label.textContent, "Fingerprint");
  assert.strictEqual(fpHelp(p).textContent, FPHELP);
  cancel(p);
  await flow;
  assert.strictEqual(fpNodes(p).input, null, "the field leaves with the dialog");
  assert.strictEqual(L.calls.length, 0);
});

test("step 1: no_fingerprint shows the field with that sentence and keeps the address", async () => {
  const words = "Paste the fingerprint the publisher lists for this file.";
  const L = libApi({ "POST /api/library/check": [refusal(words, "no_fingerprint", 422), refusal("x", "download", 422)] });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  type(p.el("ask-input"), "https://get.example.com/kubectl");
  assert.strictEqual(fpShown(p), false);
  ok(p);
  await asks(p, 2);
  assert.strictEqual(p.el("ask-input").value, "https://get.example.com/kubectl");
  assert.strictEqual(fpShown(p), true);
  assert.deepStrictEqual([fpHelp(p).textContent, classes(fpHelp(p)).includes("err")], [words, true]);
  assert.strictEqual(addrHelp(p).textContent, HELP);
  type(p.el("ask-input"), "https://get.example.com/other");
  assert.strictEqual(fpShown(p), false, "another address has to look like a download itself");
  type(p.el("ask-input"), "https://get.example.com/kubectl");
  type(fpNodes(p).input, "  " + FP + " ");
  ok(p);
  await asks(p, 3);
  assert.deepStrictEqual(L.calls[1][2], { address: "https://get.example.com/kubectl", fingerprint: FP });
  assert.strictEqual(fpNodes(p).input.value, FP, "what was typed stays");
  cancel(p);
  await flow;
});

test("step 1: a hidden fingerprint is not sent, and Enter in the field checks", async () => {
  const L = libApi({ "POST /api/library/check": refusal("no", "bad_address", 422) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  type(p.el("ask-input"), ADDR);
  type(fpNodes(p).input, FP);
  type(p.el("ask-input"), "https://github.com/o/r");
  ok(p);
  await asks(p, 2);
  assert.deepStrictEqual(L.calls[0][2], { address: "https://github.com/o/r" });
  type(p.el("ask-input"), ADDR);
  fpNodes(p).input.onkeydown({ key: "Enter", preventDefault() {} });
  await asks(p, 3);
  assert.deepStrictEqual(L.calls[1][2], { address: ADDR, fingerprint: FP });
  cancel(p);
  await flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// The check that runs.

const working = (done, total) => ({ check: "c1", kind: "tool", tool: Object.assign({ state: "working", host: "github.com", file: "ops-cli_2.4.0_linux_amd64.tar.gz", name: "ops-cli", version: "2.4.0" }, done ? { done } : {}, total ? { total } : {}) });
const PROGRAMS = [
  { name: "opsctl", path: "opsctl" },
  { name: "ops-report", path: "ops-report", needs: "ruby" },
  { name: "ops-agent", path: "ops-agent", refuse: "other_arch", refuse_text: "ops-agent will not run in a box: it is built for another kind of processor." },
  { name: "jq", path: "jq", box_has: true },
];
const ready = (over) => ({ check: "c1", kind: "tool", tool: Object.assign({ state: "ready", host: "github.com", file: "ops-cli_2.4.0_linux_amd64.tar.gz", name: "ops-cli", version: "2.4.0",
  size: 18 * MB, published: "2026-12-16T10:00:00Z", recent: true, fingerprint: FP, programs: PROGRAMS }, over) });
const refused = (code, text) => ({ check: "c1", kind: "tool", tool: { state: "refused", code, text, host: "github.com", file: "f", name: "ops-cli", version: "2.4.0" } });

// toWait: step 1 with a download and its fingerprint, up to the dialog of the running check.
async function toWait(answers, view) {
  const L = libApi(Object.assign({ "POST /api/library/check": working(), "GET /api/library/check/c1": working(8 * MB, 18 * MB) }, answers), view);
  const p = page({ api: L.api });
  p.lex("paintSettingsHead")("library");
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  type(p.el("ask-input"), ADDR);
  type(fpNodes(p).input, FP);
  ok(p);
  const ask = await asks(p, 2);
  return { p, L, flow, ask };
}

test("a running check: its line, the progress, the footer, Cancel alone, and the page asks every 2 s", async () => {
  const { p, L, ask, flow } = await toWait();
  assert.strictEqual(ask.title, "Add from somewhere else");
  assert.strictEqual(ask.hint, "You can close this. The check goes on.");
  assert.strictEqual(ask.cancelLabel, "Cancel");
  assert.strictEqual(p.el("ask-ok").hidden, true);
  assert.strictEqual(p.el("ask-input").hidden, true);
  assert.strictEqual(p.doc.activeElement, p.el("ask-x"), "Enter closes, it does not stop the check");
  const where = inDialog(p, "p.lib-where"), line = inDialog(p, "p.libt-line"), meter = inDialog(p, "div.meter"), count = inDialog(p, "p.libt-count");
  assert.strictEqual(where.textContent, ADDR);
  assert.strictEqual(line.textContent, "CuliBox is downloading and checking this file. This can take a few minutes.");
  assert.ok(classes(line).includes("pending-line"));
  assert.deepStrictEqual([meter.hidden, count.textContent], [true, "0 MB"]);
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000]);
  await fire(p);
  assert.deepStrictEqual([meter.hidden, meter.children[0].style.width, count.textContent], [false, "44%", "8 MB of 18 MB"]);
  assert.strictEqual(gets(L, "/api/library/check/c1"), 1);
  assert.strictEqual(headButton(p).textContent, "Checking…");
  cancel(p);
  await flow;
});

test("a check of unknown size shows no bar", async () => {
  const { p, flow } = await toWait({ "GET /api/library/check/c1": working(3 * MB) });
  await fire(p);
  assert.deepStrictEqual([inDialog(p, "div.meter").hidden, inDialog(p, "p.libt-count").textContent], [true, "3 MB"]);
  cancel(p);
  await flow;
});

test("Cancel stops the check: DELETE, no more polling, and the button has its own label", async () => {
  const { p, L, flow } = await toWait();
  cancel(p);
  await flow;
  assert.deepStrictEqual(deletes(L), ["/api/library/check/c1"]);
  assert.strictEqual(p.box.timers.length, 0);
  assert.strictEqual(headButton(p).textContent, "Add");
  assert.strictEqual(p.el("ask-ok").hidden, false, "the next dialog has its button");
});

for (const [how, close] of [["×", closeX], ["Esc or the backdrop", esc]]) {
  test(how + " closes the dialog and keeps the check: no DELETE, the button reads Checking… and opens it again", async () => {
    const { p, L, flow } = await toWait();
    close(p);
    await flow;
    assert.deepStrictEqual(deletes(L), []);
    assert.strictEqual(p.lex("libpAdding"), false);
    assert.strictEqual(headButton(p).textContent, "Checking…");
    assert.ok(!headButton(p).disabled);
    p.lex("paintSettingsHead")("library"); // a tab change draws the head again
    assert.strictEqual(headButton(p).textContent, "Checking…");
    await fire(p);
    assert.strictEqual(gets(L, "/api/library/check/c1"), 1, "the page keeps asking");
    headButton(p).click();
    const again = await asks(p, 3);
    assert.strictEqual(again.hint, "You can close this. The check goes on.");
    assert.strictEqual(inDialog(p, "p.libt-count").textContent, "8 MB of 18 MB");
    assert.strictEqual(L.calls.filter((c) => c[1] === "POST").length, 1, "no second check");
    close(p);
  });
}

test("a check that ends while its dialog is open goes on to step 2 by itself", async () => {
  const { p, L, flow } = await toWait({ "GET /api/library/check/c1": ready() });
  await fire(p);
  const two = await asks(p, 3);
  assert.strictEqual(two.title, "Add ops-cli to the library?");
  assert.strictEqual(headButton(p).textContent, "Add");
  assert.strictEqual(p.box.timers.length, 0);
  assert.deepStrictEqual(deletes(L), []);
  cancel(p);
  await flow;
});

// closedThenEnded: the dialog closed, the check ends behind it.
async function closedThenEnded(end) {
  const x = await toWait({ "GET /api/library/check/c1": end });
  closeX(x.p);
  await x.flow;
  await fire(x.p);
  assert.strictEqual(x.p.box.asks.length, 2, "nothing opens by itself");
  assert.strictEqual(headButton(x.p).textContent, "See the check result…");
  x.p.lex("paintSettingsHead")("library");
  assert.strictEqual(headButton(x.p).textContent, "See the check result…");
  assert.strictEqual(x.p.box.timers.length, 0);
  headButton(x.p).click();
  return x;
}

test("ended ready behind a closed dialog: See the check result… opens step 2, and the label is then its own", async () => {
  const { p } = await closedThenEnded(ready());
  assert.strictEqual((await asks(p, 3)).title, "Add ops-cli to the library?");
  assert.strictEqual(headButton(p).textContent, "Add");
  closeX(p);
});

test("ended refused: step 1 with the refusal under the address, the fingerprint kept", async () => {
  const words = "This program is built for another kind of processor. Choose the publisher's file for Linux on amd64 (also called x86_64).";
  const { p } = await closedThenEnded(refused("other_arch", words));
  await asks(p, 3);
  assert.strictEqual(p.el("ask-input").value, ADDR);
  assert.deepStrictEqual([addrHelp(p).textContent, classes(addrHelp(p)).includes("err")], [words, true]);
  assert.deepStrictEqual([fpNodes(p).input.value, fpHelp(p).textContent], [FP, FPHELP]);
  assert.strictEqual(headButton(p).textContent, "Add");
  closeX(p);
});

test("a fingerprint that does not match is said under the fingerprint", async () => {
  const words = "The downloaded file does not match the fingerprint. CuliBox kept nothing.";
  const { p, flow } = await toWait({ "GET /api/library/check/c1": refused("checksum", words) });
  await fire(p);
  await asks(p, 3);
  assert.strictEqual(addrHelp(p).textContent, HELP);
  assert.deepStrictEqual([fpHelp(p).textContent, classes(fpHelp(p)).includes("err")], [words, true]);
  cancel(p);
  await flow;
});

test("a check that expired says so on step 1", async () => {
  const words = "This check has expired. Check the address again.";
  const gone = refusal(words, "check_expired", 410);
  const { p, L } = await closedThenEnded(gone);
  await asks(p, 3);
  assert.deepStrictEqual([addrHelp(p).textContent, p.el("ask-input").value], [words, ADDR]);
  assert.strictEqual(headButton(p).textContent, "Add");
  assert.deepStrictEqual(deletes(L), []);
  closeX(p);
});

test("a ready check is asked about again when its result is opened: it may have expired", async () => {
  const words = "This check has expired. Check the address again.";
  const { p } = await closedThenEnded([ready(), refusal(words, "check_expired", 410)]);
  await asks(p, 3);
  assert.strictEqual(addrHelp(p).textContent, words);
  closeX(p);
});

test("a page loaded again finds the check in the list and goes on with it", async () => {
  const L = libApi({ "GET /api/library/check/c9": [Object.assign(working(MB, 4 * MB), { check: "c9" }), Object.assign(ready(), { check: "c9" })] }, { entries: [], checking: { id: "c9", address: ADDR } });
  const p = page({ api: L.api });
  p.lex("paintSettingsHead")("library");
  await p.lex("loadLibrary")();
  await settle();
  assert.strictEqual(headButton(p).textContent, "Checking…");
  await p.lex("loadLibrary")();
  await settle();
  assert.strictEqual(gets(L, "/api/library/check/c9"), 1, "the same check is not taken twice");
  await fire(p);
  assert.strictEqual(headButton(p).textContent, "See the check result…");
  headButton(p).click();
  await asks(p, 1);
  assert.strictEqual(inDialog(p, "p.lib-where").textContent, ADDR);
  closeX(p);
  await settle();
  await p.lex("loadLibrary")();
  await settle();
  assert.strictEqual(headButton(p).textContent, "Add", "a result that was shown does not come back");
});

// ---------------------------------------------------------------------------------------------------------------------------
// Step 2.

async function toStep2(res, answers) {
  const L = libApi(Object.assign({ "POST /api/library/check": res }, answers));
  const p = page({ api: L.api });
  p.lex("paintSettingsHead")("library");
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  type(p.el("ask-input"), ADDR);
  type(fpNodes(p).input, FP);
  ok(p);
  const ask = await asks(p, 2);
  return { p, L, flow, ask };
}
function grid(p) {
  const kvs = inDialog(p, "div.libt-kvs");
  const out = {};
  for (let i = 0; i < kvs.children.length; i += 2) out[kvs.children[i].textContent] = kvs.children[i + 1];
  return out;
}
const progRows = (p) => grid(p)["Programs it adds"].querySelectorAll("div.libt-prog").map((d) => {
  const box = d.querySelector("input");
  const why = d.querySelectorAll("div.libt-why").map((n) => [n.textContent, classes(n).includes("lib-warn") ? "amber" : classes(n).includes("libf-muted") ? "muted" : ""]);
  return { name: d.querySelector("label").textContent, ticked: box.checked, off: box.disabled, why, box };
});

test("step 2: the rows, the recent version, the programs with their ticks and reasons, the note and the name", async () => {
  const { p, ask, flow } = await toStep2(ready());
  assert.strictEqual(ask.title, "Add ops-cli to the library?");
  assert.deepStrictEqual([ask.confirmLabel, ask.cancelLabel, ask.input, ask.label, ask.value, ask.wide, ask.cls], ["Add to library", "Cancel", true, "Name", "ops-cli", true, "lib-check"]);
  assert.deepStrictEqual(plain(ask.notes), [["CuliBox keeps this exact version and never updates it by itself. It starts turned off in every project."]]);
  assert.strictEqual(inDialog(p, "p.lib-where").textContent, ADDR);
  const g = grid(p);
  assert.deepStrictEqual(Object.keys(g), ["Kind", "Downloaded from", "Size", "Version", "Published", "Fingerprint", "Programs it adds", "Runs install scripts"]);
  assert.deepStrictEqual([g.Kind.textContent, g["Downloaded from"].textContent, g.Size.textContent, g.Version.textContent, g["Runs install scripts"].textContent], ["Tool", "github.com", "18 MB", "2.4.0", "no"]);
  const published = g.Published.querySelectorAll("span");
  assert.match(published[0].textContent, /2026/);
  assert.deepStrictEqual([published[1].textContent, classes(published[1]).includes("lib-warn")], ["This version is less than two weeks old. Problems in a new release are often found in its first two weeks.", true]);
  assert.strictEqual(g.Fingerprint.querySelector("span.libf-mono").textContent, "9f2c41d07ab8");
  assert.deepStrictEqual(progRows(p).map((r) => [r.name, r.ticked, r.off, r.why]), [
    ["opsctl", true, false, []],
    ["ops-report", true, false, [["ops-report needs ruby, which the box does not have", "amber"]]],
    ["ops-agent", false, true, [["ops-agent will not run in a box: it is built for another kind of processor.", "amber"]]],
    ["jq", true, false, [["jq: the box's own jq is used", "muted"]]],
  ]);
  assert.strictEqual(p.el("ask-ok").disabled, false);
  cancel(p);
  await flow;
});

test("step 2: an unknown date says so, and a check with no version shows the start of the fingerprint", async () => {
  const { p, flow } = await toStep2(ready({ published: undefined, recent: undefined, version: "" }));
  const g = grid(p);
  assert.strictEqual(g.Published.textContent, "CuliBox could not tell when this was published.");
  assert.strictEqual(g.Version.textContent, FP.slice(0, 7));
  cancel(p);
  await flow;
});

test("step 2: Add sends the name, the version of the check and the ticked programs, then reads the list again", async () => {
  const { p, L, flow } = await toStep2(ready());
  const jq = progRows(p)[3];
  jq.box.checked = false; jq.box.onchange();
  type(p.el("ask-input"), " ops ");
  ok(p);
  await flow;
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2]), [{ check: "c1", name: "ops", version: "2.4.0", programs: ["opsctl", "ops-report"] }]);
  assert.strictEqual(gets(L, "/api/library"), 1);
  assert.deepStrictEqual(deletes(L), []);
});

test("step 2: Add is off with no program ticked or no name", async () => {
  const { p, flow } = await toStep2(ready({ programs: [PROGRAMS[0]] }));
  const [a] = progRows(p);
  a.box.checked = false; a.box.onchange();
  assert.strictEqual(p.el("ask-ok").disabled, true);
  a.box.checked = true; a.box.onchange();
  assert.strictEqual(p.el("ask-ok").disabled, false);
  type(p.el("ask-input"), "");
  assert.strictEqual(p.el("ask-ok").disabled, true);
  cancel(p);
  await flow;
});

test("step 2: no program found: the sentence, and Add is off with it as the reason", async () => {
  const { p, flow } = await toStep2(ready({ programs: undefined }));
  const why = "No program was found in this download.";
  assert.strictEqual(grid(p)["Programs it adds"].textContent, why);
  assert.deepStrictEqual([p.el("ask-ok").disabled, p.el("ask-ok").title], [true, why]);
  cancel(p);
  await flow;
  assert.strictEqual(p.el("ask-ok").title, "", "the next dialog's button has no reason");
});

test("step 2: View shows the whole fingerprint and comes back with the ticks and the name", async () => {
  const { p, L, flow } = await toStep2(ready());
  const jq = progRows(p)[3];
  jq.box.checked = false; jq.box.onchange();
  type(p.el("ask-input"), "mine");
  grid(p).Fingerprint.querySelector("button.link").click();
  const view = await asks(p, 3);
  assert.deepStrictEqual([view.cls, view.confirmLabel], ["lib-file", "Back"]);
  assert.strictEqual(extra(p).querySelector("pre").textContent, FP);
  ok(p);
  const again = await asks(p, 4);
  assert.strictEqual(again.value, "mine");
  assert.strictEqual(progRows(p)[3].ticked, false);
  assert.deepStrictEqual(deletes(L), []);
  cancel(p);
  await flow;
});

test("step 2: a refused add keeps the dialog with the server's words; an expired check goes back to step 1", async () => {
  const words = "CuliBox is installing another tool. Try again when it is done.";
  const gone = "This check has expired. Check the address again.";
  const { p, flow } = await toStep2(ready(), { "POST /api/library/add": [refusal(words, "busy", 429), refusal(gone, "check_expired", 410)] });
  ok(p);
  await asks(p, 3);
  assert.strictEqual(extra(p).querySelector("p.lib-help.err").textContent, words);
  ok(p);
  await asks(p, 4);
  assert.deepStrictEqual([addrHelp(p).textContent, p.el("ask-input").value], [gone, ADDR]);
  cancel(p);
  await flow;
});

test("step 2: Cancel drops the check; × leaves it to expire and it does not come back", async () => {
  const a = await toStep2(ready());
  cancel(a.p);
  await a.flow;
  assert.deepStrictEqual(deletes(a.L), ["/api/library/check/c1"]);
  const b = await toStep2(ready());
  closeX(b.p);
  await b.flow;
  assert.deepStrictEqual(deletes(b.L), []);
  assert.strictEqual(headButton(b.p).textContent, "Add");
});

// ---------------------------------------------------------------------------------------------------------------------------
// A tool as an MCP server.

const TEMPLATES = { templates: [
  { id: "sentry", provider: "sentry", label: "Sentry", group: "tokens" },
  { id: "github-pat", provider: "github", label: "GitHub personal access token", group: "github" },
  { id: "github-app", provider: "github", label: "GitHub App", group: "github" },
  { id: "aws-sso", provider: "aws", label: "AWS", group: "aws" },
  { id: "other", provider: "other", label: "Other", group: "tokens" },
] };
const OPS = added("ops-cli", { state: "ready", installed: "2.3.1", version: "2.3.1", programs: ["opsctl", "ops-report"] });
const mcpFields = (p) => {
  const form = inDialog(p, "div.libt-mcp");
  return { labelNodes: form.querySelectorAll("label"), labels: form.querySelectorAll("label").map((l) => l.textContent), name: form.querySelector("input.libt-name"),
    program: form.querySelector("select.libt-program"), args: form.querySelector("input.libt-args"), token: form.querySelector("select.libt-token") };
};

test("the MCP dialog: Name first and filled, the program, the arguments, the token; it posts them", async () => {
  const { p, L } = await loaded([OPS], { "GET /api/credentials/templates": TEMPLATES });
  p.box.credLoadTemplates = async () => (await L.api("/api/credentials/templates")).templates;
  button(row(p, "ops-cli"), "Use as an MCP server…").click();
  const ask = await asks(p, 1);
  assert.deepStrictEqual([ask.title, ask.confirmLabel, ask.cancelLabel, ask.input], ["Use ops-cli as an MCP server", "Add MCP server", "Cancel", undefined]);
  const f = mcpFields(p);
  assert.deepStrictEqual(f.labels, ["Name", "Program", "Arguments", "Token it needs"]);
  assert.strictEqual(f.name.value, "ops-cli");
  const controls = [f.name, f.program, f.args, f.token];
  assert.deepStrictEqual(f.labelNodes.map((l) => l.getAttribute("for")), controls.map((c) => c.id), "each label names its control");
  assert.strictEqual(new Set(controls.map((c) => c.id).filter(Boolean)).size, 4);
  assert.strictEqual(p.doc.activeElement, f.name);
  assert.deepStrictEqual(f.program.children.map((o) => o.value), ["opsctl", "ops-report"]);
  assert.deepStrictEqual(f.token.children.map((o) => [o.value, o.textContent]), [["", "none"], ["sentry", "Sentry"], ["github", "GitHub personal access token"]]);
  type(f.name, "");
  assert.strictEqual(p.el("ask-ok").disabled, true);
  type(f.name, "ops-mcp");
  type(f.args, "  mcp   serve ");
  f.program.value = "ops-report"; f.program.onchange();
  f.token.value = "sentry"; f.token.onchange();
  ok(p);
  await settle();
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "POST"), [["/api/library/entries/tool/ops-cli/mcp", "POST", { tool: "ops-cli", name: "ops-mcp", command: "ops-report", args: ["mcp", "serve"], provider: "sentry" }]]);
  assert.strictEqual(gets(L, "/api/library"), 2);
});

test("a taken or bad name keeps the MCP dialog open with the server's words and the typed fields", async () => {
  const words = "The library already has an entry named ops-cli.";
  const { p, L } = await loaded([OPS], { "POST /api/library/entries/tool/ops-cli/mcp": [refusal(words, "name_taken", 409), { added: [] }] });
  button(row(p, "ops-cli"), "Use as an MCP server…").click();
  await asks(p, 1);
  type(mcpFields(p).args, "serve");
  ok(p);
  await asks(p, 2);
  assert.strictEqual(extra(p).querySelector("p.lib-help.err").textContent, words);
  assert.strictEqual(mcpFields(p).args.value, "serve");
  assert.deepStrictEqual(mcpFields(p).token.children.map((o) => o.textContent), ["none"], "no templates read: none alone");
  cancel(p);
  await settle();
  assert.strictEqual(L.calls.filter((c) => c[1] === "POST").length, 1);
});

// ---------------------------------------------------------------------------------------------------------------------------
// Every refusal ends as words at its field, and the dialog keeps what was typed.

test("the MCP dialog stays open on each refusal and says the server's words at the field they are about", async () => {
  // [code, status, the field the words sit under ("" the dialog's foot)]
  const cases = [
    ["bad_name", 409, "name"], ["name_reserved", 409, "name"], ["name_taken", 409, "name"], ["no_program", 422, "program"],
    ["bad_args", 422, "args"], ["secret_arg", 422, "args"], ["variable_arg", 422, "args"], ["bad_provider", 422, "token"],
    ["shipped", 422, ""], ["not_installed", 422, ""], ["too_many", 422, ""], ["busy", 429, ""],
  ];
  for (const [code, status, field] of cases) {
    const words = "The server's words for " + code + ".";
    const { p, L } = await loaded([OPS], { "POST /api/library/entries/tool/ops-cli/mcp": [refusal(words, code, status), { added: [] }] });
    button(row(p, "ops-cli"), "Use as an MCP server…").click();
    await asks(p, 1);
    type(mcpFields(p).name, "ops-mcp");
    type(mcpFields(p).args, "serve now");
    ok(p);
    await asks(p, 2);
    const kids = inDialog(p, "div.libt-mcp").children;
    const at = kids.findIndex((n) => classes(n).includes("err"));
    assert.strictEqual(kids[at].textContent, words, code);
    assert.strictEqual(extra(p).querySelectorAll("p.lib-help.err").length, 1, code);
    const f = mcpFields(p);
    if (field) {
      assert.strictEqual(kids[at - 1], f[field], code + ": right under its field");
      // Arguments keeps its own line, below the refusal.
      assert.strictEqual(f[field].getAttribute("aria-describedby"), kids[at].id + (field === "args" ? " libt-mcp-args-help" : ""), code);
      assert.strictEqual(f[field].getAttribute("aria-invalid"), "true", code);
      assert.strictEqual(p.doc.activeElement, f[field], code);
    } else {
      assert.strictEqual(at, kids.length - 1, code + ": at the foot");
      assert.strictEqual(p.doc.activeElement, f.name, code);
    }
    assert.deepStrictEqual([f.name.value, f.args.value], ["ops-mcp", "serve now"], code);
    assert.strictEqual(p.el("library-err").textContent, "", code + ": no page error");
    cancel(p);
    await settle();
    assert.strictEqual(L.calls.filter((c) => c[1] === "POST").length, 1);
  }
});

test("the MCP dialog says under Arguments that they are split at spaces", async () => {
  const { p } = await loaded([OPS]);
  button(row(p, "ops-cli"), "Use as an MCP server…").click();
  await asks(p, 1);
  const { args } = mcpFields(p);
  const kids = inDialog(p, "div.libt-mcp").children;
  const help = kids[kids.indexOf(args) + 1];
  assert.deepStrictEqual([help.textContent, classes(help).includes("lib-help"), classes(help).includes("err")], ["Split at spaces; quotes are not read.", true, false]);
  assert.strictEqual(args.getAttribute("aria-describedby"), help.id);
});

test("Show what happened: closing gives the focus back to the button, or to the tool's row as it is drawn now", async () => {
  const failed = tool("gitleaks", { state: "failed", failed_code: "download", failed_text: "It failed." });
  const gone = tool("gitleaks", { state: "not_installed" });
  const { p } = await loaded([failed], { "GET /api/library": [{ entries: [failed] }, { entries: [failed] }, { entries: [gone] }] });
  const openLog = async (b, n) => {
    b.click();
    await asks(p, n);
  };
  const close = async () => {
    p.doc.activeElement = null; // the dialog saw no opener: the button was disabled while the log was read
    ok(p);
    await settle();
  };
  const same = button(row(p, "gitleaks"), "Show what happened");
  await openLog(same, 1);
  await close();
  assert.strictEqual(p.doc.activeElement, same);

  await openLog(same, 2);
  await p.lex("loadLibrary")(); // the table is drawn again while the log is open
  same.isConnected = false;
  await close();
  const next = button(row(p, "gitleaks"), "Show what happened");
  assert.notStrictEqual(next, same);
  assert.strictEqual(p.doc.activeElement, next);

  await openLog(next, 3);
  await p.lex("loadLibrary")(); // and the link is gone with the failure
  next.isConnected = false;
  await close();
  assert.strictEqual(p.doc.activeElement, button(row(p, "gitleaks"), "Install"));
});

test("the head's add button keeps its width while it reads Checking… or See the check result…", () => {
  const css = read("desktop.css");
  const at = css.indexOf("\n  #set-act-library { min-width: 208px; }");
  assert.ok(at > css.indexOf("@media (min-width: 701px)"), "a desktop rule: the phone paints no head");
});

test("the dialogs' labels of a download and of the MCP server are uppercase, as the first label is", () => {
  assert.match(read("desktop.css"), /#ask-modal \.libt-lbl \{[^}]*text-transform: uppercase; letter-spacing: var\(--track-caps\);[^}]*\}/);
});

test("a tool the box VM lacks says so on its row in the Library", async () => {
  const { p } = await loaded([tool("eksctl", { state: "ready", installed: "1.0.0", not_shared: true }), tool("sops", { state: "ready", installed: "1.0.0" })]);
  assert.deepStrictEqual(longLines(row(p, "eksctl")), [["eksctl — needs a box VM restart first: press Apply in Settings › VM folders", "amber"]]);
  assert.deepStrictEqual(chipOf(row(p, "eksctl")), ["Ready", "chip-ok"]);
  assert.deepStrictEqual(longLines(row(p, "sops")), []);
});

const serverOf = (name, from, over) => Object.assign({ name, kind: "mcp", origin: "added", source: { type: "tool", tool: from, command: from }, version: {}, scripts: 0, extra: [], on_in: [] }, over);

test("an MCP server from a tool names the tool under its name, and has no version", async () => {
  const { p } = await loaded([OPS, serverOf("ops-mcp", "ops-cli")]);
  const tds = section(p, "mcp").querySelector("tbody.crow").children[0].children;
  assert.strictEqual(tds[0].querySelector("div.c-sub").textContent, "ops-cli");
  assert.deepStrictEqual([tds[1].textContent, tds[2].textContent], ["Added by you", ""]);
});

test("Remove of a tool names the servers that run from it, and never says no project uses it when one is on", async () => {
  const UNUSED = "No project uses it.";
  const STOPS = "The MCP server ops-mcp runs from it and will stop working.";
  const LATER = "If you add a tool under the same name with the same program later, that server will run it.";
  const cases = [
    [[added("ops-cli")], UNUSED],
    [[added("ops-cli"), serverOf("ops-mcp", "other-tool", { on_in: ["infra-prod"] })], UNUSED],
    [[added("ops-cli"), serverOf("ops-mcp", "ops-cli")], UNUSED + " " + STOPS + " " + LATER],
    [[added("ops-cli"), serverOf("ops-mcp", "ops-cli", { on_in: ["infra-prod", "web"], provider: "sentry" })],
      "The MCP server ops-mcp (on in: infra-prod, web) runs from it and will stop working. If you add a tool under the same name with the same program later, that server will run it, with its token."],
    [[added("ops-cli", {}, { on_in: ["dev"] }), serverOf("a-mcp", "ops-cli", { on_in: ["dev"], provider: "sentry" }), serverOf("b-mcp", "ops-cli")],
      "It is on in: dev. Removing it turns it off there for new sessions. The MCP servers a-mcp (on in: dev), b-mcp run from it and will stop working. If you add a tool under the same name with the same program later, those servers will run it, with any token they have."],
    [[added("ops-cli"), serverOf("a-mcp", "ops-cli", { provider: "sentry" }), serverOf("b-mcp", "ops-cli", { provider: "grafana" })],
      UNUSED + " The MCP servers a-mcp, b-mcp run from it and will stop working. If you add a tool under the same name with the same program later, those servers will run it, with their tokens."],
    [[added("ops-cli"), serverOf("a-mcp", "ops-cli"), serverOf("b-mcp", "ops-cli")],
      UNUSED + " The MCP servers a-mcp, b-mcp run from it and will stop working. If you add a tool under the same name with the same program later, those servers will run it."],
  ];
  for (const [entries, body] of cases) {
    const { p, L } = await loaded(entries);
    button(row(p, "ops-cli"), "Remove…").click();
    const ask = await asks(p, 1);
    assert.strictEqual(ask.body, body);
    ok(p);
    await settle();
    assert.deepStrictEqual(deletes(L), ["/api/library/entries/tool/ops-cli"], "removing stays allowed");
  }
});

// ---------------------------------------------------------------------------------------------------------------------------
// Two leftovers: the project page's count, and the left-out line.

test("the project page lists the tools that are on and counts those that cannot load", () => {
  const p = page();
  const entries = [tool("a", { state: "ready" }), tool("b", { state: "not_installed" }), tool("c", { state: "installing" }), tool("d", { state: "failed" }), tool("e", { state: "no_arch" })];
  const block = (picks, list) => p.run("pfvLibraryBlock(" + JSON.stringify({ library: { entries: list, tokens: [] } }) + ", {}, " + JSON.stringify({ library: picks.map((name) => ({ kind: "tool", name })) }) + ", false)");
  assert.deepStrictEqual(block(["a", "b", "c", "d", "e", "gone"], entries).rows, [{ kind: "Tools", line: "a, b, c, d, e, gone", attn: "4 need attention" }]);
  assert.deepStrictEqual(block(["a", "c"], entries).rows, [{ kind: "Tools", line: "a, c", attn: "" }]);
  assert.deepStrictEqual(block(["a"], []).rows, [{ kind: "Tools", line: "a", attn: "" }], "a list not read yet counts nothing");
});

test("a tool that is not installed reads so in a left-out line", () => {
  const p = page();
  assert.strictEqual(p.run("mcpLineText({ name: 'eksctl', code: 'tool_missing' }, false)"), "eksctl — not installed yet");
});

// ---------------------------------------------------------------------------------------------------------------------------
// Fix round 1: a newer version that failed to install, requests that fail or hang, the two other ways into a held check, and hidden
// characters.

const DOWN = "CuliBox could not download this file. Try again.";

test("a failed install of a newer version shows beside the tool that still works; a cancelled one does not", async () => {
  const failed = { state: "ready", installed: "1.0.0", version: "1.1.0", failed_code: "download", failed_text: DOWN };
  const { p } = await loaded([
    tool("a", failed), added("b", { state: "ready", installed: "1.0.0", failed_code: "disk", failed_text: DOWN }),
    tool("c", Object.assign({}, failed, { failed_code: "cancelled", failed_text: "The install was cancelled." })),
  ]);
  assert.deepStrictEqual(["a", "b", "c"].map((n) => [chipOf(row(p, n)), actionsOf(row(p, n)), longLines(row(p, n))]), [
    [["Ready", "chip-ok"], ["Try again", "Show what happened", "Uninstall…"], [[DOWN, "amber"]]],
    [["Ready", "chip-ok"], ["Show what happened", "Remove…", "Use as an MCP server…"], [[DOWN, "amber"]]],
    [["Ready", "chip-ok"], ["Install", "Uninstall…"], []],
  ]);
  button(row(p, "a"), "Show what happened").click();
  await asks(p, 1);
  assert.deepStrictEqual(extra(p).children.map((n) => n.textContent), [DOWN, "line one\nline two\n"]);
});

test("a Cancel the server does not take keeps the check: the page says why and goes on asking", async () => {
  const { p, L, flow } = await toWait({ "DELETE /api/library/check/c1": new Error("boom") });
  cancel(p);
  await flow;
  await settle();
  assert.strictEqual(p.el("library-err").textContent, "boom");
  assert.strictEqual(headButton(p).textContent, "Checking…");
  await fire(p);
  assert.strictEqual(gets(L, "/api/library/check/c1"), 1);
  assert.ok(L.deadlines.some(([k, ms]) => k === "DELETE /api/library/check/c1" && ms > 0), "a DELETE that hangs fails");
});

test("a Cancel of a check that is gone lets it go", async () => {
  const { p, flow } = await toWait({ "DELETE /api/library/check/c1": refusal("This check has expired. Check the address again.", "check_expired", 410) });
  cancel(p);
  await flow;
  assert.deepStrictEqual([p.el("library-err").textContent, headButton(p).textContent, p.box.timers.length], ["", "Add", 0]);
});

test("a Cancel on step 2 that fails keeps the result to be seen again", async () => {
  const { p, flow } = await toStep2(ready(), { "DELETE /api/library/check/c1": new Error("boom") });
  cancel(p);
  await flow;
  assert.deepStrictEqual([headButton(p).textContent, p.box.timers.length], ["See the check result…", 0]);
});

test("a poll that a tab load overtakes asks again when that load fails", async () => {
  const view = { entries: [tool("a", { state: "installing" })] };
  let release;
  const answers = [Promise.resolve(view), new Promise((r) => { release = r; }), Promise.reject(new Error("boom"))];
  answers[2].catch(() => {});
  const p = page({ api: () => answers.shift() });
  await p.lex("loadLibrary")();
  await fire(p);
  await p.lex("loadLibrary")();
  assert.strictEqual(p.el("library-err").textContent, "Could not load the library: boom");
  release(view);
  await settle();
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000]);
});

test("the list is asked with a deadline, and less often while CuliBox does not answer", async () => {
  let down = false;
  const deadlines = [];
  const p = page({ api: async (path, o) => {
    deadlines.push(o && o.timeoutMs);
    if (down) throw new Error("The server did not answer within 10 s.");
    return { entries: [tool("a", { state: "installing" })] };
  } });
  await p.lex("loadLibrary")();
  down = true;
  const waits = [];
  for (let i = 0; i < 6; i++) { waits.push(p.box.timers.map((t) => t.ms)); await fire(p); }
  assert.deepStrictEqual(waits, [[2000], [4000], [8000], [16000], [30000], [30000]]);
  assert.ok(deadlines.slice(1).every((ms) => ms === 10000), JSON.stringify(deadlines));
  down = false;
  await fire(p);
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000], "an answer brings the pace back");
  down = true;
  await fire(p);
  down = false;
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000], "so does the tab's own load");
});

test("a check is asked with a deadline, and less often while CuliBox does not answer", async () => {
  const late = new Error("The server did not answer within 10 s.");
  const { p, L, flow } = await toWait({ "GET /api/library/check/c1": [late, late, working(8 * MB, 18 * MB)] });
  const waits = [];
  for (let i = 0; i < 4; i++) { waits.push(p.box.timers.map((t) => t.ms)); await fire(p); }
  assert.deepStrictEqual(waits, [[2000], [4000], [8000], [2000]]);
  assert.deepStrictEqual(L.deadlines.filter(([k]) => k === "GET /api/library/check/c1").map(([, ms]) => ms), [10000, 10000, 10000, 10000]);
  cancel(p);
  await flow;
});

const FOLDER = { check: "f1", kind: "folder", name: "tools", folder: { name: "tools", path: "/srv/tools", programs: [] } };

// byPath: a check is held behind a closed dialog; then "Add from this machine…" and its folder link.
async function byPath(second, answers) {
  const x = await toWait(Object.assign({ "POST /api/library/check": [working(), second], "GET /api/library/host": {} }, answers));
  closeX(x.p);
  await x.flow;
  const flow = x.p.lex("libhAddStart")();
  await asks(x.p, 3);
  extra(x.p).querySelector("button.link").click();
  const ask = await asks(x.p, 4);
  return Object.assign(x, { flow, ask });
}

test("Add a folder by its path… asks for the folder while a download check is held, and leaves that check alone", async () => {
  const { p, L, flow, ask } = await byPath(FOLDER);
  assert.deepStrictEqual([ask.label, ask.value || ""], ["Where is it?", ""]);
  type(p.el("ask-input"), "/srv/tools");
  ok(p);
  const two = await asks(p, 5);
  assert.strictEqual(two.value, "tools");
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "POST")[1][2], { address: "/srv/tools" });
  cancel(p);
  await flow;
  assert.strictEqual(headButton(p).textContent, "Checking…");
  assert.deepStrictEqual(deletes(L), []);
});

test("a download typed in the folder's step is checked and shown", async () => {
  const { p, flow } = await byPath(Object.assign(working(), { check: "c2" }), { "GET /api/library/check/c1": new Error("no answer") });
  await fire(p);
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [4000], "the first check is not answered");
  type(p.el("ask-input"), ADDR);
  ok(p);
  const wait = await asks(p, 5);
  assert.strictEqual(wait.hint, "You can close this. The check goes on.");
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000], "the new check is not asked at the old one's pace");
  closeX(p);
  await flow;
});

test("step 2: the head button reads Checking… until the Add returns", async () => {
  let release;
  const slow = new Promise((r) => { release = r; });
  const { p, flow } = await toStep2(ready(), { "POST /api/library/add": slow });
  ok(p);
  await settle();
  p.lex("paintSettingsHead")("library"); // a tab change while the server waits behind another install
  assert.strictEqual(headButton(p).textContent, "Checking…");
  release({ added: [] });
  await flow;
  assert.strictEqual(headButton(p).textContent, "Add");
});

test("step 2: a refused add gives the head button its own words back", async () => {
  const { p, flow } = await toStep2(ready(), { "POST /api/library/add": refusal("CuliBox is installing another tool. Try again when it is done.", "busy", 429) });
  ok(p);
  await asks(p, 3);
  assert.strictEqual(headButton(p).textContent, "Add");
  cancel(p);
  await flow;
});

// Bidi and control characters are shown marked wherever a download's own words or an address are drawn.
const RLO = "\u202E", BEL = "\u0007";
const marked = (s) => s.replaceAll(RLO, "\u27E6U+202E\u27E7").replaceAll(BEL, "\u27E6U+0007\u27E7");

test("hidden characters are marked in the row and in the log", async () => {
  const { p } = await loaded([added("a", { state: "ready", host: "ex" + RLO + "ample.com", installed: "1" + BEL, version: "2" + RLO, failed_code: "disk", failed_text: "full" + RLO })], {}, {
    fetch: async () => ({ ok: true, status: 200, text: async () => "log" + RLO + BEL, json: async () => ({}) }),
  });
  const c = cells(row(p, "a"));
  assert.strictEqual(c[0].querySelector("div.c-sub").textContent, marked("Download from ex" + RLO + "ample.com"));
  assert.deepStrictEqual([c[2].querySelector("div.c-main").textContent, c[2].querySelector("div.c-sub").textContent], [marked("1" + BEL), marked("CuliBox has 2" + RLO)]);
  assert.deepStrictEqual(longLines(row(p, "a")), [[marked("full" + RLO), "amber"]]);
  button(row(p, "a"), "Show what happened").click();
  await asks(p, 1);
  assert.deepStrictEqual(extra(p).children.map((n) => n.textContent), [marked("full" + RLO), marked("log" + RLO + BEL)]);
});

test("hidden characters are marked in the running dialog and in step 2", async () => {
  const address = "https://example.com/o" + RLO + "ps.tar.gz";
  const res = ready({ host: "ex" + RLO + "ample.com", name: "", file: "op" + RLO + "s.tar.gz", version: "2" + BEL,
    programs: [{ name: "op" + RLO + "s", path: "x", needs: "ru" + BEL + "by" }, { name: "b", path: "b", refuse: "other_os", refuse_text: "b" + RLO + " will not run." }] });
  const L = libApi({ "POST /api/library/check": working(), "GET /api/library/check/c1": res });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  type(p.el("ask-input"), address);
  ok(p);
  await asks(p, 2);
  assert.strictEqual(inDialog(p, "p.lib-where").textContent, marked(address));
  await fire(p);
  const two = await asks(p, 3);
  assert.strictEqual(two.title, marked("Add op" + RLO + "s.tar.gz to the library?"));
  assert.strictEqual(inDialog(p, "p.lib-where").textContent, marked(address));
  const g = grid(p);
  assert.deepStrictEqual([g["Downloaded from"].textContent, g.Version.textContent], [marked("ex" + RLO + "ample.com"), marked("2" + BEL)]);
  const rows = progRows(p);
  assert.deepStrictEqual(rows.map((r) => r.name), [marked("op" + RLO + "s"), "b"]);
  assert.strictEqual(rows[0].why[0][0], marked("op" + RLO + "s needs ru" + BEL + "by, which the box does not have"));
  assert.strictEqual(rows[1].why[0][0], marked("b" + RLO + " will not run."));
  cancel(p);
  await flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// A dialog opened after CuliBox was away, and the head while a Cancel is on its way.

const checkGets = (L) => gets(L, "/api/library/check/c1");

// awayThenOpen: the dialog closed, two questions unanswered (the next one is 8 s off), then the head button is clicked.
async function awayThenOpen(after) {
  const late = new Error("The server did not answer within 10 s.");
  const x = await toWait({ "GET /api/library/check/c1": [late, late, after] });
  closeX(x.p);
  await x.flow;
  await fire(x.p);
  await fire(x.p);
  assert.deepStrictEqual([checkGets(x.L), x.p.box.timers.map((t) => t.ms)], [2, [8000]]);
  headButton(x.p).click();
  await settle();
  return x;
}

test("the check dialog asks at once when the next question is far off", async () => {
  const { p, L } = await awayThenOpen(working(8 * MB, 18 * MB));
  assert.strictEqual(checkGets(L), 3, "asked without waiting for the timer");
  assert.strictEqual(inDialog(p, "p.libt-count").textContent, "8 MB of 18 MB");
  assert.deepStrictEqual(p.box.timers.map((t) => t.ms), [2000], "one timer, at the normal pace");
  closeX(p);
});

test("a check that ended while CuliBox was away is shown by the click that opens it", async () => {
  const { p } = await awayThenOpen(ready());
  assert.strictEqual((await asks(p, 4)).title, "Add ops-cli to the library?");
  assert.strictEqual(p.box.timers.length, 0);
  closeX(p);
});

test("the check dialog waits for the timer when the pace is normal", async () => {
  const { p, L, flow } = await toWait();
  closeX(p);
  await flow;
  headButton(p).click();
  await asks(p, 3);
  assert.strictEqual(checkGets(L), 0);
  closeX(p);
});

test("while a Cancel is on its way the head is busy and off, not a button that does nothing", async () => {
  let release;
  const slow = new Promise((r) => { release = r; });
  const { p, flow } = await toWait({ "DELETE /api/library/check/c1": slow });
  cancel(p);
  await settle();
  const busy = () => [headButton(p).textContent, !!headButton(p).disabled, !!headButton(p).querySelector("span.libt-dot")];
  assert.deepStrictEqual(busy(), ["Checking…", true, true]);
  p.lex("paintSettingsHead")("library");
  assert.deepStrictEqual(busy(), ["Checking…", true, true]);
  release(null);
  await flow;
  assert.deepStrictEqual(busy(), ["Add", false, false]);
});

test("a Cancel that fails leaves the head open for the check again", async () => {
  const { p, flow } = await toWait({ "DELETE /api/library/check/c1": new Error("boom") });
  cancel(p);
  await flow;
  await settle();
  assert.deepStrictEqual([headButton(p).textContent, !!headButton(p).disabled], ["Checking…", false]);
});

test("while step 2's Add is out the head is off too", async () => {
  let release;
  const slow = new Promise((r) => { release = r; });
  const { p, flow } = await toStep2(ready(), { "POST /api/library/add": slow });
  ok(p);
  await settle();
  p.lex("paintSettingsHead")("library");
  assert.strictEqual(headButton(p).disabled, true);
  release({ added: [] });
  await flow;
  assert.ok(!headButton(p).disabled);
});
