"use strict";
// An app that runs without a sign-in, on its card, on the run page and in the Turn on dialog (appsmodel.js, appsenable.js). How each connection
// stands is the server's (`unattended` of the card and of the preview: {connection, state, text}, internal/apps/ownrole.go). Only "on" works:
// any other state, also one this page does not know, is a problem of the card. And a run that was taken and could not start (`not_started`).
const test = require("node:test");
const assert = require("node:assert");

const M = require("../static/appsmodel.js");
const E = require("../static/appsenable.js");

const target = (connection, narrowed_by) => ({ provider: "aws", connection, account: "123456789012", identity: "arn:aws:iam::123456789012:role/x", narrowed_by: narrowed_by || "premade_role", actions: ["ce:GetTags"] });
const card = (unattended, over) => Object.assign({
  app: "1cost", project: "web", version: "1.0.0", in_catalog: true, enabled: true, state: "approved", state_text: "Approved: it runs on its schedule, and Run now works", approved: true,
  problems: [], run_now_left: 3, needs_hash: "h1", open_findings: null, sso_connections: [],
  schedule: { cron: "0 7 * * 1", hhmm: "07:00", time_editable: true, next: "2026-12-28T07:00:00+07:00", zone: "+07" },
  approval: { id: "a1", state: "approved", term: "90d", ends: "2027-03-24T10:00:00+07:00", renew: false, power_digest: "d1", targets: unattended.map((u) => target(u.connection)), hosts: [], paid: [] },
  unattended,
}, over);
const ON = { connection: "sandbox", state: "on" };
const BROKEN = { connection: "sandbox", state: "broken", text: 'CuliBox\'s key for the connection "sandbox" is not on this computer any more: press Fix or Turn off for it under Credentials' };
const NOT_COVERED = { connection: "prod", state: "not_covered", text: 'The AWS file that is applied does not cover this app on the connection "prod": apply the updated file, then press Check and Turn on, or press Turn off' };
const OFF = { connection: "sandbox", state: "off", text: 'Running without a sign-in is off for the connection "sandbox", but this app is still approved for it: press Turn off again, or confirm the app' };
const NOW = Date.parse("2026-12-24T15:00:00+07:00");
const model = (c, o) => M.appsCardModel(c, Object.assign({ now: NOW }, o));
const kinds = (m) => m.lines.map((l) => l.kind);
const own = (m) => m.lines.filter((l) => l.kind === "own").map((l) => l.text);

test("on: one quiet line, and nothing else of the card changes", () => {
  const m = model(card([ON]));
  assert.deepStrictEqual(own(m), ["Runs without you."]);
  assert.deepStrictEqual(m.problems, []);
  const before = model(card([ON], { unattended: undefined }));
  assert.deepStrictEqual(Object.assign({}, m, { lines: m.lines.filter((l) => l.kind !== "own") }), before);
  assert.deepStrictEqual(own(model(card([ON], { state: "running", state_text: "Running now" }))), ["Runs without you."]);
});

test("the line is not said of an app that does not run by itself, or that still waits for a sign-in somewhere", () => {
  const firstTrial = card([ON], { state: "running", state_text: "Running now", approved: false });
  firstTrial.approval.state = "trial";
  const none = {
    "in trial": card([ON], { state: "trial", approved: false }), "waiting for approval": card([ON], { state: "waiting_approval" }), held: card([ON], { state: "held" }),
    "another problem": card([ON], { problems: [{ kind: "egress", text: "x", fix: "add_host", host: "a.example.net" }] }),
    "its first trial runs": firstTrial, off: card([ON], { state: "off", enabled: false }), "no state from the server": card([ON], { unattended: undefined }),
  };
  for (const [name, c] of Object.entries(none)) assert.deepStrictEqual(own(model(c)), [], name);
  const half = card([ON]);
  half.approval.targets.push(target("prod", "per_task"));
  assert.deepStrictEqual(own(model(half)), [], "the other connection needs a sign-in");
  assert.deepStrictEqual(own(model(card([ON]), { readOnly: true })), []);
});

test("nor beside a line that says its scheduled runs do not happen", () => {
  assert.deepStrictEqual(own(model(card([ON]), { vmOff: true })), []);
  const lost = (trigger) => own(model(card([ON], { not_started: { trigger, text: "x" } })));
  assert.deepStrictEqual([lost("schedule"), lost("catch_up"), lost("now")], [[], [], ["Runs without you."]]);
});

