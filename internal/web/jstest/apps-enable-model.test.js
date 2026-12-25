"use strict";
// appsenable.js (apps phase 1, task F3): the Turn on / confirm-again dialog as data. The summary, the needs hash, the full-access
// state of each source and the open picks are the server's (POST …/preview, internal/web/apps_api.go appPreview); this model keeps the
// person's picks, ticks and settings, and binds the confirm to the preview that was shown: the confirm posts exactly the picks and ticks
// that preview was asked with, and its needs_hash, never a hash of an older preview.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const M = require("../static/appsenable.js");
const { APPS_SSO_NOTE } = require("../static/appsmodel.js");

const WARN = "Warning: the app's steps would get the full permission set of prod-admin, not limited to the declared actions, and run without anyone watching";
const reply = (over) => Object.assign({
  app: "cost-watch", version: "1.0.0", needs_hash: "h1",
  summary: "Reads Cost Explorer of account 1234… · reaches ce.us-east-1.amazonaws.com and the Claude API · writes nothing · runs Mondays 07:00 (host time) under the default account · up to $0.50 a run in Cost Explorer fees, at most $5.00 a month · one agent run a week",
  sources: [{ name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod", account_id: "123456789012", kind: "assume_role", narrowed: true, ack_required: false, acked: false }],
  picks: [], unmet: [], actions: ["ce:GetCostAndUsage"], hosts: ["api.anthropic.com", "ce.us-east-1.amazonaws.com"], agent: true,
  params: [], sso_connections: [], enabled: false,
}, over);
const ssoSource = (over) => Object.assign({ name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod-admin", account_id: "123456789012", kind: "sso_direct", narrowed: false, ack_required: true, acked: false, ack_fp: "fp1" }, over);
const fresh = (over) => M.appsEnNew(Object.assign({ mode: "enable", project: "infra-prod", app: "cost-watch" }, over));
// One preview round: ask, then the reply comes back for that ask.
function round(st, r) {
  const a = M.appsEnAsk(st);
  assert.ok(M.appsEnTake(st, a.seq, a.body, r));
  return a;
}

// ---- who it signs in as ------------------------------------------------------------------------------------------------------------------

const READER = "arn:aws:iam::123456789012:role/reader";
const tgt = (over) => Object.assign({ provider: "aws", connection: "prod", account: "123456789012", identity: READER, narrowed_by: "per_task", actions: ["ce:GetTags"] }, over);

test("the list names who the app would sign in as, on each connection, from the server's targets", () => {
  const view = (over) => { const st = fresh(); round(st, reply(Object.assign({ power_digest: "d1" }, over))); return M.appsEnView(st); };
  assert.deepStrictEqual(view({ targets: [tgt()] }).signs, [{ text: "Signs in as the role reader", full: READER }]);
  assert.deepStrictEqual(view({ targets: [tgt(), tgt({ connection: "own", identity: "AWSReservedSSO_ReadOnly" })] }).signs.map((s) => s.text),
    ['On "prod" it signs in as the role reader', 'On "own" it signs in with the permission set ReadOnly']);
  assert.deepStrictEqual(view({ targets: [] }).signs, [], "an app with no AWS connection");
  assert.deepStrictEqual(view({}).signs, [], "an older server says nothing of it");
});

test("how it signs in cannot be read now: one line for the whole app, also when only one of its connections cannot be read", () => {
  const src = (over) => Object.assign({ name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod" }, over);
  const signs = (sources) => { const st = fresh(); round(st, reply({ power_digest: "", targets: [], sources })); return M.appsEnView(st).signs; };
  const LINE = [{ text: "CuliBox cannot read who it signs in as", full: "" }];
  assert.deepStrictEqual(signs([src(), src({ name: "b" })]), LINE);
  assert.deepStrictEqual(signs([src(), src({ name: "b", connection: "audit" })]), LINE);
  assert.deepStrictEqual(signs([src({ on: false }), src({ name: "d", aws: false, connection: "" }), src({ name: "e", connection: "" })]), [], "no AWS connection is in use, or it is not picked yet");
});

test("the confirm names the sign-in of the record and the one of now, in the server's data", () => {
  const signing = [{ connection: "prod", approved: true, was: { account: "123456789012", identity: READER, narrowed_by: "per_task" },
    now: { account: "123456789012", identity: "arn:aws:iam::123456789012:role/other", narrowed_by: "per_task" } }];
  const st = fresh({ mode: "reconfirm", lead: "Paused" });
  round(st, reply({ power_digest: "d1", targets: [tgt({ identity: "arn:aws:iam::123456789012:role/other" })], signing }));
  const v = M.appsEnView(st);
  assert.deepStrictEqual(v.changed, ["It signed in as the role reader when you approved it, and signs in as the role other now."]);
  assert.strictEqual(v.signs[0].text, "Signs in as the role other");
  const plain = fresh();
  round(plain, reply({ power_digest: "d1", targets: [tgt()] }));
  assert.deepStrictEqual(M.appsEnView(plain).changed, []);
});

test("the confirm says when a new trial follows", () => {
  const note = (over, mode) => { const st = fresh({ mode: mode || "reconfirm" }); round(st, reply(Object.assign({ power_digest: "d1", existing: true, enabled: true, keeps_approval: false }, over))); return M.appsEnView(st).note; };
  assert.strictEqual(note(), "It needs a new trial after this, and your approval of what it did.");
  assert.strictEqual(note({ keeps_approval: true }), "");
  assert.strictEqual(note({ power_digest: "" }), "", "not worked out");
  assert.strictEqual(note({ keeps_approval: undefined }), "", "an older server does not say");
  assert.notStrictEqual(note({}, "enable"), M.APPS_EN_NEW_TRIAL);
});

// ---- asking and binding ----------------------------------------------------------------------------------------------------------------

test("the first preview asks with no pick and no tick: a full-access box is never pre-ticked", () => {
  const st = fresh();
  assert.deepStrictEqual(M.appsEnAsk(st).body, { picks: {}, acked: {} });
  // Confirming again starts unticked too, whatever the instance accepted before: the person ticks it again.
  assert.deepStrictEqual(M.appsEnAsk(fresh({ mode: "reconfirm" })).body, { picks: {}, acked: {} });
});

test("the confirm posts exactly the picks and ticks the shown preview was asked with, and its needs_hash", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()], summary: "Reads x · " + WARN }));
  M.appsEnTick(st, "prod-admin", true);
  const a = M.appsEnAsk(st);
  assert.deepStrictEqual(a.body, { picks: {}, acked: { "prod-admin": "fp1" } });
  M.appsEnTake(st, a.seq, a.body, reply({ needs_hash: "h2", sources: [ssoSource({ acked: true })] }));
  assert.deepStrictEqual(M.appsEnReady(st), { ok: true, why: "" });
  assert.deepStrictEqual(M.appsEnConfirmBody(st, { weeks: 4 }), { picks: {}, acked: { "prod-admin": "fp1" }, params: { weeks: 4 }, needs_hash: "h2" });
});

test("a pick or tick not yet previewed keeps the confirm off: the hash on screen is not the one for what is ticked now", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()] }));
  assert.ok(M.appsEnReady(st).ok);
  M.appsEnTick(st, "prod-admin", true);
  assert.deepStrictEqual(M.appsEnReady(st), { ok: false, why: M.APPS_EN_READING });
  M.appsEnTick(st, "prod-admin", false);
  // Back to what was shown: the shown preview holds again.
  assert.ok(M.appsEnReady(st).ok);
});

