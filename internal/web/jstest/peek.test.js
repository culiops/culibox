"use strict";
// Replies are ON for the assertions below; the kill-switch group at the end turns them off.
globalThis.repliesEnabled = true;
const test = require("node:test");
const assert = require("node:assert");
const { peekState, replyTextError, sendState, notWaitingReason, offerEnableReplies, sheetGateInput, optinChecked } = require("../static/peek.js");

test("peekState distinguishes the empty cases", () => {
  // 200 with text: normal
  assert.deepEqual(peekState(true, 200, { text: "hi" }),
    { kind: "text", text: "hi" });
  // 200 with no text: the agent has not spoken yet
  assert.deepEqual(peekState(true, 200, { text: "" }),
    { kind: "empty", text: "No message yet." });
  // 204 on a claude session: transcript could not be read
  assert.deepEqual(peekState(true, 204, null),
    { kind: "notranscript", text: "Transcript not readable for this session." });
  // 204 on a non-claude session: expected, not an error
  assert.deepEqual(peekState(false, 204, null),
    { kind: "unsupported", text: "Only Claude sessions report a summary." });
});

test("peekState does not blame the transcript for a dead connection", () => {
  // status 0 is app.js's catch arm: the request never completed. It must not
  // fall through to the transcript wording, which sends the reader to look in
  // the wrong place — and it outranks the claude test, because a request that
  // never happened says nothing about which agent this is.
  const off = peekState(true, 0, null);
  assert.equal(off.kind, "offline");
  assert.match(off.text, /reach the server/);
  assert.deepEqual(peekState(false, 0, null), off);
});

test("replyTextError rejects empty, newline and control characters", () => {
  assert.equal(replyTextError("looks fine"), "");
  assert.equal(replyTextError(""), "empty");
  assert.equal(replyTextError("   "), "empty");
  assert.equal(replyTextError("two\nlines"), "newline");
  assert.equal(replyTextError("bell\x07"), "control");
  assert.equal(replyTextError("esc\x1b[31m"), "control");
  assert.equal(replyTextError("del\x7f"), "control");
  // A tab is a control character too: it triggers completion in a TUI.
  assert.equal(replyTextError("a\tb"), "control");
});

test("sendState enables only when all three guards pass", () => {
  const ok = { replyable: true, activity: "waiting", pending: false };
  assert.deepEqual(sendState(ok), { enabled: true, reason: "" });
  assert.deepEqual(sendState({ ...ok, replyable: false }),
    { enabled: false, reason: "Enable replies for this session first." });
  assert.deepEqual(sendState({ ...ok, activity: "working" }),
    { enabled: false, reason: "Session is working — wait until it stops." });
  assert.deepEqual(sendState({ ...ok, pending: true }),
    { enabled: false, reason: "Session is inside a tool call. Open the tab to answer it." });
  // replyable is checked first: the most actionable message wins.
  assert.equal(sendState({ replyable: false, activity: "working", pending: true }).reason,
    "Enable replies for this session first.");
});

test("sendState reports pending before activity, matching canReply", () => {
  // A session on a permission prompt redraws it, which keeps resetting the
  // idle timer — so the most common blocked state arrives here as
  // working+pending. Testing activity first told the operator to "wait until
  // it stops" about a session that had already stopped and was waiting on
  // them. The refusal is identical either way; only the words change. This
  // order must stay in step with canReply in internal/session/peek.go.
  const st = sendState({ replyable: true, activity: "working", pending: true });
  assert.equal(st.enabled, false);
  assert.equal(st.reason, "Session is inside a tool call. Open the tab to answer it.");
});

// reply_ready is the server's own SendMessage verdict (List). When present it
// decides, so the control never offers a send the server refuses nor blocks
// one it accepts; an older server that does not send it keeps today's gate.
test("sendState: a waiting session the server is not ready for says it is finishing its turn", () => {
  const st = sendState({ replyable: true, activity: "waiting", pending: false, need: "turn", reply_ready: false });
  assert.deepEqual(st, { enabled: false, reason: "Session is finishing its turn — try again in a moment." });
});

