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

widths("an app whose runs AWS does not limit says so beside what it may read", (o) => {
  const text = (targets) => line(model(card({ approval: approval({ targets }) }), o), "approval").text;
  for (const narrowed_by of ["not_narrowed", "", undefined, "something_new"]) {
    assert.strictEqual(text([target({ connection: "sso-full", narrowed_by })]), 'May read 5 things in account "sso-full", but its runs are not limited to them, until 24 Mar 2027', String(narrowed_by));
  }
  assert.strictEqual(text([target(), target({ connection: "own", narrowed_by: "not_narrowed" })]),
    'May read 5 things in accounts "sandbox" and "own", but its runs on "own" are not limited to them, until 24 Mar 2027');
  assert.strictEqual(text([target({ narrowed_by: "not_narrowed" }), target({ connection: "own", narrowed_by: "not_narrowed" })]),
    'May read 5 things in accounts "sandbox" and "own", but its runs are not limited to them, until 24 Mar 2027');
  assert.strictEqual(text([target({ narrowed_by: "premade_role" })]), 'May read 5 things in account "sandbox", until 24 Mar 2027');
});

test("See: an approval that was taken over from an older CuliBox names the day its days count from, not a day it was approved", () => {
  const said = (over) => M.appsSeeList(approval(Object.assign({ approved_where: "an older CuliBox", approved_at: "2026-12-21T05:00:00+07:00" }, over))).approved;
  assert.strictEqual(said(), "Approved in an older CuliBox. Its 90 days count from 21 Dec 2026.");
  assert.strictEqual(said({ term: "until_stopped" }), "Approved in an older CuliBox.");
  // The very words of the server.
  assert.match(fs.readFileSync(path.join(__dirname, "../../apps/requests.go"), "utf8"), /approvedOlder = "an older CuliBox"/);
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
      { kind: "actions", head: 'Account "sandbox" (123456789012)', signs: { text: "Signs in as the role reader", full: "arn:aws:iam::123456789012:role/reader" }, items: ACTIONS, limited: true, note: "Limited to these reads" },
      { kind: "hosts", head: "Websites", signs: null, items: ["ce.us-east-1.amazonaws.com", "api.anthropic.com"], limited: null, note: "" },
      { kind: "paid", head: "Paid APIs", signs: null, items: ["Cost Explorer: $0.01 a request, up to 50 requests a run, at most $5.00 a month"], limited: null, note: "" },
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

// ---- who it signs in as -----------------------------------------------------------------------------------------------------------------

const ROLE = (name, account) => "arn:aws:iam::" + (account || "123456789012") + ":role/" + name;

test("See names who the app signs in as on each account, and the same list with another identity reads otherwise", () => {
  const signs = (over) => M.appsSeeList(approval({ targets: [target(over)] })).groups[0].signs;
  assert.deepStrictEqual(signs({ identity: ROLE("culibox-reader") }), { text: "Signs in as the role culibox-reader", full: ROLE("culibox-reader") });
  assert.deepStrictEqual(signs({ identity: ROLE("team/ops/other-reader") }), { text: "Signs in as the role other-reader", full: ROLE("team/ops/other-reader") });
  assert.deepStrictEqual(signs({ identity: "AWSReservedSSO_ReadOnly", narrowed_by: "not_narrowed" }), { text: "Signs in with the permission set ReadOnly", full: "" });
  assert.deepStrictEqual(signs({ identity: ROLE("agentbox-app-1cost"), narrowed_by: "premade_role" }), { text: "Signs in as its own role agentbox-app-1cost, without you", full: ROLE("agentbox-app-1cost") });
  assert.deepStrictEqual(signs({ identity: "arn:aws:iam::123456789012:user/someone" }), { text: "Signs in as arn:aws:iam::123456789012:user/someone", full: "" }, "what the page does not know is shown as it is");
});

test("an identity that is empty says so", () => {
  for (const identity of ["", undefined, null, 7]) {
    assert.deepStrictEqual(M.appsSeeList(approval({ targets: [target({ identity })] })).groups[0].signs, { text: "CuliBox cannot read who it signs in as", full: "" }, String(identity));
  }
});

test("two accounts: each says its own", () => {
  const groups = M.appsSeeList(approval({ targets: [target(), target({ connection: "prod", account: "111122223333", identity: ROLE("audit", "111122223333") })] })).groups;
  assert.deepStrictEqual(groups.slice(0, 2).map((g) => g.head + ": " + g.signs.text), ['Account "sandbox" (123456789012): Signs in as the role reader', 'Account "prod" (111122223333): Signs in as the role audit']);
  assert.deepStrictEqual([groups[2].signs, groups[3].signs], [null, null], "websites and paid APIs have none");
});

const as = (identity, over) => Object.assign({ account: "123456789012", identity, narrowed_by: "per_task" }, over);
const change = (was, now, over) => Object.assign({ connection: "sandbox", approved: true, was, now }, over);
const OWN = as(ROLE("agentbox-app-1cost"), { narrowed_by: "premade_role" });
const SET = (name) => as("AWSReservedSSO_" + name, { narrowed_by: "not_narrowed" });

test("a sign-in that changed: what it was when it was approved, and what it is now", () => {
  for (const [name, c, want] of [
    ["another role", change(as(ROLE("X")), as(ROLE("Y"))), "It signed in as the role X when you approved it, and signs in as the role Y now."],
    ["another permission set", change(SET("ReadOnly"), SET("Admin")), "It signed in with the permission set ReadOnly when you approved it, and signs in with the permission set Admin now."],
    ["its own role on", change(as(ROLE("X")), OWN), "It signed in as the role X when you approved it, and signs in as its own role agentbox-app-1cost now."],
    ["its own role off", change(OWN, as(ROLE("X"))), "It signed in as its own role agentbox-app-1cost when you approved it, and signs in as the role X now."],
    ["a trial", change(as(ROLE("X")), as(ROLE("Y")), { approved: false }), "It signed in as the role X before, and signs in as the role Y now."],
    ["another account", change(as(ROLE("X")), as(ROLE("X", "111122223333"), { account: "111122223333" })),
      "It signed in as the role X in account 123456789012 when you approved it, and signs in as the role X in account 111122223333 now."],
    ["two roles with one short name", change(as(ROLE("a/X")), as(ROLE("b/X"))),
      "It signed in as the role " + ROLE("a/X") + " when you approved it, and signs in as the role " + ROLE("b/X") + " now."],
    ["no name now", change(as(ROLE("X")), as("")), "It signed in as the role X when you approved it, and signs in as someone CuliBox cannot read now."],
    ["and not limited any more", change(as(ROLE("X")), SET("Admin")),
      "It signed in as the role X when you approved it, and signs in with the permission set Admin now. AWS limited it to this app's reads then, and does not now."],
    ["only the limit", change(as("AWSReservedSSO_ReadOnly"), SET("ReadOnly")), "AWS limited it to this app's reads then, and does not now."],
  ]) assert.deepStrictEqual(M.appsSigningLines([c], false), [want], name);
});

test("two connections that changed: a line for each, with its name", () => {
  assert.deepStrictEqual(M.appsSigningLines([change(as(ROLE("X")), as(ROLE("Y"))), change(SET("A"), SET("B"), { connection: "prod" })], true), [
    'On "sandbox" it signed in as the role X when you approved it, and signs in as the role Y now.',
    'On "prod" it signed in with the permission set A when you approved it, and signs in with the permission set B now.',
  ]);
  assert.deepStrictEqual(M.appsSigningLines(undefined, false), []);
  assert.deepStrictEqual(M.appsSigningLines([null, "x"], false), []);
});

widths("the card of an app that waits because its sign-in changed names both; it has no See of what is not in force", (o) => {
  const m = model(card({
    state: "paused", paused: "need_reconfirm", state_text: "Paused: How this app signs in to AWS changed since you approved it: confirm it again", approved: false,
    problems: [{ kind: "need_reconfirm", text: "Paused: How this app signs in to AWS changed since you approved it: confirm it again", fix: "reconfirm" }],
    approval: approval({ state: "void" }), signing: [change(as(ROLE("X")), as(ROLE("Y")))],
  }), o);
  assert.strictEqual(line(m, "signing").text, "It signed in as the role X when you approved it, and signs in as the role Y now.");
  assert.strictEqual(line(m, "approval"), null);
  assert.strictEqual(line(model(card(), o), "signing"), null);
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
    notes: ["Access a run already has ends within 15 minutes."], confirmLabel: "Stop",
  });
});