test("stale preview: an older answer that comes after a newer ask is dropped, and the confirm waits for the newest", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()] }));
  M.appsEnTick(st, "prod-admin", true);
  const a1 = M.appsEnAsk(st);
  M.appsEnTick(st, "prod-admin", false);
  const a2 = M.appsEnAsk(st);
  assert.ok(a2.seq > a1.seq);
  // While the newest is out, the confirm is off even though the screen still shows an answer.
  assert.deepStrictEqual(M.appsEnReady(st), { ok: false, why: M.APPS_EN_READING });
  // The newest answers first; the older one comes late and is dropped.
  assert.strictEqual(M.appsEnTake(st, a2.seq, a2.body, reply({ needs_hash: "h-untick", sources: [ssoSource()] })), true);
  assert.strictEqual(M.appsEnTake(st, a1.seq, a1.body, reply({ needs_hash: "h-tick", sources: [ssoSource({ acked: true })] })), false);
  assert.ok(M.appsEnReady(st).ok);
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}), { picks: {}, acked: {}, params: {}, needs_hash: "h-untick" });
});

test("stale preview: the older answer that comes while the newer is still out does not turn the confirm on", () => {
  const st = fresh();
  round(st, reply());
  const a1 = M.appsEnAsk(st);
  const a2 = M.appsEnAsk(st);
  assert.strictEqual(M.appsEnTake(st, a1.seq, a1.body, reply({ needs_hash: "old" })), false);
  assert.strictEqual(M.appsEnReady(st).ok, false);
  M.appsEnTake(st, a2.seq, a2.body, reply({ needs_hash: "new" }));
  assert.strictEqual(M.appsEnConfirmBody(st, {}).needs_hash, "new");
});

test("a failed preview: its words, no summary to confirm; an older failure after a newer ask is dropped", () => {
  const st = fresh();
  const a = M.appsEnAsk(st);
  assert.strictEqual(M.appsEnFail(st, a.seq, "this project does not exist"), true);
  assert.strictEqual(M.appsEnReady(st).ok, false);
  assert.strictEqual(M.appsEnView(st).err, "this project does not exist");
  const b = M.appsEnAsk(st);
  const c = M.appsEnAsk(st);
  assert.strictEqual(M.appsEnFail(st, b.seq, "late"), false);
  M.appsEnTake(st, c.seq, c.body, reply());
  assert.ok(M.appsEnReady(st).ok);
});

