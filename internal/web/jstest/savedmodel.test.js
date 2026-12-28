"use strict";
// What a saved prompt or command may be typed into (savedmodel.js), and which items a project shows. Every gate here is fail-closed:
// a field that is missing or not the one value that means yes refuses, and says why.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { svProjectOf, svFor, svFirstLine, svCount, svOffers, svPromptGate, svShellGate, svShellFor } = require("../static/savedmodel.js");

const GONE = { ok: false, why: "That session is gone" };
const OFF = { ok: false, why: "Not connected" };
const OK = { ok: true, why: "" };

// The rows as GET /api/sessions gives them.
const agent = (o) => Object.assign({ id: "a", name: "api", agent: "shop", exited: false, status: "live", activity: "idle", agent_prompt: true, created: "2026-12-01T10:00:00Z" }, o);
const shell = (o) => Object.assign({ id: "s1", name: "shell 1", agent: "shell", parent_id: "a", exited: false, status: "live", activity: "idle", shell_prompt: true, created: "2026-12-01T11:00:00Z" }, o);
// A row without one of its fields.
const without = (row, field) => { const r = Object.assign({}, row); delete r[field]; return r; };

// A terminal tab as the gates read it: open socket, nothing replaying, normal screen, bracketed paste on.
function term(id, o) {
  const v = Object.assign({ bracketed: true, screen: "normal", ready: 1, replay: false }, o);
  return { id, ws: { readyState: v.ready }, replaying: () => v.replay, term: { modes: { bracketedPasteMode: v.bracketed }, buffer: { active: { type: v.screen } } } };
}

// Each way the connection of a terminal can be missing, for both gates.
const CONNECTION = [
  ["no terminal", () => null],
  ["undefined", () => undefined],
  ["a tab with no xterm", (id) => without(term(id), "term")],
  ["no socket", (id) => without(term(id), "ws")],
  ["a socket that is connecting", (id) => term(id, { ready: 0 })],
  ["a socket that is closing", (id) => term(id, { ready: 2 })],
  ["a closed socket (ended, taken over)", (id) => term(id, { ready: 3 })],
  ["a socket with no state", (id) => term(id, { ready: undefined })],
  ["a replay", (id) => term(id, { replay: true })],
  ["an unknown replay state", (id) => term(id, { replay: undefined })],
  ["a tab that cannot say whether it replays", (id) => without(term(id), "replaying")],
  ["another session's terminal", () => term("other")],
  ["a terminal with no id", (id) => without(term(id), "id")],
];

const ENDED = [
  ["no row", () => null], ["undefined", () => undefined],
  ["exited", (r) => ({ ...r, exited: true, status: "exited", activity: "done" })],
  ["exited, with an activity that says otherwise", (r) => ({ ...r, exited: true })],
  ["status exited", (r) => ({ ...r, status: "exited" })],
  ["stopped by a reboot", (r) => ({ ...r, stopped: true })],
  ["a row that does not say whether it ended", (r) => without(r, "exited")],
];

test("svPromptGate passes an agent at its prompt: idle, or a finished turn", () => {
  assert.deepStrictEqual(svPromptGate(agent(), term("a")), OK);
  assert.deepStrictEqual(svPromptGate(agent({ activity: "waiting", need: "turn" }), term("a")), OK);
  assert.deepStrictEqual(svPromptGate(agent({ need: "turn" }), term("a")), OK);
  // Claude runs on the alternate screen, so the screen says nothing about an agent.
  assert.deepStrictEqual(svPromptGate(agent(), term("a", { screen: "alternate" })), OK);
});

test("svPromptGate refuses a session that is gone", () => {
  for (const [what, f] of ENDED) assert.deepStrictEqual(svPromptGate(f(agent()), term("a")), GONE, what);
});

