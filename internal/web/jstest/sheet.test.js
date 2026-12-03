"use strict";
const test = require("node:test");
const assert = require("node:assert");
const sheet = require("../static/sheet.js");
const { sheetActions, sheetMeta } = sheet;
const { ICON_MENU, iconOf } = require("../static/iconmap.js");

const claude = { id: "a", bin: "claude", cwd: "/home/user/x", model: "claude-opus-5", effort: "high", startedAt: 1 };
const shell = { id: "b", bin: "sh" };

test("open-terminal is first, end is last and danger", () => {
  const a = sheetActions(claude);
  assert.strictEqual(a[0].id, "open-terminal");
  assert.strictEqual(a[a.length - 1].id, "end");
  assert.strictEqual(a[a.length - 1].danger, true);
});

test("newpane is never offered on mobile", () => {
  assert.ok(!sheetActions(claude).some((x) => x.id === "newpane"));
});

test("every action carries an icon kind that is an ICON_MENU glyph, and no glyph text", () => {
  const stopped = { id: "c", bin: "claude", cwd: "/home/user/x", exited: true, status: "exited", stopped: true, resumable: true };
  for (const s of [claude, { ...claude, claude: true }, stopped]) {
    const acts = sheetActions(s);
    assert.ok(acts.length > 0);
    for (const x of acts) {
      assert.ok(x.icon, "missing icon for " + x.id);
      assert.ok(iconOf(ICON_MENU, x.icon), "icon " + x.icon + " of " + x.id + " is no ICON_MENU glyph");
      assert.ok(!("glyph" in x), "no glyph key on " + x.id);
    }
  }
});

test("End draws the power icon (not the tofu square) and Open terminal the terminal icon", () => {
  const a = sheetActions(claude);
  const end = a.find((x) => x.id === "end");
  assert.strictEqual(end.icon, "end");
  assert.strictEqual(iconOf(ICON_MENU, end.icon), "power");
  const open = a.find((x) => x.id === "open-terminal");
  assert.strictEqual(open.icon, "open-terminal");
  assert.strictEqual(iconOf(ICON_MENU, open.icon), "terminal");
});

test("the module exports no SHEET_GLYPHS", () => {
  assert.ok(!("SHEET_GLYPHS" in sheet));
});

test("row order matches the M5 canvas: terminal, files, rename, copy, end", () => {
  const full = { ...claude, claude: true };
  const ids = sheetActions(full).map((x) => x.id);
  // "attribution" (Context by tool) is dropped on mobile: it opens the steer
  // rail whose only dismiss control is hidden ≤700px (un-closable dead-end).
  assert.deepStrictEqual(ids, ["open-terminal", "files", "rename", "copycwd", "end"]);
});

test("an exited session offers Restart right after Open terminal (#2)", () => {
  const ids = sheetActions({ ...claude, exited: true }).map((x) => x.id);
  assert.deepStrictEqual(ids, ["open-terminal", "restart", "files", "rename", "copycwd", "end"]);
  const r = sheetActions({ ...claude, exited: true, resumable: true }).find((x) => x.id === "restart");
  assert.strictEqual(r.label, "Restart (resume conversation)");
  assert.strictEqual(r.icon, "restart");
});

test("a live session never offers Restart", () => {
  assert.ok(!sheetActions(claude).some((x) => x.id === "restart"));
});

test("attribution is never offered on mobile (un-closable steer-rail dead-end)", () => {
  const full = { ...claude, claude: true };
  assert.ok(!sheetActions(full).some((x) => x.id === "attribution"));
});

test("a non-claude shell session drops the claude-only items but keeps end", () => {
  const ids = sheetActions(shell).map((x) => x.id);
  assert.ok(ids.includes("open-terminal"));
  assert.ok(ids.includes("end"));
  assert.ok(!ids.includes("attribution")); // claude-only, per menuItems
});

test("meta parts omit missing fields", () => {
  const m = sheetMeta(shell);
  assert.strictEqual(m.model, "");
  assert.strictEqual(typeof m.cwd, "string");
});

test("Bring work home now is offered only for a boxed clone session, before end", () => {
  const clone = { ...claude, clone_of: "/r", runtime: "box" };
  const ids = sheetActions(clone).map((x) => x.id);
  assert.deepStrictEqual(ids, ["open-terminal", "files", "rename", "copycwd", "bringhome", "end"]);
  const it = sheetActions(clone).find((x) => x.id === "bringhome");
  assert.strictEqual(it.label, "Bring work home now");
  assert.strictEqual(it.icon, "bringhome");
  assert.ok(!sheetActions({ ...clone, runtime: "host" }).some((x) => x.id === "bringhome"));
  assert.ok(!sheetActions(claude).some((x) => x.id === "bringhome"));
});

test("a stopped row's sheet has Restart and End; a restart_blocked one has End only", () => {
  const stopped = { id: "c", bin: "claude", cwd: "/home/user/x", exited: true, status: "exited", stopped: true, resumable: true };
  const a = sheetActions(stopped);
  assert.strictEqual(a.find((x) => x.id === "restart").label, "Restart (resume conversation)");
  assert.ok(a.some((x) => x.id === "end"));
  const b = sheetActions({ ...stopped, restart_blocked: "parent stopped" });
  assert.ok(!b.some((x) => x.id === "restart"));
  assert.ok(b.some((x) => x.id === "end"));
});
