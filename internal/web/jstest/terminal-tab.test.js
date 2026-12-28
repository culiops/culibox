"use strict";
const test = require("node:test");
const assert = require("node:assert");
// classifyTermPath normalises through fsops.js's global, as in the browser.
global.normalizePath = require("../static/fsops.js").normalizePath;
const { isBrokenMouseReport, hasSize, resolveTermPath, classifyTermPath, termKeyAction, termTheme } = require("../static/terminal-tab.js");

test("an SGR mouse report with NaN coordinates is dropped", () => {
  assert.strictEqual(isBrokenMouseReport("\x1b[<0;NaN;NaNm"), true);
  assert.strictEqual(isBrokenMouseReport("\x1b[<0;NaN;NaNM"), true);
  assert.strictEqual(isBrokenMouseReport("\x1b[<32;NaN;5M"), true);
});

test("a well-formed mouse report is left alone", () => {
  assert.strictEqual(isBrokenMouseReport("\x1b[<0;11;2M"), false);
  assert.strictEqual(isBrokenMouseReport("\x1b[<0;11;2m"), false);
  assert.strictEqual(isBrokenMouseReport("\x1b[<64;138;40M"), false);
});

// Typing N, a, N reaches onData as three one-character chunks, so real input
// cannot be mistaken for a broken report — but pin it anyway.
test("typed text is never treated as a mouse report", () => {
  for (const s of ["N", "a", "NaN", "NaN;NaNm", "echo NaN", ""]) {
    assert.strictEqual(isBrokenMouseReport(s), false, s);
  }
});

test("another escape sequence carrying NaN is not touched", () => {
  assert.strictEqual(isBrokenMouseReport("\x1b[NaN;NaNH"), false); // not a CSI < report
});

test("non-strings never match", () => {
  assert.strictEqual(isBrokenMouseReport(null), false);
  assert.strictEqual(isBrokenMouseReport(undefined), false);
});

test("hasSize is true only for positive width AND height", () => {
  assert.strictEqual(hasSize(100, 40), true);
});

test("hasSize is false when either dimension is zero or negative", () => {
  assert.strictEqual(hasSize(0, 40), false);
  assert.strictEqual(hasSize(100, 0), false);
  assert.strictEqual(hasSize(0, 0), false);
  assert.strictEqual(hasSize(-5, 40), false);
  assert.strictEqual(hasSize(100, -1), false);
});

// --- touch scrolling -------------------------------------------------------
// xterm.js ships no touch handling, and its scroller (.xterm-scrollable-element)
// is a synthetic one: MEASURED on a live session, the element under a finger in
// the middle of the terminal is .xterm-link-layer and NOTHING in its ancestor
// chain is a scrollable box. So a drag has nothing to scroll and the terminal is
// frozen on a phone. These cover the gesture that replaces it.
const { cellHeightOf, touchScrollStep, installTouchScroll, emitWheel } =
  require("../static/terminal-tab.js");

function fakeEl() {
  const ls = {};
  return {
    addEventListener(type, fn) { (ls[type] = ls[type] || []).push(fn); },
    removeEventListener(type, fn) { ls[type] = (ls[type] || []).filter((f) => f !== fn); },
    fire(type, e) { for (const fn of (ls[type] || []).slice()) fn(e); return e; },
    count(type) { return (ls[type] || []).length; },
  };
}
function fakeTerm() {
  return { rows: 24, scrolled: [], scrollLines(n) { this.scrolled.push(n); } };
}
function touches(...ys) { return ys.map((y, i) => ({ identifier: i + 1, clientX: 0, clientY: y })); }
function tev(list) {
  return { touches: list, changedTouches: list, cancelable: true, prevented: false,
           preventDefault() { this.prevented = true; } };
}
// drag runs a whole gesture: down at ys[0], move through the rest, then up.
function drag(el, ys) {
  const evs = [];
  evs.push(el.fire("touchstart", tev(touches(ys[0]))));
  for (const y of ys.slice(1)) evs.push(el.fire("touchmove", tev(touches(y))));
  evs.push(el.fire("touchend", tev([])));
  return evs;
}

test("cellHeightOf divides the screen box by its rows", () => {
  assert.strictEqual(cellHeightOf(340, 20), 17);
});

test("cellHeightOf is 0 when either measurement is missing", () => {
  for (const [px, rows] of [[0, 20], [340, 0], [-5, 20], [340, -1], [NaN, 20]]) {
    assert.strictEqual(cellHeightOf(px, rows), 0, px + "/" + rows);
  }
});

// A finger moving DOWN drags the content down, which means going BACK through
// history — the sign xterm's scrollLines() wants for that is negative.
test("dragging down scrolls back through history, and keeps the remainder", () => {
  assert.deepEqual(touchScrollStep(40, 17), { lines: -2, rest: 6 });
});

test("dragging up scrolls forward", () => {
  assert.deepEqual(touchScrollStep(-40, 17), { lines: 2, rest: -6 });
});

test("a drag shorter than one line scrolls nothing and carries the whole distance", () => {
  assert.deepEqual(touchScrollStep(10, 17), { lines: 0, rest: 10 });
});

test("an unknown cell height scrolls nothing", () => {
  assert.deepEqual(touchScrollStep(40, 0), { lines: 0, rest: 40 });
});

test("a one-finger drag scrolls the buffer and takes the gesture from the browser", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 17 });
  const evs = drag(el, [300, 290, 270, 240]);
  assert.deepEqual(term.scrolled, [1, 2]); // 10px is under a line; 30 and 60 are not
  assert.ok(evs.slice(1, -1).some((e) => e.prevented), "the move must be preventDefault'd");
});

// A tap is how you focus the terminal and raise the keyboard. It must reach the
// browser untouched.
test("a tap is not a scroll and is never preventDefault'd", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 17 });
  const evs = drag(el, [300, 302, 301]);
  assert.deepEqual(term.scrolled, []);
  assert.ok(!evs.some((e) => e.prevented));
});

test("two fingers are left alone so pinch-zoom still works", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 17 });
  el.fire("touchstart", tev(touches(300, 400)));
  const e = el.fire("touchmove", tev(touches(240, 460)));
  assert.deepEqual(term.scrolled, []);
  assert.ok(!e.prevented);
});

// Without a reset the next touchstart would measure against the last gesture's
// position and jump the buffer by the distance between two taps.
test("each gesture starts from its own finger position", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 17 });
  drag(el, [300, 240]);
  term.scrolled.length = 0;
  drag(el, [600, 602]); // a tap far from where the last drag ended
  assert.deepEqual(term.scrolled, []);
});

test("a cancelled touch ends the gesture", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 17 });
  el.fire("touchstart", tev(touches(300)));
  el.fire("touchcancel", tev([]));
  const e = el.fire("touchmove", tev(touches(200)));
  assert.deepEqual(term.scrolled, []);
  assert.ok(!e.prevented);
});

// Nothing can be scrolled without a cell height, so swallowing the gesture would
// only break the page's own behaviour for no gain.
test("an unmeasurable terminal leaves the gesture to the browser", () => {
  const el = fakeEl(), term = fakeTerm();
  installTouchScroll(term, el, { cellHeight: () => 0 });
  const evs = drag(el, [300, 240, 200]);
  assert.deepEqual(term.scrolled, []);
  assert.ok(!evs.some((e) => e.prevented));
});

test("dispose removes every listener it added", () => {
  const el = fakeEl(), term = fakeTerm();
  const dispose = installTouchScroll(term, el, { cellHeight: () => 17 });
  dispose();
  for (const t of ["touchstart", "touchmove", "touchend", "touchcancel"]) {
    assert.strictEqual(el.count(t), 0, t);
  }
});

// clientHeight forces a layout flush, and touchmove fires at frame rate on a
// phone. The line height cannot change mid-gesture, so measure it once.
test("the line height is measured once per gesture, not on every move", () => {
  const el = fakeEl(), term = fakeTerm();
  let calls = 0;
  installTouchScroll(term, el, { cellHeight: () => { calls++; return 17; } });
  drag(el, [300, 280, 260, 240, 220]);
  assert.strictEqual(calls, 1);
  drag(el, [300, 240]);
  assert.strictEqual(calls, 2, "a new gesture measures again — the pane may have been resized");
});

// --- apps that own the mouse ----------------------------------------------
// MEASURED on a live claude session: buffer.type === "alternate", length ===
// rows (zero scrollback), modes.mouseTrackingMode === "any". scrollLines() has
// nothing to scroll there. The wheel works because xterm turns it into
// ESC[<64;x;yM and the APP scrolls itself — verified: 6 notches moved claude's
// transcript from line 172 to 165. A finger has to do the same.
function trackingTerm() {
  const t = fakeTerm();
  t.modes = { mouseTrackingMode: "any" };
  return t;
}

test("a mouse-tracking app is sent wheel notches instead of a buffer scroll", () => {
  const el = fakeEl(), term = trackingTerm(), wheels = [];
  installTouchScroll(term, el, { cellHeight: () => 17, wheel: (lines) => wheels.push(lines) });
  drag(el, [300, 360]); // 60px down = 3 lines back
  assert.deepEqual(wheels, [-3]);
  assert.deepEqual(term.scrolled, [], "the alternate buffer has nothing to scroll");
});

test("a terminal whose app ignores the mouse still scrolls its own buffer", () => {
  const el = fakeEl(), term = fakeTerm(), wheels = [];
  term.modes = { mouseTrackingMode: "none" };
  installTouchScroll(term, el, { cellHeight: () => 17, wheel: (lines) => wheels.push(lines) });
  drag(el, [300, 360]);
  assert.deepEqual(term.scrolled, [-3]);
  assert.deepEqual(wheels, []);
});

test("wheel notches carry the drag direction", () => {
  const el = fakeEl(), term = trackingTerm(), wheels = [];
  installTouchScroll(term, el, { cellHeight: () => 17, wheel: (lines) => wheels.push(lines) });
  drag(el, [300, 240]); // dragging up = forward
  assert.deepEqual(wheels, [3]);
});

// node has no WheelEvent; emitWheel builds real ones in the browser. The shim
// only has to carry deltaY — what is under test is the count and the direction.
if (typeof globalThis.WheelEvent !== "function") {
  globalThis.WheelEvent = class WheelEvent { constructor(type, init) { Object.assign(this, { type }, init); } };
}

test("emitWheel sends one notch per line, in the drag's direction", () => {
  const sent = [];
  const term = { element: { querySelector: () => ({ dispatchEvent: (e) => sent.push(e.deltaY) }) } };
  emitWheel(term, -3, 10, 20);
  assert.deepEqual(sent, [-120, -120, -120]);
  sent.length = 0;
  emitWheel(term, 2, 10, 20);
  assert.deepEqual(sent, [120, 120]);
});

// A single touchmove reporting a huge jump (a fling, or a coalesced event) must
// not turn into a hundred escape sequences on the wire at once.
test("emitWheel caps the notches one move can produce", () => {
  const sent = [];
  const term = { element: { querySelector: () => ({ dispatchEvent: (e) => sent.push(e.deltaY) }) } };
  emitWheel(term, -500, 0, 0);
  assert.strictEqual(sent.length, 20);
});

