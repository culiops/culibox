"use strict";
// #409 Task 6: the phone's ⋯ sheet names the remote MCP servers a box left out, and Allow fills the project's websites box.
// A vm run of openActionsSheet, sheetMCPRow and pfPhoneAllowHost (app.js) over the fake DOM, beside the real accessmodel.js
// and accesstab.js (the lines and the confirm are theirs), plus the phone.css rules. The browser check (390x800) is Task 7's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, EvNode, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = () => new Promise((r) => setImmediate(r));

// A top-level function's source, from "function name(" to its closing brace at column 0.
function fnSrc(file, name) {
  const src = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(src);
  assert.ok(m, name + " is a top-level function of " + file);
  const end = src.indexOf("\n}\n", m.index);
  assert.ok(end > m.index, name + " ends at column 0");
  return src.slice(m.index, end + 2);
}
const rulesOf = (css) => [...css.replace(/\/\*[\s\S]*?\*\//g, "").matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ sel: m[1].trim().split(/\s*,\s*/), body: m[2].replace(/\s+/g, " ").trim() }));

const MCPD = (name, host, code, over) => Object.assign({ kind: "mcp", name, reason: "r", host, port: 443, code: code || "not_allowed", allowable: (code || "not_allowed") === "not_allowed" }, over);
const DROPS = [MCPD("kb", "mcp.example-kb.com"), MCPD("tracker", "mcp.tracker.example.net"), MCPD("plain", "mcp.plain.example.org", "http", { port: 80 })];
const WORK = { name: "work", aws_connections: ["staging-read"], editable: true, egress_allow: [] };
const session = (over) => Object.assign({ id: "s1", name: "work-1", agent: "work", runtime: "box", bundle_drops: DROPS }, over);

const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const buttons = (n) => Array.from(n.querySelectorAll("button"));

// One phone page: the sheet code from app.js, the model and the lines from their own files.
function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new EvNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.body = doc.createElement("body");
  const sheetBody = doc.createElement("div");
  const calls = { closeSheet: 0, allow: [], actions: [], toasts: [], order: [] };
  const box = {
    document: doc, window: { innerWidth: 390 }, console, Promise, Array, Map, Set, Event: class { constructor(type, o) { this.type = type; Object.assign(this, o); } },
    paneViewRenderers: {}, profiles: [WORK], boxRuntime: "runc", calls, sheetBody,
    openSheet: (build) => { sheetBody.replaceChildren(); build(sheetBody); return true; },
    closeSheet: () => { calls.closeSheet++; calls.order.push("closeSheet"); },
    sessionDot: () => ({ cls: "dot" }), tierBadge: () => null, acctBadgeEl: () => null, awsBadgeEl: () => null,
    terminalTabFor: () => null, sheetMeta: () => ({ cwd: "", started: "" }), shortPath: (p) => p,
    sheetActions: () => [{ id: "open-terminal", label: "Open terminal", icon: "open-terminal" }, { id: "end", label: "End", icon: "end", danger: true }],
    menuIconSvg: () => null, runSessionAction: (id, s) => calls.actions.push([id, s.id]),
    mobileActive: () => true, showToast: (m, o) => calls.toasts.push([m, !!(o && o.error)]),
    pfvAllowHost: async () => { calls.allow.push(["pfv"]); return "added"; },
    pfPhoneAllowHost: async (n, h) => { calls.order.push("allow"); calls.allow.push([n, h]); return "added"; },
  };
  Object.assign(box, over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["accessmodel.js", "accesstab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  vm.runInContext([fnSrc("app.js", "openActionsSheet"), fnSrc("app.js", "sheetMCPRow")].join("\n"), ctx);
  return { box, doc, calls, body: sheetBody, run: (code) => vm.runInContext(code, ctx) };
}
const rowsOf = (body) => body.children;

test("openActionsSheet shows one collapsed amber row for coded MCP drops, after the header and meta and before the first action", () => {
  const p = page();
  p.box.openActionsSheet(session());
  const kids = rowsOf(p.body);
  const at = kids.findIndex((k) => buttons(k).concat(k.tag === "button" ? [k] : []).some((b) => classes(b).includes("mcp-row")));
  const rows = p.body.querySelectorAll("button.mcp-row");
  assert.strictEqual(rows.length, 1);
  const row = rows[0];
  assert.strictEqual(row.textContent.replace(/^[▸▾]\s*/, ""), "3 MCP servers left out");
  assert.strictEqual(row.getAttribute("aria-expanded"), "false");
  assert.ok(classes(row).includes("arow") && classes(row).includes("tone-warn"));
  assert.strictEqual(p.body.querySelectorAll(".mcp-line").length, 0);
  assert.ok(classes(kids[0]).includes("shd") && classes(kids[1]).includes("sheet-meta"), "header and meta first");
  assert.ok(at === 2, "the row is the third child, before the first action");
  assert.ok(classes(kids[3]).includes("arow") && !classes(kids[3]).includes("mcp-row"), "the actions follow");
});

test("one left out is the singular word", () => {
  const p = page();
  p.box.openActionsSheet(session({ bundle_drops: [DROPS[0]] }));
  assert.match(p.body.querySelector("button.mcp-row").textContent, /1 MCP server left out$/);
});

test("no coded drop, a Host session or the old uncoded kind: no row", () => {
  for (const s of [session({ bundle_drops: [] }), session({ runtime: "host" }), session({ bundle_drops: [{ kind: "mcp", name: "local-stdio", reason: "x" }] }), session({ bundle_drops: undefined })]) {
    const p = page();
    p.box.openActionsSheet(s);
    assert.strictEqual(p.body.querySelectorAll(".mcp-row").length, 0, JSON.stringify(s.runtime) + JSON.stringify(s.bundle_drops));
    assert.ok(p.body.querySelectorAll(".arow").length === 2, "the actions are drawn");
  }
});

test("the sheet row expands in place and collapses again", () => {
  const p = page();
  p.box.openActionsSheet(session());
  const row = p.body.querySelector("button.mcp-row");
  row.onclick();
  const open = p.body.querySelector("button.mcp-row");
  assert.strictEqual(open.getAttribute("aria-expanded"), "true");
  assert.strictEqual(p.body.querySelectorAll(".mcp-line").length, 3);
  assert.strictEqual(buttons(p.body).filter((b) => b.textContent === "Allow for this project…").length, 2);
  assert.strictEqual(p.body.querySelectorAll("button.mcp-row").length, 1, "still one row");
  assert.strictEqual(p.calls.closeSheet, 0);
  p.body.querySelector("button.mcp-row").onclick();
  assert.strictEqual(p.body.querySelector("button.mcp-row").getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.body.querySelectorAll(".mcp-line").length, 0);
});

test("Allow then Open closes the sheet, then asks the phone editor", async () => {
  const p = page();
  p.box.openActionsSheet(session());
  p.body.querySelector("button.mcp-row").onclick();
  buttons(p.body).find((b) => b.textContent === "Allow for this project…").click();
  const asks = p.body.querySelectorAll(".ac-deny-ask");
  assert.strictEqual(asks.length, 1);
  assert.match(asks[0].querySelector("p").textContent, /^Allow mcp\.example-kb\.com for every session of work\? .* kb comes back in the next session\.$/);
  assert.deepStrictEqual(buttons(asks[0]).map((b) => b.textContent), ["Cancel", "Open work with mcp.example-kb.com filled in"]);
  assert.strictEqual(p.doc.activeElement, buttons(asks[0])[0], "the keyboard starts on Cancel");
  assert.strictEqual(p.body.querySelector("button.mcp-row").getAttribute("aria-expanded"), "true", "the sheet stays open while it asks");
  buttons(asks[0])[1].click();
  await tick();
  assert.deepStrictEqual(p.calls.order, ["closeSheet", "allow"]);
  assert.deepStrictEqual(p.calls.allow, [["work", "mcp.example-kb.com"]]);
});

test("Cancel closes the confirm and the keyboard goes back to that line's Allow", () => {
  const p = page();
  p.box.openActionsSheet(session());
  p.body.querySelector("button.mcp-row").onclick();
  buttons(p.body).filter((b) => b.textContent === "Allow for this project…")[1].click();
  assert.match(p.body.querySelector(".ac-deny-ask p").textContent, /^Allow mcp\.tracker\.example\.net /);
  buttons(p.body.querySelector(".ac-deny-ask"))[0].click();
  assert.strictEqual(p.body.querySelectorAll(".ac-deny-ask").length, 0);
  assert.strictEqual(p.doc.activeElement, buttons(p.body).filter((b) => b.textContent === "Allow for this project…")[1]);
  assert.strictEqual(p.calls.allow.length, 0);
});

test("a project that is not editable shows its note and no Allow", () => {
  const p = page({ profiles: [{ ...WORK, editable: false }] });
  p.box.openActionsSheet(session());
  p.body.querySelector("button.mcp-row").onclick();
  assert.strictEqual(buttons(p.body).filter((b) => b.textContent === "Allow for this project…").length, 0);
  assert.strictEqual(p.body.querySelector(".ac-ref-note").textContent, "work is set in config.json: add the host to its egress_allow there.");
});

test("hostile server names and hosts are text in the sheet row", () => {
  const p = page();
  p.box.openActionsSheet(session({ bundle_drops: [MCPD("<img src=x onerror=alert(1)>", "<b>h.example.com</b>")] }));
  p.body.querySelector("button.mcp-row").onclick();
  assert.ok(p.body.querySelector(".mcp-line").textContent.includes("<img src=x onerror=alert(1)>"));
  assert.strictEqual(p.body.querySelectorAll("img").length + p.body.querySelectorAll("b").length, 0);
});

// ---- pfPhoneAllowHost -------------------------------------------------------------------------------------

function editor(over) {
  const doc = { activeElement: null };
  const ta = new EvNode("textarea", doc);
  ta.value = "";
  ta.scrolled = null;
  ta.scrollIntoView = (o) => { ta.scrolled = o; };
  const fired = [];
  ta.addEventListener("input", (e) => fired.push(e));
  const calls = { edit: [], closed: [], put: 0 };
  const box = {
    Promise, console, Event: class { constructor(type, o) { this.type = type; Object.assign(this, o); } },
    $: (id) => (id === "pf-egress-allow" ? ta : null),
    closeDialog: (id) => calls.closed.push(id),
    editProfile: async (n) => { calls.edit.push(n); if (box.fill !== undefined) ta.value = box.fill; return box.loaded !== false; },
    api: async () => { calls.put++; },
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext(fnSrc("profileform.js", "egressAllowFromText") + "\n" + fnSrc("app.js", "pfPhoneAllowHost"), ctx);
  return { box, ta, fired, calls, run: (n, h) => vm.runInContext("pfPhoneAllowHost", ctx)(n, h) };
}

test("pfPhoneAllowHost appends the host as a new line, unsaved, and fires input", async () => {
  const e = editor();
  e.box.fill = "a.example.com\n";
  assert.strictEqual(await e.run("work", "mcp.example-kb.com"), "added");
  assert.strictEqual(e.ta.value, "a.example.com\nmcp.example-kb.com");
  assert.strictEqual(e.fired.length, 1);
  assert.strictEqual(e.fired[0].bubbles, true);
  assert.deepStrictEqual(e.calls.edit, ["work"]);
  assert.strictEqual(e.calls.put, 0, "nothing is saved");
  assert.strictEqual(JSON.stringify(e.ta.scrolled), JSON.stringify({ block: "center" }));
  assert.strictEqual(e.ta.doc.activeElement, e.ta);
  assert.deepStrictEqual(e.calls.closed, ["spawn-modal"]);
});

test("pfPhoneAllowHost: an empty box gets the host alone; no trailing newline gets one added", async () => {
  const a = editor();
  a.box.fill = "";
  assert.strictEqual(await a.run("work", "h.example.com"), "added");
  assert.strictEqual(a.ta.value, "h.example.com");
  const b = editor();
  b.box.fill = "a.example.com\nb.example.com";
  await b.run("work", "h.example.com");
  assert.strictEqual(b.ta.value, "a.example.com\nb.example.com\nh.example.com");
});

test("pfPhoneAllowHost: the host already on a line is present, and nothing changes", async () => {
  const e = editor();
  e.box.fill = "a.example.com\n  mcp.example-kb.com \n";
  assert.strictEqual(await e.run("work", "mcp.example-kb.com"), "present");
  assert.strictEqual(e.ta.value, "a.example.com\n  mcp.example-kb.com \n");
  assert.strictEqual(e.fired.length, 0);
  assert.strictEqual(JSON.stringify(e.ta.scrolled), JSON.stringify({ block: "center" }), "present shows the line where it is");
  assert.strictEqual(e.ta.doc.activeElement, e.ta);
  const sub = editor();
  sub.box.fill = "x.mcp.example-kb.com";
  assert.strictEqual(await sub.run("work", "mcp.example-kb.com"), "added", "a longer host is another host");
});

test("pfPhoneAllowHost: a host in a comma-separated line is present, as Save reads the box", async () => {
  const e = editor();
  e.box.fill = "a.com, mcp.example-kb.com";
  assert.strictEqual(await e.run("work", "mcp.example-kb.com"), "present");
  assert.strictEqual(e.ta.value, "a.com, mcp.example-kb.com");
  assert.strictEqual(e.fired.length, 0);
  assert.strictEqual(JSON.stringify(e.ta.scrolled), JSON.stringify({ block: "center" }));
  assert.strictEqual(e.ta.doc.activeElement, e.ta);
  const other = editor();
  other.box.fill = "a.com,mcp.example-kb.com.evil.example";
  assert.strictEqual(await other.run("work", "mcp.example-kb.com"), "added");
});

test("pfPhoneAllowHost: the editor did not load, or its websites box is disabled: unavailable", async () => {
  const no = editor();
  no.box.loaded = false;
  no.box.fill = "a";
  assert.strictEqual(await no.run("work", "h.example.com"), "unavailable");
  assert.strictEqual(no.fired.length, 0);
  const off = editor();
  off.ta.disabled = true;
  off.box.fill = "a";
  assert.strictEqual(await off.run("work", "h.example.com"), "unavailable");
  assert.strictEqual(off.ta.value, "a");
  const blank = editor();
  assert.strictEqual(await blank.run("", "h.example.com"), "unavailable");
  assert.strictEqual(await blank.run("work", "  "), "unavailable");
  assert.deepStrictEqual(blank.calls.edit, []);
});

// ---- pfPhoneAddFolder (#428) ------------------------------------------------------------------------------

function ctxEditor(over) {
  const doc = { activeElement: null };
  const ta = new EvNode("textarea", doc);
  ta.value = "";
  ta.scrolled = null;
  ta.scrollIntoView = (o) => { ta.scrolled = o; };
  const fired = [];
  ta.addEventListener("input", (e) => fired.push(e));
  const calls = { edit: [], put: 0, open: [] };
  const box = {
    Promise, console, Event: class { constructor(type, o) { this.type = type; Object.assign(this, o); } },
    $: (id) => (id === "pf-context" ? ta : id === "settings-modal" ? { classList: { contains: (c) => c === "editing" && box.editing === true } } : null),
    // The editor on the phone: which project it shows (selectedProfile, with the modal's .editing) and whether it holds unsaved edits.
    selectedProfile: "", pfFormDirty: false, editing: false, pfFormIsDirty: () => box.pfFormDirty === true, // the real one is run in phone-editor-dirty.test.js
    editProfile: async (n) => { calls.edit.push(n); if (box.fill !== undefined) ta.value = box.fill; return box.loaded !== false; },
    openSettings: (t) => { calls.open.push(t); },
    api: async () => { calls.put++; },
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext(fnSrc("profileform.js", "contextPathsFromText") + "\n" + fnSrc("app.js", "pfPhoneAddFolder"), ctx);
  return { box, ta, fired, calls, run: (n, p) => vm.runInContext("pfPhoneAddFolder", ctx)(n, p) };
}

test("pfPhoneAddFolder appends the path as one new line of the readable paths, unsaved, and fires input", async () => {
  const e = ctxEditor();
  e.box.fill = "/home/you/docs\n";
  assert.strictEqual(await e.run("work", "/Users/me/notes"), "added");
  assert.strictEqual(e.ta.value, "/home/you/docs\n/Users/me/notes");
  assert.strictEqual(e.fired.length, 1);
  assert.strictEqual(e.fired[0].bubbles, true);
  assert.deepStrictEqual(e.calls.edit, ["work"]);
  assert.strictEqual(e.calls.put, 0, "nothing is saved");
  assert.strictEqual(JSON.stringify(e.ta.scrolled), JSON.stringify({ block: "center" }));
  assert.strictEqual(e.ta.doc.activeElement, e.ta);
  const empty = ctxEditor();
  empty.box.fill = "";
  await empty.run("work", "/Users/me/notes");
  assert.strictEqual(empty.ta.value, "/Users/me/notes");
  const bare = ctxEditor();
  bare.box.fill = "/a\n/b";
  await bare.run("work", "/Users/me/notes");
  assert.strictEqual(bare.ta.value, "/a\n/b\n/Users/me/notes");
});

test("pfPhoneAddFolder: a path already on a line is present, and nothing changes", async () => {
  const e = ctxEditor();
  e.box.fill = "/a\n  /Users/me/notes \n";
  assert.strictEqual(await e.run("work", "/Users/me/notes"), "present");
  assert.strictEqual(e.ta.value, "/a\n  /Users/me/notes \n");
  assert.strictEqual(e.fired.length, 0);
  assert.strictEqual(e.ta.doc.activeElement, e.ta);
  const sub = ctxEditor();
  sub.box.fill = "/Users/me/notes/deeper";
  assert.strictEqual(await sub.run("work", "/Users/me/notes"), "added", "a longer path is another path");
});

test("pfPhoneAddFolder: the editor did not load, or its readable paths box is disabled: unavailable", async () => {
  const no = ctxEditor();
  no.box.loaded = false;
  no.box.fill = "/a";
  assert.strictEqual(await no.run("work", "/Users/me/notes"), "unavailable");
  assert.strictEqual(no.fired.length, 0);
  const off = ctxEditor();
  off.ta.disabled = true;
  off.box.fill = "/a";
  assert.strictEqual(await off.run("work", "/Users/me/notes"), "unavailable");
  assert.strictEqual(off.ta.value, "/a");
  const blank = ctxEditor();
  assert.strictEqual(await blank.run("", "/Users/me/notes"), "unavailable");
  assert.strictEqual(await blank.run("work", "  "), "unavailable");
  assert.deepStrictEqual(blank.calls.edit, []);
});

// The "Use in a project…" of a project the phone editor already shows must not refill it from the server: that wiped what was typed
// (#428 final review). The live box gets the line, the editor is brought to the front, and nothing is fetched.
test("pfPhoneAddFolder: the project the editor already shows keeps its unsaved edits; the line is added to the live box", async () => {
  const e = ctxEditor({ selectedProfile: "work", editing: true, pfFormDirty: true });
  e.box.fill = "SERVER VALUE";
  e.ta.value = "/typed/unsaved";
  assert.strictEqual(await e.run("work", "/Users/me/notes"), "added");
  assert.strictEqual(e.ta.value, "/typed/unsaved\n/Users/me/notes");
  assert.deepStrictEqual(e.calls.edit, [], "no editProfile: no refill from the server");
  assert.deepStrictEqual(e.calls.open, ["manage"], "the editor is brought to the front");
  assert.strictEqual(e.fired.length, 1);
  assert.strictEqual(e.calls.put, 0);
  // Asked twice for one path, or for a path typed by hand: the second is present, and the first line is still there.
  assert.strictEqual(await e.run("work", "/Users/me/notes"), "present");
  assert.strictEqual(e.ta.value, "/typed/unsaved\n/Users/me/notes");
  assert.strictEqual(await e.run("work", "/Users/me/more"), "added");
  assert.strictEqual(e.ta.value, "/typed/unsaved\n/Users/me/notes\n/Users/me/more", "a second pick keeps the first unsaved line");
  assert.deepStrictEqual(e.calls.edit, []);
});

test("pfPhoneAddFolder: another project with unsaved edits open is refused, and nothing is replaced", async () => {
  const e = ctxEditor({ selectedProfile: "other", editing: true, pfFormDirty: true });
  e.box.fill = "SERVER VALUE";
  e.ta.value = "/typed/unsaved";
  assert.strictEqual(await e.run("work", "/Users/me/notes"), "refused");
  assert.strictEqual(e.ta.value, "/typed/unsaved");
  assert.deepStrictEqual(e.calls.edit, []);
  assert.strictEqual(e.fired.length, 0);
  // An unsaved new project (no name yet) holds edits too.
  const draft = ctxEditor({ selectedProfile: "", editing: true, pfFormDirty: true });
  draft.ta.value = "/typed";
  assert.strictEqual(await draft.run("work", "/Users/me/notes"), "refused");
  assert.deepStrictEqual(draft.calls.edit, []);
});

test("pfPhoneAddFolder: another project with nothing unsaved, or no editor open, loads the project as before", async () => {
  const clean = ctxEditor({ selectedProfile: "other", editing: true, pfFormDirty: false });
  clean.box.fill = "/a";
  assert.strictEqual(await clean.run("work", "/Users/me/notes"), "added");
  assert.deepStrictEqual(clean.calls.edit, ["work"]);
  assert.strictEqual(clean.ta.value, "/a\n/Users/me/notes");
  // The list is showing (no .editing): a stale dirty flag from an editor that is gone does not refuse.
  const list = ctxEditor({ selectedProfile: "work", editing: false, pfFormDirty: true });
  list.box.fill = "/a";
  assert.strictEqual(await list.run("work", "/Users/me/notes"), "added");
  assert.deepStrictEqual(list.calls.edit, ["work"]);
});

// ---- the phone's readable-path lines (#428) ---------------------------------------------------------------

// The #pf-context textarea and its #pf-context-vm host, with the real vmfolders.js (vmrpMount) and profileform.js (the parser Save reads).
const walkAll = (n, f, out = []) => { for (const c of n.children || []) { if (f(c)) out.push(c); walkAll(c, f, out); } return out; };
function ctxVMPage(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const ta = new EvNode("textarea", doc);
  const host = new Node("div", doc);
  const box = Object.assign({
    document: doc, console, Promise, Array, Map, Set, encodeURIComponent, decodeURIComponent,
    vmFoldersOn: true, gets: [], timers: [], answers: {}, ctxs: [],
    $: (id) => (id === "pf-context" ? ta : id === "pf-context-vm" ? host : null),
    api: async (p) => { box.gets.push(decodeURIComponent(p.split("path=")[1])); return box.answers[decodeURIComponent(p.split("path=")[1])] || { state: "shared" }; },
    setTimeout: (fn, ms) => { box.timers.push({ fn, ms }); return box.timers.length; },
    clearTimeout: (id) => { if (box.timers[id - 1]) box.timers[id - 1].gone = true; },
    safetyHomeLink: (label, state, ctx) => { box.ctxs.push([state, ctx.path, ctx.mode]); const b = new Node("button", doc); b.textContent = label; return b; },
  }, over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("vmfolders.js"), { filename: "vmfolders.js" }).runInContext(ctx);
  vm.runInContext(fnSrc("profileform.js", "contextPathsFromText") + "\n" + fnSrc("app.js", "pfContextVMSync"), ctx);
  const lines = () => walkAll(host, (n) => n.className.split(" ").includes("vmrp-line")).map((n) => n.textContent);
  const flush = async () => { for (const t of box.timers.splice(0)) if (!t.gone) await t.fn(); await tick(); await tick(); };
  return { box, ta, host, lines, flush, sync: (edit, fresh) => vm.runInContext("pfContextVMSync", ctx)(edit, fresh) };
}

test("phone readable paths: one line per path the VM cannot see, in the box's order; none for a shared one; relative lines are skipped", async () => {
  const e = ctxVMPage();
  e.box.answers = { "/Users/me/a": { state: "not_shared" }, "/Users/me/c": { state: "pending" } };
  e.ta.value = "/Users/me/a\n/Users/me/b\n  \nrelative/dir\n/Users/me/c\n/Users/me/a\n";
  e.sync(false);
  await tick(); await tick();
  assert.deepStrictEqual(e.lines(), [
    "/Users/me/a is not shared with the box VM, so a box can’t read it.Share this folder…",
    "/Users/me/c was added to the box VM folders but not applied yet, so a box can’t read it.Open VM folders",
  ]);
  assert.deepStrictEqual(e.box.gets.sort(), ["/Users/me/a", "/Users/me/b", "/Users/me/c"], "each absolute path asked once");
  assert.deepStrictEqual(e.box.ctxs, [["vmfolder", "/Users/me/a", "ro"], ["vmfolder", "", undefined]]);
});

test("phone readable paths: an edit waits 400 ms; the lines go at once; a Linux page, or a failed check, draws nothing", async () => {
  const e = ctxVMPage();
  e.box.answers = { "/Users/me/a": { state: "not_shared" } };
  e.ta.value = "/Users/me/a";
  e.sync(false);
  await tick(); await tick();
  assert.strictEqual(e.lines().length, 1);
  e.ta.value = "/Users/me/a\n/Users/me/new";
  e.sync(true);
  assert.deepStrictEqual(e.lines(), [], "the lines were for the old text");
  assert.deepStrictEqual(e.box.timers.map((t) => t.ms), [400]);
  await e.flush();
  assert.strictEqual(e.lines().length, 1);
  const off = ctxVMPage({ vmFoldersOn: false });
  off.ta.value = "/Users/me/a";
  off.sync(false);
  await tick();
  assert.deepStrictEqual(off.box.gets, []);
  assert.deepStrictEqual(off.lines(), []);
  const bad = ctxVMPage({ api: async () => { throw new Error("busy"); } });
  bad.ta.value = "/Users/me/a";
  bad.sync(false);
  await tick(); await tick();
  assert.deepStrictEqual(bad.lines(), []);
});

test("phone readable paths: a path with markup is text; fillForm and the box's input event both run the sync; the host is in the page", () => {
  const e = ctxVMPage();
  e.box.answers = { "/x/<img src=x onerror=alert(1)>": { state: "not_shared" } };
  e.ta.value = "/x/<img src=x onerror=alert(1)>";
  e.sync(false);
  return tick().then(tick).then(() => {
    assert.strictEqual(e.lines()[0], "/x/<img src=x onerror=alert(1)> is not shared with the box VM, so a box can’t read it.Share this folder…");
    assert.strictEqual(walkAll(e.host, (n) => n.tag === "img").length, 0);
    const app = read("app.js");
    assert.match(fnSrc("app.js", "fillForm"), /\$\("pf-context"\)\.value = contextPathsToText\(p\.context_paths\);\n\s*pfContextVMSync\(false, true\);/);
    assert.match(app, /\$\("pf-context"\)\.addEventListener\("input", \(\) => pfContextVMSync\(true\)\);/);
    assert.match(read("index.html"), /<p class="warnbox tiny" id="pf-context-warn"[^>]*><\/p>\s*<div id="pf-context-vm" class="vmrp-lines"><\/div>/);
  });
});

// A folder shared from a terminal, or an Apply, changes the VM's answer without the VM folders view changing: the check cache is dropped
// whenever the editor fills (fillForm), the Settings editor is shown again (openSettings "manage") or the project page shows a project
// (pfvShow), and the line is asked again (#428 final review).
test("phone readable paths: a fresh sync asks the check again, a plain one is answered from the cache", async () => {
  const e = ctxVMPage();
  e.box.answers = { "/Users/me/a": { state: "not_shared" } };
  e.ta.value = "/Users/me/a";
  e.sync(false);
  await tick(); await tick();
  assert.strictEqual(e.lines().length, 1);
  e.box.answers["/Users/me/a"] = { state: "shared" }; // shared from a terminal meanwhile
  e.sync(false);
  await tick(); await tick();
  assert.strictEqual(e.lines().length, 1, "still the cached answer");
  assert.strictEqual(e.box.gets.length, 1);
  e.sync(false, true);
  await tick(); await tick();
  assert.deepStrictEqual(e.lines(), [], "the editor shown again asks again: now shared");
  assert.strictEqual(e.box.gets.length, 2);
});

test("the editor, the Settings tab and the project page each drop the check cache when they show a project", () => {
  assert.match(fnSrc("app.js", "fillForm"), /pfContextVMSync\(false, true\)/);
  assert.match(fnSrc("shell.js", "openSettings"), /pfContextVMSync\(false, true\)/);
  const show = fnSrc("profilepage.js", "pfvShow");
  assert.match(show.slice(0, show.indexOf("const gen = pfvPageGen")), /vmrpForget\(\)/, "before any early return");
});

// ---- accAllowOpen on the phone ----------------------------------------------------------------------------

function allowPage(over) {
  const calls = { phone: [], desk: [], toasts: [] };
  const doc = { activeElement: null, createElement: (t) => new Node(t, null), createTextNode: (t) => new Text(t) };
  const box = Object.assign({
    document: doc, window: { innerWidth: 390 }, console, Promise, Array, Map, Set, paneViewRenderers: {},
    mobileActive: (w) => w <= 700,
    pfPhoneAllowHost: async (n, h) => { calls.phone.push([n, h]); return box.said || "added"; },
    pfvAllowHost: async (n, h) => { calls.desk.push([n, h]); return box.said || "added"; },
    showToast: (m, o) => calls.toasts.push([m, !!(o && o.error)]),
  }, over || {});
  const ctx = vm.createContext(box);
  new vm.Script(read("accesstab.js"), { filename: "accesstab.js" }).runInContext(ctx);
  return { box, calls, ctx };
}

test("accAllowOpen on the phone asks pfPhoneAllowHost, not the desktop page", async () => {
  const p = allowPage();
  await p.box.accAllowOpen("work", "mcp.example-kb.com");
  assert.deepStrictEqual(p.calls.phone, [["work", "mcp.example-kb.com"]]);
  assert.deepStrictEqual(p.calls.desk, []);
  assert.deepStrictEqual(p.calls.toasts, [], "added needs no word");
});

test("accAllowOpen on the desktop keeps the desktop page", async () => {
  const p = allowPage({ window: { innerWidth: 1280 } });
  await p.box.accAllowOpen("work", "h.example.com");
  assert.deepStrictEqual(p.calls.desk, [["work", "h.example.com"]]);
  assert.deepStrictEqual(p.calls.phone, []);
});

test("accAllowOpen on the phone says why for present and unavailable, in the desktop's words", async () => {
  const present = allowPage({ said: "present" });
  await present.box.accAllowOpen("work", "h.example.com");
  assert.deepStrictEqual(present.calls.toasts, [["h.example.com is already in work's websites. Save it there if it is not saved yet.", false]]);
  const gone = allowPage({ said: "unavailable" });
  await gone.box.accAllowOpen("work", "h.example.com");
  assert.deepStrictEqual(gone.calls.toasts, [["Could not open the project work here.", false]]);
});

test("accAllowOpen with no phone page and no desktop page says so", async () => {
  const p = allowPage({ pfPhoneAllowHost: undefined, pfvAllowHost: undefined });
  await p.box.accAllowOpen("work", "h.example.com");
  assert.deepStrictEqual(p.calls.toasts, [["The project page is not available here.", true]]);
});

// ---- phone.css --------------------------------------------------------------------------------------------

const PHONE = read("phone.css");
const phoneRules = rulesOf(PHONE);
const phoneRule = (sel) => phoneRules.filter((r) => r.sel.includes(sel)).map((r) => r.body).join(" ");

test("phone.css: a left-out host wraps whole and breaks inside only when it alone is wider than the row", () => {
  const host = phoneRule("#sheet-modal .mcp-host");
  assert.match(host, /display: inline-block/);
  assert.match(host, /max-width: 100%/);
  assert.match(host, /overflow-wrap: anywhere/);
  assert.doesNotMatch(host, /white-space: nowrap/);
  assert.doesNotMatch(phoneRule("#sheet-modal .mcp-line"), /overflow-wrap: anywhere|nowrap/);
});

test("phone.css: the sheet row is amber, its lines are indented under the label, the confirm has a look", () => {
  assert.match(phoneRule("#sheet-modal .mcp-row"), /color: var\(--warn-fg\)/);
  assert.match(phoneRule("#sheet-modal .mcp-lines"), /padding: 0 var\(--sp-4\) var\(--sp-3\) 36px/);
  assert.ok(phoneRule("#sheet-modal .ac-deny-ask"), "the confirm has a phone rule (desktop.css's sits in the 701px block)");
  assert.match(phoneRule("#sheet-modal .ac-deny-ask"), /display: flex/);
  assert.match(phoneRule("#sheet-modal .ac-deny-open"), /white-space: normal/);
});

// New session's "What it gets" draws the same lines (#spawn-reach, not #sheet-modal): the shared rules reach both (phone.css).
test("phone.css: the lines and the confirm are styled in New session's What it gets as well as in the sheet", () => {
  for (const scope of ["#sheet-modal", "#spawn-reach"]) {
    const host = phoneRule(scope + " .mcp-host");
    assert.match(host, /display: inline-block/, scope);
    assert.match(host, /max-width: 100%/, scope);
    assert.match(host, /overflow-wrap: anywhere/, scope);
    assert.doesNotMatch(host, /white-space: nowrap/, scope);
    assert.match(phoneRule(scope + " .mcp-lines"), /display: flex; flex-direction: column; gap: var\(--sp-3\)/, scope);
    assert.match(phoneRule(scope + " .mcp-line"), /min-width: 0/, scope);
    assert.match(phoneRule(scope + " .mcp-line > .btn"), /min-height: var\(--tap\)/, scope);
    assert.match(phoneRule(scope + " .ac-deny-ask"), /display: flex[^;]*; flex-direction: column/, scope);
    assert.match(phoneRule(scope + " .ac-deny-ask"), /border: 1px solid var\(--line\)/, scope);
    const open = phoneRule(scope + " .ac-deny-open");
    assert.match(open, /white-space: normal/, scope);
    assert.match(open, /overflow-wrap: anywhere/, scope);
    assert.match(open, /max-width: 100%/, scope);
    assert.match(open, /min-width: 0/, scope);
  }
  // Only the sheet's own row is sheet-only: its amber tone and the indent under the label.
  assert.ok(!phoneRule("#spawn-reach .mcp-row"));
  assert.doesNotMatch(phoneRule("#spawn-reach .mcp-lines"), /36px/);
});

test("the Access tab's older drop text under the MCP lines has the gap between two lines (desktop.css)", () => {
  const css = read("desktop.css");
  const rule = rulesOf(css).find((r) => r.sel.includes(".mcp-rest"));
  assert.ok(rule && /margin-top: var\(--sp-2\)/.test(rule.body));
  assert.match(fnSrc("accesstab.js", "accContainment"), /accEl\("div", "t-md mcp-rest", c\.dropped\.v\)/, "the old text carries the class");
});

test("the sheet body scrolls when the row grows past the screen", () => {
  const app = rulesOf(read("app.css"));
  assert.match(app.filter((r) => r.sel.includes("#sheet-modal .sheet-body")).map((r) => r.body).join(" "), /overflow-y: auto/);
});

// ---- Task 23 (R14): the Library's drops on the phone sheet ---------------------------------------------------------------

test("a credential drop and a not_allowed drop are two MCP servers on the sheet, the provider label in the first line", () => {
  const p = page();
  p.box.openActionsSheet(session({ bundle_drops: [{ kind: "mcp", name: "sentry", code: "credential", provider: "Sentry" }, MCPD("docs-kb", "mcp.example-kb.com")] }));
  assert.strictEqual(p.body.querySelector("button.mcp-row").textContent.replace(/^[▸▾]\s*/, ""), "2 MCP servers left out");
  p.body.querySelector("button.mcp-row").onclick();
  const lines = p.body.querySelectorAll(".mcp-line");
  assert.strictEqual(lines.length, 2);
  assert.strictEqual(lines[0].textContent, "sentry — needs a Sentry token");
  assert.strictEqual(lines[1].textContent, "docs-kb — mcp.example-kb.com is not allowed" + "Allow for this project…");
});

test("a skill drop is not counted as an MCP server, and alone it makes no row", () => {
  const skill = { kind: "skill", name: "x", code: "image", reason: "not available in this box" };
  const p = page();
  p.box.openActionsSheet(session({ bundle_drops: [{ kind: "mcp", name: "sentry", code: "credential", provider: "Sentry" }, skill] }));
  assert.match(p.body.querySelector("button.mcp-row").textContent, /1 MCP server left out$/);
  const alone = page();
  alone.box.openActionsSheet(session({ bundle_drops: [skill] }));
  assert.strictEqual(alone.body.querySelectorAll(".mcp-row").length, 0);
});
