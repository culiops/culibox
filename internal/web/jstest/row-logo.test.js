// The desktop sidebar row's provider logo carries the state the dot used to (#377). deskLogoState and deskLogoLabel
// are derived from deskDot so the two cannot disagree; the words below are the dot's words.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const d = require("../static/deskshell.js");

test("deskLogoState + deskLogoLabel: every state of the row, with the words the dot uses today", () => {
  const rows = [
    [{ id: "a", activity: "working" }, undefined, "working", "working"],
    [{ id: "b", activity: "waiting", need: "ask", ask: "x" }, undefined, "waiting", "waiting for input"],
    [{ id: "c", activity: "working", need: "sso" }, undefined, "waiting", "AWS sign-in needed"],
    [{ id: "c2", activity: "working", need: "store_locked" }, undefined, "waiting", "Store locked"],
    [{ id: "d", activity: "waiting", need: "turn", claude: true, summary: "x" }, undefined, "muted", "your turn"],
    [{ id: "e", activity: "idle" }, undefined, "muted", "idle"],
    [{ id: "f", activity: "crashed", exited: true }, undefined, "crashed", "crashed"],
    [{ id: "g", activity: "done", exited: true }, undefined, "muted", "ended"],
    [{ id: "h", activity: "detached" }, undefined, "muted", "detached · reconnecting"],
    [{ id: "i" }, undefined, "muted", ""],
    [{ id: "a", activity: "working" }, { takenOver: true }, "working", "open in another tab"],
    // A finished turn with a background task running (Batch E): the neutral idle dot, so a muted logo.
    [{ id: "j", activity: "idle", need: "turn", background: true, claude: true }, undefined, "muted", "your turn · background task running"],
    [{ id: "j", activity: "idle", attention: "background" }, undefined, "muted", "your turn · background task running"],
  ];
  for (const [s, opts, state, word] of rows) {
    const dot = d.deskDot(s, opts);
    const where = JSON.stringify(s) + " " + JSON.stringify(opts);
    assert.equal(dot.title, word, "dot word " + where);
    assert.equal(d.deskLogoState(dot), state, "state " + where);
    const label = d.deskLogoLabel("Claude Code session", dot, false);
    const want = "Claude Code session" + (word ? " · " + word : "");
    assert.equal(label.aria, want, "aria " + where);
    assert.equal(label.title, label.aria, "title " + where);
  }
});

test("deskLogoLabel: a shell kind and the viewed-elsewhere text", () => {
  const dot = { cls: "dot working", title: "working" };
  assert.deepEqual(d.deskLogoLabel("bash shell", dot, false), { title: "bash shell · working", aria: "bash shell · working" });
  const v = d.deskLogoLabel("bash shell", dot, true);
  assert.equal(v.aria, "bash shell · working; someone is viewing this session elsewhere");
  assert.ok(v.title.startsWith("bash shell · working\n"));
  assert.ok(v.title.endsWith("Opening it here disconnects them."));
  assert.equal(d.deskLogoLabel("Claude Code session", { cls: "dot idle", title: "" }, true).aria,
    "Claude Code session; someone is viewing this session elsewhere");
});

test("deskLogoState + deskLogoLabel: the viewed-elsewhere strings are the shared constants", () => {
  const v = d.deskLogoLabel("x", null, true);
  assert.equal(v.aria, "x" + d.DESK_VIEWED_ARIA);
  assert.equal(v.title, "x\n" + d.DESK_VIEWED_TITLE);
});

test("deskLogoState: an unknown or future dot is muted and never throws (default branch)", () => {
  for (const dot of [null, undefined, {}, { cls: "dot nonsense", title: "" }, { cls: "dot background", title: "your turn · background task running" }]) {
    assert.equal(d.deskLogoState(dot), "muted");
  }
  // Class tokens, not substrings: a class that merely contains a state word is not that state.
  assert.equal(d.deskLogoState({ cls: "dot notworking", title: "" }), "muted");
  assert.deepEqual(d.deskLogoLabel("x", null, false), { title: "x", aria: "x" });
});