// F3 fix round 1 (M1): after a failed preview nothing is being read: the confirm's reason says so (not "Reading…"), and the view offers
// Try again; while a new ask is out, it is "Reading…" again with no Try again.
test("a failed preview: the confirm says to read it again, not that it is reading; Try again is offered until a new ask is out", () => {
  const st = fresh();
  const a = M.appsEnAsk(st);
  M.appsEnFail(st, a.seq, "Could not read what this app asks for: offline");
  assert.deepStrictEqual(M.appsEnReady(st), { ok: false, why: M.APPS_EN_FAILED });
  assert.notStrictEqual(M.APPS_EN_FAILED, M.APPS_EN_READING);
  let v = M.appsEnView(st);
  assert.strictEqual(v.retry, true);
  assert.strictEqual(v.wait, "");
  M.appsEnAsk(st);
  v = M.appsEnView(st);
  assert.strictEqual(v.retry, false);
  assert.strictEqual(M.appsEnReady(st).why, M.APPS_EN_READING);
  // A refused confirm with a summary on screen: its words, no Try again (the summary is there to confirm).
  const shown = fresh();
  round(shown, reply());
  shown.err = "the summary changed";
  assert.strictEqual(M.appsEnView(shown).retry, false);
  // Before the first answer (nothing failed): Reading…, no Try again.
  const f = fresh();
  assert.strictEqual(M.appsEnView(f).retry, false);
  assert.strictEqual(M.appsEnReady(f).why, M.APPS_EN_READING);
});

// F3 fix round 1 (M2): a tick is kept only for a connection the answer still asks a tick for (ack_required). One whose Credentials
// acknowledgement went away loses it, so when the acknowledgement comes back (a new one) its box is drawn unticked; the dialog then asks
// again with what is ticked now (appsEnTake says so).
test("A4: a tick for a connection that no longer asks for one is dropped; when it asks again the box is unticked", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()] }));
  M.appsEnTick(st, "prod-admin", true);
  const a = M.appsEnAsk(st);
  assert.deepStrictEqual(a.body.acked, { "prod-admin": "fp1" });
  // Credentials' acknowledgement was taken away meanwhile.
  assert.strictEqual(M.appsEnTake(st, a.seq, a.body, reply({ sources: [ssoSource({ ack_required: false })] })), true);
  assert.deepStrictEqual(st.acked, {});
  assert.strictEqual(M.appsEnStale(st), true, "what is ticked now is not what was shown: ask again");
  const b = M.appsEnAsk(st);
  assert.deepStrictEqual(b.body.acked, {});
  M.appsEnTake(st, b.seq, b.body, reply({ sources: [ssoSource({ ack_required: false })] }));
  assert.strictEqual(M.appsEnStale(st), false);
  // It comes back, acknowledged again on Credentials: unticked.
  const c = M.appsEnAsk(st);
  M.appsEnTake(st, c.seq, c.body, reply({ sources: [ssoSource()] }));
  assert.strictEqual(M.appsEnView(st).ack[0].checked, false);
  assert.strictEqual(M.appsEnView(st).ack[0].disabled, false);
  // A tick for a connection the answer still asks one for stays; an off source's is dropped.
  M.appsEnTick(st, "prod-admin", true);
  const d = M.appsEnAsk(st);
  M.appsEnTake(st, d.seq, d.body, reply({ sources: [ssoSource({ acked: true })] }));
  assert.deepStrictEqual(st.acked, { "prod-admin": "fp1" });
  assert.strictEqual(M.appsEnStale(st), false);
  // While an ask is out it is not stale: its answer is coming.
  M.appsEnTick(st, "prod-admin", false);
  M.appsEnAsk(st);
  assert.strictEqual(M.appsEnStale(st), false);
  M.appsEnTick(st, "prod-admin", true);
  const e = M.appsEnAsk(st);
  M.appsEnTake(st, e.seq, e.body, reply({ sources: [ssoSource({ on: false })] }));
  assert.deepStrictEqual(st.acked, {});
});

// F3 fix round 2 (item 1): a tick carries the acknowledgement it was given for (the preview's ack_fp). An answer that names another one
// (Credentials acknowledged again while the dialog was open) drops the tick: the box is drawn unticked, and the dialog asks again.
test("A4: a tick names its acknowledgement; a new acknowledgement drops it and the box is unticked", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()] }));
  M.appsEnTick(st, "prod-admin", true);
  const a = M.appsEnAsk(st);
  assert.deepStrictEqual(a.body.acked, { "prod-admin": "fp1" });
  M.appsEnTake(st, a.seq, a.body, reply({ needs_hash: "h-fp1", sources: [ssoSource({ acked: true })] }));
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}).acked, { "prod-admin": "fp1" });
  // The confirm was refused (needs_changed) and read again with the same tick: the answer names fp2.
  const b = M.appsEnAsk(st);
  assert.deepStrictEqual(b.body.acked, { "prod-admin": "fp1" });
  M.appsEnTake(st, b.seq, b.body, reply({ needs_hash: "h-fp2", sources: [ssoSource({ ack_fp: "fp2" })] }));
  assert.deepStrictEqual(st.acked, {});
  assert.strictEqual(M.appsEnStale(st), true);
  assert.strictEqual(M.appsEnView(st).ack[0].checked, false);
  assert.strictEqual(M.appsEnReady(st).ok, false);
  // Ticked again, for fp2.
  const c = M.appsEnAsk(st);
  M.appsEnTake(st, c.seq, c.body, reply({ needs_hash: "h-fp2-plain", sources: [ssoSource({ ack_fp: "fp2" })] }));
  M.appsEnTick(st, "prod-admin", true);
  assert.deepStrictEqual(M.appsEnAsk(st).body.acked, { "prod-admin": "fp2" });
  // A box with no acknowledgement named cannot be ticked.
  const d = fresh();
  round(d, reply({ sources: [ssoSource({ ack_fp: undefined })] }));
  M.appsEnTick(d, "prod-admin", true);
  assert.deepStrictEqual(M.appsEnAsk(d).body.acked, {});
});