// The mobile reply sheet outlives many polls: it must gate on the poll's live
// copy of the session, not the copy it was opened with, or Send stays shut
// after reply_ready (or an opt-in) turns true until the sheet is reopened.
test("sheetGateInput: the poll's live copy wins over the copy the sheet opened with", () => {
  const opened = { id: "a", replyable: false, activity: "waiting", need: "turn", reply_ready: false };
  const live = { id: "a", replyable: true, activity: "waiting", need: "turn", reply_ready: true };
  assert.deepEqual(sendState(sheetGateInput([{ id: "b" }, live], opened, false, true)), { enabled: true, reason: "" });
});

test("sheetGateInput: before the list has ever loaded, the opened copy decides", () => {
  const opened = { id: "a", replyable: true, activity: "waiting", need: "turn", reply_ready: false };
  assert.deepEqual(sheetGateInput([], opened, false, false),
    { replyable: true, activity: "waiting", reattach: undefined, pending: false, need: "turn", reply_ready: false });
});

test("sheetGateInput: a loaded list without the session closes the gate as ended", () => {
  const opened = { id: "a", replyable: true, activity: "waiting", need: "turn", reply_ready: true };
  assert.deepEqual(sendState(sheetGateInput([{ id: "b" }], opened, false, true)),
    { enabled: false, reason: "Session has ended — there is nothing listening." });
  assert.deepEqual(sendState(sheetGateInput([], { ...opened, replyable: false }, false, true)),
    { enabled: false, reason: "Session has ended — there is nothing listening." }, "ended, not 'enable replies'");
});

test("sheetGateInput: pending is the /peek flag or an ask (an older server without reply_ready)", () => {
  const s = { id: "a", replyable: true, activity: "waiting", need: "turn" };
  assert.strictEqual(sheetGateInput([s], s, true, true).pending, true);
  assert.strictEqual(sheetGateInput([{ ...s, need: "ask" }], s, false, true).pending, true);
  assert.strictEqual(sheetGateInput([s], s, false, true).pending, false);
});

test("sheetGateInput: with reply_ready the /peek flag frozen at open no longer closes the gate", () => {
  // The server's reply_ready already includes the pending check (replyGate):
  // a tool call that ended after the sheet opened must not keep Send shut.
  const live = { id: "a", replyable: true, activity: "waiting", need: "turn", reply_ready: true };
  assert.deepEqual(sendState(sheetGateInput([live], live, true, true)), { enabled: true, reason: "" });
  // An ask is still pending whatever reply_ready says.
  assert.strictEqual(sheetGateInput([{ ...live, need: "ask" }], live, false, true).pending, true);
});

// The sheet's "Enable replies" box follows the server's replyable from the
// poll (another tab or device can change it), except while its own POST is in
// flight, when the operator's tick stands.
test("optinChecked: follows the live replyable unless an opt-in POST is in flight", () => {
  const s = { id: "a" };
  assert.strictEqual(optinChecked([{ id: "a", replyable: true }], s, false, false), true);
  assert.strictEqual(optinChecked([{ id: "a", replyable: false }], s, false, true), false);
  assert.strictEqual(optinChecked([{ id: "a", replyable: false }], s, true, true), true, "in flight: keep the tick");
  assert.strictEqual(optinChecked([], s, false, true), true, "not listed: leave it");
});

test("sendState: a refusal that is not a finishing turn gets neutral words, never 'try again'", () => {
  // need "turn" is the server saying it read the transcript: without it (an
  // unreadable transcript is a permanent refusal) or unknown, do not promise.
  for (const need of ["", undefined, "sso"]) {
    assert.deepEqual(sendState({ replyable: true, activity: "waiting", pending: false, need, reply_ready: false }),
      { enabled: false, reason: "Session is not ready for a message right now." }, String(need));
  }
});

test("sendState: the server's ready verdict opens a session the dot shows working (background shell)", () => {
  assert.deepEqual(sendState({ replyable: true, activity: "working", pending: false, reply_ready: true }), { enabled: true, reason: "" });
});

test("sendState: a working session the server refuses keeps the activity's own words", () => {
  assert.deepEqual(sendState({ replyable: true, activity: "working", pending: false, reply_ready: false }),
    { enabled: false, reason: "Session is working — wait until it stops." });
});

test("sendState: opt-in and pending still come first whatever reply_ready says", () => {
  assert.equal(sendState({ replyable: false, activity: "waiting", reply_ready: true }).reason, "Enable replies for this session first.");
  assert.equal(sendState({ replyable: true, activity: "waiting", pending: true, reply_ready: true }).enabled, false);
});

