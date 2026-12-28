"use strict";
// Typing a saved item (savedtype.js): the text lands at the prompt the person sees, as one pasted block, and only the person's own
// Enter sends it. It runs on svrig.js: real panes, real xterm, and the bytes on the socket.
const test = require("node:test");
const assert = require("node:assert");
const { ON, OFF, ALT, block, plain, PROMPT, COMMAND, agent, shell, rig } = require("./svrig.js");

const NOT_READY = "The new shell did not get ready. Copy the command and paste it.";
const AWAY = "You went on working while the shell started, so nothing was typed. Copy the command and paste it.";

// ---- what is typed ----

test("never Enter: a prompt and a command reach the socket as one bracketed block, once, and nothing else", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  assert.strictEqual(r.prompt("a"), true);
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
  assert.strictEqual(r.keyboard(), "a");
  assert.strictEqual(r.p.st.focused.at(-1), "a", "the next key is the person's Enter");
  assert.deepStrictEqual(r.toasts, [{ msg: "\"Review\" is at alpha's prompt. Press Enter to send it.", opt: {} }]);
  const w = r.command("a");
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text), s1: block(COMMAND.text) });
  assert.strictEqual(r.keyboard(), "s1");
  assert.strictEqual(r.p.st.focused.at(-1), "s1");
  assert.strictEqual(r.msgs()[1], "\"Status\" is at shell 1's prompt. Press Enter to run it.");
  assert.deepStrictEqual(r.posts, []);
});

test("what is typed is what was picked, also when the item is changed while the shell starts (D5)", async () => {
  const r = rig({ newShell: () => {} });
  const it = Object.assign({}, COMMAND);
  const w = r.command("a", it);
  await r.pass(300);
  it.text = "rm -rf ~"; it.kind = "prompt";
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
});

test("a command picked on the shell itself goes to that shell, not to the one in front", async () => {
  const r = rig({ shells: [shell("s1", "a"), shell("s2", "a")] });
  assert.strictEqual(await r.command("s1").p, true);
  assert.deepStrictEqual(r.sent(), { s1: block(COMMAND.text) });
  assert.strictEqual(r.ca._shownShell().id, "s1");
});

// ---- the key that picked it ----

test("held Enter: its repeats send nothing; released and pressed again it is the person's", () => {
  const r = rig();
  r.prompt("a");
  for (let i = 0; i < 5; i++) r.event("keydown", { key: "Enter", repeat: true });
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
  assert.ok(r.lis.every((l) => l.capture), "before xterm sees the key");
  r.event("keyup", { key: "Enter" });
  assert.deepStrictEqual(r.lis, [], "no listener is left");
  r.event("keydown", { key: "Enter" });
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) + "\r" });
});

test("held Enter: the rest of the same press (its keypress) is stopped too, and a new press without a keyup passes", () => {
  const r = rig();
  r.p.ctx.svHoldEnter();
  let stopped = 0;
  const press = { key: "Enter", repeat: false, preventDefault() {}, stopImmediatePropagation() { stopped++; } };
  for (const l of r.lis.filter((x) => x.type === "keypress")) l.fn(press);
  assert.strictEqual(stopped, 1);
  r.focusOn(r.ca);
  r.event("keydown", { key: "Enter" });
  assert.deepStrictEqual(r.sent(), { a: "\r" }, "a mouse pick had no Enter to wait for");
  assert.deepStrictEqual(r.lis, []);
});

test("held Enter: other keys pass; the window's blur and 3 s without a repeat end it; two picks leave one set of listeners", async () => {
  const r = rig();
  r.focusOn(r.ca);
  r.p.ctx.svHoldEnter();
  const n = r.lis.length;
  r.p.ctx.svHoldEnter();
  assert.strictEqual(r.lis.length, n);
  r.event("keydown", { key: "x", repeat: true });
  assert.deepStrictEqual(r.sent(), { a: "x" });
  r.event("blur", { target: r.p.ctx.window });
  assert.deepStrictEqual(r.lis, []);
  r.p.ctx.svHoldEnter();
  await r.pass(2900);
  assert.strictEqual(r.lis.length, n);
  await r.pass(200);
  assert.deepStrictEqual(r.lis, []);
});

// The pick is made in a menu or the palette: the keyboard was in `menu`, and goes to a terminal while Enter is down.
function inMenu(r) {
  const el = new r.p.DNode("div");
  r.p.doc.body.appendChild(el);
  r.moveFocus(el);
  return el;
}
const holdEnter = (r, n) => { for (let i = 0; i < (n || 5); i++) r.event("keydown", { key: "Enter", repeat: true }); };