test("an open pick keeps the confirm off until a connection is chosen; the pick stays on screen to change it later", () => {
  const st = fresh();
  const picked = reply({ picks: [{ source: "aws", options: ["dev", "prod"] }], sources: [{ name: "aws", label: "AWS costs", on: true, aws: false, kind: "", narrowed: false, ack_required: false, acked: false }] });
  round(st, picked);
  assert.deepStrictEqual(M.appsEnReady(st), { ok: false, why: "Choose an AWS connection first" });
  let v = M.appsEnView(st);
  assert.deepStrictEqual(v.picks, [{ source: "aws", label: "AWS connection for AWS costs", options: ["dev", "prod"], value: "" }]);
  M.appsEnPick(st, "aws", "prod");
  const a = M.appsEnAsk(st);
  assert.deepStrictEqual(a.body, { picks: { aws: "prod" }, acked: {} });
  M.appsEnTake(st, a.seq, a.body, reply({ needs_hash: "h-prod" }));
  assert.ok(M.appsEnReady(st).ok);
  v = M.appsEnView(st);
  assert.deepStrictEqual(v.picks, [{ source: "aws", label: "AWS connection for AWS costs", options: ["dev", "prod"], value: "prod" }]);
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}).picks, { aws: "prod" });
  // Choosing nothing again takes the pick out of what is asked.
  M.appsEnPick(st, "aws", "");
  assert.deepStrictEqual(M.appsEnAsk(st).body, { picks: {}, acked: {} });
});

test("posting: the confirm is off while the confirm is out", () => {
  const st = fresh();
  round(st, reply());
  st.posting = true;
  assert.strictEqual(M.appsEnReady(st).ok, false);
});

// ---- the view ----------------------------------------------------------------------------------------------------------------------------

test("the summary is the server's, one line per part; the AWS actions are listed; enable says it starts with a trial", () => {
  const st = fresh();
  assert.strictEqual(M.appsEnView(st).wait, M.APPS_EN_READING, "nothing shown until the first preview answers");
  round(st, reply());
  const v = M.appsEnView(st);
  assert.strictEqual(v.title, "Turn on cost-watch in infra-prod");
  assert.strictEqual(v.confirmLabel, "Turn on");
  assert.strictEqual(v.wait, "");
  assert.deepStrictEqual(v.summary, [
    "Reads Cost Explorer of account 1234…", "Reaches ce.us-east-1.amazonaws.com and the Claude API", "Writes nothing",
    "Runs Mondays 07:00 (host time) under the default account", "Up to $0.50 a run in Cost Explorer fees, at most $5.00 a month", "One agent run a week",
  ]);
  assert.strictEqual(v.actions, "AWS actions: ce:GetCostAndUsage");
  assert.strictEqual(v.note, M.APPS_EN_TRIAL_NOTE);
  assert.deepStrictEqual(v.ack, []);
  assert.strictEqual(v.sso, "");
});

test("final review B I1: turning on an app that was off says it continues, and whether its approval is kept", () => {
  const view = (over) => { const st = fresh(); round(st, reply(over)); return M.appsEnView(st); };
  // Never on before: a trial, as ever.
  assert.strictEqual(view({ existing: false }).note, M.APPS_EN_TRIAL_NOTE);
  assert.strictEqual(view({}).note, M.APPS_EN_TRIAL_NOTE, "an older server that sends no existing flag");
  // Off, and approved for exactly these needs: continues, approval kept (no trial promised).
  assert.strictEqual(view({ existing: true, enabled: false, keeps_approval: true }).note, M.APPS_EN_KEEPS_NOTE);
  assert.ok(/data and history are kept/.test(M.APPS_EN_KEEPS_NOTE) && /keeps your approval/.test(M.APPS_EN_KEEPS_NOTE) && !/trial/.test(M.APPS_EN_KEEPS_NOTE));
  // Off, and not approved for these needs (never approved, or the needs changed): continues, but starts with a trial.
  const again = view({ existing: true, enabled: false, keeps_approval: false }).note;
  assert.strictEqual(again, M.APPS_EN_AGAIN_NOTE);
  assert.ok(/data and history are kept/.test(again) && /trial/.test(again));
  // Nothing is claimed before the preview is read.
  assert.strictEqual(M.appsEnView(fresh()).note, "");
});