test("Stop always says how long access a run already has can last, for each kind of connection, whether a run is going or not", () => {
  const notes = (targets, over) => M.appsOffAsk(card(Object.assign({ approval: approval({ targets }) }, over))).notes;
  const own = (narrowed_by) => target({ connection: "own", narrowed_by });
  const sso = (narrowed_by) => target({ connection: "sso", identity: "AWSReservedSSO_Reader", narrowed_by });
  const SHORT = "Access a run already has ends within 15 minutes.";
  const LONG = 'Access a run already has on "own" is not limited, and can last for hours after this.';
  const OTHER = "Access a run already has on the other connections ends within 15 minutes.";
  // AWS may limit a permission set only since the last run: the record does not keep that, so the line holds for both.
  const EITHER = (on) => "Access a run already has" + on + " ends within 15 minutes, or can last for hours if AWS did not limit it yet when the run got it.";
  for (const over of [{}, RUNNING]) {
    assert.deepStrictEqual(notes([target()], over), [SHORT]);
    assert.deepStrictEqual(notes([own("premade_role")], over), [SHORT]);
    assert.deepStrictEqual(notes([own("not_narrowed")], over), [LONG]);
    assert.deepStrictEqual(notes([own("something_new")], over), [LONG], "a way of narrowing the page does not know is not called limited");
    assert.deepStrictEqual(notes([target(), own("not_narrowed")], over), [LONG, OTHER]);
    assert.deepStrictEqual(notes([sso("per_task")], over), [EITHER("")]);
    assert.deepStrictEqual(notes([target(), sso("per_task")], over), [EITHER(' on "sso"'), OTHER]);
    assert.deepStrictEqual(notes([target(), sso("per_task"), own("not_narrowed")], over), [LONG, EITHER(' on "sso"'), OTHER]);
    assert.deepStrictEqual(notes([sso("not_narrowed")], over), [LONG.replace("own", "sso")]);
    assert.deepStrictEqual(notes([target({ identity: "" })], over), [EITHER("")], "nobody is named, so it is not known to be a role");
  }
  assert.deepStrictEqual(notes([], {}), [], "an app with no AWS access has none to end");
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
  for (const n of ["appsHostDay", "appsSeeList", "appsSignsLine", "appsSigningLines", "appsTermField", "appsApprovalNotice", "appsRenewNew", "appsRenewTerm", "appsRenewView", "appsRenewBody", "appsApproveSentence",
    "appsApproveBody", "appsWaitNew", "appsWaitView", "appsWaitDone", "appsWaitCancel"]) assert.strictEqual(vm.runInContext("typeof " + n, ctx), "function", n);
});