test("held Enter, picked in a menu: the keyboard moving to the agent does not let the repeats send the prompt", () => {
  for (const id of ["a", "b"]) {
    const r = rig();
    inMenu(r);
    assert.strictEqual(r.prompt(id), true);
    inMenu(r); // the menu closes last: its button gets the keyboard, then the terminal again
    r.focusOn(id === "a" ? r.ca : r.cb);
    holdEnter(r);
    assert.deepStrictEqual(r.sent(), { [id]: block(PROMPT.text) });
  }
});

test("held Enter, picked in a menu: a new shell gets no empty lines, and the person is not taken to have gone on working", async () => {
  const r = rig({ newShell: () => {} });
  inMenu(r);
  const w = r.command("a");
  await r.pass(200);
  holdEnter(r);
  r.tab("new1").shows(ON);
  await r.pass(200);
  holdEnter(r);
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
});

test("held Enter, picked in a menu and refused: it does not answer the question of the agent that gets the keyboard back", async () => {
  for (const pick of [(r) => r.prompt("a"), (r) => r.command("a").p]) {
    const r = rig({ a: { activity: "waiting", need: "ask" }, shells: [shell("s1", "a", { need: "ask" })] });
    inMenu(r);
    assert.strictEqual(await pick(r), false);
    r.focusOn(r.ca); // the menu is gone
    holdEnter(r);
    assert.deepStrictEqual(r.sent(), {});
  }
});

test("a second quick Enter that was pressed before the text was there is dropped, with its repeats; one pressed after it sends", () => {
  const r = rig();
  inMenu(r);
  const open = r.p.ctx.openTerminal;
  r.p.ctx.openTerminal = (...a) => { r.clock.now += 400; open(...a); }; // the page is busy
  assert.strictEqual(r.prompt("a"), true);
  const typed = r.clock.now;
  r.event("keyup", { key: "Enter", timeStamp: typed - 350 });
  r.event("keydown", { key: "Enter", timeStamp: typed - 300 });
  holdEnter(r);
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
  r.event("keyup", { key: "Enter" });
  r.event("keydown", { key: "Enter" });
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) + "\r" });
});

test("the same after a refused pick: an Enter pressed before the refusal was on screen answers nothing", () => {
  const r = rig({ a: { activity: "waiting", need: "ask" } });
  inMenu(r);
  r.clock.now += 400;
  assert.strictEqual(r.prompt("a"), false);
  r.focusOn(r.ca);
  r.event("keyup", { key: "Enter", timeStamp: r.clock.now - 200 });
  r.event("keydown", { key: "Enter", timeStamp: r.clock.now - 100 });
  assert.deepStrictEqual(r.sent(), {});
});

test("held Enter: a pick that is refused does not press Enter in the terminal that has the keyboard", async () => {
  for (const pick of [(r) => r.prompt("a"), (r) => r.command("a").p]) {
    const r = rig({ a: { activity: "working" }, shells: [shell("s1", "a", { need: "sso" })] });
    r.focusOn(r.cb);
    assert.strictEqual(await pick(r), false);
    r.event("keydown", { key: "Enter", repeat: true });
    assert.deepStrictEqual(r.sent(), {});
  }
});

test("held Enter for longer than 3 s still sends nothing", async () => {
  const r = rig();
  r.prompt("a");
  for (let i = 0; i < 40; i++) { await r.pass(200); r.event("keydown", { key: "Enter", repeat: true }); }
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
});

test("an Enter pressed while the shell starts is meant for something else: the command is not typed under it", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(1000);
  r.event("keyup", { key: "Enter" });
  r.event("keydown", { key: "Enter" });
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, false);
  assert.deepStrictEqual(r.sent(), { new1: "\r" });
  assert.deepStrictEqual(r.msgs(), [AWAY]);
});

test("held Enter: the command that lands seconds later, in another terminal, is not run by it", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  for (let i = 0; i < 20; i++) { await r.pass(200); r.event("keydown", { key: "Enter", repeat: true }); }
  r.tab("new1").shows(ON);
  for (let i = 0; i < 5; i++) { await r.pass(200); r.event("keydown", { key: "Enter", repeat: true }); }
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
});

// ---- changed between the menu and the click ----

