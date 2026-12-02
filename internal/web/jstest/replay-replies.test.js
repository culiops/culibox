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
  "\x1bP>|xterm.js(5.5.0)\x1b\\",      // DCS (XTVERSION)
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

test("while the replay is parsed, a reply is dropped and a key still goes through", () => {
  const r = inputRig({ hold: 1 });
  const warn = console.warn; console.warn = () => {};
  try {
    for (const reply of REPLIES) r.tab.onInput(reply);
    r.tab.onInput("a");
    assert.deepStrictEqual(r.sent, ["a"]);
  } finally { console.warn = warn; r.cleanup(); }
});

// A query that arrives live, after the replay, is a program waiting now: it
// must get its answer.
test("after the replay, a reply to a live query is sent", () => {
  const r = inputRig({ hold: 0 });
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

// A ring resync mid-session (ESC c + the whole ring) holds again, so its old
// queries are not answered either.
test("a resync frame holds replies again until it is parsed", () => {
  const r = inputRig({ hold: 0, first: false });
  const warn = console.warn; console.warn = () => {};
  try {
    r.tab.term = { write() {} };
    assert.strictEqual(r.tab.holdForReplay(r.tab.replay, "\x1bcold ring"), true);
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