// --- mobile: latched ctrl ---------------------------------------------------
// The DOM/WS wiring (onData's latch branch) is smoke-tested on DEV; this pins
// the intended byte so a future edit to ctrlByte can't silently change what a
// latched key sends without a test noticing.
test("latched-ctrl transform matches what onData will send", () => {
  const mt = require("../static/mobileterm.js");
  // The onData latch sends ctrlByte(d) for a 1-char payload, else the char as-is.
  assert.equal(mt.ctrlByte("c"), "\x03"); // ^C via keyboard while armed
  assert.equal(mt.ctrlByte("d"), "\x04"); // ^D
  assert.equal(mt.ctrlByte("5"), "");     // digit -> sent literally, not a byte
});

// --- mobile: swipe gesture math ---------------------------------------------
// installSwipe (below) is built entirely on these two pure helpers; pinning
// the math here, beside the touch-scroll tests it shares a gesture with,
// keeps the axis-lock and threshold behavior visible from this file too.
test("swipe gesture: horizontal past slop + past threshold picks prev/next", () => {
  const mt = require("../static/mobileterm.js");
  assert.equal(mt.gestureAxis(30, 6, 8), "horizontal"); // committed to swipe
  assert.equal(mt.gestureAxis(6, 30, 8), "vertical");   // committed to scroll
  assert.equal(mt.swipeIntent(-70, 50), "next");        // dragged left
  assert.equal(mt.swipeIntent(70, 50), "prev");
  assert.equal(mt.swipeIntent(-30, 50), null);          // not far enough -> no switch
});

// A Claude session that entered a worktree prints paths relative to the
// worktree, while its spawn cwd is still the main checkout. Joining onto the
// spawn cwd 404s a worktree-only file and silently opens the MAIN copy of one
// that exists in both.
test("a relative path resolves against the agent's live cwd when known", () => {
  assert.strictEqual(resolveTermPath("docs/a.md", "/r", "/r/.claude/worktrees/wt", "/h"), "/r/.claude/worktrees/wt/docs/a.md");
  assert.strictEqual(resolveTermPath("./docs/a.md", "/r", "/r/wt/", "/h"), "/r/wt/docs/a.md");
});

test("a relative path falls back to the spawn cwd without a live cwd", () => {
  assert.strictEqual(resolveTermPath("docs/a.md", "/r/", "", "/h"), "/r/docs/a.md");
  assert.strictEqual(resolveTermPath("docs/a.md", "", "", "/h"), "docs/a.md");
});

test("absolute and home paths ignore both cwds", () => {
  assert.strictEqual(resolveTermPath("/etc/x", "/r", "/r/wt", "/h"), "/etc/x");
  assert.strictEqual(resolveTermPath("~/x.md", "/r", "/r/wt", "/h"), "/h/x.md");
  assert.strictEqual(resolveTermPath("~/x.md", "/r", "/r/wt", ""), "~/x.md");
});

// classifyTermPath: where a clicked path lives for this session. A boxed
// session's `~` and /tmp are the BOX's, not the host's.
test("classifyTermPath: host session unchanged", () => {
  assert.deepStrictEqual(classifyTermPath("~/a.md", "/r", "", "/h", false), { kind: "host", path: "/h/a.md" });
  assert.deepStrictEqual(classifyTermPath("/tmp/playwright-mcp/p.png", "/r", "", "/h", false), { kind: "host", path: "/tmp/playwright-mcp/p.png" });
});

test("classifyTermPath: boxed, ~ is the box home", () => {
  assert.deepStrictEqual(classifyTermPath("~/a.md", "/r", "", "/h", true), { kind: "boxonly", path: "/home/agent/a.md" });
});

test("classifyTermPath: boxed, absolute out-dir path", () => {
  assert.deepStrictEqual(classifyTermPath("/tmp/playwright-mcp/page-1.png", "/r", "", "/h", true), { kind: "box", path: "/tmp/playwright-mcp/page-1.png" });
});

test("classifyTermPath: boxed, ../ prefix maps to the out dir at any depth", () => {
  const want = { kind: "box", path: "/tmp/playwright-mcp/p.png" };
  assert.deepStrictEqual(classifyTermPath("../../tmp/playwright-mcp/p.png", "/r", "/r/.claude/worktrees/w", "/h", true), want);
  assert.deepStrictEqual(classifyTermPath("../../../../../../tmp/playwright-mcp/p.png", "/r", "/r/.claude/worktrees/w", "/h", true), want);
});

test("classifyTermPath: boxed, other /tmp and /home/agent are boxonly", () => {
  assert.strictEqual(classifyTermPath("/tmp/claude-1001/x.txt", "/r", "", "/h", true).kind, "boxonly");
  assert.strictEqual(classifyTermPath("/home/agent/.claude.json", "/r", "", "/h", true).kind, "boxonly");
});

test("classifyTermPath: boxed, a workspace under /tmp wins over the toast", () => {
  assert.deepStrictEqual(classifyTermPath("/tmp/ab-x/src/a.go", "/tmp/ab-x", "", "/h", true), { kind: "host", path: "/tmp/ab-x/src/a.go" });
  assert.deepStrictEqual(classifyTermPath("src/a.go", "/tmp/ab-x", "", "/h", true), { kind: "host", path: "/tmp/ab-x/src/a.go" });
  // the live agent cwd counts too
  assert.strictEqual(classifyTermPath("/tmp/ab-x/wt/a.go", "/tmp/ab-x", "/tmp/ab-x/wt", "/h", true).kind, "host");
});

test("classifyTermPath: boxed, a host workspace path stays host", () => {
  assert.deepStrictEqual(classifyTermPath("docs/a.md", "/home/u/repo", "", "/h", true), { kind: "host", path: "/home/u/repo/docs/a.md" });
});

test("classifyTermPath: boxed, traversal out of the out dir is not box", () => {
  assert.deepStrictEqual(classifyTermPath("/tmp/playwright-mcp/../x.png", "/r", "", "/h", true), { kind: "boxonly", path: "/tmp/x.png" });
});

test("classifyTermPath: a sibling dir sharing the cwd prefix is not the workspace", () => {
  assert.strictEqual(classifyTermPath("/tmp/ab-xyz/a.go", "/tmp/ab-x", "", "/h", true).kind, "boxonly");
});

// The usage poll is the only thing that learns the agent entered (or left) a
// git worktree. When agentCwd moves, the tree has to hear about it: until the
// next focus change it would otherwise keep listing the main checkout (#49).
test("setUsage re-syncs the tree exactly when the agent's worktree changes", () => {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const tab = Object.create(TerminalTab.prototype);
  tab.agentCwd = "";
  let syncs = 0;
  global.syncFocusedTree = () => { syncs++; };
  try {
    const WT = "/home/u/repo/.claude/worktrees/t49";
    tab.setUsage({ contextTokens: 1, model: "m", effort: "low", cwd: WT });
    assert.strictEqual(tab.agentCwd, WT);
    assert.strictEqual(syncs, 1, "entering a worktree re-syncs");
    tab.setUsage({ contextTokens: 2, model: "m", effort: "low", cwd: WT });
    assert.strictEqual(syncs, 1, "a poll that only moves the numbers does not");
    // A 204 (no usage line in the transcript tail: right after /clear, or after
    // a tool result over 256 KiB) says nothing about where the agent is. Taking
    // it as "left the worktree" flipped the tree to the main checkout and back,
    // dropping a root the user picked by hand.
    tab.setUsage(null);
    assert.strictEqual(tab.agentCwd, WT, "a 204 keeps the last known worktree");
    assert.strictEqual(syncs, 1, "and does not re-sync");
    tab.setUsage({ contextTokens: 3, model: "m", effort: "low", cwd: "" });
    assert.strictEqual(tab.agentCwd, "");
    assert.strictEqual(syncs, 2, "leaving it re-syncs");
  } finally {
    delete global.syncFocusedTree;
  }
});

// The pane header shows the working folder, so a move of the usage's cwd (and only a move) repaints it.
test("setUsage repaints (onUpdate) when the cwd moves, and not when nothing it shows moved", () => {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const tab = Object.create(TerminalTab.prototype);
  tab.agentCwd = "";
  let paints = 0;
  tab.onUpdate = () => { paints++; };
  global.syncFocusedTree = () => {};
  try {
    tab.setUsage({ contextTokens: 1, model: "m", effort: "low", cwd: "/a" });
    assert.strictEqual(paints, 1);
    tab.setUsage({ contextTokens: 1, model: "m", effort: "low", cwd: "/a" });
    assert.strictEqual(paints, 1, "same readout: no repaint");
    tab.setUsage({ contextTokens: 1, model: "m", effort: "low", cwd: "/b" });
    assert.strictEqual(paints, 2, "the folder moved");
    assert.strictEqual(tab.usage().cwd, "/b", "the header reads the new folder from usage()");
  } finally {
    delete global.syncFocusedTree;
  }
});

// #50: a box-only click says what IS shared, not just "no".
test("box-only click toast says only /tmp/playwright-mcp is shared", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/terminal-tab.js"), "utf8");
  assert.ok(src.includes('showToast("This file is inside the box only — just /tmp/playwright-mcp is shared out")'));
  assert.ok(!src.includes("This file is only inside the box"));
});

// --- termKeyAction: what the xterm key handler does with a keydown ---------
const kev = (code, m) => Object.assign({ type: "keydown", code, key: code.replace(/^Key/, "").toLowerCase(),
  ctrlKey: false, shiftKey: false, altKey: false, metaKey: false, isComposing: false }, m);

test("termKeyAction: Ctrl+Shift+C off mac copies a selection, else is consumed", () => {
  const e = kev("KeyC", { ctrlKey: true, shiftKey: true });
  assert.strictEqual(termKeyAction(e, false, true), "copy");
  assert.strictEqual(termKeyAction(e, false, false), "consume");
});

test("termKeyAction: Cmd+C on mac copies a selection, else reaches the PTY", () => {
  const e = kev("KeyC", { metaKey: true });
  assert.strictEqual(termKeyAction(e, true, true), "copy");
  assert.strictEqual(termKeyAction(e, true, false), "pass");
});

test("termKeyAction: Cmd+Shift+C on mac with a selection copies", () => {
  assert.strictEqual(termKeyAction(kev("KeyC", { metaKey: true, shiftKey: true }), true, true), "copy");
});

test("termKeyAction: Ctrl+V pastes off mac and reaches the PTY on mac", () => {
  const e = kev("KeyV", { ctrlKey: true });
  assert.strictEqual(termKeyAction(e, false, false), "paste");
  assert.strictEqual(termKeyAction(e, true, false), "pass");
});

test("termKeyAction: Ctrl+Shift+V off mac is not swallowed", () => {
  assert.strictEqual(termKeyAction(kev("KeyV", { ctrlKey: true, shiftKey: true }), false, false), "pass");
});