const CHANGED = [
  ["the row is gone", (r) => r.drop("a"), "That session is gone"],
  ["it has ended", (r) => r.set("a", { exited: true, activity: "done" }), "That session is gone"],
  ["it asks for permission", (r) => r.set("a", { activity: "waiting", need: "ask" }), "alpha is waiting on you; answer it first"],
  ["it needs a sign-in", (r) => r.set("a", { need: "sso" }), "alpha needs you first; see its row"],
  ["it is working", (r) => r.set("a", { activity: "working" }), "alpha is working; wait until it finishes"],
  ["the socket is closed", (r) => { r.ta.ws.readyState = 3; }, "Not connected"],
  ["another browser took it over", (r) => { r.ta.ws = null; }, "Not connected"],
  ["old output is still being parsed", (r) => { r.ta.replay.hold = 1; }, "Not connected"],
  ["the program does not take pasted blocks", (r) => r.ta.shows(OFF), "This program does not accept pasted blocks"],
  ["the pane is removed", (r) => { r.p.ctx.__c = r.ca; r.p.run("removeCell(__c)"); }, "Not connected"],
];
for (const [what, change, why] of CHANGED) {
  test("changed between menu and click, " + what + ": nothing is sent to any terminal, the keyboard stays, one toast", () => {
    const r = rig({ shells: [shell("s1", "a")] });
    r.focusOn(r.cb);
    change(r);
    r.quiet();
    assert.strictEqual(r.prompt("a"), false);
    assert.deepStrictEqual(r.sent(), {});
    assert.deepStrictEqual(r.p.st.focused, []);
    assert.strictEqual(r.keyboard(), "b");
    assert.deepStrictEqual(r.toasts, [{ msg: why, opt: { error: true } }]);
  });
}

test("the state is read again right before the paste: what changes while the pane is brought up refuses", () => {
  const r = rig();
  const open = r.p.ctx.openTerminal;
  r.p.ctx.openTerminal = (...a) => { open(...a); r.set("a", { activity: "waiting", need: "ask" }); };
  assert.strictEqual(r.prompt("a"), false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.msgs(), ["alpha is waiting on you; answer it first"]);
});

test("a terminal that comes up as another session's is not typed into", () => {
  const r = rig();
  r.p.run("terminalTabFor = () => __tb;");
  r.p.ctx.__tb = r.tb;
  assert.strictEqual(r.prompt("a"), false);
  assert.deepStrictEqual(r.sent(), {});
});

test("a dialog over the panes: nothing is typed, its Enter is not ours", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  r.dialogs = 1;
  assert.strictEqual(r.prompt("a"), false);
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.msgs(), ["A dialog is open; close it first", "A dialog is open; close it first."]);
});

// ---- kinds ----

test("kinds: a prompt never reaches a shell and a command never an agent, whatever kind the item says", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  const sv = r.p.ctx;
  assert.strictEqual(r.prompt("s1"), false, "a shell takes pasted blocks too");
  assert.strictEqual(r.prompt("s1", Object.assign({}, PROMPT, { kind: "command" })), false);
  assert.strictEqual(r.prompt("a", COMMAND), false);
  assert.strictEqual(await r.command("a", PROMPT).p, false);
  // The one paste, called with a gate that does not go with the item, or on the wrong terminal.
  assert.strictEqual(sv.svPasteNow("a", COMMAND, sv.svPromptGate), false);
  assert.strictEqual(sv.svPasteNow("a", COMMAND, sv.svShellGate), false);
  assert.strictEqual(sv.svPasteNow("s1", PROMPT, sv.svShellGate), false);
  assert.strictEqual(sv.svPasteNow("s1", PROMPT, sv.svPromptGate), false);
  assert.strictEqual(sv.svPasteNow("s1", Object.assign({}, COMMAND, { kind: "constructor" }), sv.svShellGate), false);
  assert.strictEqual(sv.svPasteNow("s1", COMMAND, () => ({ ok: true })), false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.posts, []);
});

test("a command for an agent that can have no shell is refused, with Copy", async () => {
  const r = rig({ a: { app_open: true } });
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.posts, []);
  assert.strictEqual(r.msgs()[0], "alpha does not accept pasted text here.");
});

test("the one paste on its own: it checks the text itself, takes the keyboard there, and drops an Enter that is down", () => {
  const r = rig();
  const sv = r.p.ctx;
  assert.strictEqual(sv.svPasteNow("a", Object.assign({}, PROMPT, { text: HIDDEN["ESC, a paste end"] }), sv.svPromptGate), false);
  assert.deepStrictEqual(r.sent(), {});
  assert.strictEqual(sv.svPasteNow("a", PROMPT, sv.svPromptGate), true);
  assert.strictEqual(r.keyboard(), "a");
  r.event("keydown", { key: "Enter", repeat: true });
  assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
});

// ---- the text ----

