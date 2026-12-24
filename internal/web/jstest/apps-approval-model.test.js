"use strict";
// appsmodel.js: an app's approval on its card (what it may read, until when, its end), its renewal, Stop, the approve panel's sentence, and
// the wait for a sign-in a run or a trial needs. The card JSON is the server's (GET /api/projects/{p}/apps): the approval's state, its end
// and whether it may be renewed are read, never worked out here. A card without an approval (an older server) draws as it always did.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const M = require("../static/appsmodel.js");

const ACTIONS = ["ce:GetCostAndUsage", "ce:GetCostForecast", "ce:GetDimensionValues", "ce:GetTags", "ce:GetAnomalies"];
const target = (over) => Object.assign({
  provider: "aws", connection: "sandbox", account: "123456789012", identity: "arn:aws:iam::123456789012:role/reader", narrowed_by: "per_task", actions: ACTIONS,
}, over);
const approval = (over) => Object.assign({
  id: "00112233aabbccdd", state: "approved", term: "90d", ends: "2027-03-24T10:00:00+07:00", renew: false, approved_at: "2026-12-24T10:00:00+07:00",
  approved_where: "CuliBox", power_digest: "d1", targets: [target()], hosts: ["ce.us-east-1.amazonaws.com", "api.anthropic.com"],
  paid: [{ name: "Cost Explorer", usd_per_request: 0.01, per_run_requests: 50, per_month_usd: 5 }],
}, over);
const APPROVED_TEXT = "Approved: it runs on its schedule, and Run now works";
const ENDED_TEXT = "The approval ended on 20 Dec 2026: renew it to let the app run again";
const ENDED_AT = "2026-12-20T10:00:00+07:00";
const card = (over) => Object.assign({
  app: "1cost", project: "infra-prod", version: "1.0.0", in_catalog: true, summary: "Weekly cost findings", enabled: true,
  state: "approved", state_text: APPROVED_TEXT, approved: true, problems: [], run_now_left: 3, needs_hash: "h1",
  open_findings: 0, sso_connections: [],
  schedule: { cron: "0 7 * * 1", default: "0 7 * * 1", hhmm: "07:00", time_editable: true, missed: "catch_up_once", next: "2026-12-28T07:00:00+07:00", zone: "+07" },
  approval: approval(),
}, over);
const due = (over) => card(Object.assign({ approval: approval({ renew: true }) }, over));
const ended = (over) => card(Object.assign({ state: "ended", state_text: ENDED_TEXT, approved: false, approval: approval({ state: "ended", renew: true, ends: ENDED_AT }) }, over));
const EGRESS = { kind: "egress", text: "this project does not allow ce.us-east-1.amazonaws.com", fix: "add_host", host: "ce.us-east-1.amazonaws.com" };
const DRIFT = { kind: "drifted", text: "This project changed since you confirmed the app: confirm what it asks for now", fix: "reconfirm" };
const NOW = Date.parse("2026-12-24T15:00:00+07:00");

const model = (c, o) => M.appsCardModel(c, Object.assign({ now: NOW }, o));
const line = (m, kind) => m.lines.find((l) => l.kind === kind) || null;
const said = (m) => [m.stateText].concat(m.lines.map((l) => l.text), m.problems.map((p) => p.text)).filter(Boolean);
// Both widths say the same: each row of the card is checked on the desktop and on the phone.
const widths = (name, fn) => { for (const phone of [false, true]) test(name + (phone ? " (phone)" : " (desktop)"), () => fn({ phone })); };

// ---- what it may read, and until when -------------------------------------------------------------------------------------------------

widths("an approved card says what it may read and until when, with See", (o) => {
  const l = line(model(card(), o), "approval");
  assert.strictEqual(l.text, 'May read 5 things in account "sandbox", until 24 Mar 2027');
  assert.deepStrictEqual(l.button, { id: "see", label: "See", off: false, why: "" });
  const m = model(card({ approval: approval({ term: "until_stopped", ends: "" }) }), o);
  assert.strictEqual(line(m, "approval").text, 'May read 5 things in account "sandbox", until you stop it');
  assert.strictEqual(line(m, "ends"), null);
});

test("the count is of different reads; one is a thing; two accounts are both named", () => {
  const text = (targets) => line(model(card({ approval: approval({ targets }) })), "approval").text;
  assert.strictEqual(text([target({ actions: ["ce:GetTags"] })]), 'May read 1 thing in account "sandbox", until 24 Mar 2027');
  assert.strictEqual(text([target({ actions: ["ce:GetTags", "CE:getTags"] }), target({ connection: "prod", account: "111122223333", actions: ["ce:GetTags", "ce:GetAnomalies"] })]),
    'May read 2 things in accounts "sandbox" and "prod", until 24 Mar 2027');
});