test("confirm again: its own title and button, and the reason it waits", () => {
  const st = fresh({ mode: "reconfirm", lead: "Needs to be confirmed again: v1.1.0 asks for more" });
  round(st, reply());
  const v = M.appsEnView(st);
  assert.strictEqual(v.title, "Confirm cost-watch again");
  assert.strictEqual(v.confirmLabel, "Confirm");
  assert.strictEqual(v.lead, "Needs to be confirmed again: v1.1.0 asks for more");
  assert.strictEqual(v.note, "");
});

test("A4: a full-access connection: the founder's warning moves from the summary to its box, the risk is named, the box is not ticked", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()], summary: "Reads Cost Explorer of account 1234… (this connection cannot be limited to these actions) · writes nothing · " + WARN }));
  const v = M.appsEnView(st);
  assert.deepStrictEqual(v.summary, ["Reads Cost Explorer of account 1234… (this connection cannot be limited to these actions)", "Writes nothing"]);
  assert.strictEqual(v.ack.length, 1);
  const a = v.ack[0];
  assert.strictEqual(a.connection, "prod-admin");
  assert.strictEqual(a.warning, WARN);
  assert.strictEqual(a.risk, M.APPS_EN_RISK);
  assert.strictEqual(a.label, "Let cost-watch use the full access of prod-admin");
  assert.strictEqual(a.checked, false);
  assert.strictEqual(a.disabled, false);
  assert.strictEqual(a.credsFirst, false);
  assert.strictEqual(a.refused, "Not ticked: steps that use prod-admin are refused");
  // Ticked and previewed: no refusal line.
  M.appsEnTick(st, "prod-admin", true);
  const b = M.appsEnAsk(st);
  M.appsEnTake(st, b.seq, b.body, reply({ sources: [ssoSource({ acked: true })], summary: "writes nothing · " + WARN }));
  const w = M.appsEnView(st).ack[0];
  assert.strictEqual(w.checked, true);
  assert.strictEqual(w.refused, "");
});

test("A4 (m6): a warning the summary does not carry is the server's own words, not a second wording", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource()], summary: "writes nothing" }));
  const a = M.appsEnView(st).ack[0];
  assert.strictEqual(a.warning, WARN);
  assert.strictEqual(M.appsEnWarnText("prod-admin"), WARN);
});

test("A4 (m6): the server's ack_warning is the box's warning as it is, and the summary's copy of it is dropped, whatever the connection is called", () => {
  const conn = "prod \u00b7 admin, ro"; // the summary's own " · " separator and the ", " the old match looked for
  const w = M.appsEnWarnText(conn);
  const st = fresh();
  round(st, reply({ sources: [ssoSource({ connection: conn, ack_warning: w })], summary: "Reads Cost Explorer \u00b7 writes nothing \u00b7 " + w }));
  const v = M.appsEnView(st);
  assert.strictEqual(v.ack[0].warning, w);
  assert.deepStrictEqual(v.summary, ["Reads Cost Explorer", "Writes nothing"], "the warning is shown once, by its box");
  // A server word that differs from the client template wins: the dialog shows what the server said.
  const st2 = fresh();
  round(st2, reply({ sources: [ssoSource({ ack_warning: "Warning: the server's other words for prod-admin" })], summary: "writes nothing \u00b7 Warning: the server's other words for prod-admin" }));
  const v2 = M.appsEnView(st2);
  assert.strictEqual(v2.ack[0].warning, "Warning: the server's other words for prod-admin");
  assert.deepStrictEqual(v2.summary, ["Writes nothing"]);
});

test("A4: no Credentials acknowledgement yet: the box is off, unticked, and points to Credentials first", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource({ ack_required: false })] }));
  const a = M.appsEnView(st).ack[0];
  assert.strictEqual(a.credsFirst, true);
  assert.strictEqual(a.disabled, true);
  assert.strictEqual(a.checked, false);
  assert.strictEqual(a.link, M.APPS_EN_CREDS_FIRST);
  assert.strictEqual(M.APPS_EN_CREDS_FIRST, "acknowledge on Credentials first");
  assert.match(a.warning, /refused/);
  // A tick sent for it anyway is not drawn as ticked.
  M.appsEnTick(st, "prod-admin", true);
  assert.strictEqual(M.appsEnView(st).ack[0].checked, false);
});

test("A4: one box per connection, even when two sources use it; an assume_role or an off source has none", () => {
  const st = fresh();
  round(st, reply({ sources: [ssoSource(), ssoSource({ name: "aws2", label: "" }), { name: "gh", on: true, aws: false, narrowed: false, ack_required: false, acked: false },
    { name: "aws3", on: true, aws: true, connection: "dev", kind: "assume_role", narrowed: true, ack_required: false, acked: false }] }));
  assert.deepStrictEqual(M.appsEnView(st).ack.map((a) => a.connection), ["prod-admin"]);
});

test("the founder's SSO line shows when the preview names an SSO connection", () => {
  const st = fresh();
  round(st, reply({ sso_connections: ["prod"] }));
  assert.strictEqual(M.appsEnView(st).sso, APPS_SSO_NOTE);
});