test("sendState: without reply_ready (an older server) the activity decides, as before", () => {
  assert.deepEqual(sendState({ replyable: true, activity: "waiting", pending: false }), { enabled: true, reason: "" });
  assert.equal(sendState({ replyable: true, activity: "working", pending: false }).enabled, false);
});

test("notWaitingReason does not tell a dead session to keep working", () => {
  assert.match(notWaitingReason({ activity: "working" }), /wait until it stops/);
  // "wait until it stops" used to be shown for all four: an agent that has
  // exited or crashed being told to wait until it stops is wrong in a way an
  // operator notices immediately.
  assert.match(notWaitingReason({ activity: "done" }), /ended/);
  assert.match(notWaitingReason({ activity: "crashed" }), /crashed/);
  assert.match(notWaitingReason({ activity: "detached" }), /detached/);
  for (const a of ["done", "crashed", "detached"]) {
    assert.doesNotMatch(notWaitingReason({ activity: a }), /wait until it stops/);
  }
  // An activity value this client does not know about still gets a sentence,
  // never an empty reason next to a disabled button.
  assert.equal(notWaitingReason({ activity: "something-new" }), "Session is not ready for a message.");
});

test("notWaitingReason tells an idle session to be prompted in its terminal", () => {
  assert.match(notWaitingReason({ activity: "idle" }), /terminal/);
  assert.doesNotMatch(notWaitingReason({ activity: "idle" }), /wait until it stops/);
});

// #484: true in both states: the server is still trying, or it gave up and a person has to press Reattach.
test("notWaitingReason: a detached session says what is happening to it", () => {
  const trying = "Session is detached \u2014 CuliBox is reattaching it. Try again in a moment.";
  assert.equal(notWaitingReason({ activity: "detached" }), trying);
  assert.equal(notWaitingReason({ activity: "detached", reattach: "trying" }), trying);
  assert.equal(notWaitingReason({ activity: "detached", reattach: "failed" }), "Session is detached \u2014 open it and press Reattach first.");
  assert.equal(notWaitingReason(null), "Session is not ready for a message.");
});

test("sendState through sheetGateInput: the reply sheet follows the poll from reattaching to gave up", () => {
  const opened = { id: "a", replyable: true, activity: "detached", status: "detached", reattach: "trying" };
  const reason = (live) => sendState(sheetGateInput([live], opened, false, true)).reason;
  assert.match(reason(opened), /is reattaching it/);
  assert.match(reason({ ...opened, reattach: "failed" }), /press Reattach first/);
  assert.match(reason({ ...opened, reattach: "failed", reply_ready: false }), /press Reattach first/);
});

test("offerEnableReplies: a live claude that has not opted in", () => {
  assert.strictEqual(offerEnableReplies({ claude: true, replyable: false }), true);
  assert.strictEqual(offerEnableReplies({ claude: true, replyable: true }), false);
  assert.strictEqual(offerEnableReplies({ claude: false, replyable: false }), false);
  assert.strictEqual(offerEnableReplies({ claude: true, replyable: false, exited: true }), false);
  assert.strictEqual(offerEnableReplies(null), false);
});

// The button must appear exactly where the gate's reason names the missing
// opt-in — the two must not drift apart.
test("offerEnableReplies agrees with sendState's not-replyable reason", () => {
  const why = "Enable replies for this session first.";
  for (const replyable of [true, false]) {
    for (const activity of ["working", "waiting", "idle"]) {
      for (const pending of [true, false]) {
        const s = { claude: true, replyable, activity, pending };
        assert.strictEqual(offerEnableReplies(s), sendState(s).reason === why, JSON.stringify(s));
      }
    }
  }
});

// Kill-switch: the reply gates close unless globalThis.repliesEnabled is the boolean true.
for (const off of [undefined, "true"]) {
  test("reply gates in peek.js are closed when repliesEnabled is " + String(off), () => {
    if (off === undefined) delete globalThis.repliesEnabled; else globalThis.repliesEnabled = off;
    try {
      assert.strictEqual(offerEnableReplies({ claude: true, replyable: false }), false);
      assert.deepEqual(sendState({ replyable: true, activity: "waiting" }), { enabled: false, reason: "" });
    } finally {
      globalThis.repliesEnabled = true;
    }
  });
}