test("an app that reads websites only names those", () => {
  const l = line(model(card({ approval: approval({ targets: [], paid: [], hosts: ["api.example.net"] }) })), "approval");
  assert.strictEqual(l.text, "May reach 1 website, until 24 Mar 2027");
});

test("an approval that is not in force has no such line: a trial, a void, a stopped and an ended one, or an app that is off", () => {
  for (const state of ["trial", "void", "stopped", "ended", "surprise"]) assert.strictEqual(line(model(card({ approval: approval({ state }) })), "approval"), null, state);
  assert.strictEqual(line(model(card({ state: "off", enabled: false })), "approval"), null);
});

test("an end that cannot be read is never shown as no end", () => {
  for (const ends of ["", "soon", null]) assert.strictEqual(line(model(card({ approval: approval({ ends }) })), "approval"), null, String(ends));
});

test("the dates are the host's days, never moved to the browser's zone", () => {
  for (const [ends, day] of [["2027-03-24T23:30:00-08:00", "24 Mar 2027"], ["2027-03-24T00:10:00+14:00", "24 Mar 2027"]]) {
    assert.strictEqual(line(model(card({ approval: approval({ ends }) })), "approval").text, 'May read 5 things in account "sandbox", until ' + day);
  }
  assert.strictEqual(M.appsHostDay("2027-03-01T00:00:00Z"), "1 Mar 2027");
  assert.strictEqual(M.appsHostDay("2027-13-01T00:00:00Z"), "");
  assert.strictEqual(M.appsHostDay(""), "");
});

// ---- the list behind See ----------------------------------------------------------------------------------------------------------------

test("See: the actions of each account and whether they are limited, the websites, the paid APIs with their price, and where it was approved", () => {
  assert.deepStrictEqual(model(card()).see, {
    groups: [
      { kind: "actions", head: 'Account "sandbox" (123456789012)', items: ACTIONS, limited: true, note: "Limited to these reads" },
      { kind: "hosts", head: "Websites", items: ["ce.us-east-1.amazonaws.com", "api.anthropic.com"], limited: null, note: "" },
      { kind: "paid", head: "Paid APIs", items: ["Cost Explorer: $0.01 a request, up to 50 requests a run, at most $5.00 a month"], limited: null, note: "" },
    ],
    approved: "Approved 24 Dec 2026 in CuliBox",
  });
});

test("See: only a way of narrowing the page knows counts as limited", () => {
  const note = (narrowed_by) => M.appsSeeList(approval({ targets: [target({ narrowed_by })] })).groups[0].note;
  assert.strictEqual(note("per_task"), "Limited to these reads");
  assert.strictEqual(note("premade_role"), "Limited to these reads");
  for (const n of ["not_narrowed", "", undefined, "something_new"]) assert.strictEqual(note(n), "Not limited to these reads", String(n));
});

test("See: a price below a cent is said in full, never rounded away; an approval not given yet has no approved line", () => {
  const l = M.appsSeeList(approval({ approved_at: "", hosts: [], paid: [{ name: "Tiny API", usd_per_request: 0.0004, per_run_requests: 1, per_month_usd: 0.5 }] }));
  assert.deepStrictEqual(l.groups[1].items, ["Tiny API: $0.0004 a request, up to 1 request a run, at most $0.50 a month"]);
  assert.strictEqual(l.approved, "");
  assert.strictEqual(l.groups.length, 2);
});

test("See: a price that floating point left a hair off is the price", () => {
  const item = (usd_per_request, per_month_usd) => M.appsSeeList(approval({ targets: [], hosts: [], paid: [{ name: "X", usd_per_request, per_run_requests: 2, per_month_usd }] })).groups[0].items[0];
  assert.strictEqual(item(0.1 + 0.2, 2.5000000000000004), "X: $0.30 a request, up to 2 requests a run, at most $2.50 a month");
  assert.strictEqual(item(2.5000000000000004, 7.999), "X: $2.50 a request, up to 2 requests a run, at most $8.00 a month");
});

// ---- near its end, and after it ---------------------------------------------------------------------------------------------------------