test("termKeyAction: TUI keys always reach the PTY", () => {
  for (const mac of [false, true]) {
    for (const sel of [false, true]) {
      assert.strictEqual(termKeyAction(kev("KeyC", { ctrlKey: true }), mac, sel), "pass", "Ctrl+C");
      assert.strictEqual(termKeyAction(kev("KeyR", { ctrlKey: true }), mac, sel), "pass", "Ctrl+R");
      assert.strictEqual(termKeyAction(kev("KeyW", { ctrlKey: true }), mac, sel), "pass", "Ctrl+W");
      assert.strictEqual(termKeyAction(kev("KeyB", { altKey: true }), mac, sel), "pass", "Alt+B");
      assert.strictEqual(termKeyAction(kev("Escape", { key: "Escape" }), mac, sel), "pass", "Esc");
    }
  }
});

test("termKeyAction: AltGr and IME composition never copy or paste", () => {
  const ag = kev("KeyV", { ctrlKey: true, altKey: true });
  assert.strictEqual(termKeyAction(ag, false, true), "pass");
  const gm = Object.assign(kev("KeyV", { ctrlKey: true }), { getModifierState: (k) => k === "AltGraph" });
  assert.strictEqual(termKeyAction(gm, false, true), "pass");
  assert.strictEqual(termKeyAction(kev("KeyC", { ctrlKey: true, shiftKey: true, isComposing: true }), false, true), "pass");
});

// The key handler runs on EVERY keydown. getSelection() builds the whole
// selection string; hasSelection() is a cheap boolean. Only the copy branch
// needs the text.
test("the terminal key handler asks hasSelection(), and reads getSelection() only to copy", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/terminal-tab.js"), "utf8");
  const m = /attachCustomKeyEventHandler\(\(e\) => \{([\s\S]*?)\n    \}\);/.exec(src);
  assert.ok(m, "key handler found");
  const body = m[1];
  assert.match(body, /termKeyAction\(e, IS_MAC, this\.term\.hasSelection\(\)\)/);
  assert.strictEqual((body.match(/getSelection\(\)/g) || []).length, 1, "getSelection once, in the copy branch");
  assert.ok(body.indexOf("getSelection()") > body.indexOf('act === "copy"'));
});

// #53: a relative token carries {base, rel} so the viewer can look for the file
// in the repo's OTHER checkouts when the first read is a 404. Whether the file
// is in the main checkout or a worktree depends on where the agent was when it
// printed the path, which the click cannot know: the lookup is symmetric, so
// every relative host token gets it, with or without a live agentCwd.
function clickWith(tok, cwd, agentCwd, opts, boxed) {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const tab = Object.create(TerminalTab.prototype);
  tab.cwd = cwd; tab.agentCwd = agentCwd; tab.runtime = boxed ? "box" : "";
  const calls = [];
  global.window = { HOME_DIR: "/h" };
  global.openFile = (p, o) => calls.push([p, o]);
  try { tab.openClickedPath(tok, opts); } finally { delete global.openFile; delete global.window; }
  return calls;
}

test("a relative token passes alt with no agentCwd: base is the spawn cwd", () => {
  const calls = clickWith("./docs/a.md", "/r/", "", { line: 3, col: 2 });
  assert.deepStrictEqual(calls, [["/r/docs/a.md", { line: 3, col: 2, alt: { base: "/r", rel: "docs/a.md" } }]]);
});

test("a relative token passes alt with agentCwd set: base is the agent's live cwd", () => {
  const calls = clickWith("docs/a.md", "/r", "/r/.claude/worktrees/w", undefined);
  assert.deepStrictEqual(calls, [["/r/.claude/worktrees/w/docs/a.md", { alt: { base: "/r/.claude/worktrees/w", rel: "docs/a.md" } }]]);
});

test("a :line:col suffix left on the token is not part of rel", () => {
  const calls = clickWith("src/a.go:12:5", "/r", "", undefined);
  assert.strictEqual(calls[0][1].alt.rel, "src/a.go");
});

test("absolute and home tokens carry no alt, and the caller's opts are not mutated", () => {
  assert.deepStrictEqual(clickWith("/etc/x", "/r", "", { line: 1 }), [["/etc/x", { line: 1 }]]);
  assert.deepStrictEqual(clickWith("~/x.md", "/r", "/r/w", undefined), [["/h/x.md", undefined]]);
  const o = { line: 4 };
  clickWith("a.md", "/r", "", o);
  assert.deepStrictEqual(o, { line: 4 });
});

test("a relative token with no cwd at all has no base to look up from", () => {
  const calls = clickWith("a.md", "", "", undefined);
  assert.deepStrictEqual(calls, [["a.md", undefined]]);
});

test("a boxed session's workspace-relative token also carries alt", () => {
  const calls = clickWith("docs/a.md", "/home/u/repo", "", undefined, true);
  assert.deepStrictEqual(calls, [["/home/u/repo/docs/a.md", { alt: { base: "/home/u/repo", rel: "docs/a.md" } }]]);
});

// --- WebGL renderers (#127) ---------------------------------------------------
// MEASURED in Chromium: 16 live WebGL contexts per page, and the 17th kills the
// OLDEST, which were the panes on screen while hidden tabs kept theirs. A lost
// pane painted nothing until reload. dispose() alone does not free a slot (the
// context lives until GC); loseContext() does.
const { makeWebglPool, webglCapFor, webglPool, loadWebgl, dropWebgl } = require("../static/terminal-tab.js");

function member(name, shown = true, on = true) {
  return {
    name, isShown: shown, gl: false, offs: 0,
    shown() { return this.isShown; },
    webglOn() { if (on) this.gl = true; return on; },
    webglOff() { this.gl = false; this.offs++; },
  };
}

const DESKTOP_UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36";
const ANDROID_UA = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Mobile Safari/537.36";

test("the WebGL cap leaves room for every on-screen pane under the browser's 16", () => {
  assert.ok(webglCapFor(DESKTOP_UA) >= 8, "4 panes, each with a docked shell, are on screen at once");
  assert.ok(webglCapFor(DESKTOP_UA) < 16, "Chromium kills the oldest context past 16");
});

test("on Android the WebGL cap stays under Chromium's 8 there", () => {
  assert.ok(webglCapFor(ANDROID_UA) < 8);
  assert.ok(webglCapFor(ANDROID_UA) >= 1);
  assert.strictEqual(webglCapFor(""), webglCapFor(DESKTOP_UA), "no user agent: the desktop cap");
});

// dropWebgl reaches the context through the vendored addon's private fields.
// If a re-vendor renames them it silently falls back to a plain dispose, the
// slot waits for GC, and #127 comes back under churn: pin them here.
test("the vendored WebGL addon still keeps its context where dropWebgl looks", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/xterm/addon-webgl.js"), "utf8");
  assert.ok(src.includes("this._renderer=this._register(new"), "addon._renderer");
  assert.ok(src.includes('this._gl=this._canvas.getContext("webgl2"'), "renderer._gl");
});

test("a shown tab gets WebGL while the pool has room", () => {
  const pool = makeWebglPool(2);
  const a = member("a");
  assert.strictEqual(pool.acquire(a), true);
  assert.strictEqual(a.gl, true);
  assert.strictEqual(pool.size(), 1);
  assert.strictEqual(pool.acquire(a), true, "showing it again keeps it");
  assert.strictEqual(pool.size(), 1);
});

test("past the cap the least recently shown hidden tab gives its WebGL up", () => {
  const pool = makeWebglPool(2);
  const a = member("a"), b = member("b"), c = member("c");
  pool.acquire(a); pool.acquire(b);
  a.isShown = false; b.isShown = false;
  pool.acquire(a); // a shown again more recently than b
  assert.strictEqual(pool.acquire(c), true);
  assert.strictEqual(b.gl, false, "b was the least recently shown");
  assert.strictEqual(a.gl, true);
  assert.strictEqual(c.gl, true);
  assert.strictEqual(pool.size(), 2);
});

test("a pane on screen never loses its WebGL to a newer tab", () => {
  const pool = makeWebglPool(2);
  const a = member("a"), b = member("b", false), c = member("c");
  pool.acquire(a); pool.acquire(b); // a is older but on screen, b is hidden
  assert.strictEqual(pool.acquire(c), true);
  assert.strictEqual(a.gl, true, "on screen: kept although oldest");
  assert.strictEqual(b.gl, false);
});

test("when every holder is on screen the new tab keeps the DOM renderer", () => {
  const pool = makeWebglPool(2);
  const a = member("a"), b = member("b"), c = member("c");
  pool.acquire(a); pool.acquire(b);
  assert.strictEqual(pool.acquire(c), false);
  assert.strictEqual(c.gl, false);
  assert.strictEqual(a.gl && b.gl, true);
  assert.strictEqual(pool.size(), 2);
});

test("a tab whose WebGL cannot start takes no slot", () => {
  const pool = makeWebglPool(1);
  const bad = member("bad", true, false), a = member("a");
  assert.strictEqual(pool.acquire(bad), false);
  assert.strictEqual(pool.size(), 0);
  assert.strictEqual(pool.acquire(a), true);
});

test("release turns WebGL off and frees the slot", () => {
  const pool = makeWebglPool(1);
  const a = member("a"), b = member("b");
  pool.acquire(a);
  pool.release(a);
  assert.strictEqual(a.gl, false);
  assert.strictEqual(pool.size(), 0);
  assert.strictEqual(pool.acquire(b), true);
  assert.strictEqual(a.offs, 1);
});

function fakeAddonClass(log) {
  return class {
    constructor() { this.disposed = false; this._renderer = { _gl: { getExtension: (n) => (n === "WEBGL_lose_context" ? { loseContext: () => log.push("lose") } : null) } }; }
    onContextLoss(fn) { this.lossFn = fn; return { dispose() {} }; }
    dispose() { this.disposed = true; log.push("dispose"); }
  };
}

test("loadWebgl loads the renderer and reports its context loss", () => {
  const loaded = [];
  const term = { loadAddon(a) { loaded.push(a); } };
  let lost = null;
  const a = loadWebgl(term, fakeAddonClass([]), (x) => { lost = x; });
  assert.ok(a);
  assert.deepStrictEqual(loaded, [a]);
  a.lossFn(new Event("webglcontextlost"));
  assert.strictEqual(lost, a, "the loss names the addon that lost it");
});

test("loadWebgl answers null when the browser has no WebGL2", () => {
  const log = [];
  const term = { loadAddon() { throw new Error("WebGL2 not supported"); } };
  assert.strictEqual(loadWebgl(term, fakeAddonClass(log), () => {}), null);
  assert.deepStrictEqual(log, ["dispose", "lose"], "a half-made renderer is still released");
});

test("dropWebgl disposes the renderer and then frees its context slot", () => {
  const log = [];
  const A = fakeAddonClass(log);
  dropWebgl(new A());
  assert.deepStrictEqual(log, ["dispose", "lose"]);
});

