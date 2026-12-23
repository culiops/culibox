// Mac run 2026-11-30, source pins for wiring a node test cannot run (app.js and filesdrawer.js need the whole page):
// - a session in a folder typed through a link (macOS /tmp -> /private/tmp) roots the Files dock at its resolved
//   spelling: every place that roots the tree from a session record passes the record's cwd_resolved on
//   (treefollow.test.js runs the rule, treeCwd; terminal-tab.test.js the tab's copy of it);
// - the dock leaves a session the list no longer names (drawerfiles.test.js runs the rule, drawerGoneStep).
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
// fnBody: the source of `function name(` up to the next top-level function.
const fnBody = (src, name) => {
  const at = src.indexOf("function " + name + "(");
  assert.ok(at >= 0, name + " is defined");
  const next = src.indexOf("\nfunction ", at + 1);
  return src.slice(at, next < 0 ? undefined : next);
};

test("the dock's can't-be-browsed verdict reads the session's resolved spelling", () => {
  const js = stripComments(read("filesdrawer.js"));
  const where = fnBody(js, "drawerSessionWhere");
  assert.match(where, /resolved: t\.cwdResolved \|\| ""/, "the terminal's copy");
  assert.match(where, /resolved: \(s && s\.cwd_resolved\) \|\| ""/, "else the list's record");
  const paint = fnBody(js, "drawerPaint");
  assert.match(paint, /rootableCwd\(where\.cwd, undefined, where\.resolved\)/);
});

test("drawerRootTree and the phone's Files action root at treeCwd of the record, with its cwd_resolved", () => {
  const js = stripComments(read("app.js"));
  const root = fnBody(js, "drawerRootTree");
  assert.match(root, /treeCwd\(s\.cwd, undefined, s\.cwd_resolved\)/);
  assert.doesNotMatch(root, /rootableCwd\(s\.cwd\)/, "no textual-only check of the typed cwd is left");
  assert.match(js, /files: \(\) => \{[\s\S]*?treeCwd\(s\.cwd, undefined, s\.cwd_resolved\)[\s\S]*?setMobileScreen\("files"\)/);
});

test("every session list runs the gone check after the pin check, and it acts only on drawerGoneStep's answer", () => {
  const js = stripComments(read("app.js"));
  const pin = js.indexOf("drawerPinCheck();");
  const gone = js.indexOf("drawerGoneCheck();");
  assert.ok(pin > 0 && gone > pin, "drawerGoneCheck() runs right after drawerPinCheck() in refreshSessions");
  const body = fnBody(js, "drawerGoneCheck");
  assert.match(body, /if \(!drawerState\.open \|\| !drawerState\.sessionId\) return;/, "a closed dock costs nothing per poll");
  assert.match(body, /drawerGoneStep\(drawerState, lastSessions, term \? term\.id : null, typeof drawerHasUnsaved === "function" && drawerHasUnsaved\(\)\)/);
  assert.match(body, /step === "follow"\) syncFocusedTree\(\)/);
  assert.match(body, /step === "close"\) closeDrawerFor\(drawerState\.sessionId\)/);
});

// #480: a tab's folder comes with the session list too, so one lost request never leaves the tree on another session.
test("tabsLearnWhere gives a tab that has no folder yet the one in the list, docked shells included, and says whether any learned", () => {
  const vm = require("node:vm");
  const tab = (id, cwd) => ({ id, kind: "terminal", cwd, learnWhere(s) { if (!s || this.cwd || !s.cwd) return false; this.cwd = s.cwd; return true; } });
  const a = tab("a", "/w/a"), b = tab("b", ""), c = tab("c", ""), d = tab("d", "");
  const ctx = vm.createContext({ cells: [{ tabs: [a, b, { kind: "viewer", path: "/x" }], dockTabs: new Map([["c", c]]) }, { tabs: [d], dockTabs: new Map() }] });
  vm.runInContext(fnBody(read("tabs.js"), "tabsLearnWhere"), ctx);
  const learn = (list) => { ctx.list = list; return vm.runInContext("tabsLearnWhere(list)", ctx); };
  assert.strictEqual(learn([{ id: "a", cwd: "/other" }]), false, "a tab that knows its folder keeps it");
  assert.strictEqual(learn([{ id: "b", cwd: "/w/b" }, { id: "c", cwd: "/w/c" }, null]), true);
  assert.deepStrictEqual([a.cwd, b.cwd, c.cwd, d.cwd], ["/w/a", "/w/b", "/w/c", ""]);
  assert.strictEqual(learn([{ id: "b", cwd: "/w/b" }]), false, "a later poll changes nothing");
});