widths("from 14 days before the end (the server says so): when it ends, and Renew", (o) => {
  const m = model(due(), o);
  assert.strictEqual(line(m, "ends").text, "This approval ends on 24 Mar 2027.");
  assert.deepStrictEqual(line(m, "ends").button, { id: "renew", label: "Renew", off: false, why: "" });
  assert.deepStrictEqual(m.actions.map((a) => a.id), ["run"], "it still runs");
  assert.strictEqual(line(model(card(), o), "ends"), null, "not before the server says so");
});

widths("ended: the chip, one sentence, Renew, and no run button", (o) => {
  const m = model(ended(), o);
  assert.deepStrictEqual([m.chip, m.tone], ["Ended", "needs"]);
  assert.deepStrictEqual(said(m).filter((t) => /approval|May read/i.test(t)), ["The approval ended on 20 Dec 2026, so it does not run."]);
  assert.deepStrictEqual(line(m, "ended").button, { id: "renew", label: "Renew", off: false, why: "" });
  assert.deepStrictEqual(m.actions, []);
  assert.strictEqual(line(m, "next"), null);
});

widths("ended and a problem: the problem's sentence and its fix only; Renew comes when it is fixed", (o) => {
  const m = model(ended({ problems: [EGRESS] }), o);
  assert.strictEqual(line(m, "ended"), null);
  assert.strictEqual(m.stateText, "");
  assert.deepStrictEqual(m.problems.map((p) => p.text), ["This project does not allow ce.us-east-1.amazonaws.com"]);
  assert.ok(!said(m).some((t) => /approval ended/i.test(t)));
  assert.ok(!m.lines.some((l) => l.button && l.button.id === "renew"));
  // Near the end the same: the problem is the one thing to do.
  const d = model(due({ problems: [DRIFT] }), o);
  assert.strictEqual(line(d, "ends"), null);
});

test("ended, with a problem whose words only repeat the state line: one sentence is still there", () => {
  const m = model(ended({ problems: [{ kind: "ended", text: ENDED_TEXT }] }));
  assert.deepStrictEqual(said(m).filter((t) => /approval ended/i.test(t)).length, 1);
});

test("ended with an end that cannot be read, or with no approval: the server's own words stay", () => {
  const m = model(ended({ approval: approval({ state: "ended", ends: "", renew: true }) }));
  assert.deepStrictEqual(said(m).filter((t) => /approval ended/i.test(t)), [ENDED_TEXT]);
  assert.strictEqual(line(m, "ended").button.id, "renew");
  assert.strictEqual(model(ended({ approval: undefined })).stateText, ENDED_TEXT);
});

widths("a read-only store: no Renew, near the end or after it; the ended sentence stays", (o) => {
  const ro = Object.assign({ readOnly: true }, o);
  for (const c of [due(), ended()]) {
    const m = model(c, ro);
    assert.ok(!m.lines.some((l) => l.button && l.button.id === "renew"));
    assert.strictEqual(M.appsRenewNew(c, ro), null);
  }
  assert.strictEqual(line(model(ended(), ro), "ended").text, "The approval ended on 20 Dec 2026, so it does not run.");
  assert.strictEqual(line(model(card(), ro), "approval").button.id, "see", "the list can still be read");
});

test("Renew waits for a run to end, and says so", () => {
  const m = model(due({ state: "running", state_text: "Running now", running: { id: "1", state: "running" } }));
  assert.deepStrictEqual(line(m, "ends").button, { id: "renew", label: "Renew", off: true, why: "This app is running now: try again when it is done" });
});

test("Renew only when the server offers it, and only with the hash and the digest it posts", () => {
  const has = (c) => model(c).lines.some((l) => l.button && l.button.id === "renew");
  assert.ok(has(due()));
  assert.ok(!has(ended({ approval: approval({ state: "ended", renew: false, ends: ENDED_AT }) })));
  assert.ok(!has(due({ needs_hash: undefined })));
  assert.ok(!has(due({ approval: approval({ renew: true, power_digest: "" }) })));
});

test("the run page's notice is the card's: near the end, ended, nothing with a problem or without an approval", () => {
  assert.deepStrictEqual(M.appsApprovalNotice(due()), { kind: "ends", text: "This approval ends on 24 Mar 2027.", button: { id: "renew", label: "Renew", off: false, why: "" } });
  assert.strictEqual(M.appsApprovalNotice(ended()).text, "The approval ended on 20 Dec 2026, so it does not run.");
  for (const c of [card(), ended({ problems: [EGRESS] }), due({ state: "off", enabled: false }), due({ approval: undefined }), null]) assert.strictEqual(M.appsApprovalNotice(c), null);
});