test("svPromptGate never lets a prompt into a shell, whatever else is right", () => {
  const no = { ok: false, why: "This session has no agent prompt" };
  assert.deepStrictEqual(svPromptGate(shell(), term("s1")), no);
  assert.deepStrictEqual(svPromptGate(shell({ activity: "waiting", need: "turn" }), term("s1")), no);
  assert.deepStrictEqual(svPromptGate(shell({ need: "sso" }), term("s1")), no);
  assert.deepStrictEqual(svPromptGate(without(agent(), "agent_prompt"), term("a")), no);
  for (const v of [false, null, 1, "true"]) assert.deepStrictEqual(svPromptGate(agent({ agent_prompt: v }), term("a")), no);
  assert.deepStrictEqual(svPromptGate(without(agent({ claude: true, replyable: true }), "agent_prompt"), term("a")), no); // not "is Claude", not the reply opt-in
});

test("svPromptGate refuses an agent that is working or waiting on the person", () => {
  const why = (o) => { const g = svPromptGate(agent(o), term("a")); assert.strictEqual(g.ok, false); return g.why; };
  assert.strictEqual(why({ activity: "working" }), "api is working; wait until it finishes");
  assert.strictEqual(why({ activity: "working", need: "turn" }), "api is working; wait until it finishes");
  assert.strictEqual(why({ activity: "waiting", need: "ask" }), "api is waiting on you; answer it first");
  assert.strictEqual(why({ activity: "waiting" }), "api is waiting on you; answer it first");
  assert.strictEqual(why({ need: "something new" }), "api is waiting on you; answer it first");
  for (const need of ["sso", "store_locked", "login"]) for (const activity of ["idle", "waiting"]) assert.strictEqual(why({ activity, need }), "api needs you first; see its row");
  for (const activity of ["detached", "done", "crashed", "something new", undefined]) assert.strictEqual(why({ activity }), "Not connected");
});

test("svPromptGate refuses a terminal that is not connected, or still replays old output", () => {
  for (const [what, f] of CONNECTION) assert.deepStrictEqual(svPromptGate(agent(), f("a")), OFF, what);
});

test("svPromptGate refuses when bracketed paste is not on", () => {
  for (const bracketed of [false, undefined, null, 1]) {
    assert.deepStrictEqual(svPromptGate(agent(), term("a", { bracketed })), { ok: false, why: "This program does not accept pasted blocks" });
  }
});

test("svShellGate passes a shell at its prompt; one that has just printed is working and passes too", () => {
  assert.deepStrictEqual(svShellGate(shell(), term("s1")), OK);
  assert.deepStrictEqual(svShellGate(shell({ activity: "working" }), term("s1")), OK);
  assert.deepStrictEqual(svShellGate(without(shell(), "parent_id"), term("s1")), OK); // a shell session of its own
});

test("svShellGate refuses a session that is gone", () => {
  for (const [what, f] of ENDED) assert.deepStrictEqual(svShellGate(f(shell()), term("s1")), GONE, what);
});

test("svShellGate never lets a command into an agent or another program", () => {
  assert.deepStrictEqual(svShellGate(agent(), term("a")), { ok: false, why: "api does not accept pasted text here" });
  const no = { ok: false, why: "shell 1 does not accept pasted text here" };
  assert.deepStrictEqual(svShellGate(without(shell(), "shell_prompt"), term("s1")), no); // codex, python: not an agent is not a shell
  for (const v of [false, null, 1, "true"]) assert.deepStrictEqual(svShellGate(shell({ shell_prompt: v }), term("s1")), no);
});

test("svShellGate refuses a shell that needs the person first", () => {
  const why = (o) => { const g = svShellGate(shell(o), term("s1")); assert.strictEqual(g.ok, false); return g.why; };
  for (const need of ["sso", "store_locked", "login"]) assert.strictEqual(why({ need }), "shell 1 needs you first; see its row");
  for (const need of ["ask", "turn", "something new"]) assert.strictEqual(why({ need }), "shell 1 is waiting on you; answer it first");
  assert.strictEqual(why({ activity: "waiting" }), "shell 1 is waiting on you; answer it first");
  for (const activity of ["detached", "done", "crashed", "something new", undefined]) assert.strictEqual(why({ activity }), "Not connected");
});