// ---- an app that reads GitHub ----------------------------------------------------------------------------------------------------------

const ghTarget = (over) => Object.assign({
  provider: "github", connection: "github:acme", account: "acme", identity: "github-app:main:Iv1.abc", narrowed_by: "per_task",
  actions: ["contents:read", "metadata:read", "vulnerability_alerts:read"], app: "main",
  repos: ["api", "docs-site", "infra", "old-tool", "shop-admin", "shop-api", "shop-cart", "shop-mail", "shop-pay", "shop-web"],
}, over);
const ghApproval = (over) => approval(Object.assign({ targets: [ghTarget()], hosts: ["api.github.com", "www.cisa.gov"], paid: [] }, over));
const ghCard = (over) => card(Object.assign({ app: "watch", project: "shop", approval: ghApproval() }, over));

widths("an app on GitHub: what it may read, in how many repositories of whom, and until when", (o) => {
  const text = (targets, over) => line(model(ghCard({ approval: ghApproval(Object.assign({ targets }, over)) }), o), "approval").text;
  assert.strictEqual(text([ghTarget()]), "May read 3 things in 10 repositories of acme, until 24 Mar 2027");
  assert.strictEqual(text([ghTarget({ repos: ["shop-web"], actions: ["contents:read"] })], { term: "until_stopped", ends: "" }), "May read 1 thing in 1 repository of acme, until you stop it");
  assert.strictEqual(text([ghTarget({ repos: ["shop-web", "shop-api"] }), ghTarget({ connection: "github:acme-labs", account: "acme-labs", repos: ["old-tool"] })]),
    "May read 3 things in 2 repositories of acme and 1 of acme-labs, until 24 Mar 2027");
  // Beside an AWS account the two are said one after the other, each with its own count.
  assert.strictEqual(text([target(), ghTarget({ repos: ["shop-web"] })]), 'May read 5 things in account "sandbox" and 3 things in 1 repository of acme, until 24 Mar 2027');
  assert.strictEqual(text([ghTarget({ narrowed_by: "not_narrowed" })]), "May read 3 things in 10 repositories of acme, but its runs are not limited to them, until 24 Mar 2027");
});

