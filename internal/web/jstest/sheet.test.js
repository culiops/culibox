"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { sheetActions, sheetMeta, SHEET_GLYPHS } = require("../static/sheet.js");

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

test("every action carries a glyph", () => {
  for (const x of sheetActions(claude)) assert.ok(x.glyph, "missing glyph for " + x.id);
});

test("files and attribution use distinct glyphs (M5 differentiates them)", () => {
  assert.notStrictEqual(SHEET_GLYPHS.files, SHEET_GLYPHS.attribution);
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
  assert.ok(r.glyph);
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
  assert.ok(it.glyph);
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