test("broken, not covered, off, or a state this page does not know: a problem, with Fix and Turn off, and nothing promises a run", () => {
  const odd = { connection: "sandbox", state: "resting", text: 'The connection "sandbox" rests' };
  for (const u of [BROKEN, NOT_COVERED, OFF, odd]) {
    for (const phone of [false, true]) {
      const m = model(card([u]), { phone });
      assert.deepStrictEqual(m.problems, [{ kind: "own_role", text: u.text, fix: { id: "own_role", label: "Fix", connection: u.connection }, off: { label: "Turn off" }, note: "" }], u.state);
      assert.deepStrictEqual([m.actions, m.stateText, own(m)], [[], "", []], u.state);
      assert.ok(!kinds(m).includes("next"), u.state + ": no next run");
    }
    for (const state of ["trial", "waiting_approval"]) assert.deepStrictEqual(model(card([u], { state, approve_run: "00112233aabbccdd" })).actions, [], u.state + ", " + state);
  }
});

test("a state with no words, or none at all, is still a problem that names its connection", () => {
  const want = 'This app cannot get into the connection "sandbox" without you now';
  for (const u of [{ connection: "sandbox", state: "surprise" }, { connection: "sandbox" }, { connection: "sandbox", state: "broken", text: "" }, { connection: "sandbox", state: "ON" }]) {
    assert.deepStrictEqual(model(card([u])).problems.map((p) => p.text), [want], JSON.stringify(u));
  }
});

test("of several connections each that is not on is named, and one that is on beside it says nothing", () => {
  const stopping = { connection: "prod", state: "broken", text: "Turning off is not finished: press Turn off again" };
  const m = model(card([ON, NOT_COVERED]));
  assert.deepStrictEqual([own(m), m.problems.map((p) => [p.text, p.fix.connection]), m.actions], [[], [[NOT_COVERED.text, "prod"]], []]);
  assert.deepStrictEqual(model(card([BROKEN, stopping])).problems.map((p) => p.text), [BROKEN.text, 'The connection "prod": Turning off is not finished: press Turn off again']);
});

test("words that the state line has already are not said twice; the buttons stay", () => {
  const m = model(card([BROKEN], { state: "held", state_text: BROKEN.text }));
  assert.strictEqual(m.stateText, BROKEN.text);
  assert.deepStrictEqual(m.problems.map((p) => [p.text, p.fix.label]), [["", "Fix"]]);
});

test("beside the server's own problems it is one more; an app that is off, and an older server, have none", () => {
  const m = model(card([BROKEN], { problems: [{ kind: "egress", text: "x", fix: "add_host", host: "a.example.net" }] }));
  assert.deepStrictEqual(m.problems.map((p) => p.kind), ["egress", "own_role"]);
  assert.deepStrictEqual(model(card([BROKEN], { state: "off", enabled: false })).problems, []);
  assert.deepStrictEqual(model(card([], { unattended: "x" })).problems, []);
});

test("a store that can only be read: the problem is said, with nothing to press", () => {
  assert.deepStrictEqual(model(card([BROKEN]), { readOnly: true }).problems.map((p) => [p.text, p.fix, p.off]), [[BROKEN.text, null, null]]);
});

test("the problem is said before a renewal, as every problem is", () => {
  const c = card([BROKEN]);
  c.approval.renew = true;
  assert.strictEqual(M.appsApprovalNotice(c, { now: NOW }), null);
  c.unattended = [ON];
  assert.strictEqual(M.appsApprovalNotice(c, { now: NOW }).kind, "ends");
});

// ---- a run that could not start ----

test("a run that was taken and could not start is told in one line, by what asked for it", () => {
  const said = (trigger, over) => model(card([], Object.assign({ not_started: { at: "2026-12-24T14:00:00+07:00", trigger, text: "this app is already running" } }, over))).lines.filter((l) => l.kind === "notstarted").map((l) => l.text);
  assert.deepStrictEqual(said("trial", { state: "trial" }), ["The trial could not start: this app is already running"]);
  assert.deepStrictEqual(said("now"), ["The run could not start: this app is already running"]);
  assert.deepStrictEqual(said("schedule"), ["The scheduled run could not start: this app is already running"]);
  assert.deepStrictEqual(said("catch_up"), ["The catch-up run could not start: this app is already running"]);
  assert.deepStrictEqual(said("other"), ["The run could not start: this app is already running"]);
  for (const not_started of [null, "x", {}, { trigger: "now", text: "" }]) assert.deepStrictEqual(said("now", { not_started }), [], JSON.stringify(not_started));
  assert.deepStrictEqual(said("now", { state: "off", enabled: false }), []);
});