const HIDDEN = {
  "ESC, a paste end": "a\x1b[201~b", NUL: "a\x00b", CR: "a\rb", DEL: "a\x7fb", C1: "a\u009bb", VT: "a\vb",
  bidi: "a\u202eb", "zero width": "a\u200bb", BOM: "\ufeffab", tag: "a\u{E0041}b", "unassigned tag": "a\u{E0002}b", "line separator": "a\u2028b",
  "paragraph separator": "a\u2029b", "variation selector": "a\ufe0fb", "a second selector": "\u2764\ufe0f\ufe0f", "selector 17": "a\u{E0100}b",
  "mongolian selector": "a\u180bb", "hangul filler": "a\u3164b", "hangul choseong": "a\u115fb", "halfwidth filler": "a\uffa0b", "grapheme joiner": "a\u034fb",
  "braille blank": "a\u2800b", "unassigned, ignorable": "a\u2065b", "soft hyphen": "a\u00adb", "replacement character": "a\ufffdb", "half a character": "a\ud83db", "a selector on the next line": "\u2764\n\ufe0f",
};
test("the text is checked again: a hidden or damaged character is refused in both kinds, and such a command is not offered as Copy", async () => {
  for (const [what, text] of Object.entries(HIDDEN)) {
    const r = rig({ shells: [shell("s1", "a")] });
    r.quiet();
    assert.strictEqual(r.prompt("a", Object.assign({}, PROMPT, { text })), false, what);
    assert.strictEqual(await r.command("a", Object.assign({}, COMMAND, { text })).p, false, what);
    assert.deepStrictEqual(r.sent(), {}, what);
    assert.deepStrictEqual(r.p.st.focused, [], what);
    assert.strictEqual(r.toasts.length, 2);
    for (const t of r.toasts) { assert.ok(!t.opt.link, what); assert.ok(!t.msg.includes(text), "the text is not shown"); }
  }
});

test("the text: a command is one line of plain spaces; an empty or missing text is refused; what the server accepts is typed as it is", async () => {
  for (const text of ["a\nb", "a\tb", "rm\u00a0-r x", "", "  ", undefined, 7]) {
    const r = rig({ shells: [shell("s1", "a")] });
    assert.strictEqual(await r.command("a", Object.assign({}, COMMAND, { text })).p, false, JSON.stringify(text));
    assert.deepStrictEqual(r.sent(), {});
  }
  for (const text of ["\u2764\ufe0f done", "\u2714\ufe0e ok", "\u{1f6e0}\ufe0f fix", "\u{1f600} \u6f22\u5b57 Ti\u1ebfng Vi\u1ec7t e\u0302"]) {
    const r = rig({ shells: [shell("s1", "a")] });
    assert.strictEqual(r.prompt("a", Object.assign({}, PROMPT, { text: text + "\n\tb\u00a0" })), true, text);
    assert.strictEqual(await r.command("a", Object.assign({}, COMMAND, { text })).p, true, text);
    assert.deepStrictEqual(r.sent(), { a: block(text + "\n\tb\u00a0"), s1: block(text) });
  }
  const r = rig();
  assert.strictEqual(r.p.ctx.svTypePrompt("a", null), false);
  assert.deepStrictEqual(r.sent(), {});
});

// ---- shown first ----

const SHOWN = [
  ["Full mode", (r) => { r.p.full(true); }],
  ["Full mode the window forced", (r) => { r.p.full(true); r.p.drawer.dataset.forced = "1"; }],
  ["the pane's Activity view", (r) => { r.ca.setView("activity"); }],
  ["another pane maximized", (r) => { r.p.maximize(r.cb); }],
  ["a background tab", (r) => { r.rows.push(agent("c", "gamma")); r.ca.addTab(r.p.term("c", "gamma")); }],
  ["behind a file tab", (r) => { r.ca.addTab(r.p.viewer("/w/f.go")); }],
  ["its half hidden by the shell", (r) => { r.p.ctx.__c = r.ca; r.p.run("toggleHalf(__c, 'shell')"); }],
  ["a page open", (r) => { r.p.openPage("audit-page"); r.p.run("closePageNow = function () { pageNow = null; }"); }],
];
for (const [what, hide] of SHOWN) {
  test("shown first, " + what + ": the prompt is brought on screen, then typed", () => {
    const r = rig({ shells: [shell("s1", "a")] });
    r.ca.hideDock(); r.ca.activateShell("s1");
    r.focusOn(r.cb);
    hide(r);
    assert.strictEqual(r.p.decide(r.ta).ok, false, "hidden before");
    assert.strictEqual(r.prompt("a"), true);
    assert.strictEqual(r.p.decide(r.ta).ok, true, "on screen after");
    assert.deepStrictEqual(r.sent(), { a: block(PROMPT.text) });
    assert.strictEqual(r.keyboard(), "a");
  });
}
for (const [what, hide] of [
  ["a hidden dock", (r) => { r.ca.hideDock(); }],
  ["its half hidden by the agent", (r) => { r.p.ctx.__c = r.ca; r.p.run("toggleHalf(__c, 'agent')"); }],
  ["Full mode", (r) => { r.p.full(true); }],
  ["another pane maximized", (r) => { r.p.maximize(r.cb); }],
  ["its agent a background tab", (r) => { r.rows.push(agent("c", "gamma")); r.ca.addTab(r.p.term("c", "gamma")); }],
]) {
  test("shown first, a shell behind " + what + ": it is brought on screen, then the command is typed", async () => {
    const r = rig({ shells: [shell("s1", "a")] });
    hide(r);
    assert.strictEqual(r.p.decide(r.tab("s1")).ok, false, "hidden before");
    assert.strictEqual(await r.command("a").p, true);
    assert.deepStrictEqual(r.sent(), { s1: block(COMMAND.text) });
    assert.deepStrictEqual(r.posts, []);
    assert.strictEqual(r.keyboard(), "s1");
  });
}