test("ended with no Renew to offer: the server's sentence, which says what to do, stays the one sentence", () => {
  const c = ended({ approval: approval({ state: "ended", renew: false, ends: ENDED_AT }) });
  assert.deepStrictEqual(M.appsApprovalNotice(c), { kind: "ended", text: ENDED_TEXT, button: null });
  assert.deepStrictEqual(said(model(c)).filter((t) => /approval ended/i.test(t)), [ENDED_TEXT]);
  // With no words from the server either, it still says that it ended.
  assert.strictEqual(M.appsApprovalNotice(Object.assign({}, c, { state_text: "" })).text, "The approval ended on 20 Dec 2026, so it does not run.");
});

test("ended with an end that is still to come, or a stopped approval: the server's words, never an end that did not happen; Renew stays", () => {
  const STOPPED = "The approval was stopped: renew it to let the app run again";
  for (const c of [
    ended({ state_text: STOPPED, approval: approval({ state: "stopped", renew: true, ends: "2027-03-24T10:00:00+07:00" }) }),
    ended({ state_text: STOPPED, approval: approval({ state: "stopped", renew: true, ends: "2026-12-01T10:00:00+07:00" }) }),
    ended({ state_text: STOPPED, approval: approval({ state: "ended", renew: true, ends: "2027-03-24T10:00:00+07:00" }) }),
    ended({ state_text: STOPPED, approval: approval({ state: "stopped", renew: true, term: "until_stopped", ends: "" }) }),
  ]) {
    const m = model(c);
    assert.strictEqual(line(m, "ended").text, STOPPED);
    assert.strictEqual(line(m, "ended").button.id, "renew");
    assert.strictEqual(m.stateText, "");
  }
});

test("an approval that starts in the future: the server's words with Renew, no Run trial, and no line of what it may read", () => {
  const CLOCK = "The approval starts in the future, so this computer's clock may be wrong: check the date";
  const m = model(card({ state: "trial", state_text: CLOCK, approved: false, approval: approval({ renew: true }) }));
  assert.deepStrictEqual(said(m).filter((t) => /approval|May read/i.test(t)), [CLOCK]);
  assert.strictEqual(line(m, "future").button.id, "renew");
  assert.deepStrictEqual(m.actions, []);
  assert.ok(M.appsRenewNew(card({ state: "trial", state_text: CLOCK, approval: approval({ renew: true }) }), { now: NOW }));
  // A plain trial keeps its button and its words.
  const plain = model(card({ state: "trial", state_text: "Waiting for your trial and approval", approval: approval({ state: "trial", ends: "" }) }));
  assert.deepStrictEqual(plain.actions.map((a) => a.id), ["trial"]);
  assert.strictEqual(plain.stateText, "Waiting for your trial and approval");
});

test("an approval that starts in the future on a held card: the same words and Renew; another hold keeps its own words and no Renew", () => {
  const CLOCK = "The approval starts in the future, so this computer's clock may be wrong: check the date";
  const m = model(card({ state: "held", state_text: CLOCK, approved: false, approval: approval({ renew: true }) }));
  assert.deepStrictEqual(said(m).filter((x) => x === CLOCK), [CLOCK], "once");
  assert.strictEqual(line(m, "future").button.id, "renew");
  assert.strictEqual(line(m, "approval"), null);
  assert.deepStrictEqual(m.actions, []);
  const unknown = "How this connection signs in could not be read";
  const other = model(card({ state: "held", state_text: unknown, approved: false, approval: approval({ renew: false }) }));
  assert.strictEqual(other.stateText, unknown);
  assert.strictEqual(line(other, "future"), null);
});

test("a paused card offers no Renew, whatever the server says of the renewal", () => {
  for (const c of [due({ state: "paused", paused: "budget_ceiling", state_text: "Paused" }), due({ state: "paused", state_text: "Paused" }), ended({ paused: "need_reconfirm" })]) {
    assert.ok(!model(c).lines.some((l) => l.button && l.button.id === "renew"));
    assert.strictEqual(M.appsRenewNew(c), null);
    assert.ok(model(c).stateText, "its own state line stays");
  }
});

// ---- the renew dialog -------------------------------------------------------------------------------------------------------------------