test("dropWebgl tolerates no addon, no renderer and a lost context", () => {
  dropWebgl(null);
  dropWebgl({ dispose() {} });
  dropWebgl({ dispose() {}, _renderer: { _gl: { getExtension: () => null } } });
  dropWebgl({ dispose() { throw new Error("already disposed"); }, _renderer: null });
});

// TerminalTab as a pool member: shown when sized, a lost renderer gives its
// slot back, a late loss from a renderer already dropped changes nothing.
function webglTab() {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const tab = Object.create(TerminalTab.prototype);
  tab.termEl = { clientWidth: 800, clientHeight: 400 };
  tab.term = { rows: 24, cols: 80, loadAddon() {} };
  tab.fitAddon = { fit() {} };
  tab.ws = null;
  tab.closed = false;
  tab.webgl = null;
  tab.webglBroken = false;
  return tab;
}

test("a shown terminal draws with WebGL and falls back when its context is lost", () => {
  global.WebglAddon = { WebglAddon: fakeAddonClass([]) };
  try {
    const tab = webglTab();
    const before = webglPool.size();
    tab.fit();
    assert.ok(tab.webgl, "a sized fit takes a renderer");
    assert.strictEqual(webglPool.size(), before + 1);
    tab.webgl.lossFn();
    assert.strictEqual(tab.webgl, null, "lost: back to the DOM renderer");
    assert.strictEqual(webglPool.size(), before, "and the slot is free");
    tab.fit();
    assert.ok(tab.webgl, "retried the next time it shows");
    webglPool.release(tab);
  } finally { delete global.WebglAddon; }
});

test("a loss reported by a renderer the tab already dropped is ignored", () => {
  global.WebglAddon = { WebglAddon: fakeAddonClass([]) };
  try {
    const tab = webglTab();
    tab.fit();
    const old = tab.webgl;
    webglPool.release(tab);
    tab.fit();
    const now = tab.webgl;
    old.lossFn();
    assert.strictEqual(tab.webgl, now);
    webglPool.release(tab);
  } finally { delete global.WebglAddon; }
});

test("a closed tab, or one whose WebGL already failed, takes no slot and evicts nobody", () => {
  const log = [];
  let made = 0;
  global.WebglAddon = { WebglAddon: class extends fakeAddonClass(log) { constructor() { super(); made++; } } };
  try {
    const before = webglPool.size();
    const broken = webglTab();
    broken.term.loadAddon = () => { throw new Error("WebGL2 not supported"); };
    broken.fit(); // the first try is the only one
    assert.strictEqual(broken.webglBroken, true);
    assert.strictEqual(webglPool.size(), before);
    // A full pool of hidden holders: any acquire would evict one of them.
    const cap = webglCapFor(typeof navigator !== "undefined" ? navigator.userAgent : "");
    const holders = [];
    while (webglPool.size() < cap) {
      const h = member("h" + holders.length, false);
      webglPool.acquire(h);
      holders.push(h);
    }
    const full = webglPool.size();
    const closed = webglTab();
    closed.closed = true;
    made = 0;
    closed.fit();
    broken.fit();
    assert.strictEqual(made, 0, "neither tries to start a renderer");
    assert.strictEqual(webglPool.size(), full);
    assert.ok(holders.every((h) => h.gl), "no hidden holder was evicted for them");
    for (const h of holders) webglPool.release(h);
    assert.strictEqual(webglPool.size(), before);
  } finally { delete global.WebglAddon; }
});

// One resize per size (#126). MEASURED: a size change reached the server three
// times (ResizeObserver, font load, fitAll), 60 messages for 20 sizes. A new
// socket must still send its first: the server repaints the TUI on it.
const { resizeToSend } = require("../static/terminal-tab.js");

test("a socket that has sent nothing sends the size", () => {
  assert.deepStrictEqual(resizeToSend(null, 24, 80), { type: "resize", rows: 24, cols: 80 });
});

test("the size this socket already sent is not sent again", () => {
  assert.strictEqual(resizeToSend({ rows: 24, cols: 80 }, 24, 80), null);
});

test("a changed row or column count is sent", () => {
  assert.deepStrictEqual(resizeToSend({ rows: 24, cols: 80 }, 24, 81), { type: "resize", rows: 24, cols: 81 });
  assert.deepStrictEqual(resizeToSend({ rows: 24, cols: 80 }, 25, 80), { type: "resize", rows: 25, cols: 80 });
});

test("sendResize sends each size once per socket and again on a new one", () => {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const sockets = [];
  global.location = { protocol: "http:", host: "127.0.0.1:8899" };
  global.WebSocket = class {
    constructor() { this.readyState = 0; this.sent = []; sockets.push(this); }
    send(m) { this.sent.push(JSON.parse(m)); }
    close() {}
  };
  global.WebSocket.OPEN = 1;
  try {
    const tab = Object.create(TerminalTab.prototype);
    tab.term = { rows: 24, cols: 80, reset() {}, focus() {} };
    tab.connect();
    sockets[0].readyState = 1;
    sockets[0].onopen();
    tab.sendResize(); tab.sendResize();
    assert.strictEqual(sockets[0].sent.length, 1, "onopen sent the size; repeats are dropped");
    tab.term.cols = 100;
    tab.sendResize(); tab.sendResize();
    assert.strictEqual(sockets[0].sent.length, 2);
    tab.connect(); // reconnect: a new socket must hear the size once
    sockets[1].readyState = 1;
    sockets[1].onopen();
    tab.sendResize();
    assert.deepStrictEqual(sockets[1].sent, [{ type: "resize", rows: 24, cols: 100 }]);
  } finally { delete global.WebSocket; delete global.location; }
});

// Which terminal has the keyboard is the person's to say: a socket that opens is no press of theirs.
test("a socket that opens gives its terminal the keyboard, but never from a place the person has gone on typing in", () => {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const { escOwnedBy } = require("../static/drawersize.js");
  const place = (sel) => ({ closest: (list) => (sel && list.split(/, */).includes(sel) ? {} : null) });
  const own = place("textarea"), file = place(".monaco-editor"), row = place(null);
  const socks = [];
  global.location = { protocol: "http:", host: "127.0.0.1:8899" };
  global.WebSocket = class { constructor() { this.readyState = 1; socks.push(this); } send() {} close() {} };
  global.WebSocket.OPEN = 1;
  global.document = { activeElement: null };
  global.escOwnedBy = escOwnedBy;
  let focused = 0;
  const make = () => {
    const tab = Object.create(TerminalTab.prototype);
    tab.term = { rows: 24, cols: 80, reset() {}, focus() { focused++; } };
    tab.el = { contains: (n) => n === own };
    return tab;
  };
  const opens = (tab, at) => { global.document.activeElement = at; focused = 0; tab.connect(); socks.at(-1).onopen(); return focused; };
  try {
    let tab = make();
    global.focusedTerminal = () => tab;
    assert.strictEqual(opens(tab, row), 1, "its row was clicked");
    assert.strictEqual(opens(tab, row), 1, "Reconnect was pressed");
    assert.strictEqual(opens(tab, own), 1);
    assert.strictEqual(opens(tab, file), 0, "the server was restarted while a file is typed in");
    tab = make();
    assert.strictEqual(opens(tab, file), 1, "a shortcut from the file has just opened it");
    for (const at of [file, row]) { // a restart, or a new shell, that was answered while the person typed elsewhere
      tab = make();
      tab.keysAway = true;
      assert.strictEqual(opens(tab, at), 0);
    }
    const given = []; // Files in Full mode may cover it (app.js dockTakeKeys): asked each time it takes the keyboard, after it did
    global.dockTakeKeys = () => given.push(focused);
    tab = make();
    opens(tab, row);
    opens(tab, file);
    assert.deepStrictEqual(given, [1], "and only then");
    global.focusedTerminal = () => null;
    assert.strictEqual(opens(make(), row), 0, "another pane's");
  } finally { for (const k of ["WebSocket", "location", "document", "escOwnedBy", "focusedTerminal", "dockTakeKeys"]) delete global[k]; }
});

// #416: the ask strip mounting under the header takes rows from the grid while the
// agent waits, and a TUI that does not repaint for the smaller size leaves its
// bottom rows (Claude Code's prompt box, a question's last options) out of the
// grid until it next prints. Once a size change has held still, the page asks the
// server for one repaint nudge (ForceRedraw). The socket's first size gets none:
// the server already nudges on it.
function redrawRig() {
  const { TerminalTab, REDRAW_SETTLE_MS } = require("../static/terminal-tab.js");
  const sockets = [];
  const timers = [];
  global.location = { protocol: "http:", host: "127.0.0.1:8899" };
  global.WebSocket = class {
    constructor() { this.readyState = 0; this.sent = []; sockets.push(this); }
    send(m) { this.sent.push(JSON.parse(m)); }
    close() {}
  };
  global.WebSocket.OPEN = 1;
  const realSet = global.setTimeout, realClear = global.clearTimeout;
  global.setTimeout = (fn, ms) => { const t = { fn, ms, live: true }; timers.push(t); return t; };
  global.clearTimeout = (t) => { if (t && typeof t === "object") t.live = false; };
  const restore = () => {
    global.setTimeout = realSet; global.clearTimeout = realClear;
    delete global.WebSocket; delete global.location;
  };
  const tab = Object.create(TerminalTab.prototype);
  tab.term = { rows: 24, cols: 80, reset() {}, focus() {} };
  const open = () => { tab.connect(); const s = sockets[sockets.length - 1]; s.readyState = 1; s.onopen(); return s; };
  // fire runs the live timers that ask for a redraw, as the clock passing would.
  const fire = () => { for (const t of timers.splice(0)) if (t.live && t.ms === REDRAW_SETTLE_MS) t.fn(); };
  const pending = () => timers.filter((t) => t.live && t.ms === REDRAW_SETTLE_MS).length;
  return { tab, open, fire, pending, restore, REDRAW_SETTLE_MS };
}
const redraws = (s) => s.sent.filter((m) => m.type === "redraw").length;

test("a size change asks for one repaint once it holds still, not at once (#416)", () => {
  const r = redrawRig();
  try {
    const s = r.open();
    assert.strictEqual(r.pending(), 0, "the socket's first size: the server already repaints on it");
    r.tab.term.rows = 21; // the strip mounted
    r.tab.sendResize();
    assert.strictEqual(redraws(s), 0, "not before the size settles");
    assert.strictEqual(r.pending(), 1);
    r.fire();
    assert.deepStrictEqual(s.sent, [{ type: "resize", rows: 24, cols: 80 }, { type: "resize", rows: 21, cols: 80 }, { type: "redraw" }]);
  } finally { r.restore(); }
});

test("a burst of size changes asks for one repaint, after the last (#416)", () => {
  const r = redrawRig();
  try {
    const s = r.open();
    for (const rows of [23, 22, 21]) { r.tab.term.rows = rows; r.tab.sendResize(); }
    r.tab.sendResize(); // a repeat of the same size changes nothing
    assert.strictEqual(r.pending(), 1, "each change restarts the wait; one timer is live");
    r.fire();
    assert.strictEqual(redraws(s), 1);
    assert.deepStrictEqual(s.sent[s.sent.length - 1], { type: "redraw" }, "after the last size");
  } finally { r.restore(); }
});

