"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { activityClass, connStateLabel, opensAtWords, reattachGaveUp, detachedWhy, sessionConn } = require("../static/activity.js");

test("known states map to their class + human title", () => {
  assert.deepEqual(activityClass("working"), { cls: "dot working", title: "working" });
  assert.deepEqual(activityClass("waiting"), { cls: "dot waiting", title: "waiting for input" });
  assert.deepEqual(activityClass("crashed"), { cls: "dot crashed", title: "crashed" });
  assert.deepEqual(activityClass("done"), { cls: "dot done", title: "exited" });
  assert.deepEqual(activityClass("detached"), { cls: "dot detached", title: "reconnecting" });
  assert.deepEqual(activityClass("idle"), { cls: "dot idle", title: "idle" });
});

test("unknown/missing activity is muted with no crash", () => {
  for (const v of [undefined, null, "", "bogus"]) {
    assert.equal(activityClass(v).cls, "dot unknown", JSON.stringify(v));
  }
});

test("a tab waiting only on an AWS sign-in does not claim to wait for input", () => {
  assert.deepEqual(activityClass("waiting", "sso"), { cls: "dot waiting", title: "AWS sign-in needed" });
  assert.deepEqual(activityClass("waiting", ""), { cls: "dot waiting", title: "waiting for input" });
  assert.equal(activityClass("working", "sso").title, "working", "why only relabels the waiting dot");
});

// F55 (#172): one vocabulary for connection states. The phone's dot titles above
// are unchanged ("reconnecting" stays the phone's word for a detached session);
// the desktop row and dot read this map instead. Plan 7 reuses it on pane bars.
test("connStateLabel: detached, taken over and offline have their one wording, anything else is empty", () => {
  assert.strictEqual(connStateLabel("detached"), "detached \u00b7 reconnecting");
  assert.strictEqual(connStateLabel("taken-over"), "open in another tab");
  assert.strictEqual(connStateLabel("offline"), "offline");
  for (const v of ["", "working", "connected", "taken over", undefined, null, 7]) assert.strictEqual(connStateLabel(v), "", String(v));
});

test("connStateLabel does not touch the dot titles the phone draws", () => {
  assert.strictEqual(activityClass("detached").title, "reconnecting");
  assert.strictEqual(activityClass("working").title, "working");
  assert.strictEqual(activityClass("waiting").title, "waiting for input");
  assert.strictEqual(activityClass("done").title, "exited");
});

test("connStateLabel: ended and crashed are the row sub-line words the pane bars mirror (F55/F56)", () => {
  assert.strictEqual(connStateLabel("ended"), "ended");
  assert.strictEqual(connStateLabel("crashed"), "crashed");
});

test("connStateLabel: stopped and reopening are the row words of a session stopped by a restart", () => {
  assert.strictEqual(connStateLabel("stopped"), "stopped");
  assert.strictEqual(connStateLabel("reopening"), "reopening…");
});

// #495: a stopped session whose folder is closed until write credentials expire opens by itself then.
test("opensAtWords: the reader's own time, rounded up to the minute; nothing when it does not wait", () => {
  const at = (h, m, s, ms) => new Date(2026, 11, 30, h, m, s, ms || 0), now = at(14, 16, 0).getTime();
  assert.strictEqual(opensAtWords(at(14, 32, 0).toISOString(), now), "opens at 14:32");
  assert.strictEqual(opensAtWords(at(14, 32, 0, 1).toISOString(), now), "opens at 14:33", "never too early");
  assert.strictEqual(opensAtWords(at(23, 59, 30).toISOString(), now), "opens at 00:00");
  assert.strictEqual(opensAtWords(at(14, 15, 0).toISOString(), now), "opens in a moment", "a machine that slept");
  for (const v of ["", undefined, null, "soon", "0001-01-01T00:00:00Z"]) assert.strictEqual(opensAtWords(v, now), "", String(v));
});

// #484: the server attaches a lost terminal again by itself and says when it stopped trying (reattach: "failed").
test("reattachGaveUp: only a detached session whose reattach failed; a missing or unknown value is still trying", () => {
  assert.strictEqual(reattachGaveUp({ activity: "detached", status: "detached", reattach: "failed" }), true);
  assert.strictEqual(reattachGaveUp({ activity: "waiting", status: "detached", reattach: "failed" }), true, "the status alone says detached");
  for (const s of [null, undefined, {}, { activity: "detached" }, { activity: "detached", reattach: "trying" },
    { activity: "detached", reattach: "later" }, { activity: "working", status: "live", reattach: "failed" }]) {
    assert.strictEqual(reattachGaveUp(s), false, JSON.stringify(s));
  }
});

test("connStateLabel: a session the server gave up on never reads reconnecting, on the row or in the pane", () => {
  assert.strictEqual(connStateLabel("gave-up"), "detached \u00b7 open it to reattach");
  assert.strictEqual(connStateLabel("gave-up-pane"), "detached \u00b7 the agent is still running");
  assert.strictEqual(connStateLabel("reattach-failed"), "could not reattach \u00b7 the agent is still running");
});

test("the phone's dot: detachedWhy turns 'reconnecting' into 'detached' once the server gave up, and touches nothing else", () => {
  const failed = { activity: "detached", status: "detached", reattach: "failed" };
  assert.strictEqual(detachedWhy(failed), "gave-up");
  assert.deepEqual(activityClass("detached", detachedWhy(failed)), { cls: "dot detached", title: "detached" });
  const trying = { activity: "detached", status: "detached", reattach: "trying" };
  assert.strictEqual(detachedWhy(trying), "");
  assert.strictEqual(activityClass("detached", detachedWhy(trying)).title, "reconnecting");
  assert.strictEqual(activityClass("waiting", "gave-up").title, "waiting for input");
});

test("sessionConn: what a terminal needs from its record; no record is a session that is gone", () => {
  assert.deepEqual(sessionConn(undefined), { status: null, restartBlocked: false, gaveUp: false, attached: false });
  assert.deepEqual(sessionConn({ status: "live", attached: true }), { status: "live", restartBlocked: false, gaveUp: false, attached: true });
  assert.deepEqual(sessionConn({ status: "exited", restart_blocked: true }), { status: "exited", restartBlocked: true, gaveUp: false, attached: false });
  assert.deepEqual(sessionConn({ status: "detached", activity: "detached", reattach: "failed" }),
    { status: "detached", restartBlocked: false, gaveUp: true, attached: false });
});