test("Renew: the same list and the same choice, 90 days preselected; it posts the hash and the digest that were on screen", () => {
  const c = due();
  const st = M.appsRenewNew(c);
  const v = M.appsRenewView(st);
  assert.strictEqual(v.title, "Renew 1cost in infra-prod");
  assert.deepStrictEqual(v.see, M.appsSeeList(c.approval));
  assert.deepStrictEqual(v.term, { label: "Allow this for", value: "90d", options: [{ value: "90d", label: "90 days, then ask me again" }, { value: "until_stopped", label: "Until I stop it" }] });
  assert.strictEqual(v.confirmLabel, "Renew");
  assert.deepStrictEqual(M.appsRenewBody(st), { needs_hash: "h1", power_digest: "d1", term: "90d" });
  M.appsRenewTerm(st, "until_stopped");
  assert.strictEqual(M.appsRenewView(st).term.value, "until_stopped");
  // The card is read again under the open dialog: what was on screen is what is posted.
  c.needs_hash = "h2";
  c.approval.power_digest = "d2";
  assert.deepStrictEqual(M.appsRenewBody(st), { needs_hash: "h1", power_digest: "d1", term: "until_stopped" });
  M.appsRenewTerm(st, "forever");
  assert.strictEqual(M.appsRenewBody(st).term, "until_stopped", "a word that is no choice changes nothing");
});

test("no renew dialog for a card that offers no Renew, or while it is off", () => {
  for (const c of [card(), ended({ problems: [EGRESS] }), due({ needs_hash: "" }), due({ state: "running", running: { state: "running" } }), {}, null]) assert.strictEqual(M.appsRenewNew(c), null);
});

// ---- the approve panel ------------------------------------------------------------------------------------------------------------------

const waiting = (over) => card(Object.assign({
  state: "waiting_approval", state_text: "Your trial ran: look at what it did, then approve it", approved: false, approve_run: "fedcba9876543210",
  last_trial: { id: "fedcba9876543210", trigger: "trial", state: "succeeded", class: "ok", created: "2026-12-24T14:00:00+07:00", ended: "2026-12-24T14:09:30+07:00" },
  approval: approval({ state: "trial", ends: "", approved_at: "" }),
}, over));

test("Approve says until when: 90 days from now on the host's calendar, or until you stop it", () => {
  assert.strictEqual(M.appsApproveSentence(waiting(), NOW), "Approving lets it run on its schedule and with Run now until 24 Mar 2027.");
  // Late in the evening here is already the next day on a host further east: the host's day counts.
  assert.strictEqual(M.appsApproveSentence(waiting(), Date.parse("2026-12-24T18:00:00Z")), "Approving lets it run on its schedule and with Run now until 25 Mar 2027.");
  assert.strictEqual(M.appsApproveSentence(waiting({ approval: approval({ state: "trial", term: "until_stopped", ends: "" }) }), NOW),
    "Approving lets it run on its schedule and with Run now until you stop it.");
});

test("Approve on a card without an approval, or with a term the page does not know, keeps the words it had", () => {
  const old = "Approving lets it run on its schedule and with Run now, inside the same limits.";
  assert.strictEqual(M.appsApproveSentence(waiting({ approval: undefined }), NOW), old);
  assert.strictEqual(M.appsApproveSentence(waiting({ approval: approval({ state: "trial", term: "7d", ends: "" }) }), NOW), old);
});

test("Approve posts the run, the hash and the digest of the card it was opened on; an older server's card posts no digest", () => {
  const a = model(waiting()).actions[0];
  assert.strictEqual(a.id, "approve");
  assert.deepStrictEqual(M.appsApproveBody(a), { run: "fedcba9876543210", needs_hash: "h1", power_digest: "d1" });
  assert.deepStrictEqual(M.appsApproveBody(model(waiting({ approval: undefined })).actions[0]), { run: "fedcba9876543210", needs_hash: "h1" });
});

test("no Approve action, no body: a card with a problem has none to post", () => {
  const a = model(waiting({ problems: [EGRESS] })).actions.find((x) => x.id === "approve");
  assert.strictEqual(M.appsApproveBody(a), null);
  assert.strictEqual(M.appsApproveBody(null), null);
});

// ---- a missed run ------------------------------------------------------------------------------------------------------------------------

const MISSED_RUN = { id: "0123456789abcdef", trigger: "schedule", state: "failed", class: "auth", slot: "2026-12-21T07:00:00+07:00", created: "2026-12-21T07:00:01+07:00", ended: "2026-12-21T07:00:09+07:00" };