test("a repeated size asks for no repaint (#416)", () => {
  const r = redrawRig();
  try {
    const s = r.open();
    r.tab.sendResize(); r.tab.sendResize();
    r.fire();
    assert.strictEqual(redraws(s), 0);
  } finally { r.restore(); }
});

test("a pending repaint never reaches a socket that was replaced or a closed tab (#416)", () => {
  const r = redrawRig();
  try {
    const s1 = r.open();
    r.tab.term.rows = 21; r.tab.sendResize();
    const s2 = r.open(); // reconnect before the wait ends: the new socket's first size gets the server's nudge
    r.fire();
    assert.strictEqual(redraws(s1) + redraws(s2), 0);
    r.tab.term.rows = 20; r.tab.sendResize();
    r.tab.closed = true; // what dispose sets (the real one needs a DOM)
    r.fire();
    assert.strictEqual(redraws(s2), 0, "a closed tab sends nothing");
  } finally { r.restore(); }
});

test("the settle wait is longer than a frame and short enough not to be seen (#416)", () => {
  const { REDRAW_SETTLE_MS } = require("../static/terminal-tab.js");
  assert.ok(REDRAW_SETTLE_MS > 50 && REDRAW_SETTLE_MS <= 300, String(REDRAW_SETTLE_MS));
});

// #178: double-clicking a session name opens the pane on the first click, and the
// terminal focuses itself later (onShow, or the socket's open on a cold pane),
// which pulled focus off the rename input that the second click had just opened:
// the typed name then went to the session's PTY. While a rename is open no
// terminal may take the keyboard.
test("a terminal does not take focus from an open rename (#178)", () => {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const sockets = [];
  global.location = { protocol: "http:", host: "127.0.0.1:8899" };
  global.WebSocket = class {
    constructor() { this.readyState = 0; sockets.push(this); }
    send() {}
    close() {}
  };
  global.WebSocket.OPEN = 1;
  try {
    const tab = Object.create(TerminalTab.prototype);
    let focused = 0;
    tab.term = { rows: 24, cols: 80, reset() {}, focus() { focused++; } };
    tab.fit = () => {};
    global.renameActive = () => true;
    tab.onShow();
    tab.connect();
    sockets[0].readyState = 1;
    sockets[0].onopen();
    assert.strictEqual(focused, 0, "neither onShow nor the socket opening may focus the terminal mid-rename");
    global.renameActive = () => false;
    tab.onShow();
    assert.strictEqual(focused, 1, "with no rename open, onShow still focuses the terminal");
    tab.connect();
    sockets[1].readyState = 1;
    sockets[1].onopen();
    assert.strictEqual(focused, 2, "with no rename open, a connected socket still focuses the terminal");
  } finally { delete global.WebSocket; delete global.location; delete global.renameActive; }
});

// termTheme (F05): the xterm theme, built from the kit tokens on a desktop and
// pinned to the old black on a phone. get(name) reads one CSS custom property.
const TOKENS = {
  "--bg": "#0d0f12", "--term-bg": "#0d0f12", "--term-fg": "#e6e9ee", "--term-cursor": "#6ea8fe", "--term-sel": "#283a54",
};
for (let i = 0; i < 16; i++) TOKENS["--ansi-" + i] = "#a0" + (i < 10 ? "0" : "") + i;
const fakeGet = (name) => (name in TOKENS ? TOKENS[name] : "");
const ANSI_NAMES = ["black", "red", "green", "yellow", "blue", "magenta", "cyan", "white",
  "brightBlack", "brightRed", "brightGreen", "brightYellow", "brightBlue", "brightMagenta", "brightCyan", "brightWhite"];

test("termTheme on a phone is exactly the old black, whatever the tokens say", () => {
  assert.deepStrictEqual(termTheme(fakeGet, true), { background: "#000000" });
  assert.deepStrictEqual(termTheme(() => { throw new Error("a phone never reads a token"); }, true), { background: "#000000" });
});

test("termTheme on a desktop maps the kit tokens to the xterm option names", () => {
  const t = termTheme(fakeGet, false);
  assert.strictEqual(t.background, "#0d0f12");
  assert.strictEqual(t.foreground, "#e6e9ee");
  assert.strictEqual(t.cursor, "#6ea8fe");
  assert.strictEqual(t.cursorAccent, "#0d0f12");
  assert.strictEqual(t.selectionBackground, "#283a54");
  assert.strictEqual(ANSI_NAMES.length, 16);
  ANSI_NAMES.forEach((name, i) => assert.strictEqual(t[name], TOKENS["--ansi-" + i], name + " = --ansi-" + i));
  assert.deepStrictEqual(Object.keys(t).sort(),
    ["background", "foreground", "cursor", "cursorAccent", "selectionBackground", ...ANSI_NAMES].sort());
});

test("termTheme trims a token read from getComputedStyle", () => {
  const t = termTheme((n) => "  " + fakeGet(n) + " ", false);
  assert.strictEqual(t.background, "#0d0f12");
  assert.strictEqual(t.brightWhite, "#a015");
});

test("termTheme leaves out an empty token, and the background falls back to the old black", () => {
  const t = termTheme((n) => (n === "--term-bg" || n === "--ansi-3" || n === "--term-sel" ? "" : fakeGet(n)), false);
  assert.strictEqual(t.background, "#000000");
  assert.ok(!("yellow" in t), "an empty --ansi-3 sets no yellow");
  assert.ok(!("selectionBackground" in t), "an empty --term-sel sets no selection colour");
  assert.strictEqual(t.red, "#a001");
  assert.deepStrictEqual(termTheme(() => "", false), { background: "#000000" });
});

test("termTheme without --bg sets no cursorAccent", () => {
  const t = termTheme((n) => (n === "--bg" ? "" : fakeGet(n)), false);
  assert.ok(!("cursorAccent" in t));
  assert.strictEqual(t.cursor, "#6ea8fe");
});

// currentTermTheme / applyTermThemeAll: the tokens are read once per desktop
// entry, a phone crossing drops them, and the crossing re-themes every terminal.
function withDesktopGlobals(width, fn) {
  const saved = ["window", "document", "getComputedStyle", "mobileActive", "eachTerminal"].map((k) => [k, global[k], k in global]);
  const reads = { n: 0 };
  global.window = { innerWidth: width.v };
  global.document = { documentElement: {} };
  global.getComputedStyle = () => ({ getPropertyValue: (name) => { reads.n++; return " " + fakeGet(name) + " "; } });
  global.mobileActive = (w) => Number(w) <= 700;
  try { fn(reads); } finally {
    for (const [k, v, had] of saved) { if (had) global[k] = v; else delete global[k]; }
  }
}

test("currentTermTheme reads the tokens once per desktop entry and hands out copies", () => {
  const { currentTermTheme } = require("../static/terminal-tab.js");
  const w = { v: 1440 };
  withDesktopGlobals(w, (reads) => {
    const a = currentTermTheme();
    assert.strictEqual(a.background, "#0d0f12");
    assert.strictEqual(a.brightWhite, "#a015");
    const reads1 = reads.n;
    assert.ok(reads1 > 0);
    const b = currentTermTheme();
    assert.strictEqual(reads.n, reads1, "the second desktop call does not read the stylesheet again");
    assert.notStrictEqual(a, b, "each terminal gets its own object");
    assert.deepStrictEqual(a, b);
    a.background = "#123456";
    assert.strictEqual(currentTermTheme().background, "#0d0f12", "editing a copy never edits the cache");

    w.v = 390; global.window.innerWidth = 390;
    assert.deepStrictEqual(currentTermTheme(), { background: "#000000" });
    assert.strictEqual(reads.n, reads1, "a phone reads no token");

    w.v = 1440; global.window.innerWidth = 1440;
    assert.strictEqual(currentTermTheme().background, "#0d0f12");
    assert.ok(reads.n > reads1, "the next desktop entry reads the tokens again");
  });
});

test("applyTermThemeAll themes every terminal eachTerminal yields, pane tabs and docked shells", () => {
  const { applyTermThemeAll, TerminalTab } = require("../static/terminal-tab.js");
  const w = { v: 1440 };
  withDesktopGlobals(w, () => {
    const mk = () => { const t = Object.create(TerminalTab.prototype); t.term = { options: { theme: { background: "#000000" } } }; return t; };
    const pane = mk(), dock = mk(), noTerm = Object.create(TerminalTab.prototype);
    global.eachTerminal = (cb) => { for (const t of [pane, dock, noTerm]) cb(t); };
    applyTermThemeAll();
    assert.strictEqual(pane.term.options.theme.background, "#0d0f12");
    assert.strictEqual(dock.term.options.theme.background, "#0d0f12");
    assert.notStrictEqual(pane.term.options.theme, dock.term.options.theme);
    w.v = 390; global.window.innerWidth = 390;
    applyTermThemeAll();
    assert.deepStrictEqual(pane.term.options.theme, { background: "#000000" });
    assert.deepStrictEqual(dock.term.options.theme, { background: "#000000" });
  });
});

// A crossing always re-reads the stylesheet (applyTermThemeAll drops the cache first), so a theme
// cached from an empty first read (tokens not applied yet) cannot stick, and neither can a stale one.
function withTokens(tokens, fn) {
  const saved = ["window", "document", "getComputedStyle", "mobileActive", "eachTerminal"].map((k) => [k, global[k], k in global]);
  const reads = { n: 0 };
  global.window = { innerWidth: 1440 };
  global.document = { documentElement: {} };
  global.getComputedStyle = () => ({ getPropertyValue: (name) => { reads.n++; return tokens.v[name] || ""; } });
  global.mobileActive = (w) => Number(w) <= 700;
  // Start from no cached desktop theme whatever ran before: one phone read drops it.
  global.window.innerWidth = 390;
  require("../static/terminal-tab.js").currentTermTheme();
  global.window.innerWidth = 1440;
  try { fn(reads); } finally {
    for (const [k, v, had] of saved) { if (had) global[k] = v; else delete global[k]; }
  }
}

test("applyTermThemeAll clears the cached desktop theme, so an empty first read does not stick", () => {
  const { applyTermThemeAll, currentTermTheme, TerminalTab } = require("../static/terminal-tab.js");
  const tokens = { v: {} }; // the kit tokens are not defined yet: every read is empty
  withTokens(tokens, (reads) => {
    assert.deepStrictEqual(currentTermTheme(), { background: "#000000" });
    tokens.v = { "--term-bg": "#0d0f12", "--term-fg": "#e6e8eb" }; // the stylesheet has arrived
    assert.strictEqual(currentTermTheme().background, "#000000", "without a crossing the cache is kept");
    const t = Object.create(TerminalTab.prototype);
    t.term = { options: { theme: { background: "#000000" } } };
    global.eachTerminal = (cb) => cb(t);
    const before = reads.n;
    applyTermThemeAll();
    assert.ok(reads.n > before, "the crossing reads the tokens again");
    assert.strictEqual(t.term.options.theme.background, "#0d0f12");
    assert.strictEqual(t.term.options.theme.foreground, "#e6e8eb");
    assert.strictEqual(currentTermTheme().background, "#0d0f12", "and the fresh read is what later terminals copy");
  });
});