test("the button to try again stays, and a slot that could not start is not also told as slept through", () => {
  const slot = "2026-12-21T07:00:00+07:00";
  const last_run = { id: "00112233aabbccdd", trigger: "schedule", state: "skipped", class: "skipped_missed", slot, created: slot };
  const m = model(card([], { last_run, not_started: { trigger: "schedule", slot, text: "the app is no longer in the catalog" } }));
  assert.ok(kinds(m).includes("notstarted") && !kinds(m).includes("last"));
  assert.deepStrictEqual(m.actions.map((a) => a.id), ["run"]);
  for (const not_started of [{ trigger: "now", text: "x" }, { trigger: "schedule", slot: "2026-12-14T07:00:00+07:00", text: "x" }, { trigger: "schedule", text: "x" }]) {
    const k = kinds(model(card([], { last_run, not_started })));
    assert.ok(k.includes("notstarted") && k.includes("last"), JSON.stringify(not_started));
  }
});

// ---- the Turn on dialog ----

const reply = (over) => Object.assign({
  app: "1cost", version: "1.0.0", needs_hash: "h1", power_digest: "d1", summary: "Reads Cost Explorer", sources: [], targets: [], picks: [], unmet: [], actions: [], hosts: [], params: [], sso_connections: [], enabled: false,
}, over);
const dialog = (over, mode) => {
  const st = E.appsEnNew({ mode: mode || "enable", project: "web", app: "1cost" });
  const a = E.appsEnAsk(st);
  E.appsEnTake(st, a.seq, a.body, reply(over));
  return { v: E.appsEnView(st), body: E.appsEnConfirmBody(st, {}) };
};

test("Turn on, not covered: one line says it gets no access there yet and that no trial starts; the press stays, without a trial", () => {
  const { v, body } = dialog({ unattended: [NOT_COVERED] });
  assert.deepStrictEqual(v.own, [NOT_COVERED.text + ". Until then this app gets no AWS access there, and no trial starts now."]);
  assert.strictEqual(v.ready.ok, true);
  assert.strictEqual(v.confirmLabel, "Turn on");
  assert.strictEqual("run_trial" in body, false);
  assert.strictEqual(v.note, "Nothing runs on its schedule until you run a trial and approve what it did.");
});

test("Turn on, broken, off or unknown: the same; on, or an older server: as it was", () => {
  for (const u of [BROKEN, OFF, { connection: "sandbox", state: "resting" }]) {
    const { v, body } = dialog({ unattended: [u] });
    assert.ok(v.own.length === 1 && v.own[0].endsWith("Until then this app gets no AWS access there, and no trial starts now."), u.state);
    assert.ok(!("run_trial" in body), u.state);
  }
  for (const over of [{ unattended: [ON] }, {}]) {
    const { v, body } = dialog(over);
    assert.deepStrictEqual([v.own, v.confirmLabel, body.run_trial], [[], "Turn on and run a trial", true]);
  }
});

test("several connections: a line each, and the trial once", () => {
  const { v } = dialog({ unattended: [ON, BROKEN, NOT_COVERED] });
  assert.deepStrictEqual(v.own, [BROKEN.text + ". Until then this app gets no AWS access there.", NOT_COVERED.text + ". Until then this app gets no AWS access there, and no trial starts now."]);
});

test("an app that comes back with its approval, and a confirm again: no word of a trial, and no promise that it runs", () => {
  const kept = dialog({ existing: true, keeps_approval: true, unattended: [BROKEN] }).v;
  assert.deepStrictEqual(kept.own, [BROKEN.text + ". Until then this app gets no AWS access there."]);
  assert.strictEqual(kept.note, "It continues where it stopped: its data and history are kept, and it keeps your approval.");
  assert.deepStrictEqual(dialog({ unattended: [BROKEN] }, "reconfirm").v.own, [BROKEN.text + ". Until then this app gets no AWS access there."]);
});
