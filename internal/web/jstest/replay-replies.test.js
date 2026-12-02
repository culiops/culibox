"use strict";
// A reconnect replays the session's output ring into a reset xterm. Queries a
// program sent long ago (cursor position, device attributes, colours, mode
// reports) are in that ring, and xterm answers each one again. Sent on, the
// answers reach the PTY as typed input: a shell then shows
// `2RR0;276;0c11;rgb:0d0d/0f0f/1212…2$y`, one more set per refresh (founder
// report 2026-12-02). While the replay is parsed, replies are dropped; the
// user's keys are not.
const test = require("node:test");
const assert = require("node:assert");
const { TerminalTab, isTerminalReply } = require("../static/terminal-tab.js");
const { ctrlByte } = require("../static/mobileterm.js");

// What the vendored xterm.js sent for `ESC[6n ESC[>c ESC]10;? ESC]11;? ESC[?2026$p`
// (measured 2026-12-02 in Chromium with the CuliBox theme), plus the other
// reply families it can produce.
const REPLIES = [
  "\x1b[2;1R",                         // CPR
  "\x1b[>0;276;0c",                    // DA2
  "\x1b]10;rgb:e6e6/e8e8/ebeb\x1b\\",  // OSC 10, ST
  "\x1b]11;rgb:0d0d/0f0f/1212\x1b\\",  // OSC 11, ST
  "\x1b[?2026;2$y",                    // DECRPM
  "\x1b[?1;2c",                        // DA1
  "\x1b[0n",                           // DSR
  "\x1b[?12;5R",                       // DECXCPR
  "\x1b]11;rgb:0000/0000/0000\x07",    // OSC 11, BEL (the phone theme is black)
  "\x1bP1$r0m\x1b\\",                  // DCS (DECRQSS)
];

// What a person types or does: keys, arrows, F1, Alt+Shift+P, focus and mouse
// reports, a bracketed paste, and a paste that merely contains a reply.
const INPUT = [
  "a", "\r", "\x1b", "\x1b[A", "\x1b[1;5D", "\x1bOP", "\x1bP", "\x1b[I", "\x1b[O",
  "\x1b[<0;3;4M", "\x1b[200~hi\x1b[201~", "x\x1b[2;1R",
];

test("isTerminalReply knows every reply xterm sends for a query", () => {
  for (const r of REPLIES) assert.strictEqual(isTerminalReply(r), true, JSON.stringify(r));
});

test("isTerminalReply never takes what a person types for a reply", () => {
  for (const d of INPUT) assert.strictEqual(isTerminalReply(d), false, JSON.stringify(d));
  assert.strictEqual(isTerminalReply(undefined), false);
});

// A tab with an open socket that records what reaches the PTY.
function inputRig(replay) {
  global.WebSocket = { OPEN: 1 };
  global.enc = new TextEncoder();
  global.ctrlByte = ctrlByte; // a page global (mobileterm.js), like enc (app.js)
  const sent = [];
  const tab = Object.create(TerminalTab.prototype);
  Object.assign(tab, {
    replay, ctrlArmed: false,
    ws: { readyState: 1, send: (b) => sent.push(new TextDecoder().decode(b)) },
  });
  return { tab, sent, cleanup: () => { delete global.WebSocket; delete global.enc; delete global.ctrlByte; } };
}

// The server sends the ring as two frames before any live output: what a viewer
// was already sent, then what nobody was sent yet (Session.deliver). connect()
// holds copy gestures for both (#107) and replies for the first only.
test("while the frame of already-seen output is parsed, a reply is dropped and a key still goes through", () => {
  const r = inputRig({ hold: 2, old: 1, ring: 1 });
  const warn = console.warn; console.warn = () => {};
  try {
    for (const reply of REPLIES) r.tab.onInput(reply);
    r.tab.onInput("a");
    assert.deepStrictEqual(r.sent, ["a"]);
  } finally { console.warn = warn; r.cleanup(); }
});

// Output nobody was sent yet: a new session's startup, or what arrived while no
// one watched. Its program may still be waiting for the answer.
test("while the frame of never-seen output is parsed, a reply is sent", () => {
  const r = inputRig({ hold: 1, old: 0, ring: 0 });
  try {
    r.tab.onInput("\x1b[>0;276;0c");
    assert.deepStrictEqual(r.sent, ["\x1b[>0;276;0c"]);
  } finally { r.cleanup(); }
});

// A query that arrives live, after the replay, is a program waiting now.
test("after the replay, a reply to a live query is sent", () => {
  const r = inputRig({ hold: 0, old: 0, ring: 0 });
  try {
    r.tab.onInput("\x1b[>0;276;0c");
    assert.deepStrictEqual(r.sent, ["\x1b[>0;276;0c"]);
  } finally { r.cleanup(); }
});

test("with no replay at all, a reply is sent", () => {
  const r = inputRig(undefined);
  try {
    r.tab.onInput("\x1b[2;1R");
    assert.deepStrictEqual(r.sent, ["\x1b[2;1R"]);
  } finally { r.cleanup(); }
});

test("the first frame is old output, the second the never-seen ring, the rest live", () => {
  const r = inputRig(undefined);
  try {
    const rp = { hold: 2, old: 1, ring: 2 };
    assert.strictEqual(r.tab.holdForReplay(rp, "seen"), "old");
    assert.strictEqual(r.tab.holdForReplay(rp, "unseen"), "ring");
    assert.strictEqual(r.tab.holdForReplay(rp, "live"), null);
    assert.deepStrictEqual(rp, { hold: 2, old: 1, ring: 0 }, "the holds were taken in connect()");
  } finally { r.cleanup(); }
});

// A ring resync mid-session (ESC c + the whole ring) is old output again: its
// queries were answered when they were live.
test("a resync frame holds replies again until it is parsed", () => {
  const r = inputRig({ hold: 0, old: 0, ring: 0 });
  const warn = console.warn; console.warn = () => {};
  try {
    assert.strictEqual(r.tab.holdForReplay(r.tab.replay, "\x1bcold ring"), "old");
    assert.deepStrictEqual(r.tab.replay, { hold: 1, old: 1, ring: 0 });
    r.tab.onInput("\x1b]11;rgb:0d0d/0f0f/1212\x1b\\");
    assert.deepStrictEqual(r.sent, []);
  } finally { console.warn = warn; r.cleanup(); }
});

test("the ctrl latch still turns the next key into its control byte", () => {
  const r = inputRig(undefined);
  try {
    r.tab.ctrlArmed = true;
    r.tab.onInput("c");
    assert.deepStrictEqual(r.sent, ["\x03"]);
    assert.strictEqual(r.tab.ctrlArmed, false);
  } finally { r.cleanup(); }
});
