"use strict";
// A link to a port of the box (linkgate.js, spec "Agent pages" 4.3): in a boxed session a localhost address is the box's, so nothing opens; the
// dialog offers to ask the agent for a page, or the address to copy. In a Host session everything is as it was.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

Node.prototype.addEventListener = Node.prototype.addEventListener || function () {};
const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const ASK = "I cannot open ports in this box. Show it as one self-contained .html file in the workspace and give me its path.";

function rig(o) {
  o = Object.assign({ hostname: "box.tail.ts.net", runtime: "box", prompt: true, outcome: "cancel", rows: true, tab: true }, o);
  const doc = { addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const row = { id: "s1", name: "box-work", runtime: o.runtime, agent_prompt: o.prompt, activity: "waiting", need: "turn" };
  const box = {
    document: doc, console, JSON, Map, Set, Math, Promise, Array, Object, String, Number, Date, URL, Error, RegExp,
    location: { hostname: o.hostname }, module: { exports: {} },
    opened: [], asks: [], pastes: [], copied: [], toasts: [],
    window: { open: (...a) => box.opened.push(a) },
    showToast: (m, x) => box.toasts.push([m, !!(x && x.error)]),
    askDialog: async (opts) => { box.asks.push(opts); return { outcome: o.outcome }; },
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ hosts: [] }) }),
    lastSessions: o.rows ? [row] : [],
    reviewBarRow: (sid) => box.lastSessions.find((s) => s.id === sid) || null,
    terminalTabFor: (sid) => (o.tab && sid === "s1" ? { runtime: o.runtime } : null),
    pasteAgentGate: (sid) => ({ ok: true, why: "", label: "Paste to box-work", sid }),
    pasteAtPrompt: (sid, p) => { box.pastes.push([sid, p.gate().label, p.text(), !!p.show]); return true; },
    copyText: (t, done) => { box.copied.push(t); done(true); },
  };
  const ctx = vm.createContext(box);
  for (const f of ["links.js", "linkgate.js"]) vm.runInContext(read(f), ctx, { filename: f });
  box.open = (raw, c) => vm.runInContext("openAgentLink", ctx)(raw, c === undefined ? { source: "terminal", where: "box-work", sid: "s1" } : c);
  return box;
}
const words = (a) => [].concat(a.extra || []).map((n) => n.textContent).join("\n");

test("a localhost address of a box opens the dialog and nothing else, wherever CuliBox itself is opened", async () => {
  for (const hostname of ["box.tail.ts.net", "localhost", "127.0.0.1"]) {
    for (const url of ["http://localhost:5173/x", "http://127.0.0.1:8000/", "http://0.0.0.0:3000/a?b=1", "http://[::1]:5173/", "https://LOCALHOST/"]) {
      const p = rig({ hostname });
      assert.equal(await p.open(url), false, url);
      assert.deepEqual(p.opened, [], hostname + " " + url);
      assert.equal(p.asks.length, 1);
      const a = p.asks[0];
      assert.equal(a.title, "This address is inside the box.");
      assert.equal(a.body, "Your browser cannot reach it.");
      assert.equal(a.confirmLabel, "Ask the agent for a page");
      assert.equal(a.altLabel, "Copy address");
      assert.equal(words(a), new URL(url).href, "the address as it is, not one that was rewritten");
      assert.deepEqual([p.pastes, p.copied], [[], []], "Cancel does nothing");
    }
  }
});

test("Ask the agent for a page pastes the sentence at that session's prompt", async () => {
  const p = rig({ outcome: "confirm" });
  await p.open("http://localhost:5173/x");
  assert.deepEqual(JSON.parse(JSON.stringify(p.pastes)), [["s1", "Paste to box-work", { ok: true, why: "", text: ASK }, false]]);
  assert.deepEqual(p.opened, []);
});

test("Copy address copies the address", async () => {
  const p = rig({ outcome: "alt" });
  await p.open("http://localhost:5173/x");
  assert.deepEqual([p.copied, p.pastes, p.opened], [["http://localhost:5173/x"], [], []]);
  assert.deepEqual(p.toasts, [["Copied the address", false]]);
});

test("a session with no agent prompt (a shell) offers the copy alone", async () => {
  const p = rig({ prompt: false, outcome: "confirm" });
  await p.open("http://localhost:5173/x");
  assert.equal(p.asks[0].confirmLabel, "Copy address");
  assert.ok(!p.asks[0].altLabel);
  assert.deepEqual([p.copied, p.pastes], [["http://localhost:5173/x"], []]);
});

test("the list was not read yet: the terminal knows where its session runs", async () => {
  const p = rig({ rows: false });
  await p.open("http://localhost:5173/x");
  assert.equal(p.asks[0].title, "This address is inside the box.");
  assert.deepEqual(p.opened, []);
});

test("a link in a page of that session is the same, and its paste shows the terminal first", async () => {
  const p = rig({ outcome: "confirm" });
  await p.open("http://localhost:5173/x", { source: "page", where: "options.html", sid: "s1", show: () => {} });
  assert.equal(p.pastes[0][3], true);
});

test("in a Host session, with no session, and for any other address it is as it was", async () => {
  for (const [o, url, c] of [
    [{ runtime: "host" }, "http://localhost:5173/x"],
    [{}, "http://localhost:5173/x", { source: "settings" }],
    [{}, "http://192.168.1.4:5173/x"],
    [{}, "https://example.com/localhost"],
  ]) {
    const p = rig({ outcome: "confirm", ...o });
    assert.equal(await p.open(url, c), true, url);
    assert.equal(p.asks[0].title, "Open this link?");
    assert.equal(p.opened.length, 1);
  }
  const p = rig({ runtime: "host", outcome: "confirm" });
  await p.open("http://localhost:5173/x");
  assert.equal(p.opened[0][0], "http://box.tail.ts.net:5173/x", "the rewrite of a Host session stays");
});

test("a terminal and a page say which session a link comes from", () => {
  const term = read("terminal-tab.js");
  assert.equal((term.match(/openTerminalUrl\((?:text|l\.text), this\.name, this\.id\)/g) || []).length, 2);
  assert.match(term, /function openTerminalUrl\(raw, where, sid\)[\s\S]*?openAgentLink\(raw, \{ source: "terminal", where, sid \}\)/);
  assert.match(read("pagebar.js"), /openAgentLink\(url, \{ source: "page", where: file, sid: o\.sid\(\), show:/);
});