test("applyTermThemeAll drops the cache even when there is no terminal to theme yet", () => {
  const { applyTermThemeAll, currentTermTheme } = require("../static/terminal-tab.js");
  const tokens = { v: { "--term-bg": "#111111" } };
  withTokens(tokens, () => {
    assert.strictEqual(currentTermTheme().background, "#111111");
    tokens.v = { "--term-bg": "#222222" };
    delete global.eachTerminal; // tabs.js not loaded: nothing to theme
    applyTermThemeAll();
    assert.strictEqual(currentTermTheme().background, "#222222");
  });
});

test("the breakpoint listener re-themes the terminals BEFORE renderGrid, so a terminal the grid builds on the crossing copies a fresh theme", () => {
  const fs = require("node:fs"), path = require("node:path"), vm = require("node:vm");
  const app = fs.readFileSync(path.join(__dirname, "../static/app.js"), "utf8");
  const at = app.indexOf('if (typeof mobileMediaQuery === "function" && window.matchMedia) {');
  assert.ok(at > 0);
  const block = app.slice(at, app.indexOf("\n}\n", at) + 3);
  const calls = [];
  const log = (n) => () => { calls.push(n); return { ignoreCollapsed: false }; };
  let cb = null;
  const ctx = {
    window: { innerWidth: 390, matchMedia: () => ({ addEventListener: (_, f) => { cb = f; } }) },
    mobileMediaQuery: () => "(max-width: 700px)", closePage: log("closePage"), applyCollapsed: log("applyCollapsed"),
    bootFlags: log("bootFlags"), deskStorage: () => ({}), readCollapsed: () => ({}), mobileActive: () => false,
    restoreDrawerNodes: log("restoreDrawerNodes"), paintSideCost: log("paintSideCost"), paintSteerToggle: log("paintSteerToggle"),
    refreshSessions: log("refreshSessions"), renderGrid: log("renderGrid"), applyTermThemeAll: log("applyTermThemeAll"),
  };
  vm.runInNewContext(block, ctx);
  assert.equal(typeof cb, "function", "the handler registered");
  cb();
  assert.ok(calls.includes("applyTermThemeAll") && calls.includes("renderGrid"));
  assert.ok(calls.indexOf("applyTermThemeAll") < calls.indexOf("renderGrid"), "order: " + calls.join(" > "));
  assert.strictEqual(calls.filter((c) => c === "applyTermThemeAll").length, 1, "once");
});

test("the breakpoint listener re-themes the terminals, and the constructor builds its theme from termTheme", () => {
  const fs = require("node:fs"), path = require("node:path");
  const app = fs.readFileSync(path.join(__dirname, "../static/app.js"), "utf8");
  const at = app.indexOf("matchMedia(mobileMediaQuery()).addEventListener");
  assert.ok(at > 0);
  const handler = app.slice(at, app.indexOf("\n  });\n}", at));
  assert.match(handler, /applyTermThemeAll\(\)/);
  const tt = fs.readFileSync(path.join(__dirname, "../static/terminal-tab.js"), "utf8");
  assert.match(tt, /scrollback: 5000, theme: currentTermTheme\(\),/);
  assert.ok(!/theme: \{ background: "#000000" \}/.test(tt), "no hard-coded theme left in the constructor");
});

test("desktop.css frames the terminal edge to edge: graphite cell, kit padding, content-box so fit() sees the content size", () => {
  const fs = require("node:fs"), path = require("node:path");
  const css = fs.readFileSync(path.join(__dirname, "../static/desktop.css"), "utf8");
  assert.match(css, /^\s*\.cell \{ background: var\(--bg\); \}$/m);
  assert.match(css, /^\s*\.pane-term \{ box-sizing: content-box; padding: 6px 10px; background: var\(--term-bg\); \}$/m);
  // The phone's black cell and 4px padding are the shared rules, untouched.
  const app = fs.readFileSync(path.join(__dirname, "../static/app.css"), "utf8");
  assert.match(app, /\.cell \{[^}]*background: #000;/);
  assert.match(app, /\.pane-term \{ flex: 1; min-height: 0; padding: 4px; \}/);
});

// --- links (#348) ------------------------------------------------------------
// Every URL a terminal can open goes to openAgentLink (linkgate.js), the regex provider and the OSC 8 handler alike. Built through
// the real constructor with xterm stubbed, so the two call sites are the ones the browser runs.
const { TerminalTab } = require("../static/terminal-tab.js");
function linkTab(name, sessions) {
  const element = () => ({
    className: "", clientWidth: 0, clientHeight: 0, firstChild: null,
    append() {}, insertBefore() {}, remove() {}, closest: () => null, querySelector: () => null,
    addEventListener() {}, removeEventListener() {},
  });
  const seen = { opts: null, provider: null, providers: [], gate: [], opened: [] };
  const textarea = {};
  global.IS_MAC = false;
  global.window = { innerWidth: 1200, open: (...a) => seen.opened.push(a) };
  global.location = { protocol: "http:", host: "h", hostname: "h" };
  global.WebSocket = class { constructor(url) { this.url = url; } close() {} };
  global.api = () => Promise.resolve(sessions || []);
  global.document = { createElement: element, hasFocus: () => true, activeElement: textarea, visibilityState: "visible", addEventListener() {}, removeEventListener() {} };
  global.Terminal = class {
    constructor(opts) { seen.opts = opts; this.modes = { mouseTrackingMode: "any" }; this.parser = { registerOscHandler() {} }; this.textarea = textarea; this.rows = 24; this.cols = 80; }
    loadAddon() {} open() {} onData() {} attachCustomKeyEventHandler() {}
    registerLinkProvider(p) { seen.providers.push(p); seen.provider = seen.providers[0]; }
    reset() {} dispose() {} focus() {} write() {}
  };
  global.FitAddon = { FitAddon: class { fit() {} } };
  global.WebglAddon = { WebglAddon: class {} };
  global.linksForRow = () => [{ range: { start: { x: 1, y: 1 }, end: { x: 9, y: 1 } }, text: "https://example.com/a", kind: "url" }];
  global.openAgentLink = (raw, ctx) => { seen.gate.push([raw, ctx]); return Promise.resolve(true); };
  const tab = new TerminalTab("s1", name);
  return { tab, seen, cleanup: () => { for (const k of ["IS_MAC", "window", "location", "WebSocket", "api", "document", "Terminal", "FitAddon", "WebglAddon", "linksForRow", "openAgentLink"]) delete global[k]; } };
}

test("a plain-text URL click goes to the link gate as a terminal link, named after the session", () => {
  const r = linkTab("my session");
  try {
    let links;
    r.seen.provider.provideLinks(1, (l) => { links = l; });
    assert.strictEqual(links.length, 1);
    links[0].activate();
    assert.deepStrictEqual(r.seen.gate, [["https://example.com/a", { source: "terminal", where: "my session", sid: "s1" }]]);
    assert.deepStrictEqual(r.seen.opened, [], "the terminal opens nothing itself");
  } finally { r.cleanup(); }
});

test("an OSC 8 link goes to the same gate, and a rename shows in where", () => {
  const r = linkTab("");
  try {
    r.seen.opts.linkHandler.activate({}, "https://example.com/b");
    r.tab.setTitle("renamed");
    r.seen.opts.linkHandler.activate({}, "https://example.com/c");
    assert.deepStrictEqual(r.seen.gate, [
      ["https://example.com/b", { source: "terminal", where: "s1", sid: "s1" }], // no name: the id
      ["https://example.com/c", { source: "terminal", where: "renamed", sid: "s1" }],
    ]);
    assert.deepStrictEqual(r.seen.opened, []);
  } finally { r.cleanup(); }
});

// Path entries as links.js now returns them: shape and resolve ride on every one.
const rng = (a, b) => ({ start: { x: a, y: 1 }, end: { x: b, y: 1 } });
const pathLink = (text, shape, resolve, extra) => ({ text, kind: "path", shape, resolve, ...(extra || {}) });
const hit = (p) => [{ path: "/w/" + p, rel: p, worktree: "", mtime: 1, match: "exact", same: 0 }];
// answerFor builds a fake fetchFn: tokens in `hits` resolve, everything else is a miss.
function resolverFor(calls, hits) {
  const { TermResolver } = require("../static/termresolve.js");
  global.TermResolver = TermResolver;
  return new TermResolver({
    fetchFn: async (base, tokens) => {
      calls.push({ base, tokens: [...tokens] });
      return { results: tokens.map((token) => ({ token, candidates: hits[token] ? hit(token) : [], more: false, elsewhere: false })), truncated: false };
    },
  });
}
// links: what xterm shows for a row once every provider has answered, in position order
// (the sort is stable, so equal positions keep provider order).
const links = async (r, y) => {
  const all = await Promise.all(r.seen.providers.map((p) => new Promise((res) => p.provideLinks(y || 1, res))));
  const flat = all.flat().filter(Boolean);
  flat.sort((a, b) => a.range.start.x - b.range.start.x);
  return flat.length ? flat : undefined;
};
// withLinks stubs linksForRow; an entry with no range gets its own, left to right.
const withLinks = (r, list) => { global.linksForRow = () => list.map((l, i) => (l.range ? l : { ...l, range: rng(i * 10 + 1, i * 10 + 9) })); };
const clean = (r) => { r.cleanup(); delete global.TermResolver; };

test("a path click in the terminal never reaches the link gate", async () => {
  const r = linkTab("x");
  try {
    const calls = [];
    r.tab.cwd = "/w";
    r.tab.resolver = resolverFor(calls, { "src/a.go": 1, "a.go": 1, "docker/Dockerfile": 1 });
    withLinks(r, [
      pathLink("src/a.go", "a", true, { line: 1, col: 1 }),
      pathLink("a.go", "b", true),
      pathLink("docker/Dockerfile", "c", true),
      pathLink("/abs/x.go", "a", false),
    ]);
    const opened = [];
    const resolved = [];
    r.tab.openClickedPath = (t, o) => opened.push([t, o]);
    r.tab.openResolved = (l) => resolved.push(l);
    const ls = await links(r);
    assert.strictEqual(ls.length, 4);
    ls.forEach((l) => l.activate());
    assert.deepStrictEqual(r.seen.gate, []);
    // A name the server found opens through its answer (openResolved); an absolute token as it always did.
    assert.deepStrictEqual(resolved.map((l) => l.token), ["src/a.go", "a.go", "docker/Dockerfile"]);
    assert.deepStrictEqual([resolved[0].line, resolved[0].col], [1, 1], "the link keeps the token's line");
    assert.strictEqual(resolved[0].result.candidates[0].path, "/w/src/a.go");
    assert.deepStrictEqual(opened, [["/abs/x.go", { line: undefined, col: undefined }]]);
  } finally { clean(r); }
});

test("relative tokens link only after the resolver answers", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    const calls = [];
    let release;
    const gate = new Promise((res) => { release = res; });
    const { TermResolver } = require("../static/termresolve.js");
    global.TermResolver = TermResolver;
    r.tab.resolver = new TermResolver({
      fetchFn: async (base, tokens) => {
        calls.push({ base, tokens });
        await gate;
        return { results: tokens.map((token) => ({ token, candidates: hit(token), more: false, elsewhere: false })), truncated: false };
      },
    });
    withLinks(r, [pathLink("a.md", "b", true, { line: 7 }), pathLink("src/a.go", "a", true)]);
    let first = "pending";
    let got = "pending";
    r.seen.providers[0].provideLinks(1, (l) => { first = l; });
    r.seen.providers[1].provideLinks(1, (l) => { got = l; });
    assert.strictEqual(first, undefined, "the first provider answers at once, with nothing to show");
    assert.strictEqual(got, "pending", "the second returns nothing before the answer");
    release();
    await new Promise((res) => setImmediate(res));
    assert.strictEqual(got.length, 2);
    assert.deepStrictEqual(calls, [{ base: "/w", tokens: ["a.md", "src/a.go"] }]);
    assert.strictEqual(got[0].token, "a.md");
    assert.strictEqual(got[0].result.candidates.length, 1);
    assert.strictEqual(got[0].text, "a.md");
    assert.deepStrictEqual(got[0].range, rng(1, 9));
  } finally { clean(r); }
});