widths("a run missed because the sign-in had expired: said once, with Run now", (o) => {
  const m = model(card({ missed: { slot: MISSED_RUN.slot, connection: "sandbox" }, last_run: MISSED_RUN }), o);
  const l = line(m, "missed");
  assert.strictEqual(l.text, "Last run missed: your AWS sign-in had expired.");
  assert.strictEqual(l.button, m.actions[0], "the same Run now as the card's own, so it is drawn once");
  assert.strictEqual(l.button.label, "Run now (3 left today)");
  assert.strictEqual(line(m, "last"), null, "the same run is not told twice");
});

test("missed: another run since then keeps its own line; no Run now when the card has none; nothing for an app that is off", () => {
  const missed = { slot: MISSED_RUN.slot, connection: "sandbox" };
  const later = Object.assign({}, MISSED_RUN, { id: "2", trigger: "now", class: "crash", slot: "" });
  assert.ok(line(model(card({ missed, last_run: later })), "last"));
  assert.strictEqual(line(model(card({ missed, last_run: MISSED_RUN, problems: [EGRESS] })), "missed").button, null);
  assert.strictEqual(line(model(ended({ missed, last_run: MISSED_RUN })), "missed").button, null);
  const off = model(card({ state: "off", enabled: false, missed, last_run: MISSED_RUN }));
  assert.strictEqual(line(off, "missed"), null);
  assert.ok(line(off, "last"));
});

widths("a scheduled run that stopped for the agent account's sign-in is not told as an AWS one", (o) => {
  const last_run = Object.assign({}, MISSED_RUN, { reason: "the agent account is not signed in" });
  const m = model(card({ missed: { slot: MISSED_RUN.slot, connection: "sandbox" }, last_run }), o);
  assert.strictEqual(line(m, "missed"), null);
  assert.match(line(m, "last").text, /: stopped, the agent account is not signed in$/);
  assert.deepStrictEqual(m.actions.map((a) => a.id), ["run"], "Run now stays on the card");
  // The runner's own words for an AWS sign-in keep the AWS sentence.
  const aws = Object.assign({}, MISSED_RUN, { reason: "the AWS sign-in of connection sandbox has expired: sign in again, then the next run will work" });
  assert.ok(line(model(card({ missed: { slot: MISSED_RUN.slot, connection: "sandbox" }, last_run: aws }), o), "missed"));
});

test("missed with no connection named: no AWS sentence, and the last run keeps its line", () => {
  for (const connection of ["", undefined]) {
    const m = model(card({ missed: { slot: MISSED_RUN.slot, connection }, last_run: MISSED_RUN }));
    assert.strictEqual(line(m, "missed"), null);
    assert.ok(line(m, "last"));
  }
});

// ---- Stop -------------------------------------------------------------------------------------------------------------------------------

const RUNNING = { state: "running", state_text: "Running now", running: { id: "1", state: "running", trigger: "now" } };

test("Stop: the button and the dialog's words", () => {
  assert.deepStrictEqual(model(card()).power, { id: "off", label: "Stop" });
  assert.deepStrictEqual(M.appsOffAsk(card()), {
    title: "Stop 1cost?",
    body: "It stops now: nothing starts after this, and a run in progress gets no new AWS access. Its data, runs and settings stay.",
    notes: [], confirmLabel: "Stop",
  });
});

test("Stop says that a running step keeps its access for hours, only for a run on a connection that is not limited", () => {
  const LONG = "The AWS access that run already has ends by itself, within hours.";
  const notes = (narrowed_by, over) => M.appsOffAsk(card(Object.assign({ approval: approval({ targets: [target(), target({ connection: "own", narrowed_by })] }) }, over))).notes;
  assert.deepStrictEqual(notes("not_narrowed", RUNNING), [LONG]);
  assert.deepStrictEqual(notes("something_new", RUNNING), [LONG], "a way of narrowing the page does not know is not called limited");
  assert.deepStrictEqual(notes("per_task", RUNNING), []);
  assert.deepStrictEqual(notes("not_narrowed", {}), [], "no run, nothing to warn of");
});

// ---- an older server ---------------------------------------------------------------------------------------------------------------------

test("a card without approval, missed or power_digest draws as before", () => {
  const old = card({ approval: undefined, last_run: MISSED_RUN, sign_in: { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "p" } });
  const m = model(old);
  assert.deepStrictEqual(m.lines.map((l) => l.kind), ["next", "last"]);
  assert.ok(m.lines.every((l) => !("button" in l)));
  assert.strictEqual(m.see, null);
  assert.strictEqual(m.stateText, APPROVED_TEXT);
  assert.deepStrictEqual(m.power, { id: "off", label: "Turn off" });
  assert.strictEqual(M.appsOffAsk(old).title, "Turn off 1cost?");
  for (const junk of [null, "x", 7, []]) assert.deepStrictEqual(model(card({ approval: junk, missed: junk })).lines.map((l) => l.kind), ["next"]);
});