test("what is missing and what is off, in the server's words", () => {
  const st = fresh();
  round(st, reply({
    sources: [{ name: "aws", label: "AWS costs", on: false, aws: false, narrowed: false, ack_required: false, acked: false }],
    unmet: [{ kind: "egress", text: "this project does not allow ce.us-east-1.amazonaws.com", fix: "add_host", host: "ce.us-east-1.amazonaws.com" }],
  }));
  const v = M.appsEnView(st);
  assert.deepStrictEqual(v.off, ["AWS costs: off, this project has no AWS connection for it"]);
  assert.deepStrictEqual(v.unmet, ["This project does not allow ce.us-east-1.amazonaws.com"]);
});

// ---- how long, and the trial with it -------------------------------------------------------------------------------------------------------
// A server that ties a press to the power on screen sends power_digest with the preview. One that does not takes no other field in a body.

const REPLY = (over) => reply(Object.assign({ power_digest: "p1" }, over));

test("turn on: Allow this for, 90 days preselected; one button turns it on and runs the trial, and the note says so", () => {
  const st = fresh();
  round(st, REPLY());
  const v = M.appsEnView(st);
  assert.deepStrictEqual(v.term, { label: "Allow this for", value: "90d", options: [{ value: "90d", label: "90 days, then ask me again" }, { value: "until_stopped", label: "Until I stop it" }] });
  assert.strictEqual(v.confirmLabel, "Turn on and run a trial");
  assert.strictEqual(v.note, "The trial runs once now. Nothing runs on its schedule until you approve what it did.");
  assert.ok(v.summary.some((l) => /Cost Explorer fees, at most \$5\.00 a month/.test(l)), "the cost line stays");
  assert.ok(v.summary.some((l) => /one agent run a week/i.test(l)));
});

test("the confirm carries the term, run_trial and the digest on screen; the choice asks no new preview", () => {
  const st = fresh();
  round(st, REPLY());
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}), { picks: {}, acked: {}, params: {}, needs_hash: "h1", power_digest: "p1", term: "90d", run_trial: true });
  M.appsEnTerm(st, "until_stopped");
  assert.ok(M.appsEnReady(st).ok);
  assert.strictEqual(M.appsEnView(st).term.value, "until_stopped");
  assert.strictEqual(M.appsEnConfirmBody(st, {}).term, "until_stopped");
  M.appsEnTerm(st, "forever");
  assert.strictEqual(M.appsEnConfirmBody(st, {}).term, "until_stopped");
  // Read again after a refusal: the newest answer's digest, and the person's choice stays.
  round(st, REPLY({ needs_hash: "h2", power_digest: "p2" }));
  const b = M.appsEnConfirmBody(st, {});
  assert.deepStrictEqual([b.needs_hash, b.power_digest, b.term], ["h2", "p2", "until_stopped"]);
});

test("confirm again: the digest on screen, no choice and no trial", () => {
  const st = fresh({ mode: "reconfirm" });
  round(st, REPLY());
  const v = M.appsEnView(st);
  assert.deepStrictEqual([v.term, v.confirmLabel], [null, "Confirm"]);
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}), { picks: {}, acked: {}, params: {}, needs_hash: "h1", power_digest: "p1" });
});

test("turn on again: with its approval kept there is no trial to run; without it the trial runs with the press", () => {
  const kept = fresh();
  round(kept, REPLY({ existing: true, enabled: false, keeps_approval: true }));
  assert.strictEqual(M.appsEnView(kept).confirmLabel, "Turn on");
  assert.strictEqual(M.appsEnView(kept).note, M.APPS_EN_KEEPS_NOTE);
  assert.strictEqual(M.appsEnView(kept).term.value, "90d");
  const body = M.appsEnConfirmBody(kept, {});
  assert.ok(!("run_trial" in body));
  assert.strictEqual(body.term, "90d");
  const again = fresh();
  round(again, REPLY({ existing: true, enabled: false, keeps_approval: false }));
  assert.strictEqual(M.appsEnView(again).confirmLabel, "Turn on and run a trial");
  assert.strictEqual(M.appsEnView(again).note, "It continues where it stopped: its data and history are kept. The trial runs once now. Nothing runs on its schedule until you approve what it did.");
  assert.strictEqual(M.appsEnConfirmBody(again, {}).run_trial, true);
});