test("a page that asks about unsaved edits: Keep editing types nothing, Discard types once the page is shut, and only if it still may", async () => {
  for (const [answer, change, sent] of [[false, null, {}], [true, null, { a: block(PROMPT.text) }], [true, (r) => r.set("a", { need: "ask" }), {}]]) {
    const r = rig();
    r.p.openPage("settings-modal");
    r.p.run("closePageNow = function () { pageNow = null; }");
    let say;
    r.p.ctx.__hook = () => new Promise((res) => { say = res; });
    r.p.run("pageLeaveHook = __hook;");
    assert.strictEqual(r.prompt("a"), false, "not yet");
    if (change) change(r);
    say(answer);
    await r.pass(0);
    assert.deepStrictEqual(r.sent(), sent);
  }
});

test("a page is not asked to close for an item that may not be typed", () => {
  const r = rig({ a: { activity: "working" } });
  r.p.openPage("settings-modal");
  r.p.run("pageLeaveHook = () => { throw new Error('asked'); };");
  assert.strictEqual(r.prompt("a"), false);
  assert.deepStrictEqual(r.msgs(), ["alpha is working; wait until it finishes"]);
});

test("Full mode the window forced, with an unsaved edit: Save first, nothing typed, nothing closed", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  r.unsaved = true;
  r.p.full(true); r.p.drawer.dataset.forced = "1";
  assert.strictEqual(r.prompt("a"), false);
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.strictEqual(r.p.drawer.hidden, false);
  assert.match(r.msgs()[0], /^Save first/);
  assert.match(r.msgs()[1], /^Save first/);
});

test("the browser tab in the background: nothing is typed", () => {
  const r = rig();
  r.p.doc.hidden = true;
  assert.strictEqual(r.prompt("a"), false);
  assert.deepStrictEqual(r.sent(), {});
});

// ---- a shell in use ----

for (const [what, make, why] of [
  ["a program runs (y/n)", (r) => r.tab("s1").shows(OFF), "shell 1 is running something; wait for its prompt."],
  ["vim, or an agent started by hand", (r) => r.tab("s1").shows(ALT), "shell 1 is running something; wait for its prompt."],
  ["it needs a sign-in", (r) => r.set("s1", { need: "sso" }), "shell 1 needs you first; see its row."],
  ["its socket is closed", (r) => { r.tab("s1").ws.readyState = 3; }, "Not connected."],
]) {
  test("shell in use, " + what + ": refused with Copy; no second shell, nothing moves", async () => {
    const r = rig({ shells: [shell("s1", "a")] });
    r.focusOn(r.cb);
    make(r);
    r.quiet();
    assert.strictEqual(await r.command("a").p, false);
    assert.deepStrictEqual(r.sent(), {});
    assert.deepStrictEqual(r.posts, []);
    assert.deepStrictEqual(r.p.st.focused, []);
    assert.deepStrictEqual(r.msgs(), [why]);
    const { link } = r.toasts[0].opt;
    assert.strictEqual(link.label, "Copy");
    assert.ok(!r.toasts[0].msg.includes(COMMAND.text), "the toast does not show the command");
    link.run();
    assert.deepStrictEqual(r.copied, [COMMAND.text]);
  });
}

test("a running shell that is on no pane is shown, and typed into once its old output is parsed", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  r.ca.removeShell("s1", true);
  assert.strictEqual(r.tab("s1"), null);
  const wire = r.p.ctx.__wire;
  r.p.ctx.__wire = (t) => { wire(t); t.replay.hold = 2; };
  const w = r.command("a");
  await r.pass(500);
  assert.deepStrictEqual(r.sent(), {});
  r.tab("s1").replay.hold = 0;
  await r.pass(100);
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { s1: block(COMMAND.text) });
  assert.deepStrictEqual(r.posts, []);
});

test("a running shell that another window shows is not taken over", async () => {
  const r = rig({ shells: [shell("s1", "a", { attached: true })] });
  r.ca.removeShell("s1", true);
  assert.strictEqual(await r.command("a").p, false);
  assert.strictEqual(r.tab("s1"), null);
  assert.deepStrictEqual(r.msgs(), ["shell 1 is open in another window."]);
});