test("See: the reads on GitHub in plain words, the repositories by name, and the App it signs in as", () => {
  const see = model(ghCard({ approval: ghApproval({ targets: [ghTarget({ repos: ["docs-site", "shop-web"] })] }) })).see;
  assert.deepStrictEqual(see.groups[0], {
    kind: "github", head: "acme on GitHub", signs: { text: 'Signs in to acme as the GitHub App "main"', full: "" }, items: ["Dependabot alerts", "Code", "Metadata"],
    limited: true, note: "Limited to these reads in these repositories", repos: { head: "2 repositories", items: ["docs-site", "shop-web"] },
  });
  // An AWS group has none of it: what it draws is as it was.
  assert.strictEqual("repos" in model(card()).see.groups[0], false);
});

test("GitHub's permissions are said in the server's words; a name nobody knows is said as it is", () => {
  const go = fs.readFileSync(path.join(__dirname, "../../config/github.go"), "utf8");
  const block = /githubPermissionWords = map\[string\]string\{([^}]*)\}/.exec(go)[1];
  const pairs = [...block.matchAll(/"(\w+)":\s*"([^"]+)"/g)];
  assert.ok(pairs.length > 6);
  for (const [, key, words] of pairs) assert.strictEqual(M.appsGitHubWords(key), words, key);
  assert.strictEqual(M.appsGitHubWords("code_scanning"), "code_scanning");
  assert.strictEqual(M.appsGitHubWords("constructor"), "constructor");
  assert.strictEqual(M.appsGitHubList(["contents", "metadata", "vulnerability_alerts"]), "Dependabot alerts, code and metadata");
  assert.strictEqual(M.appsGitHubAlso({ vulnerability_alerts: "read" }), "Apps may also read: Dependabot alerts");
  assert.strictEqual(M.appsGitHubAlso({}), "");
  assert.strictEqual(M.appsGitHubAlso(null), "");
});

