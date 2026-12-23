"use strict";
// halfmax.js: what is stored for a maximized pane or half of one, and what the strip in place of the hidden half says.
const test = require("node:test");
const assert = require("node:assert");
const { storedMax, normalizeMax, agentStripModel, shellStripModel } = require("../static/halfmax.js");

test("storedMax and normalizeMax round-trip every state a maximized pane can be in", () => {
  for (const info of [
    { half: null, files: null, pane: null },
    { half: null, files: true, pane: null },
    { half: "agent", files: true, pane: null },
    { half: "shell", files: null, pane: { files: null } },
    { half: "shell", files: null, pane: { files: true } },
  ]) assert.deepStrictEqual(normalizeMax(JSON.parse(JSON.stringify(storedMax(info)))), info);
});

test("storedMax keeps only that Files was open, not on which session", () => {
  assert.deepStrictEqual(storedMax({ half: "agent", files: { sid: "a", pinned: true }, pane: null }), { half: "agent", wasMax: false, files: true, paneFiles: false });
  assert.deepStrictEqual(storedMax(null), { half: "pane", wasMax: false, files: false, paneFiles: false });
});

test("an unknown or incomplete stored value is null: not maximized", () => {
  const good = { half: "agent", wasMax: false, files: true, paneFiles: false };
  assert.ok(normalizeMax(good));
  for (const bad of [null, 1, "agent", [], {}, { ...good, half: "both" }, { ...good, half: undefined }, { ...good, wasMax: 1 }, { half: "agent" },
    { half: "agent", wasMax: true, files: true }, { half: "agent", files: true, paneFiles: false }]) {
    assert.strictEqual(normalizeMax(bad), null, JSON.stringify(bad));
  }
});

const S = (o) => Object.assign({ id: "a", name: "culipulse", activity: "working", need: "", claude: true }, o);

test("the agent's strip: its name and state, neutral, while it needs nothing", () => {
  assert.deepStrictEqual(agentStripModel(S(), "x"), { text: "culipulse · working", need: false, dot: "dot working" });
  assert.deepStrictEqual(agentStripModel(null, "gone"), { text: "gone", need: false, dot: "dot idle" }, "no record: the tab's name");
  assert.deepStrictEqual(agentStripModel(S({ exited: true, activity: "done" }), "x"), { text: "culipulse · ended", need: false, dot: "dot done" });
});

test("a finished turn is said but is not amber: amber is an agent blocked on you", () => {
  const m = agentStripModel(S({ activity: "waiting", need: "turn", attention: "done" }), "x");
  assert.deepStrictEqual(m, { text: "culipulse · your turn", need: false, dot: "dot idle" });
});

test("an agent that asks turns the strip amber and says what it asks", () => {
  const ask = (o) => agentStripModel(S(Object.assign({ activity: "waiting", need: "ask", attention: "block" }, o)), "x");
  assert.deepStrictEqual(ask({ ask: "Bash(terraform plan -out p)" }), { text: "culipulse asks to run terraform plan -out p", need: true, dot: "dot waiting" });
  assert.deepStrictEqual(ask({ ask: "Write(/tmp/a.txt)" }), { text: "culipulse asks to run Write(/tmp/a.txt)", need: true, dot: "dot waiting" });
  assert.deepStrictEqual(ask({ ask: "" }), { text: "culipulse asks: Waiting on a prompt in the terminal.", need: true, dot: "dot waiting" }, "no tool call is claimed");
});

test("a sign-in or a locked store is amber too, in its own words", () => {
  const m = agentStripModel(S({ activity: "waiting", need: "store_locked", attention: "block" }), "x");
  assert.strictEqual(m.need, true);
  assert.match(m.text, /^culipulse · Store locked/i);
  assert.strictEqual(agentStripModel(S({ activity: "waiting", need: "sso", attention: "block", aws: { profile: "p" } }), "x").need, true);
});

test("the shell's strip: its label and whether it runs", () => {
  assert.deepStrictEqual(shellStripModel("shell 1", {}, "connected"), { text: "shell 1 · running", need: false });
  assert.deepStrictEqual(shellStripModel("shell 2", { exited: true }, "connected"), { text: "shell 2 · ended", need: false });
  assert.deepStrictEqual(shellStripModel("shell 1", {}, "reconnecting…"), { text: "shell 1 · reconnecting…", need: false });
  assert.deepStrictEqual(shellStripModel("", null, ""), { text: "shell · running", need: false });
});