test("of two shells, the one its agent's pane shows gets the command, not the one that was in front in another pane", async () => {
  const r = rig({ shells: [shell("s2", "a"), shell("s1", "a")] });
  r.ca.removeShell("s2", true);
  r.p.run('shellDockPut("a", Object.assign({}, shellDockOf("a"), { ids: ["s2", "s1"], active: "s2" }))');
  assert.strictEqual(r.ca.dock.active, "s1", "the one the person sees");
  assert.strictEqual(await r.command("a").p, true);
  assert.deepStrictEqual(r.sent(), { s1: block(COMMAND.text) });
  assert.strictEqual(r.tab("s2"), null);
});

test("a shell that never turned bracketed paste on (dash, macOS's bash 3.2) or whose prompt this page has not seen: it says what to do and does not call it busy", async () => {
  const r = rig({ shells: [shell("s1", "a", { plain: true })] });
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.msgs(), ["shell 1 has not shown a prompt that takes pasted text; press Enter in it and pick again."]);
  assert.strictEqual(r.toasts[0].opt.link.label, "Copy");
});

// ---- a new shell ----

test("new shell: ready after 300 ms, docked under its own agent, typed once", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(300);
  assert.strictEqual(w.done, false);
  assert.deepStrictEqual(r.sent(), {});
  r.tab("new1").shows(ON);
  await r.pass(100);
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.posts, ["/api/sessions/a/shell"]);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
  assert.strictEqual(r.ca._shownShell().id, "new1");
  assert.strictEqual(r.keyboard(), "new1");
  assert.deepStrictEqual(r.msgs(), ["\"Status\" is at shell 1's prompt. Press Enter to run it."]);
  await r.pass(10000);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
  assert.deepStrictEqual(r.lis, [], "no listener is left");
  assert.deepStrictEqual(r.clock.timers, [], "no timer is left");
});

test("new shell for an agent behind another tab of its pane: it opens beside that agent, not beside the one in front", async () => {
  const r = rig();
  r.rows.push(agent("c", "gamma"));
  r.ca.addTab(r.p.term("c", "gamma"));
  assert.strictEqual(await (async () => { const w = r.command("a"); await r.pass(100); return w.p; })(), true);
  assert.deepStrictEqual(r.posts, ["/api/sessions/a/shell"]);
});

test("new shell that is not this agent's (its tab was changed, or it ended): nothing is typed", async () => {
  for (const answer of [{ parent_id: "b" }, { parent_id: "" }]) {
    const r = rig({ answer });
    const w = r.command("a");
    await r.pass(6000);
    assert.strictEqual(await w.p, false);
    assert.deepStrictEqual(r.sent(), {});
    assert.strictEqual(r.msgs().at(-1), NOT_READY);
  }
});

for (const [what, o, during] of [
  ["never lists", { neverLists: true }],
  ["never turns bracketed paste on", { newShell: () => {} }],
  ["starts in a program", { newShell: (t) => t.shows(ON + ALT) }],
  ["ends while waiting", { newShell: () => {} }, async (r) => { await r.pass(1000); r.set("new1", { exited: true }); }],
]) {
  test("new shell that " + what + ": Copy, nothing typed, not later either", async () => {
    const r = rig(o);
    const w = r.command("a");
    if (during) await during(r);
    else { await r.pass(4900); assert.strictEqual(w.done, false); }
    await r.pass(200);
    assert.strictEqual(await w.p, false);
    assert.deepStrictEqual(r.msgs(), [NOT_READY]);
    r.toasts[0].opt.link.run();
    assert.deepStrictEqual(r.copied, [COMMAND.text]);
    if (r.tab("new1")) r.tab("new1").shows("\x1b[?1049l" + ON);
    await r.pass(10000);
    assert.deepStrictEqual(r.sent(), {});
    assert.deepStrictEqual(r.lis, []);
  });
}

test("new shell: the person goes to another pane while it gets ready: nothing is typed and the keyboard stays there", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(1000);
  r.press(r.cb);
  r.quiet();
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.p.st.focused, []);
  assert.strictEqual(r.keyboard(), "b");
  assert.deepStrictEqual(r.msgs(), [AWAY]);
  assert.strictEqual(r.toasts[0].opt.link.label, "Copy");
});

test("new shell: the keyboard goes to another terminal by itself (no key, no press): nothing is typed", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(500);
  r.focusOn(r.cb);
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.strictEqual(r.keyboard(), "b");
});