test("svShellGate refuses a terminal that is not connected, or still replays old output", () => {
  for (const [what, f] of CONNECTION) assert.deepStrictEqual(svShellGate(shell(), f("s1")), OFF, what);
});

test("svShellGate refuses a shell that is running something: a question, vim, an agent started by hand", () => {
  const busy = { ok: false, why: "shell 1 is running something; wait for its prompt" };
  assert.deepStrictEqual(svShellGate(shell(), term("s1", { bracketed: false })), busy); // `read x`, y/n
  assert.deepStrictEqual(svShellGate(shell(), term("s1", { screen: "alternate" })), busy); // vim and claude turn bracketed paste on
  assert.deepStrictEqual(svShellGate(shell(), term("s1", { screen: "alternate", bracketed: false })), busy);
});

test("svShellGate: a shell that never turned bracketed paste on since it started does not accept it; it is not called busy", () => {
  const dash = (o) => Object.assign(term("s1", { bracketed: false }), { pasteSeen: false }, o);
  assert.deepStrictEqual(svShellGate(shell(), dash()), { ok: false, why: "shell 1 has not shown a prompt that takes pasted text; press Enter in it and pick again" });
  assert.strictEqual(svShellGate(shell(), dash({ pasteSeen: true })).why, "shell 1 is running something; wait for its prompt");
  const vim = Object.assign(term("s1", { bracketed: false, screen: "alternate" }), { pasteSeen: false });
  assert.strictEqual(svShellGate(shell(), vim).why, "shell 1 is running something; wait for its prompt");
});

test("svShellGate refuses a terminal that does not say its screen or its paste mode", () => {
  const no = { ok: false, why: "shell 1 does not accept pasted text here" };
  for (const bracketed of [undefined, null, 1]) assert.deepStrictEqual(svShellGate(shell(), term("s1", { bracketed })), no);
  for (const screen of [undefined, null, "other"]) assert.deepStrictEqual(svShellGate(shell(), term("s1", { screen })), no);
  for (const x of [{}, { modes: { bracketedPasteMode: true } }, { modes: { bracketedPasteMode: true }, buffer: {} }, { buffer: { active: { type: "normal" } } }]) {
    assert.deepStrictEqual(svShellGate(shell(), Object.assign(term("s1"), { term: x })), no);
  }
});

test("a refusal names the session by its id when it has no name", () => {
  assert.strictEqual(svShellGate(without(shell({ need: "sso" }), "name"), term("s1")).why, "s1 needs you first; see its row");
});

const item = (id, kind, project, name) => ({ id, kind, project, name, text: "t " + id, rev: 1 });
const ids = (r) => ({ prompts: r.prompts.map((i) => i.id), commands: r.commands.map((i) => i.id) });

test("svFor gives the project's own items first, then those for all projects, each by name", () => {
  const items = [item("1", "prompt", "", "alpha"), item("2", "prompt", "shop", "zeta"), item("3", "command", "shop", "test"), item("4", "prompt", "shop", "Beta"),
    item("5", "prompt", "other", "aa"), item("6", "command", "", "build"), item("7", "command", "", "apply")];
  assert.deepStrictEqual(ids(svFor(items, "shop")), { prompts: ["4", "2", "1"], commands: ["3", "7", "6"] });
  assert.strictEqual(svFor(items, "shop").prompts[0], items[3]); // the item itself: what the menu showed is what is typed (D5)
  // No project: only what is for all projects, each once.
  for (const none of ["", undefined, null]) assert.deepStrictEqual(ids(svFor(items, none)), { prompts: ["1"], commands: ["7", "6"] });
  assert.deepStrictEqual(items.map((i) => i.id), ["1", "2", "3", "4", "5", "6", "7"]); // the caller's list keeps its order
});

test("svFor and svCount with a project named like an object's own field", () => {
  const items = [item("1", "prompt", "constructor", "a"), item("2", "command", "__proto__", "b"), item("3", "prompt", "", "c")];
  assert.deepStrictEqual(ids(svFor(items, "constructor")), { prompts: ["1", "3"], commands: [] });
  assert.deepStrictEqual(ids(svFor(items, "__proto__")), { prompts: ["3"], commands: ["2"] });
  assert.deepStrictEqual(ids(svFor(items, "toString")), { prompts: ["3"], commands: [] });
  assert.deepStrictEqual([svCount(items, "constructor"), svCount(items, "toString")], [1, 0]);
});

