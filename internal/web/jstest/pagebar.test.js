"use strict";
// The answer bar of an agent's page (pagebar.js) with the real pagepick.js, reviewmodel.js (agentPromptGate), reviewbar.js
// (pasteAtPrompt), insertdecision.js and tabs.js layout (insertpage.js), as reviewbar.test.js does for the review notes.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { page } = require("./insertpage.js");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => JSON.parse(JSON.stringify(v));
const OPTS = [{ q: "", multi: false, names: ["Tabs", "Sidebar"] }];

function rig(opts) {
  const o = Object.assign({ activity: "waiting", need: "turn", prompt: true, bracketed: true, open: true, term: true, options: OPTS, state: null }, opts);
  const p = page();
  const row = { id: "a", name: "alpha", activity: o.activity, need: o.need, agent_prompt: o.prompt };
  p.sessions(...(o.row === false ? [] : [row]));
  if (o.term) p.focus(p.pane(p.term("a", "alpha")));
  const term = p.ctx.terminalTabFor("a");
  const pasted = [];
  if (term) {
    term.term.paste = (t) => pasted.push(t);
    term.term.modes = { bracketedPasteMode: o.bracketed };
    term.ws = { readyState: o.open ? 1 : 3 };
  }
  p.run("setFocusedCell = function (c) { setFocusedCellRaw(c); };");
  const log = { copied: [], changes: [], order: [] };
  p.ctx.copyText = (t, done) => { log.copied.push(t); done(true); };
  p.ctx.dockShowTerminal = () => false;
  p.ctx.svHoldEnter = () => log.order.push("hold:" + p.st.focused.length);
  for (const f of ["notesmodel.js", "reviewmodel.js", "editorselbar.js", "reviewbar.js", "pageclean.js", "pagepick.js", "pagebar.js"]) p.run(src(f));
  p.ctx.__o = { sid: () => (o.sid === undefined ? "a" : o.sid), file: "options.html", state: o.state, onChange: (s) => log.changes.push(plain(s)) };
  const bar = p.run("new PageBar(__o)");
  p.ctx.__opts = o.options;
  p.run("var bar__ = null;"); p.ctx.bar__ = bar;
  p.run("bar__.setOptions(__opts)");
  const q = (sel) => bar.el.querySelector(sel);
  const btns = () => bar.el.querySelectorAll(".pg-opt");
  return {
    p, bar, log, pasted, term, row, q, btns,
    act: () => q(".pg-act"), msg: () => q(".pg-msg").textContent, note: q(".pg-note"),
    pick: (n) => btns().find((b) => b.textContent === n).click(),
    write: (t) => { q(".pg-note").value = t; q(".pg-note").oninput(); },
    set: (list) => { p.ctx.__opts = list; p.run("bar__.setOptions(__opts)"); },
    typed: () => p.st.sent.a || [],
  };
}
const off = (r) => r.act().getAttribute("aria-disabled") === "true";

test("a page with nothing to pick has no bar", () => {
  const r = rig({ options: [] });
  assert.equal(r.bar.el.hidden, true);
  r.set(OPTS);
  assert.equal(r.bar.el.hidden, false);
  r.set([]);
  assert.equal(r.bar.el.hidden, true);
});

test("the options are buttons; the bar shows the message as it will be typed", () => {
  const r = rig();
  assert.equal(r.bar.el.getAttribute("role"), "region");
  assert.deepEqual(r.btns().map((b) => b.textContent), ["Tabs", "Sidebar"]);
  assert.equal(r.msg(), "Pick an option or write a note first");
  assert.ok(off(r));
  r.pick("Sidebar");
  assert.deepEqual(r.btns().map((b) => b.getAttribute("aria-pressed")), ["false", "true"]);
  assert.equal(r.msg(), 'In options.html I pick "Sidebar".');
  assert.equal(off(r), false);
  assert.deepEqual(r.log.changes.at(-1).groups[0].on, ["Sidebar"], "the page is told, to mark it");
  r.write("less padding");
  assert.equal(r.msg(), 'In options.html I pick "Sidebar".\nNote: less padding');
  r.p.run("bar__.press(0, 'Tabs')");
  assert.deepEqual(r.btns().map((b) => b.getAttribute("aria-pressed")), ["true", "false"], "a press in the page is the same press");
});

test("several questions are named, each beside its own options", () => {
  const r = rig({ options: [{ q: "Where?", multi: false, names: ["Top"] }, { q: "Which colours?", multi: true, names: ["Red", "Blue"] }] });
  const groups = r.bar.el.querySelectorAll(".pg-q");
  assert.deepEqual(groups.map((g) => g.getAttribute("aria-label")), ["Where?", "Which colours?"]);
  r.pick("Top"); r.pick("Red"); r.pick("Blue");
  assert.equal(r.msg(), 'In options.html: "Where?": "Top". "Which colours?": "Red" and "Blue".');
});

test("Paste types exactly that text, once, and no key; the terminal takes the keyboard and the answer is used up", () => {
  const r = rig();
  r.pick("Tabs"); r.write("ok");
  const want = r.msg();
  assert.equal(r.act().textContent, "Paste to alpha");
  r.act().click();
  assert.deepEqual(r.pasted, [want]);
  assert.deepEqual(r.typed(), []);
  assert.doesNotMatch(want, /[\r]|\n$/);
  assert.deepEqual(r.p.st.toasts, [["Pasted at alpha's prompt — press Enter to send", false]]);
  assert.deepEqual(r.p.st.focused, ["a"]);
  assert.deepEqual(r.log.order, ["hold:0"], "an Enter still held down on the button is not the one that sends");
  assert.equal(r.note.value, "");
  assert.ok(off(r));
  r.act().click();
  assert.equal(r.pasted.length, 1, "a second press has nothing to type");
});