// ---- signed out: the sign-in in the card, then the run by itself -------------------------------------------------------------------------

const REFUSED = { code: "sign_in_needed", error: "your AWS sign-in has expired", source_profile: "corp", connections: ["sandbox"] };
const HERE = { project: "infra-prod", gen: 4 };
const wait = (over, prev) => M.appsWaitNew(Object.assign({ op: "run", project: "infra-prod", app: "1cost", gen: 4, reply: REFUSED }, over), prev);

test("the sign-in button may open in the card on both widths", () => {
  const c = card({ sign_in: { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "p" } });
  for (const phone of [false, true]) assert.strictEqual(model(c, { phone }).signIn.here, true);
  assert.strictEqual(model(c, { phone: true }).signIn.button, false, "button is the desktop's only; the phone card draws its own from here");
  assert.strictEqual(model(card({ sign_in: { text: "x", fix: "", source_profile: "p" } })).signIn.here, false);
});

test("a run or a trial refused for a sign-in starts the sign-in in the card and says what follows", () => {
  const w = wait();
  assert.strictEqual(w.start, true);
  assert.strictEqual(w.profile, "corp");
  assert.deepStrictEqual(M.appsWaitView(w, null), { text: "Your AWS sign-in has expired", note: "The run starts by itself when the sign-in is done.", profile: "corp", signIn: true, cancelLabel: "Cancel" });
  assert.strictEqual(M.appsWaitView(w, { st: { state: "pending" } }).signIn, false, "the link is on screen");
  assert.strictEqual(M.appsWaitView(w, { state: "gone", msg: "Sign-in timed out." }).signIn, true);
  assert.match(M.appsWaitView(wait({ op: "trial" }), null).note, /^The trial starts by itself/);
});

test("a sign-in this page could not start is not followed: the note says to press again", () => {
  const cmd = { state: "cmd", command: "aws sso login" };
  const v = M.appsWaitView(wait(), cmd);
  assert.strictEqual(v.note, "Sign in on the host, then press Run now again.");
  assert.strictEqual(v.signIn, false);
  assert.strictEqual(M.appsWaitView(wait({ op: "trial" }), cmd).note, "Sign in on the host, then press Run trial again.");
});

test("no wait for another refusal, another post, or a refusal that names no sign-in", () => {
  assert.strictEqual(wait({ reply: { code: "busy", error: "x", source_profile: "corp" } }), null);
  assert.strictEqual(wait({ op: "approve" }), null);
  assert.strictEqual(wait({ reply: { code: "sign_in_needed", error: "x" } }), null);
  assert.strictEqual(wait({ reply: null }), null);
});

test("the sign-in is done: the run is posted, once", () => {
  const w = wait();
  assert.strictEqual(M.appsWaitDone(w, "other", HERE), "", "another sign-in is not this one");
  assert.strictEqual(M.appsWaitDone(w, "corp", HERE), "run");
  assert.strictEqual(M.appsWaitDone(w, "corp", HERE), "");
  assert.strictEqual(M.appsWaitView(w, null), null);
  assert.strictEqual(M.appsWaitDone(wait({ op: "trial" }), "corp", HERE), "trial");
});

test("Cancel ends the wait: a sign-in that is done after it posts nothing", () => {
  const w = wait();
  M.appsWaitCancel(w);
  assert.strictEqual(M.appsWaitView(w, null), null);
  assert.strictEqual(M.appsWaitDone(w, "corp", HERE), "");
});

test("a sign-in that ends after the page left the project posts nothing, also when the page came back to it", () => {
  for (const here of [{ project: "other", gen: 5 }, { project: "", gen: 4 }, { project: "infra-prod", gen: 6 }, null]) {
    const w = wait();
    assert.strictEqual(M.appsWaitDone(w, "corp", here), "", JSON.stringify(here));
    assert.strictEqual(M.appsWaitDone(w, "corp", HERE), "", "the wait is over for good");
  }
});

test("refused again for the sign-in that was just done: it does not open by itself again; another one does", () => {
  const first = wait();
  M.appsWaitDone(first, "corp", HERE);
  assert.strictEqual(wait({}, first).start, false);
  assert.strictEqual(wait({ reply: Object.assign({}, REFUSED, { source_profile: "second" }) }, first).start, true);
});

// ---- the page ---------------------------------------------------------------------------------------------------------------------------