test("a full-access box on screen and not ticked: the trial could only fail, so the press only turns the app on, and the note says why", () => {
  const SRC = { name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod-admin", account_id: "123456789012", kind: "sso_direct", narrowed: false, ack_required: true, acked: false, ack_fp: "fp1" };
  const st = fresh();
  round(st, REPLY({ sources: [SRC] }));
  const v = M.appsEnView(st);
  assert.strictEqual(v.confirmLabel, "Turn on");
  assert.strictEqual(v.note, "It starts with a trial, and a trial needs that tick first. Nothing runs on its schedule until you run a trial and approve what it did.");
  assert.ok(!("run_trial" in M.appsEnConfirmBody(st, {})));
  assert.strictEqual(M.appsEnConfirmBody(st, {}).term, "90d");
  // Ticked, and asked again with the tick: the trial runs with the press.
  M.appsEnTick(st, "prod-admin", true);
  round(st, REPLY({ sources: [Object.assign({}, SRC, { acked: true })] }));
  assert.strictEqual(M.appsEnView(st).confirmLabel, "Turn on and run a trial");
  assert.strictEqual(M.appsEnConfirmBody(st, {}).run_trial, true);
  // Turned on again, unticked: the same, and its data is kept.
  const again = fresh();
  round(again, REPLY({ existing: true, enabled: false, keeps_approval: false, sources: [SRC] }));
  assert.strictEqual(M.appsEnView(again).confirmLabel, "Turn on");
  assert.ok(M.appsEnView(again).note.startsWith("It continues where it stopped: its data and history are kept. It starts with a trial, and a trial needs that tick first."));
});

test("a preview without power_digest (an older server): today's button, note and body", () => {
  const st = fresh();
  round(st, reply());
  const v = M.appsEnView(st);
  assert.deepStrictEqual([v.term, v.confirmLabel, v.note], [null, "Turn on", M.APPS_EN_TRIAL_NOTE]);
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}), { picks: {}, acked: {}, params: {}, needs_hash: "h1" });
});

test("a preview that could not read how the app signs in (an empty digest): the choice stays, no trial is promised, and the press gets the server's words", () => {
  const st = fresh();
  round(st, REPLY({ power_digest: "" }));
  const v = M.appsEnView(st);
  assert.strictEqual(v.term.value, "90d");
  assert.deepStrictEqual([v.confirmLabel, v.note], ["Turn on", "Nothing runs on its schedule until you run a trial and approve what it did."]);
  assert.deepStrictEqual(M.appsEnConfirmBody(st, {}), { picks: {}, acked: {}, params: {}, needs_hash: "h1", power_digest: "", term: "90d" });
});

test("while the press is out the button says so, and cannot be pressed again", () => {
  for (const [mode, label] of [["enable", "Turning on…"], ["reconfirm", "Confirming…"]]) {
    const st = fresh({ mode });
    round(st, REPLY());
    st.posting = true;
    const v = M.appsEnView(st);
    assert.deepStrictEqual([v.confirmLabel, v.ready.ok], [label, false]);
  }
});

test("turned on: the trial started, waits for a sign-in in the card, or did not start and says why", () => {
  const st = fresh();
  assert.deepStrictEqual(M.appsEnResult(st, { app: {}, trial: { started: true } }, 2), { started: true, wait: null, err: "" });
  const out = M.appsEnResult(st, { app: {}, trial: { started: false, code: "sign_in_needed", error: "your AWS sign-in has expired", source_profile: "corp", connections: ["prod"] } }, 2);
  assert.deepStrictEqual([out.started, out.err], [false, ""]);
  assert.deepStrictEqual([out.wait.op, out.wait.project, out.wait.app, out.wait.gen, out.wait.profile, out.wait.start], ["trial", "infra-prod", "cost-watch", 2, "corp", true]);
  assert.deepStrictEqual(M.appsEnResult(st, { app: {}, trial: { started: false, code: "busy", error: "this app is running" } }, 2), { started: false, wait: null, err: "This app is running" });
  assert.strictEqual(M.appsEnResult(st, { app: {}, trial: { started: false, code: "failed" } }, 2).err, "It is on, but its trial did not start");
  // No trial was asked for (an older server, or the approval was kept).
  assert.deepStrictEqual(M.appsEnResult(st, { app: {} }, 2), { started: false, wait: null, err: "" });
  // The same press sent twice: the app is on from the first one, and nothing went wrong.
  assert.deepStrictEqual(M.appsEnResult(st, { app: {}, trial: { started: false, code: "already_on", error: "words" } }, 2), { started: false, wait: null, err: "" });
});

// ---- settings ----------------------------------------------------------------------------------------------------------------------------

test("settings: the stored value, else the default; typed values are kept; numbers are sent as numbers", () => {
  const st = fresh();
  round(st, reply({ params: [
    { name: "weeks", type: "number", optional: false, default: 4, label: "Weeks of history" },
    { name: "notify", type: "bool", optional: true, label: "" },
    { name: "tag", type: "string", optional: true, value: "team-a" },
  ] }));
  let v = M.appsEnView(st);
  assert.deepStrictEqual(v.params.map((p) => [p.name, p.label, p.type, p.value]), [["weeks", "Weeks of history", "number", 4], ["notify", "notify", "bool", false], ["tag", "tag", "string", "team-a"]]);
  M.appsEnParam(st, "weeks", "6");
  M.appsEnParam(st, "notify", true);
  v = M.appsEnView(st);
  assert.deepStrictEqual(v.params.map((p) => p.value), ["6", true, "team-a"]);
  assert.deepStrictEqual(M.appsEnParamValues(st), { params: { weeks: 6, notify: true, tag: "team-a" }, err: "" });
  // A cleared field is not sent: the server keeps the stored value or the default, or says it needs one.
  M.appsEnParam(st, "tag", "");
  assert.deepStrictEqual(M.appsEnParamValues(st).params, { weeks: 6, notify: true });
  M.appsEnParam(st, "weeks", "six");
  assert.deepStrictEqual(M.appsEnParamValues(st), { params: null, err: "Weeks of history must be a number" });
});