test("new shell: the person types to another agent before it is even docked: they keep the keyboard, their Enter runs nothing", async () => {
  let go;
  const r = rig({ post: () => new Promise((res) => { go = res; }) });
  const w = r.command("a");
  await r.pass(500);
  r.press(r.cb);
  r.event("keydown", { key: "x" });
  await r.pass(100);
  go();
  await r.pass(300);
  assert.strictEqual(await w.p, false);
  assert.strictEqual(r.keyboard(), "b");
  assert.strictEqual(r.p.doc.activeElement, r.tb.el);
  r.event("keydown", { key: "Enter" });
  assert.deepStrictEqual(r.sent(), { b: "x\r" });
  assert.deepStrictEqual(r.msgs(), [AWAY]);
});

test("new shell: the person types in a field, or in the new shell itself, while it starts: nothing is typed into their text", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(300);
  r.event("keydown", { key: "l" });
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, false);
  assert.deepStrictEqual(r.sent(), { new1: "l" });

  let go;
  const q = rig({ post: () => new Promise((res) => { go = res; }) });
  const v = q.command("a");
  await q.pass(500);
  const field = new q.p.DNode("input");
  field.focus = () => q.moveFocus(field);
  q.p.doc.body.appendChild(field);
  q.event("pointerdown", { target: field });
  field.focus();
  await q.pass(100);
  go();
  await q.pass(300);
  assert.strictEqual(await v.p, false);
  assert.strictEqual(q.p.doc.activeElement, field, "the field has the keyboard again");
  assert.deepStrictEqual(q.sent(), {});
});

test("new shell: text that comes in without a key (dictation, an input method) while it starts counts as going on", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  await r.pass(300);
  r.event("input", {});
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.msgs(), [AWAY]);
});

test("new shell: the window is made as narrow as a phone's meanwhile: nothing is typed, and it says so", async () => {
  for (const at of ["before the shell is there", "after"]) {
    let go = () => {};
    const r = rig({ newShell: () => {}, post: at === "after" ? null : () => new Promise((res) => { go = res; }) });
    const w = r.command("a");
    await r.pass(300);
    r.p.phone("terminal");
    go();
    await r.pass(100);
    if (r.tab("new1")) r.tab("new1").shows(ON);
    await r.pass(300);
    assert.strictEqual(await w.p, false, at);
    assert.deepStrictEqual(r.sent(), {});
    assert.deepStrictEqual(r.msgs(), ["The window is too narrow now, so nothing was typed. Copy the command and paste it."], at);
    assert.strictEqual(r.toasts[0].opt.link.label, "Copy");
  }
});

test("new shell: a press on the new shell, a modifier key, and a pick's own held Enter do not count as going elsewhere", async () => {
  const r = rig({ newShell: () => {} });
  const w = r.command("a");
  r.event("keydown", { key: "Enter", repeat: true });
  await r.pass(300);
  r.event("pointerdown", { target: r.tab("new1").el });
  r.event("keydown", { key: "Shift" });
  r.p.st.sent = {};
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await w.p, true);
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
});

test("new shell: the server refuses the start: nothing is typed, the command is offered as Copy", async () => {
  const r = rig({ post: () => { throw new Error("no shell profile"); } });
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.sent(), {});
  assert.strictEqual(r.toasts[0].msg, "Shell failed: no shell profile");
  assert.strictEqual(r.toasts[1].msg, NOT_READY);
  assert.strictEqual(r.toasts[1].opt.link.label, "Copy");
  // The next pick is not held up.
  assert.strictEqual(r.p.run("typeof svShellPending"), "boolean");
  assert.strictEqual(r.p.run("svShellPending"), false);
});

test("two picks start one shell; the second says so", async () => {
  const r = rig({ newShell: () => {} });
  const one = r.command("a");
  const two = r.command("b");
  assert.strictEqual(await two.p, false);
  await r.pass(200);
  r.tab("new1").shows(ON);
  await r.pass(200);
  assert.strictEqual(await one.p, true);
  assert.deepStrictEqual(r.posts, ["/api/sessions/a/shell"]);
  assert.strictEqual(r.msgs()[0], "A shell is starting");
  assert.deepStrictEqual(r.sent(), { new1: block(COMMAND.text) });
});

test("+ Shell pressed in that pane a moment ago: a pick does not start another", async () => {
  const r = rig({ post: () => new Promise(() => {}) });
  r.p.ctx.__c = r.ca;
  r.p.run("spawnShellIn(__c, 'dock')");
  await r.pass(10);
  assert.strictEqual(await r.command("a").p, false);
  assert.deepStrictEqual(r.msgs(), ["A shell is starting"]);
  assert.strictEqual(r.posts.length, 1);
});