test("a sign-in that ends while the page is elsewhere: the wait says that nothing started, and what to press", () => {
  assert.strictEqual(M.appsWaitMissed(wait()), "The run did not start: press Run now.");
  assert.strictEqual(M.appsWaitMissed(wait({ op: "trial" })), "The trial did not start: press Run trial.");
});

test("a paused app that waits for a confirm reads nothing until then, so it has no line of what it may read", () => {
  const p = card({ state: "paused", state_text: DRIFT.text, paused: "need_reconfirm", problems: [DRIFT] });
  assert.strictEqual(line(model(p), "approval"), null);
  assert.strictEqual(model(p).see, null);
  assert.strictEqual(line(model(Object.assign({}, p, { problems: [] })), "approval"), null, "the pause says it, with or without a problem");
  // Paused for another reason: what it was allowed still stands.
  assert.ok(line(model(card({ state: "paused", paused: "failing" })), "approval"));
});

test("Approve can show what it allows, before it is approved; nothing to show without an approval", () => {
  const see = M.appsApproveSee(card({ state: "waiting_approval", approval: approval({ state: "trial", ends: "", approved_at: "", approved_where: "" }) }));
  assert.deepStrictEqual(see.groups[0].items, ACTIONS);
  assert.strictEqual(see.approved, "");
  assert.strictEqual(M.appsApproveSee(card({ approval: null })), null);
  assert.strictEqual(M.appsApproveSee(card({ approval: approval({ targets: [], hosts: [], paid: [] }) })), null);
});

test("Renew whose answer was lost: a new approval on the card is told as renewed, not as a refusal", () => {
  const old = ended({ approval: approval({ id: "a1", state: "ended", renew: true, ends: ENDED_AT }) });
  const st = M.appsRenewNew(old, { now: NOW });
  const again = M.appsRenewAgain(st, card({ approval: approval({ id: "a2" }) }), "The approval could not be renewed: network", { now: NOW });
  const v = M.appsRenewView(again);
  assert.deepStrictEqual([v.said, v.err, v.ready], ["The approval is renewed, until 24 Mar 2027.", "", false]);
  // The same approval still there: the words of the failure stay.
  const same = M.appsRenewAgain(M.appsRenewNew(old, { now: NOW }), old, "The approval could not be renewed: network", { now: NOW });
  assert.deepStrictEqual([M.appsRenewView(same).said, M.appsRenewView(same).err], ["", "The approval could not be renewed: network"]);
});

test("Renew refused after the app was confirmed again elsewhere: a new record with the old end is not a renewal", () => {
  const words = "What this app needs changed since you looked: look again, then renew";
  const old = due();
  const soon = old.approval.ends;
  // The successor keeps the end: refused, as it is, and the renewal is still there to press on what the card shows now.
  const again = M.appsRenewAgain(M.appsRenewNew(old, { now: NOW }), due({ needs_hash: "h2", approval: approval({ id: "a2", renew: true, ends: soon }) }), words, { now: NOW });
  assert.deepStrictEqual([M.appsRenewView(again).said, M.appsRenewView(again).err, M.appsRenewView(again).ready, again.hash], ["", words, true, "h2"]);
  // The same end, and not due by the card: still no renewal.
  const kept = M.appsRenewAgain(M.appsRenewNew(old, { now: NOW }), card({ approval: approval({ id: "a2", ends: soon }) }), words, { now: NOW });
  assert.deepStrictEqual([M.appsRenewView(kept).said, M.appsRenewView(kept).err], ["", words]);
  // Renewed until it is stopped: no end is later than any.
  const forever = M.appsRenewAgain(M.appsRenewNew(old, { now: NOW }), card({ approval: approval({ id: "a2", term: "until_stopped", ends: "" }) }), words, { now: NOW });
  assert.strictEqual(M.appsRenewView(forever).said, "The approval is renewed, until you stop it.");
});

test("the names are page globals, with no require", () => {
  const ctx = vm.createContext({});
  new vm.Script(fs.readFileSync(path.join(__dirname, "../static/appsmodel.js"), "utf8")).runInContext(ctx);
  for (const n of ["appsHostDay", "appsSeeList", "appsTermField", "appsApprovalNotice", "appsRenewNew", "appsRenewTerm", "appsRenewView", "appsRenewBody", "appsApproveSentence",
    "appsApproveBody", "appsWaitNew", "appsWaitView", "appsWaitDone", "appsWaitCancel"]) assert.strictEqual(vm.runInContext("typeof " + n, ctx), "function", n);
});