// ---- the Library's way in: the projects the app fits (GET /api/apps fits, the server's resolver) -------------------------------------------

const catApp = (over) => Object.assign({ app: "cost-watch", sources: [{ name: "aws", aws_actions: ["ce:GetCostAndUsage"], egress: [] }], fits: [] }, over);
const NONE = { create: false, turnOn: [], more: 0, conn: "" };

test("no project fits: offer a project for the app, named after it, with the one connection Credentials has", () => {
  const f = M.appsEnFit(catApp(), [], [{ name: "prod", mode: "" }]);
  assert.deepStrictEqual(f, { create: true, turnOn: [], more: 0, conn: "prod" });
  assert.deepStrictEqual(M.appsEnSeed("cost-watch", f.conn), { name: "cost-watch", aws_connections: ["prod"], note: "For the app cost-watch, with the AWS connection prod." });
  // sso_direct can serve it too; a kind the engine does not know cannot.
  assert.strictEqual(M.appsEnFit(catApp(), [], [{ name: "me", mode: "sso_direct" }]).conn, "me");
  assert.strictEqual(M.appsEnFit(catApp(), [], [{ name: "x", mode: "static_keys" }]).conn, "");
  // A catalog entry from an older server (no fits) reads as none.
  assert.strictEqual(M.appsEnFit(catApp({ fits: undefined }), [], []).create, true);
});

test("several connections in Credentials, none, or an app that reads no AWS: no connection is filled in", () => {
  assert.deepStrictEqual(M.appsEnFit(catApp(), [], [{ name: "a" }, { name: "b", mode: "sso_direct" }]), { create: true, turnOn: [], more: 0, conn: "" });
  assert.deepStrictEqual(M.appsEnFit(catApp(), [], []), { create: true, turnOn: [], more: 0, conn: "" });
  const web = catApp({ sources: [{ name: "gh", aws_actions: [], egress: ["api.github.com"] }] });
  assert.deepStrictEqual(M.appsEnFit(web, [], [{ name: "prod" }]), { create: true, turnOn: [], more: 0, conn: "" });
  assert.deepStrictEqual(M.appsEnSeed("cost-watch", ""), { name: "cost-watch", aws_connections: [], note: "For the app cost-watch." });
});

test("projects fit: Turn on in each (three at most, then a count), never Create", () => {
  assert.deepStrictEqual(M.appsEnFit(catApp({ fits: ["infra"] }), [], [{ name: "prod" }]), { create: false, turnOn: ["infra"], more: 0, conn: "" });
  assert.deepStrictEqual(M.appsEnFit(catApp({ fits: ["a", "b", "c", "d", "e"] }), [], []), { create: false, turnOn: ["a", "b", "c"], more: 2, conn: "" });
  assert.deepStrictEqual(M.appsEnFit(catApp({ fits: ["a", 7, "", null, "b"] }), [], []), { create: false, turnOn: ["a", "b"], more: 0, conn: "" });
});

test("on somewhere: no Create; Turn on only in the other projects it fits", () => {
  assert.deepStrictEqual(M.appsEnFit(catApp({ fits: ["infra", "web"] }), ["infra"], []), { create: false, turnOn: ["web"], more: 0, conn: "" });
  assert.deepStrictEqual(M.appsEnFit(catApp({ fits: ["infra"] }), ["infra"], []), NONE);
  assert.deepStrictEqual(M.appsEnFit(catApp(), ["old"], []), NONE);
  assert.deepStrictEqual(M.appsEnFit(null, [], []), NONE);
});

// ---- words and the page -------------------------------------------------------------------------------------------------------------------

test("the words say project, never profile", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "appsenable.js"), "utf8");
  const strings = src.match(/"(?:[^"\\]|\\.)*"/g) || [];
  assert.deepStrictEqual(strings.filter((s) => /profile/i.test(s)), []);
});

test("appsenable.js defines its names as page globals in a context with no require and no module", () => {
  const ctx = vm.createContext({});
  new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "appsmodel.js"), "utf8")).runInContext(ctx);
  new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "appsenable.js"), "utf8")).runInContext(ctx);
  for (const n of ["appsEnNew", "appsEnAsk", "appsEnTake", "appsEnFail", "appsEnReady", "appsEnConfirmBody", "appsEnView", "appsEnTick", "appsEnPick", "appsEnParam", "appsEnParamValues", "appsEnFit", "appsEnSeed", "appsEnStale", "appsEnTerm", "appsEnResult"]) {
    assert.strictEqual(new vm.Script("typeof " + n).runInContext(ctx), "function", n);
  }
  // The SSO line is appsmodel.js's own constant, read bare.
  const st = new vm.Script('const s = appsEnNew({mode: "enable", project: "p", app: "a"}); const a = appsEnAsk(s); appsEnTake(s, a.seq, a.body, {needs_hash: "h", summary: "", sources: [], picks: [], unmet: [], actions: [], params: [], sso_connections: ["x"]}); appsEnView(s).sso').runInContext(ctx);
  assert.strictEqual(st, APPS_SSO_NOTE);
});