test("svFor drops an item whose kind or project it does not know, and takes no list for an empty one", () => {
  const items = [null, 3, item("1", "macro", "shop", "a"), without(item("2", "prompt", "", "b"), "project"), item("3", "prompt", null, "c"), item("4", "Prompt", "", "d")];
  assert.deepStrictEqual(ids(svFor(items, "shop")), { prompts: [], commands: [] });
  assert.deepStrictEqual(ids(svFor(items, undefined)), { prompts: [], commands: [] }); // a missing project is not "all projects"
  for (const none of [undefined, null, {}]) assert.deepStrictEqual(svFor(none, "shop"), { prompts: [], commands: [] });
});

test("svCount counts the project's own items, never the all-projects ones", () => {
  const items = [item("1", "prompt", "shop", "a"), item("2", "command", "shop", "b"), item("3", "prompt", "", "c"), item("4", "prompt", "shop-2", "d"), null];
  assert.strictEqual(svCount(items, "shop"), 2);
  for (const none of ["", undefined, null]) assert.strictEqual(svCount(items, none), 0);
  assert.strictEqual(svCount(undefined, "shop"), 0);
});

test("svFirstLine gives one line", () => {
  assert.strictEqual(svFirstLine("Review my changes"), "Review my changes");
  assert.strictEqual(svFirstLine("Read the plan \nthen start"), "Read the plan");
  assert.strictEqual(svFirstLine("\n\n  second  \nthird"), "second");
  assert.strictEqual(svFirstLine("a\r\nb"), "a");
  assert.strictEqual(svFirstLine("a\u2028b"), "a");
  for (const none of ["", "\n", undefined, null, 4]) assert.strictEqual(svFirstLine(none), "");
});

test("svProjectOf: a companion shell belongs to its parent's project", () => {
  const rows = [agent(), shell()];
  assert.strictEqual(svProjectOf(rows[0], rows), "shop");
  assert.strictEqual(svProjectOf(rows[1], rows), "shop");
  assert.strictEqual(svProjectOf(shell(), rows), "shop"); // a copy of the row
  assert.strictEqual(svProjectOf(shell({ parent_id: "gone" }), rows), "shell"); // its parent ended: the shell's own
  assert.strictEqual(svProjectOf(without(shell(), "parent_id"), rows), "shell");
  assert.strictEqual(svProjectOf(null, rows), "");
  assert.strictEqual(svProjectOf({ id: "x" }, undefined), "");
});

test("svOffers: a prompt for an agent; a command for a shell, or for a session that can have one", () => {
  const both = { prompts: true, commands: true }, cmd = { prompts: false, commands: true }, none = { prompts: false, commands: false };
  assert.deepStrictEqual(svOffers(agent(), [agent()]), both);
  assert.deepStrictEqual(svOffers(shell(), [agent(), shell()]), cmd);
  assert.deepStrictEqual(svOffers(without(shell(), "parent_id"), []), cmd);
  assert.deepStrictEqual(svOffers(without(agent(), "agent_prompt"), []), cmd); // codex: no known prompt, but it can have a shell
  // An app's Open session can have no shell.
  assert.deepStrictEqual(svOffers(agent({ app_open: true }), []), { prompts: true, commands: false });
  assert.deepStrictEqual(svOffers(shell(), [agent({ app_open: true }), shell()]), none);
  // A companion that is no known shell takes neither, and has no shell of its own.
  assert.deepStrictEqual(svOffers(without(shell(), "shell_prompt"), [agent()]), none);
  for (const [what, f] of ENDED) assert.deepStrictEqual(svOffers(f(agent()), []), none, what);
  assert.deepStrictEqual(svOffers(agent(), undefined), both);
});