test("every session list teaches the tabs before the dock is painted, and re-roots the tree only when one learned", () => {
  const js = stripComments(read("app.js"));
  const run = fnBody(js, "refreshSessionsRun");
  const learn = run.indexOf("if (tabsLearnWhere(lastSessions)) dockTreeResync();");
  assert.ok(learn > run.indexOf("lastSessions = sessions;"));
  assert.ok(learn < run.indexOf("drawerPaint()"), "before drawerPaint, which reads the tab's folder");
});

test("dockTreeResync roots the tree at the dock's own session, and follows focus with no dock", () => {
  const vm = require("node:vm");
  const calls = [];
  const ctx = vm.createContext({
    drawerState: { open: "files", sessionId: "s1" }, drawerDesktop: () => true,
    drawerRootTree: (sid) => calls.push("root " + sid), syncFocusedTree: () => calls.push("focus"),
  });
  vm.runInContext(fnBody(stripComments(read("app.js")), "dockTreeResync"), ctx);
  const go = () => vm.runInContext("dockTreeResync()", ctx);
  go();
  ctx.drawerState = { open: null, sessionId: null };
  go();
  ctx.drawerState = { open: "files", sessionId: "s1" };
  ctx.drawerDesktop = () => false; // the phone's Files screen shares the tree
  go();
  assert.deepStrictEqual(calls, ["root s1", "focus", "focus"]);
});

test("the dock covers the tree while its session's folder is not known, and says Loading, not can't be browsed", () => {
  const paint = fnBody(stripComments(read("filesdrawer.js")), "drawerPaint");
  assert.match(paint, /drawerTreeWaits\(drawerState\.sessionId, where\.cwd, !!sess\)/);
  assert.match(paint, /dr\.dataset\.noroot = blocked \|\| homeless \? "1" : "";/);
  assert.match(paint, /waits \? "Loading…" : homeless \? "This session's folder isn't known\." : "This session's workspace can't be browsed here\."/);
});

test("a session gone from the list and the page keeps the folder it had, so its held dock never says Loading for good; no other session gets it", () => {
  const vm = require("node:vm");
  const js = stripComments(read("filesdrawer.js"));
  const tabs = { s1: { cwd: "/w/one", cwdResolved: "/real/one" } };
  const ctx = vm.createContext({ terminalTabFor: (id) => tabs[id] || null, lastSessions: [{ id: "s1", cwd: "/w/one" }, { id: "s2" }] });
  vm.runInContext(/let drawerWhereLast = [^\n]+/.exec(js)[0] + "\n" + fnBody(js, "drawerSessionWhere"), ctx);
  const where = (id) => ({ ...vm.runInContext("drawerSessionWhere(" + JSON.stringify(id) + ")", ctx) });
  assert.deepStrictEqual(where("s1"), { cwd: "/w/one", resolved: "/real/one" });
  delete tabs.s1;
  ctx.lastSessions = [{ id: "s2" }]; // ended: the dock stays for an unsaved edit
  assert.deepStrictEqual(where("s1"), { cwd: "/w/one", resolved: "/real/one" });
  assert.deepStrictEqual(where("s2"), { cwd: "", resolved: "" }, "listed with no folder: not s1's");
});