test("another GitHub App than the one that was approved: who it was, who it is now", () => {
  const side = (identity) => ({ account: "acme", identity, narrowed_by: "per_task" });
  const say = (was, now, approved) => M.appsSigningLines([{ connection: "github:acme", approved, was: side(was), now: side(now) }], false);
  assert.deepStrictEqual(say("github-app:main:Iv1.abc", "github-app:ci:Iv1.def", true),
    ['It signed in to acme as the GitHub App "main" when you approved it, and signs in as the GitHub App "ci" now.']);
  // One name, another App behind it: the ids tell them apart.
  assert.deepStrictEqual(say("github-app:main:Iv1.abc", "github-app:main:Iv1.def", false),
    ['It signed in to acme as the GitHub App "main" (Iv1.abc) before, and signs in as the GitHub App "main" (Iv1.def) now.']);
  assert.deepStrictEqual(say("github-app:main:Iv1.abc", "", true), ['It signed in to acme as the GitHub App "main" when you approved it, and signs in as someone CuliBox cannot read now.']);
});

test("a press that approves shows what it approves: the list of now, not of the approval that ends", () => {
  const over = { renew: true, targets: [ghTarget({ repos: ["shop-web"] })], live_targets: [ghTarget({ repos: ["shop-web", "shop-api"] })] };
  const renew = M.appsRenewNew(ghCard({ approval: ghApproval(over) }), { now: NOW });
  assert.deepStrictEqual(renew.see.groups[0].repos.items, ["shop-web", "shop-api"]);
  const trial = M.appsApproveSee(ghCard({ state: "waiting_approval", approved: false, approval: ghApproval(over) }));
  assert.deepStrictEqual(trial.groups[0].repos.items, ["shop-web", "shop-api"]);
  // The card itself says what is approved.
  assert.deepStrictEqual(model(ghCard({ approval: ghApproval(over) })).see.groups[0].repos.items, ["shop-web"]);
  // An older server sends none: the list it has. A list it could not read is never replaced by the old one.
  assert.deepStrictEqual(M.appsApproveSee(due()).groups[0].items, ACTIONS);
  assert.strictEqual(M.appsApproveSee(ghCard({ approval: ghApproval({ live_targets: null }) })), null);
  assert.strictEqual(M.appsRenewNew(ghCard({ approval: ghApproval({ renew: true, live_targets: null }) }), { now: NOW }), null);
});

test("Stop: what a run on GitHub still has, and until when; the AWS words only where there is AWS", () => {
  const ask = M.appsOffAsk(ghCard());
  assert.strictEqual(ask.body, "It stops now: nothing starts after this, and a run in progress gets no new access to GitHub. Its data, runs and settings stay.");
  assert.deepStrictEqual(ask.notes, ["Access a run already has on GitHub ends with its step, after an hour at most."]);
  const both = M.appsOffAsk(ghCard({ approval: ghApproval({ targets: [target(), ghTarget()] }) }));
  assert.strictEqual(both.body, "It stops now: nothing starts after this, and a run in progress gets no new access to AWS or GitHub. Its data, runs and settings stay.");
  assert.deepStrictEqual(both.notes, ["Access a run already has on AWS ends within 15 minutes.", "Access a run already has on GitHub ends with its step, after an hour at most."]);
});

widths("what needs the person is said in place of the count of findings, and not in the quiet words", (o) => {
  const l = (over) => model(ghCard(over), o).lines.filter((x) => x.kind === "needs" || x.kind === "findings").map((x) => [x.kind, x.text]);
  assert.deepStrictEqual(l({ needs_you: 3, open_findings: 9, findings_run: "r" }), [["needs", "3 things need you"]]);
  assert.deepStrictEqual(l({ needs_you: 1, open_findings: 1, findings_run: "r" }), [["needs", "1 thing needs you"]]);
  assert.deepStrictEqual(l({ needs_you: 0, open_findings: 9, findings_run: "r" }), [["findings", "9 open findings"]]);
  assert.deepStrictEqual(l({ needs_you: null, open_findings: 9, findings_run: "r" }), [["findings", "9 open findings"]], "a count that could not be read is never a zero");
  assert.deepStrictEqual(l({ open_findings: null }), [["findings", "The last report could not be read"]]);
});