test("no shell template, or a session open in no pane: Copy, and nothing is started", async () => {
  const r = rig();
  r.p.ctx.window.shellProfile = "";
  assert.strictEqual(await r.command("a").p, false);
  r.rows.push(agent("z", "zulu")); r.p.ctx.lastSessions = r.rows.slice();
  assert.strictEqual(await r.command("z").p, false);
  assert.deepStrictEqual(r.msgs(), ["There is no shell template, so no shell can be opened.", "zulu is not open in a pane; open it first."]);
  assert.ok(r.toasts.every((t) => t.opt.link.label === "Copy"));
  assert.deepStrictEqual(r.posts, []);
});

// ---- after the paste ----

test("the agent asks something in the 5 s after a prompt was typed: the toast says to read it first", async () => {
  const r = rig();
  r.prompt("a");
  await r.pass(3000);
  assert.strictEqual(r.toasts.length, 1);
  r.set("a", { activity: "waiting", need: "ask" });
  await r.pass(500);
  assert.deepStrictEqual(r.toasts[1], { msg: "alpha is asking something. Read it before you press Enter.", opt: { warn: true }, instead: 1 });
  await r.pass(10000);
  assert.strictEqual(r.toasts.length, 2);
  assert.deepStrictEqual(r.clock.timers, []);
});

test("a wait that is only CuliBox's guess from silence still says to read first", async () => {
  const r = rig();
  r.prompt("a");
  r.set("a", { activity: "waiting", activity_source: "pty" });
  await r.pass(500);
  assert.strictEqual(r.toasts[1].msg, "alpha is asking something. Read it before you press Enter.");
});

test("a finished turn, an agent at its prompt with no turn yet, a question after 5 s, and a session that ended leave the toast alone", async () => {
  for (const [ms, over] of [[1000, { activity: "waiting", need: "turn" }], [1000, { activity: "waiting", activity_source: "agent" }], [5600, { need: "ask" }], [1000, { exited: true, activity: "done" }]]) {
    const r = rig();
    r.prompt("a");
    await r.pass(ms);
    r.set("a", over);
    await r.pass(10000);
    assert.strictEqual(r.toasts.length, 1, JSON.stringify(over));
    assert.deepStrictEqual(r.clock.timers, []);
  }
});

test("prompts to two agents are both watched; so are two toasts for one agent", async () => {
  const r = rig();
  r.prompt("a");
  r.prompt("b");
  await r.pass(1000);
  r.set("a", { need: "ask" });
  r.set("b", { need: "ask" });
  await r.pass(500);
  assert.deepStrictEqual(r.toasts.slice(2).map((t) => [t.instead, t.msg]), [
    [1, "alpha is asking something. Read it before you press Enter."],
    [2, "beta is asking something. Read it before you press Enter."]]);
  const q = rig();
  q.prompt("a");
  q.prompt("a");
  q.set("a", { need: "ask" });
  await q.pass(500);
  assert.deepStrictEqual(q.toasts.slice(2).map((t) => t.instead), [1, 2], "neither goes on saying to press Enter");
});

test("the watch ends with its session: gone from the list, or ended while it was asking", async () => {
  for (const end of [(r) => r.drop("a"), (r) => r.set("a", { exited: true, need: "ask", activity: "waiting" })]) {
    const r = rig();
    r.prompt("a");
    await r.pass(500);
    end(r);
    await r.pass(4000);
    assert.deepStrictEqual(r.clock.timers, []);
    assert.strictEqual(r.toasts.length, 1);
  }
});

// ---- the phone ----

test("a phone width types nothing and starts nothing", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  r.p.phone("terminal");
  const sv = r.p.ctx;
  assert.strictEqual(r.prompt("a"), false);
  assert.strictEqual(await r.command("a").p, false);
  assert.strictEqual(await r.command("b").p, false);
  assert.strictEqual(sv.svPasteNow("b", PROMPT, sv.svPromptGate), false);
  assert.deepStrictEqual(r.sent(), {});
  assert.deepStrictEqual(r.posts, []);
});

test("a pick takes the refusal of the one before it off the screen; what was typed stays said", async () => {
  const r = rig({ shells: [shell("s1", "a")] });
  const up = () => r.toasts.filter((t) => !t.gone).map((t) => t.msg);
  r.tab("s1").shows(OFF);
  await r.command("a").p;
  assert.deepStrictEqual(up(), ["shell 1 is running something; wait for its prompt."]);
  r.tab("s1").shows(ON);
  await r.command("a").p;
  assert.deepStrictEqual(up(), ["\"" + COMMAND.name + "\" is at shell 1's prompt. Press Enter to run it."]);
  r.set("a", { activity: "waiting", need: "ask" });
  r.prompt("a");
  r.prompt("a");
  assert.strictEqual(up().length, 2, "one line for what is typed, one for the last refusal: " + up());
});