test("svShellFor: the shell in front, else the first running one, else open one", () => {
  const s1 = shell(), s2 = shell({ id: "s2", created: "2026-12-01T12:00:00Z" }), s3 = shell({ id: "s3", created: "2026-12-01T13:00:00Z" });
  const rows = [agent(), s3, s2, s1];
  assert.deepStrictEqual(svShellFor("a", rows, { active: "s2", ids: ["s1", "s2"] }), { id: "s2", others: ["s1", "s3"] });
  assert.deepStrictEqual(svShellFor("a", rows, { active: "s9", ids: ["s9", "s3"] }), { id: "s3", others: ["s1", "s2"] });
  for (const dock of [null, undefined, {}, { active: null, ids: [] }, { active: "s9", ids: null }]) assert.deepStrictEqual(svShellFor("a", rows, dock), { id: "s1", others: ["s2", "s3"] });
  assert.deepStrictEqual(svShellFor("a", [agent()], null), { id: "", others: [] });
});

test("svShellFor skips a shell that ended and another session's shell", () => {
  const dock = { active: "s1", ids: ["s1", "s2"] };
  const s2 = shell({ id: "s2", created: "2026-12-01T12:00:00Z" });
  for (const over of [{ exited: true, status: "exited" }, { exited: true }, { stopped: true }]) {
    assert.deepStrictEqual(svShellFor("a", [agent(), shell(over), s2], dock), { id: "s2", others: [] });
    assert.deepStrictEqual(svShellFor("a", [agent(), shell(over)], dock), { id: "", others: [] });
  }
  assert.deepStrictEqual(svShellFor("a", [agent(), agent({ id: "b" }), shell({ parent_id: "b" })], dock), { id: "", others: [] });
});

test("svShellFor answers a busy or unready shell, so the gate refuses it: never a second one", () => {
  for (const over of [{ activity: "working" }, { need: "sso" }, { activity: "detached", status: "detached" }, { shell_prompt: false }]) {
    assert.deepStrictEqual(svShellFor("a", [agent(), shell(over)], null), { id: "s1", others: [] });
  }
});

test("svShellFor: a pane that is a shell uses itself, and nothing is opened for a session that can have no shell", () => {
  const rows = [agent(), shell(), shell({ id: "s2" })];
  assert.deepStrictEqual(svShellFor("s1", rows, { active: "s2", ids: ["s2"] }), { id: "s1", others: [] });
  const own = without(shell({ id: "own" }), "parent_id");
  assert.deepStrictEqual(svShellFor("own", [own, shell({ parent_id: "own" })], null), { id: "own", others: [] });
  // The answer is the session itself, which svShellGate then refuses; "" would open a shell.
  for (const [sid, list] of [["x", rows], ["a", undefined], ["a", [agent({ exited: true })]], ["a", [without(agent(), "exited")]], ["a", [agent({ app_open: true })]], ["s1", [agent(), without(shell(), "shell_prompt")]]]) {
    assert.deepStrictEqual(svShellFor(sid, list, null), { id: sid, others: [] });
    const row = (list || []).find((r) => r.id === sid);
    assert.strictEqual(svShellGate(row, term(sid)).ok, false);
  }
});

test("the page's own scripts are enough: every function works called bare, with no require", () => {
  const ctx = vm.createContext({ rows: [agent(), shell()], ta: term("a"), ts: term("s1") });
  for (const f of ["shellnest.js", "shelldock.js", "editorref.js", "reviewmodel.js", "savedmodel.js"]) new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8"), { filename: f }).runInContext(ctx);
  const run = (code) => vm.runInContext("JSON.stringify(" + code + ")", ctx);
  assert.strictEqual(run("typeof require"), '"undefined"');
  assert.strictEqual(run("svPromptGate(rows[0], ta)"), JSON.stringify(OK));
  assert.strictEqual(run("svShellGate(rows[1], ts)"), JSON.stringify(OK));
  assert.strictEqual(run("svShellFor('a', rows, null)"), '{"id":"s1","others":[]}');
  assert.strictEqual(run("svProjectOf(rows[1], rows)"), '"shop"');
});