test("an unresolved bare name is not linked", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    r.tab.resolver = resolverFor([], { "real.md": 1 });
    withLinks(r, [pathLink("e.g.md", "b", true), pathLink("v1.2.x", "b", true), pathLink("a/b", "c", true), pathLink("src/gone.go", "a", true)]);
    assert.strictEqual(await links(r), undefined);
    withLinks(r, [pathLink("e.g.md", "b", true), pathLink("real.md", "b", true)]);
    assert.deepStrictEqual((await links(r)).map((l) => l.text), ["real.md"]);
  } finally { clean(r); }
});

test("absolute, ~/ and ../ tokens link at once without a request", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    const calls = [];
    r.tab.resolver = resolverFor(calls, {});
    withLinks(r, [pathLink("/etc/x.md", "a", false), pathLink("~/n.md", "a", false), pathLink("../tmp/a.png", "a", false)]);
    let got;
    r.seen.provider.provideLinks(1, (l) => { got = l; });
    assert.strictEqual(got.length, 3, "the callback ran before provideLinks returned");
    assert.deepStrictEqual(calls, []);
    await links(r);
    assert.deepStrictEqual(calls, [], "the second provider asks about nothing either");
  } finally { clean(r); }
});

test("resolver failure keeps shape (a) and drops (b) and (c)", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    const { TermResolver } = require("../static/termresolve.js");
    global.TermResolver = TermResolver;
    r.tab.resolver = new TermResolver({ fetchFn: async () => { throw new Error("HTTP 503"); } });
    withLinks(r, [pathLink("src/a.go", "a", true), pathLink("a.md", "b", true), pathLink("docker/Dockerfile", "c", true), pathLink("/abs/x.go", "a", false)]);
    const ls = await links(r);
    assert.deepStrictEqual(ls.map((l) => l.text), ["src/a.go", "/abs/x.go"]);
    assert.strictEqual(ls[0].result, undefined, "an unresolved fallback link carries no result");
    let toasted = false;
    global.showToast = () => { toasted = true; };
    await links(r);
    assert.strictEqual(toasted, false, "no toast");
    delete global.showToast;
  } finally { clean(r); }
});

test("no base: relative tokens are not linked, absolute ones are", async () => {
  const r = linkTab("x");
  try {
    const calls = [];
    r.tab.resolver = resolverFor(calls, { "a.md": 1 });
    withLinks(r, [pathLink("a.md", "b", true), pathLink("src/a.go", "a", true), pathLink("/abs/x.go", "a", false)]);
    assert.deepStrictEqual((await links(r)).map((l) => l.text), ["/abs/x.go"]);
    r.tab.cwd = "relative/dir";
    assert.deepStrictEqual((await links(r)).map((l) => l.text), ["/abs/x.go"], "a relative cwd is no base");
    assert.deepStrictEqual(calls, []);
  } finally { clean(r); }
});

test("linkBase prefers the agent's worktree and asks the resolver with it", async () => {
  const r = linkTab("x");
  try {
    const calls = [];
    r.tab.resolver = resolverFor(calls, { "a.md": 1 });
    r.tab.cwd = "/w";
    assert.strictEqual(r.tab.linkBase(), "/w");
    r.tab.agentCwd = "/w/.claude/worktrees/t";
    assert.strictEqual(r.tab.linkBase(), "/w/.claude/worktrees/t");
    withLinks(r, [pathLink("a.md", "b", true)]);
    await links(r);
    assert.strictEqual(calls[0].base, "/w/.claude/worktrees/t");
    r.tab.agentCwd = "";
    r.tab.cwd = "";
    assert.strictEqual(r.tab.linkBase(), "");
  } finally { clean(r); }
});

test("a URL on the same line links at once, before the resolver answers", async () => {
  const r = linkTab("my session");
  try {
    r.tab.cwd = "/w";
    let release;
    const hold = new Promise((res) => { release = res; });
    const { TermResolver } = require("../static/termresolve.js");
    global.TermResolver = TermResolver;
    r.tab.resolver = new TermResolver({
      fetchFn: async (base, tokens) => { await hold; return { results: tokens.map((token) => ({ token, candidates: [], more: false, elsewhere: false })), truncated: false }; },
    });
    const url = { range: rng(30, 50), text: "https://example.com/a", kind: "url" };
    withLinks(r, [pathLink("e.g.md", "b", true), pathLink("/etc/x.md", "a", false), url]);
    let got;
    let late = "pending";
    r.seen.providers[0].provideLinks(1, (l) => { got = l; });
    r.seen.providers[1].provideLinks(1, (l) => { late = l; });
    assert.deepStrictEqual(got.map((l) => l.text), ["/etc/x.md", "https://example.com/a"], "returned before the resolver answered");
    assert.strictEqual(late, "pending");
    got[1].activate();
    assert.deepStrictEqual(r.seen.gate, [["https://example.com/a", { source: "terminal", where: "my session", sid: "s1" }]]);
    release();
    await new Promise((res) => setImmediate(res));
    assert.strictEqual(late, undefined, "the unresolved name is not linked");
  } finally { clean(r); }
});

test("a resolver that rejects still fires the callback, with shape (a) as it was", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    r.tab.resolver = { lookup: () => Promise.reject(new Error("boom")) };
    global.TermResolver = { sendable: () => true };
    withLinks(r, [pathLink("src/a.go", "a", true), pathLink("a.md", "b", true)]);
    assert.deepStrictEqual((await links(r)).map((l) => l.text), ["src/a.go"]);
  } finally { clean(r); }
});

test("a shape (a) token over 512 bytes is never sent and links as it did; a shape (b) one is dropped", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    const calls = [];
    r.tab.resolver = resolverFor(calls, { "a.md": 1 });
    const longA = "d/".repeat(300) + "x.go";
    withLinks(r, [pathLink(longA, "a", true), pathLink("b".repeat(600) + ".md", "b", true), pathLink("a.md", "b", true)]);
    const ls = await links(r);
    assert.deepStrictEqual(ls.map((l) => l.text), [longA, "a.md"]);
    assert.deepStrictEqual(calls.map((c) => c.tokens), [["a.md"]]);
  } finally { clean(r); }
});

test("the same token twice on a line is asked once and both occurrences link", async () => {
  const r = linkTab("x");
  try {
    r.tab.cwd = "/w";
    const calls = [];
    r.tab.resolver = resolverFor(calls, { "a.md": 1 });
    withLinks(r, [pathLink("a.md", "b", true, { range: rng(1, 4) }), pathLink("a.md", "b", true, { range: rng(10, 13) })]);
    assert.strictEqual((await links(r)).length, 2);
    assert.deepStrictEqual(calls.map((c) => c.tokens), [["a.md"]]);
  } finally { clean(r); }
});

test("without the link gate loaded a terminal link opens nothing and throws nothing: it fails closed", async () => {
  const { openTerminalUrl } = require("../static/terminal-tab.js");
  const opened = [];
  global.window = { open: (...a) => opened.push(a) };
  delete global.openAgentLink;
  try {
    assert.strictEqual(typeof global.openAgentLink, "undefined");
    assert.strictEqual(await openTerminalUrl("https://example.com/a", "s"), false);
    assert.deepStrictEqual(opened, []);
  } finally { delete global.window; }
});

// Mac run 2026-11-30: the tab keeps the session's cwd_resolved beside its cwd, so treeFollowTarget can match a folder
// typed through a link (macOS /tmp) with the workspace roots, which are stored resolved (filetree.js treeCwd).
test("the session's cwd_resolved rides on the tab beside its cwd", async () => {
  const r = linkTab("w", [{ id: "s1", cwd: "/tmp/w", cwd_resolved: "/private/tmp/w", runtime: "host" }]);
  try {
    await new Promise((res) => setImmediate(res));
    assert.strictEqual(r.tab.cwd, "/tmp/w");
    assert.strictEqual(r.tab.cwdResolved, "/private/tmp/w");
  } finally { r.cleanup(); }
});

test("a session with no link in its folder leaves cwdResolved empty", async () => {
  const r = linkTab("w", [{ id: "s1", cwd: "/home/u/w", runtime: "host" }]);
  try {
    await new Promise((res) => setImmediate(res));
    assert.strictEqual(r.tab.cwd, "/home/u/w");
    assert.strictEqual(r.tab.cwdResolved, "");
  } finally { r.cleanup(); }
});

// #418: the server reads one WebSocket message of at most 32 KiB (terminal.go
// inputReadLimit); a bigger one closes the socket (1009), the paste never reaches
// the session and the pane reconnects as if the page reloaded. Input goes out in
// pieces of at most INPUT_CHUNK_BYTES, in order, so the bytes the PTY gets are the
// ones typed or pasted.
const { inputChunks, INPUT_CHUNK_BYTES } = require("../static/terminal-tab.js");
const joinBytes = (parts) => Buffer.concat(parts.map((p) => Buffer.from(p))).toString("utf8");
const bigText = (n) => { let s = ""; for (let i = 0; s.length < n; i++) s += "dòng " + i + " Tiếng Việt có dấu ✓\r"; return s.slice(0, n); };

test("a small input is one piece, unchanged (#418)", () => {
  const b = new TextEncoder().encode("ls -la\r");
  const parts = inputChunks(b);
  assert.strictEqual(parts.length, 1);
  assert.strictEqual(parts[0], b, "the fast path sends the encoded bytes as they are");
});