test("a session that works or asks, a closed socket, no terminal: nothing is typed and the bar says why", () => {
  for (const [o, why] of [
    [{ activity: "working", need: "" }, "alpha is working; wait until it finishes"],
    [{ need: "ask" }, "alpha is waiting on you; answer it first"],
    [{ bracketed: false }, "This program does not accept pasted blocks"],
    [{ open: false }, "Not connected"],
    [{ term: false }, "Not connected"],
  ]) {
    const r = rig(o);
    r.pick("Tabs");
    assert.ok(off(r), why);
    assert.equal(r.act().title, why);
    r.act().click();
    assert.deepEqual(r.pasted, []);
    assert.deepEqual(r.typed(), []);
    assert.deepEqual(r.p.st.toasts, [[why, true]]);
    assert.equal(r.msg(), 'In options.html I pick "Tabs".', "the answer waits");
  }
});

test("an answer that was pasted is gone from what was kept of the bar too", () => {
  // Leaving a forced Full mode closes the dock and keeps the bar's state before the paste. Brought back as it was, a second press types it twice.
  const r = rig();
  r.pick("Tabs");
  r.write("smaller");
  const kept = r.p.run("bar__.state");
  r.act().click();
  assert.equal(r.pasted.length, 1);
  assert.deepEqual(plain(kept), { groups: plain(kept.groups).map((g) => ({ ...g, on: [] })), note: "", gone: false });
});

test("the state is read at the press: a session that began to work since the last paint is refused", () => {
  const r = rig();
  r.pick("Tabs");
  assert.equal(off(r), false);
  r.row.activity = "working"; r.row.need = "";
  r.act().click();
  assert.deepEqual(r.pasted, []);
  assert.equal(r.p.st.toasts[0][0], "alpha is working; wait until it finishes");
  r.p.run("pageBarRender()");
  assert.ok(off(r));
});

test("a session that is over, or takes no pasted message, or is not there: Copy", () => {
  for (const o of [{ activity: "done", need: "" }, { activity: "crashed", need: "" }, { prompt: undefined }, { row: false }, { sid: null }]) {
    const r = rig(o);
    assert.equal(r.act().textContent, "Copy");
    r.act().click();
    assert.deepEqual(r.log.copied, []);
    r.pick("Tabs");
    r.act().click();
    assert.deepEqual(r.log.copied, ['In options.html I pick "Tabs".']);
    assert.deepEqual(r.pasted, []);
    assert.deepEqual(r.p.st.toasts.at(-1), ["Copied the message", false]);
  }
});

test("the answer goes to the session the button names, also when the dock moved on before the press", () => {
  let sid = "a";
  const r = rig();
  r.p.ctx.__o.sid = null;
  const p = r.p;
  p.ctx.__s = () => sid;
  p.run("bar__.sid = __s; bar__.refresh()");
  r.pick("Tabs");
  assert.equal(r.act().textContent, "Paste to alpha");
  sid = "b";
  r.act().click();
  assert.equal(r.pasted.length, 1);
});

test("the agent writes the page again: note and pick stay; a pick that is gone is said", () => {
  const r = rig();
  r.pick("Tabs"); r.write("n");
  r.set([{ q: "", multi: false, names: ["Tabs", "Drawer"] }]);
  assert.equal(r.msg(), 'In options.html I pick "Tabs".\nNote: n');
  assert.equal(r.q(".pg-gone").hidden, true);
  r.set([{ q: "", multi: false, names: ["Drawer"] }]);
  assert.equal(r.q(".pg-gone").hidden, false);
  assert.equal(r.q(".pg-gone").textContent, "Your pick is no longer on the page.");
  assert.equal(r.msg(), "In options.html:\nNote: n");
  assert.equal(r.note.value, "n");
  r.pick("Drawer");
  assert.equal(r.q(".pg-gone").hidden, true);
});

test("the keyboard keeps its option when the bar is painted, and the note is not written over", () => {
  const r = rig();
  const b = r.btns()[0];
  r.p.run("bar__.refresh()");
  assert.equal(r.btns()[0], b, "the same button");
  r.set(OPTS);
  assert.equal(r.btns()[0], b, "also when the page came again with the same options");
});

test("what was picked comes back with the bar that takes this one's place", () => {
  const r = rig();
  r.pick("Tabs"); r.write("n");
  const s = rig({ state: plain(r.bar.state) });
  assert.equal(s.msg(), 'In options.html I pick "Tabs".\nNote: n');
  assert.equal(s.note.value, "n");
});

test("the phone shows the terminal first, then the same checks and the paste", () => {
  const r = rig();
  const seen = [];
  r.p.ctx.__show = (sid) => { seen.push(sid + ":" + r.pasted.length); };
  r.p.run("bar__.show = __show");
  r.pick("Tabs");
  r.act().click();
  assert.deepEqual(seen, ["a:0"]);
  assert.equal(r.pasted.length, 1);
  // Refused at the gate: the page stays where it is.
  r.row.activity = "working"; r.row.need = "";
  r.pick("Tabs");
  r.act().click();
  assert.equal(seen.length, 1);
});

test("source pins: the bar has no way of its own to type into a terminal", () => {
  const code = src("pagebar.js").replace(/^\s*\/\/.*$/gm, "").replace(/\s\/\/ .*$/gm, "");
  assert.doesNotMatch(code, /\.paste\(|sendText|sendKey|insertTextAtPrompt|\\r|setTimeout|await |\.then\(|innerHTML|\bclaude\b/i);
  assert.match(code, /pasteAtPrompt\(/);
});