const PERMISSION = { kind: "github_permission", text: "this project does not let apps read Dependabot alerts yet", fix: "allow_github", source: "github", permissions: ["vulnerability_alerts"], rev: "rev-of-the-problem" };

test("a permission of the project that is missing: the card offers to allow it, for what the problem names", () => {
  const p = model(ghCard({ problems: [PERMISSION] })).problems[0];
  assert.strictEqual(p.text, "This project does not let apps read Dependabot alerts yet");
  assert.deepStrictEqual(p.fix, { id: "allow_github", label: "Allow for apps", body: { rev: "rev-of-the-problem" } });
  // Nothing to post, or a store or a project that cannot be changed: no button.
  assert.strictEqual(model(ghCard({ problems: [Object.assign({}, PERMISSION, { rev: "" })] })).problems[0].fix, null);
  assert.strictEqual(model(ghCard({ problems: [PERMISSION] }), { readOnly: true }).problems[0].fix, null);
  const locked = model(ghCard({ problems: [PERMISSION] }), { profile: { name: "shop", editable: false, source: "config" } }).problems[0];
  assert.strictEqual(locked.fix, null);
  assert.strictEqual(locked.note, "shop is set in config.json: add vulnerability_alerts to app_permissions of its github there, or Duplicate it to change it.");
  assert.match(model(ghCard({ problems: [PERMISSION] }), { profile: { name: "shop", editable: false, source: "builtin" } }).problems[0].note, /^Built-in template/);
});

test("the problems of a GitHub connection are words: there is no press that could fix them", () => {
  const text = "CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection";
  const p = model(ghCard({ problems: [{ kind: "github_token", text, fix: "use_github_app", source: "github" }] })).problems[0];
  assert.deepStrictEqual([p.text, p.fix], [text, null]);
});

// ---- past conversations ---------------------------------------------------------------------------------------------------------------

const PAST = { source: "past", folder: "~/code/shop" };
const pastApproval = (over) => approval(Object.assign({ targets: [], hosts: ["api.anthropic.com"], paid: [], past_conversations: PAST }, over));

widths("an app that reads past conversations says so on its card line", (o) => {
  const text = (over) => line(model(card({ approval: pastApproval(over) }), o), "approval").text;
  assert.strictEqual(text(), "May read past conversations, until 24 Mar 2027");
  assert.strictEqual(text({ targets: [target()] }), 'May read past conversations and 5 things in account "sandbox", until 24 Mar 2027');
  const github = { provider: "github", connection: "github:acme", account: "acme", identity: "github-app:main:Iv1.x", narrowed_by: "github_token", repos: ["shop"], actions: ["contents:read"] };
  assert.match(text({ targets: [github] }), /^May read past conversations and 1 thing in 1 repository of acme/);
});

test("See names past conversations and their folder, before the rest", () => {
  const groups = M.appsSeeList(pastApproval()).groups;
  assert.deepStrictEqual(groups[0], {
    kind: "past", head: "Past conversations", signs: null, items: ["~/code/shop", "This project's boxes"], limited: null,
    note: "Also the notes agents saved here and this project's rules files",
  });
  assert.deepStrictEqual(groups.map((g) => g.kind), ["past", "hosts"]);
  // Without a folder of the Host only the boxes' conversations are read, no notes and no rules files.
  const boxes = M.appsSeeList(pastApproval({ past_conversations: { source: "past", folder: "" } })).groups[0];
  assert.deepStrictEqual([boxes.items, boxes.note], [["This project's boxes"], ""]);
  // An app that reads none keeps its list.
  assert.deepStrictEqual(M.appsSeeList(approval()).groups.map((g) => g.kind), ["actions", "hosts", "paid"]);
});

test("the trial's approve panel shows past conversations before the press", () => {
  const see = M.appsApproveSee(card({ approval: pastApproval({ state: "trial", hosts: [], live_targets: [] }) }));
  assert.deepStrictEqual(see.groups.map((g) => g.head), ["Past conversations"]);
});