test("a 100 KiB input goes out in pieces under the limit whose bytes join to the original (#418)", () => {
  const text = bigText(100 * 1024);
  const b = new TextEncoder().encode(text);
  const parts = inputChunks(b);
  assert.ok(parts.length >= Math.ceil(b.length / INPUT_CHUNK_BYTES), String(parts.length));
  for (const p of parts) assert.ok(p.length > 0 && p.length <= INPUT_CHUNK_BYTES, String(p.length));
  assert.strictEqual(joinBytes(parts), text, "split mid-character is fine: the PTY gets the bytes in order");
});

test("the piece size leaves room under the server's 32 KiB message limit (#418)", () => {
  assert.ok(INPUT_CHUNK_BYTES > 0 && INPUT_CHUNK_BYTES <= 16 * 1024, String(INPUT_CHUNK_BYTES));
});

function inputRig() {
  const { TerminalTab } = require("../static/terminal-tab.js");
  const sent = [];
  global.WebSocket = { OPEN: 1 };
  global.enc = new TextEncoder(); // app.js's, as in the browser
  const tab = Object.create(TerminalTab.prototype);
  tab.ws = { readyState: 1, send(m) { sent.push(m); } };
  tab.replayingOld = () => false;
  return { tab, sent, restore: () => { delete global.WebSocket; delete global.enc; } };
}

test("a 100 KiB paste typed into the terminal, sendText and sendKey all go out in pieces, in order (#418)", () => {
  const text = bigText(100 * 1024);
  const safe = text.replace(/\r/g, " "); // sendText refuses a newline; a paste carries them
  for (const [name, call, want] of [["onInput", (t) => t.onInput(text), text], ["sendText", (t) => t.sendText(safe), safe], ["sendKey", (t) => t.sendKey(text), text]]) {
    const r = inputRig();
    try {
      const ret = call(r.tab);
      if (name !== "onInput") assert.strictEqual(ret, true, name);
      assert.ok(r.sent.length > 1, name + " sent " + r.sent.length + " message(s)");
      for (const m of r.sent) assert.ok(m.length <= INPUT_CHUNK_BYTES, name + ": " + m.length);
      assert.strictEqual(joinBytes(r.sent), want, name);
    } finally { r.restore(); }
  }
});

// --- the click on a resolved name (Task 9) -------------------------------------------------------------------------
// openResolved opens what the server found: one candidate directly, several as the list in the viewer, none (gone since the
// hover) through today's openClickedPath. Before it opens it asks again in detail mode, which merges identical copies elsewhere
// and says whether another checkout holds a different version; a failed detail request falls back to the hover's answer.
const c0 = (rel, over) => Object.assign({ path: "/w/" + rel, rel, worktree: "", mtime: 10, match: "exact", same: 0 }, over);
function clickTab(detail) {
  const tab = Object.create(TerminalTab.prototype);
  tab.cwd = "/w";
  tab.agentCwd = "";
  const log = [];
  tab.resolver = { detail: async (base, token) => { log.push(["detail", base, token]); return typeof detail === "function" ? detail(token) : detail; } };
  tab.openClickedPath = (t, o) => log.push(["clicked", t, o]);
  global.openFile = (p, o) => log.push(["openFile", p, o]);
  return { tab, log, done: () => { delete global.openFile; } };
}
const linkOf = (token, result, line, col) => ({ text: token, token, result, line, col });

test("one candidate opens it directly", async () => {
  const differ = [{ path: "/w/.claude/worktrees/a/docs/x.md", worktree: "a", mtime: 20 }];
  const r = clickTab({ token: "docs/x.md", candidates: [c0("docs/x.md", { differ })], more: false, elsewhere: false });
  try {
    await r.tab.openResolved(linkOf("docs/x.md", { token: "docs/x.md", candidates: [c0("docs/x.md")], more: false, elsewhere: false }, 12, 3));
    assert.deepStrictEqual(r.log, [
      ["detail", "/w", "docs/x.md"], // asked at the click: only detail mode says whether another checkout differs
      ["openFile", "/w/docs/x.md", { line: 12, col: 3, differ: [{ ...differ[0], rel: "docs/x.md" }] }],
    ]);
  } finally { r.done(); }
  const plain = clickTab({ token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false });
  try {
    await plain.tab.openResolved(linkOf("a.md", { token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false }));
    assert.deepStrictEqual(plain.log[1], ["openFile", "/w/a.md", { line: undefined, col: undefined }], "no different version: no differ, no from");
  } finally { plain.done(); }
});

test("several in the checkout open the picker with the token's line", async () => {
  const two = [c0("a/index.html"), c0("b/index.html", { mtime: 5 })];
  const r = clickTab({ token: "index.html", candidates: two, more: true, elsewhere: false });
  r.tab.agentCwd = "/w/.claude/worktrees/t"; // the base follows the agent
  try {
    await r.tab.openResolved(linkOf("index.html", { token: "index.html", candidates: two, more: true, elsewhere: false }, 7, 2));
    assert.deepStrictEqual(r.log, [
      ["detail", "/w/.claude/worktrees/t", "index.html"],
      ["openFile", "pick:/w/.claude/worktrees/t/index.html", { line: 7, col: 2, pick: { token: "index.html", items: two, more: true, elsewhere: false } }],
    ]);
  } finally { r.done(); }
});

test("elsewhere asks detail before opening", async () => {
  // The hover saw two copies in other checkouts; detail mode finds them identical and merges them into one.
  const hover = { token: "x.md", candidates: [c0("x.md", { path: "/w/.claude/worktrees/a/x.md", worktree: "a" }), c0("x.md", { path: "/w/.claude/worktrees/b/x.md", worktree: "b" })], more: false, elsewhere: true };
  const merged = { token: "x.md", candidates: [c0("x.md", { path: "/w/.claude/worktrees/a/x.md", worktree: "a", same: 1 })], more: false, elsewhere: true };
  const r = clickTab(merged);
  try {
    await r.tab.openResolved(linkOf("x.md", hover, 4));
    assert.deepStrictEqual(r.log, [
      ["detail", "/w", "x.md"],
      ["openFile", "/w/.claude/worktrees/a/x.md", { line: 4, col: undefined, from: "a" }],
    ], "one version left: it opens, saying where it came from");
  } finally { r.done(); }
  const main = clickTab({ token: "x.md", candidates: [c0("x.md")], more: false, elsewhere: true });
  try {
    await main.tab.openResolved(linkOf("x.md", hover));
    assert.deepStrictEqual(main.log[1], ["openFile", "/w/x.md", { line: undefined, col: undefined, from: "" }], "the main checkout is from \"\"");
  } finally { main.done(); }
});

test("detail failure falls back to the hover answer", async () => {
  const two = [c0("a/x.go"), c0("b/x.go")];
  const r = clickTab(null);
  try {
    await r.tab.openResolved(linkOf("x.go", { token: "x.go", candidates: two, more: false, elsewhere: false }, 9));
    assert.deepStrictEqual(r.log, [
      ["detail", "/w", "x.go"],
      ["openFile", "pick:/w/x.go", { line: 9, col: undefined, pick: { token: "x.go", items: two, more: false, elsewhere: false } }],
    ]);
  } finally { r.done(); }
  const rejects = clickTab(() => { throw new Error("boom"); });
  try {
    await rejects.tab.openResolved(linkOf("a.md", { token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false }));
    assert.deepStrictEqual(rejects.log[1], ["openFile", "/w/a.md", { line: undefined, col: undefined }], "a detail that throws is a failure too");
  } finally { rejects.done(); }
});

test("a name with no file at all falls back to today's not-found path", async () => {
  const r = clickTab({ token: "gone.md", candidates: [], more: false, elsewhere: false });
  try {
    await r.tab.openResolved(linkOf("gone.md", { token: "gone.md", candidates: [], more: false, elsewhere: false }, 5, 1));
    assert.deepStrictEqual(r.log, [["detail", "/w", "gone.md"], ["clicked", "gone.md", { line: 5, col: 1 }]]);
  } finally { r.done(); }
  // The hover found a file and the detail request came back empty (cut short, or the file went): the hover's hit opens, it is
  // not replaced by nothing. The viewer says if the file is gone.
  const cut = clickTab({ token: "gone.md", candidates: [], more: false, elsewhere: false });
  try {
    await cut.tab.openResolved(linkOf("gone.md", { token: "gone.md", candidates: [c0("gone.md", { path: "/w/.claude/worktrees/a/gone.md", worktree: "a" })], more: false, elsewhere: true }, 5, 1));
    assert.deepStrictEqual(cut.log, [["detail", "/w", "gone.md"], ["openFile", "/w/.claude/worktrees/a/gone.md", { line: 5, col: 1, from: "a" }]]);
  } finally { cut.done(); }
  // The base went away since the hover (no session cwd): nothing to ask, today's path.
  const nb = clickTab({ token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false });
  nb.tab.cwd = "";
  try {
    await nb.tab.openResolved(linkOf("a.md", { token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false }));
    assert.deepStrictEqual(nb.log, [["clicked", "a.md", { line: undefined, col: undefined }]]);
  } finally { nb.done(); }
});

test("a tab closed while detail was asked opens nothing", async () => {
  let release;
  const gate = new Promise((res) => { release = res; });
  const r = clickTab(async () => { await gate; return { token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false }; });
  try {
    const p = r.tab.openResolved(linkOf("a.md", { token: "a.md", candidates: [c0("a.md")], more: false, elsewhere: false }));
    r.tab.closed = true; // dispose() ran
    release();
    await p;
    assert.deepStrictEqual(r.log, [["detail", "/w", "a.md"]]);
  } finally { r.done(); }
});

// #480: the folder a tab roots the tree at.
test("a tab takes its folder from the last session list at once, and a lost request leaves it to the next list", async () => {
  global.lastSessions = [{ id: "s1", cwd: "/w/a", cwd_resolved: "/private/w/a", runtime: "box" }];
  const r = linkTab("one", []);
  try {
    assert.deepStrictEqual([r.tab.cwd, r.tab.cwdResolved, r.tab.runtime], ["/w/a", "/private/w/a", "box"]);
  } finally { r.cleanup(); delete global.lastSessions; }
  const q = linkTab("one", []); // no list yet, and the tab's own request names nothing
  try {
    await new Promise((ok) => setImmediate(ok));
    assert.strictEqual(q.tab.cwd, "");
    assert.strictEqual(q.tab.learnWhere({ id: "s1", runtime: "host" }), false, "a record with no folder teaches the tier only");
    assert.strictEqual(q.tab.runtime, "host");
    assert.strictEqual(q.tab.learnWhere({ id: "s1", cwd: "/w/b" }), true);
    assert.strictEqual(q.tab.learnWhere({ id: "s1", cwd: "/w/b" }), false, "known already");
    assert.deepStrictEqual([q.tab.cwd, q.tab.cwdResolved], ["/w/b", ""]);
  } finally { q.cleanup(); }
});
