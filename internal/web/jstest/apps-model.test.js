"use strict";
// appsmodel.js (apps phase 1, task F2): the project page's app card as data. The card JSON is the server's (GET /api/projects/{p}/apps,
// internal/web/apps_api.go appCard); the model never re-derives a state or the approval, it maps what the server says to the lines
// and the one button each card shows.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const M = require("../static/appsmodel.js");

// A card as the server sends it (apps_api.go appCard), trial state, nothing wrong.
const card = (over) => Object.assign({
  app: "cost-watch", project: "infra-prod", version: "1.0.0", in_catalog: true, summary: "Weekly AWS cost findings", enabled: true,
  state: "trial", state_text: "Waiting for your trial and approval", approved: false, problems: [], run_now_left: 3,
  open_findings: 0, sso_connections: [],
  schedule: { cron: "0 7 * * 1", default: "0 7 * * 1", hhmm: "07:00", time_editable: true, missed: "catch_up_once", next: "2026-12-21T07:00:00+07:00", zone: "+07" },
}, over);
const run = (over) => Object.assign({ id: "0123456789abcdef", trigger: "trial", state: "succeeded", class: "ok", created: "2026-12-18T14:00:00+07:00", started: "2026-12-18T14:00:01+07:00", ended: "2026-12-18T14:09:30+07:00", cost_usd: 0.42 }, over);
const model = (c, o) => M.appsCardModel(c, Object.assign({ now: Date.parse("2026-12-18T15:00:00+07:00") }, o));
const acts = (m) => m.actions.map((a) => [a.id, a.label, a.off]);
const fixes = (m) => m.problems.map((p) => [p.kind, p.fix ? p.fix.id : null]);

// ---- the state -> buttons table (resolution 3) ----------------------------------------------------------------------------------------

test("trial: Run trial with the runs left today, nothing else", () => {
  const m = model(card());
  assert.strictEqual(m.state, "trial");
  assert.strictEqual(m.chip, "Trial");
  assert.strictEqual(m.stateText, "Waiting for your trial and approval");
  assert.deepStrictEqual(acts(m), [["trial", "Run trial (3 left today)", false]]);
});

test("trial with no runs left today: Run trial is off and says why; an unknown count shows no count", () => {
  const none = model(card({ run_now_left: 0 }));
  assert.deepStrictEqual(acts(none), [["trial", "Run trial (none left today)", true]]);
  assert.strictEqual(none.actions[0].why, "No runs left today: the limit counts Run now and Run trial together");
  assert.deepStrictEqual(acts(model(card({ run_now_left: null }))), [["trial", "Run trial", false]]);
  assert.deepStrictEqual(acts(model(card({ run_now_left: 1 }))), [["trial", "Run trial (1 left today)", false]]);
});

test("waiting_approval: Approve, carrying exactly the run and hash the server gave", () => {
  const m = model(card({ state: "waiting_approval", state_text: "Your trial ran: look at what it did, then approve it", approve_run: "fedcba9876543210", needs_hash: "h1", last_trial: run() }));
  assert.strictEqual(m.chip, "Waiting for approval");
  assert.deepStrictEqual(acts(m), [["approve", "Approve", false]]);
  assert.deepStrictEqual([m.actions[0].run, m.actions[0].hash], ["fedcba9876543210", "h1"]);
  // No run or no hash from the server: nothing to approve, so no button (the UI never makes one up).
  assert.deepStrictEqual(acts(model(card({ state: "waiting_approval", needs_hash: "h1" }))), []);
  assert.deepStrictEqual(acts(model(card({ state: "waiting_approval", approve_run: "fedcba9876543210" }))), []);
});

test("approved: Run now with the runs left today", () => {
  const m = model(card({ state: "approved", state_text: "Approved: it runs on its schedule, and Run now works", approved: true, run_now_left: 2 }));
  assert.strictEqual(m.chip, "Approved");
  assert.deepStrictEqual(acts(m), [["run", "Run now (2 left today)", false]]);
  assert.deepStrictEqual(acts(model(card({ state: "approved", approved: true, run_now_left: 0 }))), [["run", "Run now (none left today)", true]]);
});

test("running, paused, held, off and project_missing have no run button", () => {
  for (const state of ["running", "paused", "held", "off", "project_missing"]) {
    assert.deepStrictEqual(acts(model(card({ state, state_text: "x" }))), [], state);
  }
});

test("the approval is the server's: an approved flag on a trial card does not give Run now, and a trial state on an approved flag does not give Run trial twice", () => {
  assert.deepStrictEqual(acts(model(card({ state: "trial", approved: true }))), [["trial", "Run trial (3 left today)", false]]);
  assert.deepStrictEqual(acts(model(card({ state: "approved", approved: false }))), [["run", "Run now (3 left today)", false]]);
});

test("the chip words of each state", () => {
  const want = { trial: "Trial", waiting_approval: "Waiting for approval", approved: "Approved", running: "Running", paused: "Paused", held: "Held", off: "Off", project_missing: "Project deleted" };
  for (const [state, chip] of Object.entries(want)) assert.strictEqual(model(card({ state })).chip, chip, state);
  assert.strictEqual(model(card({ state: "approved" })).tone, "ok");
  for (const s of ["paused", "held", "project_missing", "waiting_approval"]) assert.strictEqual(model(card({ state: s })).tone, "needs", s);
  for (const s of ["trial", "running", "off"]) assert.strictEqual(model(card({ state: s })).tone, "", s);
});

// ---- problems and their one fix (resolution 2) -----------------------------------------------------------------------------------------

test("each problem kind maps to one fix (or words only)", () => {
  const m = model(card({ problems: [
    { kind: "egress", text: "this project does not allow ce.us-east-1.amazonaws.com", fix: "add_host", source: "aws", host: "ce.us-east-1.amazonaws.com" },
    { kind: "account", text: "this project's account has no token for unattended runs", fix: "open_accounts" },
    { kind: "connection", text: "the AWS connection prod is no longer in this project: choose another", fix: "choose_connection", connection: "prod" },
    { kind: "connection", text: "the AWS connection prod is no longer in this project, and it has no other", fix: "add_connection", connection: "prod" },
    { kind: "account_unread", text: "Can't read the AWS account for prod; check the AWS config", fix: "check_aws_config", connection: "prod" },
    { kind: "app_missing", text: "This CuliBox no longer has this app, so it does not run; delete it to remove its data" },
    { kind: "project_unreadable", text: "The project of this app could not be read; the CuliBox log has the reason" },
    { kind: "stored_choices", text: "x" },
    { kind: "folder", text: "This project has no folder, so there are no past conversations to read. Choose a folder in the project's settings.", fix: "choose_folder" },
  ] }));
  assert.deepStrictEqual(fixes(m), [
    ["egress", "add_host"], ["account", "open_accounts"], ["connection", "confirm"], ["connection", "add_connection"], ["account_unread", "check_aws_config"],
    ["app_missing", null], ["project_unreadable", null], ["stored_choices", null], ["folder", "choose_folder"],
  ]);
  assert.deepStrictEqual(m.problems.map((p) => p.fix && p.fix.label), ["Add to Websites", "Open Accounts", "Choose a connection", "Add AWS access", "Open Credentials", null, null, null, "Choose a folder"]);
  assert.strictEqual(m.problems[0].fix.host, "ce.us-east-1.amazonaws.com");
  // The words are the server's, first letter up.
  assert.strictEqual(m.problems[0].text, "This project does not allow ce.us-east-1.amazonaws.com");
});

test("need_reconfirm: the fix opens the confirm (F3's dialog)", () => {
  const m = model(card({ state: "paused", paused: "need_reconfirm", state_text: "Paused: confirm what this app asks for now",
    problems: [{ kind: "need_reconfirm", text: "Paused: confirm what this app asks for now", fix: "reconfirm" }] }));
  assert.deepStrictEqual(fixes(m), [["need_reconfirm", "confirm"]]);
  assert.strictEqual(m.problems[0].fix.label, "Review and confirm");
  // The pause words are the state line already: the problem draws only its fix, not the same sentence twice.
  assert.strictEqual(m.problems[0].text, "");
});

test("budget_ceiling: raise to the server's RaiseToUSD, never a made-up amount; no button when it cannot be raised", () => {
  const budget = { month: "2026-12", spent_usd: 5, ceiling_usd: 5, base_usd: 5, raise_to_usd: 12.5, raised: false, can_raise: true };
  const m = model(card({ state: "paused", paused: "budget_ceiling", state_text: "Paused: this month's paid-API limit is reached", budget,
    problems: [{ kind: "budget_ceiling", text: "Paused: this month's paid-API limit is reached", fix: "raise_ceiling" }] }));
  assert.deepStrictEqual(fixes(m), [["budget_ceiling", "raise"]]);
  assert.deepStrictEqual([m.problems[0].fix.label, m.problems[0].fix.usd, m.problems[0].fix.month], ["Raise this month's limit to $12.50", 12.5, "2026-12"]);
  // Raised already: the server sends no fix, the model draws none.
  const raised = model(card({ state: "paused", paused: "budget_ceiling", state_text: "x", budget: Object.assign({}, budget, { raised: true, can_raise: false }),
    problems: [{ kind: "budget_ceiling", text: "x" }] }));
  assert.deepStrictEqual(fixes(raised), [["budget_ceiling", null]]);
  // A raise fix with no budget to read the amount from: no button rather than a guess.
  const nobudget = model(card({ state: "paused", paused: "budget_ceiling", state_text: "x", problems: [{ kind: "budget_ceiling", text: "x", fix: "raise_ceiling" }] }));
  assert.deepStrictEqual(fixes(nobudget), [["budget_ceiling", null]]);
});

test("migration_failed: one line that says the next release fixes it, no button", () => {
  const m = model(card({ state: "paused", paused: "migration_failed", state_text: "Paused: its data could not be moved to the new version; it runs again with the next version",
    problems: [{ kind: "migration_failed", text: "Paused: its data could not be moved to the new version; it runs again with the next version" }] }));
  assert.deepStrictEqual(fixes(m), [["migration_failed", null]]);
  // The fallback pause words already say the next version fixes it: one line, not two that say the same.
  assert.ok(/next version/.test(m.stateText));
  assert.strictEqual(m.problems[0].note, "");
  // The real pause words name the cause, not the fix: then the plan's line says what fixes it.
  const real = model(card({ state: "paused", paused: "migration_failed", state_text: "Paused: the state migration to v1.1.0 failed: the step exited with code 1",
    problems: [{ kind: "migration_failed", text: "Paused: the state migration to v1.1.0 failed: the step exited with code 1" }] }));
  assert.strictEqual(real.problems[0].note, "Fixed in the next CuliBox release");
  // Whatever fix a server names with it, a failed migration has no button: only the next release fixes it.
  const named = model(card({ state: "paused", paused: "migration_failed", state_text: "x", problems: [{ kind: "migration_failed", text: "x", fix: "reconfirm" }] }));
  assert.deepStrictEqual(fixes(named), [["migration_failed", null]]);
  assert.strictEqual(M.APPS_MIGRATION_NOTE, "Fixed in the next CuliBox release");
});

test("a held card shows its own words once", () => {
  const t = "Can't read the AWS account for prod; check the AWS config";
  const m = model(card({ state: "held", state_text: t, problems: [{ kind: "account_unread", text: t, fix: "check_aws_config", connection: "prod" }] }));
  assert.strictEqual(m.stateText, t);
  assert.deepStrictEqual([m.problems[0].text, m.problems[0].fix.id], ["", "check_aws_config"]);
});

test("an unknown fix kind is words only", () => {
  assert.deepStrictEqual(fixes(model(card({ problems: [{ kind: "x", text: "y", fix: "launch_rockets" }] }))), [["x", null]]);
});

// ---- the lines (resolution 4) ----------------------------------------------------------------------------------------------------------

test("F5: an approved card says the founder's exact line when the box VM is off by hand; a trial card does not", () => {
  const on = model(card({ state: "approved", approved: true }), { vmOff: true, vmOffText: "Box VM is off: scheduled runs are skipped" });
  assert.ok(on.lines.some((l) => l.kind === "vm" && l.text === "Box VM is off: scheduled runs are skipped"));
  // Without the server's text the model has the same words.
  const own = model(card({ state: "approved", approved: true }), { vmOff: true });
  assert.ok(own.lines.some((l) => l.kind === "vm" && l.text === "Box VM is off: scheduled runs are skipped"));
  assert.strictEqual(M.APPS_VM_OFF_TEXT, "Box VM is off: scheduled runs are skipped");
  assert.ok(!model(card(), { vmOff: true }).lines.some((l) => l.kind === "vm"), "a trial runs nothing on schedule");
  assert.ok(!model(card({ state: "approved", approved: true }), { vmOff: false }).lines.some((l) => l.kind === "vm"));
});

test("sign-in: the server's 'Sign in before <weekday> <time>' with the sign-in button and the token's end", () => {
  const sign = { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "corp-sso", slot: "2026-12-21T07:00:00+07:00", until: "2026-12-18T20:00:00+07:00", connections: ["prod"] };
  const m = model(card({ state: "approved", approved: true, sign_in: sign }));
  assert.deepStrictEqual(m.signIn, { text: "Sign in before Monday 07:00", until: "Your sign-in ends Fri 18 Dec 20:00", profile: "corp-sso", button: true, here: true });
  const ended = model(card({ state: "approved", approved: true, sign_in: Object.assign({}, sign, { until: "2026-12-18T09:00:00+07:00" }) }));
  assert.strictEqual(ended.signIn.until, "Your sign-in ended Fri 18 Dec 09:00");
  assert.strictEqual(model(card({ sign_in: Object.assign({}, sign, { until: "" }) })).signIn.until, "");
  // The phone says the state as text only (the sign-in flow is the desktop's, #143), and a sign-in with no profile has nothing to start.
  assert.strictEqual(model(card({ sign_in: sign }), { phone: true }).signIn.button, false);
  assert.strictEqual(model(card({ sign_in: Object.assign({}, sign, { source_profile: "" }) })).signIn.button, false);
  assert.strictEqual(model(card()).signIn, null);
});

test("R16: the run time, with Change time only when the app's schedule has one time of day; not on a card whose project is gone or that is off", () => {
  const m = model(card());
  assert.deepStrictEqual(m.time, { text: "Runs at 07:00 host time (+07)", hhmm: "07:00", editable: true });
  assert.strictEqual(model(card({ schedule: Object.assign({}, card().schedule, { time_editable: false, hhmm: "" }) })).time, null);
  // The server's word decides, even with a time in the reply.
  assert.strictEqual(model(card({ schedule: Object.assign({}, card().schedule, { time_editable: false }) })).time, null);
  assert.strictEqual(model(card({ state: "project_missing" })).time, null);
  assert.strictEqual(model(card({ state: "off" })).time, null);
  assert.strictEqual(model(card({ schedule: undefined })).time, null);
  // An instance's own time (schedule.hhmm is the stored one when set).
  assert.strictEqual(model(card({ schedule: Object.assign({}, card().schedule, { hhmm: "18:30", zone: "" }) })).time.text, "Runs at 18:30 host time");
});

test("the next run is shown for an approved card only, in host time", () => {
  const m = model(card({ state: "approved", approved: true }));
  assert.ok(m.lines.some((l) => l.kind === "next" && l.text === "Next run: Mon 21 Dec 07:00 (+07)"));
  assert.ok(!model(card()).lines.some((l) => l.kind === "next"));
});

test("the last result in plain words, skipped_paused and skipped_vm_off included", () => {
  const last = (r) => model(card({ last_run: run(r) })).lines.find((l) => l.kind === "last").text;
  assert.strictEqual(last({}), "Last run (trial), Fri 18 Dec 14:09: finished");
  assert.strictEqual(last({ trigger: "schedule", state: "skipped", class: "skipped_paused", reason: "paused: budget_ceiling", ended: "" }), "Last run, Fri 18 Dec 14:00: skipped, the app was paused");
  assert.strictEqual(last({ trigger: "schedule", state: "skipped", class: "skipped_vm_off", ended: "" }), "Last run, Fri 18 Dec 14:00: skipped, the box VM was off");
  assert.strictEqual(last({ trigger: "now", state: "failed", class: "auth" }), "Last run (Run now), Fri 18 Dec 14:09: stopped, the AWS sign-in had ended");
  assert.strictEqual(last({ trigger: "catch_up", state: "failed", class: "check_failed" }), "Last run (catch-up), Fri 18 Dec 14:09: finished, but the check of the agent's answer failed");
  // A class the table does not know: the state's own word.
  assert.strictEqual(last({ trigger: "schedule", state: "failed", class: "something_new" }), "Last run, Fri 18 Dec 14:09: failed");
  // A running last run is the state line already.
  assert.ok(!model(card({ state: "running", last_run: run({ state: "running", class: "", ended: "" }) })).lines.some((l) => l.kind === "last"));
});

test("auth: the run's own reason when it is not an AWS one (the agent account); the AWS words when it is, or when there is none", () => {
  const w = (reason) => M.appsRunWords({ state: "failed", class: "auth", reason });
  assert.strictEqual(w("step think: the agent account is not signed in"), "stopped, step think: the agent account is not signed in");
  assert.strictEqual(w('step collect: the AWS sign-in of connection "prod" has expired: sign in again, then the next run will work'), "stopped, the AWS sign-in had ended");
  assert.strictEqual(w(""), "stopped, the AWS sign-in had ended");
  assert.strictEqual(w(undefined), "stopped, the AWS sign-in had ended");
  // Another class keeps its own words whatever its reason.
  assert.strictEqual(M.appsRunWords({ state: "failed", class: "crash", reason: "step a: boom" }), M.appsRunWords({ state: "failed", class: "crash" }));
});

test("a run that failed after its last step says why, and never that a step stopped", () => {
  const w = (reason, over) => M.appsRunWords(Object.assign({ state: "failed", class: "crash", reason }, over));
  assert.strictEqual(w("the findings of this run cannot be read"), "failed, the findings of this run cannot be read");
  assert.strictEqual(w("what needs you in this run could not be recorded"), "failed, what needs you in this run could not be recorded");
  assert.strictEqual(w("step report: exited 1"), "failed, a step stopped with an error");
  assert.strictEqual(w(""), "failed, a step stopped with an error");
  // A row of a step is one step: its reason has no step's name in front.
  assert.strictEqual(w("exited 1", { step: "report" }), "failed, a step stopped with an error");
  const l = model(card({ last_run: run({ trigger: "schedule", state: "failed", class: "crash", reason: "the findings of this run cannot be read" }) })).lines.find((x) => x.kind === "last");
  assert.strictEqual(l.text, "Last run, Fri 18 Dec 14:09: failed, the findings of this run cannot be read");
});

test("appsRunWords knows every class the runner and the scheduler write", () => {
  const classes = ["ok", "auth", "denied_tool", "budget_hit", "quota", "schema_invalid", "missing_file", "crash", "timeout", "need_unmet", "check_failed",
    "skipped_missed", "skipped_overlap", "skipped_reconfirm", "skipped_paused", "skipped_vm_off", "skipped_ended"];
  for (const c of classes) {
    const w = M.appsRunWords({ state: c.startsWith("skipped") ? "skipped" : c === "ok" ? "succeeded" : "failed", class: c });
    assert.ok(w !== "" && !w.includes("_"), c + ": " + w);
  }
  assert.strictEqual(M.appsRunWords({ state: "running" }), "running");
  assert.strictEqual(M.appsRunWords(null), "");
});

test("open findings and the month's paid-API money", () => {
  const f = (n, run) => model(card({ open_findings: n, findings_run: run })).lines.filter((l) => l.kind === "findings").map((l) => l.text);
  assert.deepStrictEqual(f(3, "r"), ["3 open findings"]);
  assert.deepStrictEqual(f(1, "r"), ["1 open finding"]);
  assert.deepStrictEqual(f(0, "r"), ["No open findings"]);
  assert.deepStrictEqual(f(0, undefined), [], "no report yet: nothing to say");
  assert.deepStrictEqual(f(null, undefined), ["The last report could not be read"]);
  // A run that failed says nothing about what it did not find: its report may be the very thing that failed. What it did find is still said, and
  // so is what an older run found.
  const failed = (n, run) => model(card({ open_findings: n, findings_run: run, last_run: { id: "r", state: "failed", class: "crash", reason: "the findings of this run cannot be read", ended: "2026-12-18T14:09:00Z" } })).lines.filter((l) => l.kind === "findings").map((l) => l.text);
  assert.deepStrictEqual(failed(0, "r"), []);
  assert.deepStrictEqual(failed(2, "r"), ["2 open findings"]);
  assert.deepStrictEqual(failed(0, "older"), ["No open findings"]);
  const b = model(card({ budget: { month: "2026-12", spent_usd: 1.234, ceiling_usd: 5, base_usd: 5, raise_to_usd: 10, raised: false, can_raise: false } }));
  assert.ok(b.lines.some((l) => l.kind === "budget" && l.text === "Paid API this month: $1.23 of $5.00"));
});

test("project_missing: the server's words, no button, no lines that call for an action", () => {
  const m = model(card({ state: "project_missing", state_text: "The project of this app no longer exists, so it does not run; delete the app to remove its data", sign_in: undefined }));
  assert.deepStrictEqual(m.actions, []);
  assert.strictEqual(m.stateText, "The project of this app no longer exists, so it does not run; delete the app to remove its data");
});

// ---- final review B: Turn off / Turn on, and no button the server refuses --------------------------------------------------------------

test("B-I1: an enabled card can be turned off; an off card can be turned on; a card whose project is gone has neither", () => {
  for (const state of ["trial", "waiting_approval", "approved", "running", "paused", "held"]) {
    assert.deepStrictEqual(model(card({ state, state_text: "x" })).power, { id: "off", label: "Turn off" }, state);
  }
  assert.deepStrictEqual(model(card({ state: "off", enabled: false, state_text: "Off" })).power, { id: "on", label: "Turn on" });
  assert.strictEqual(model(card({ state: "project_missing", state_text: "x" })).power, null);
  // A problem does not hide it: turning an app off is the way out of a problem the person does not want to fix.
  assert.deepStrictEqual(model(card({ state: "approved", approved: true, problems: [DRIFT] })).power, { id: "off", label: "Turn off" });
});

test("B-I1: the Turn off confirm says what stays and what a run in progress does", () => {
  const plain = M.appsOffAsk(card());
  assert.strictEqual(plain.title, "Turn off cost-watch?");
  assert.strictEqual(plain.confirmLabel, "Turn off");
  assert.ok(/data, runs and settings stay/.test(plain.body), plain.body);
  assert.ok(/on again/.test(plain.body) && /where it stopped/.test(plain.body), plain.body);
  assert.deepStrictEqual(plain.notes, []);
  const live = M.appsOffAsk(card({ state: "running", running: run({ state: "running" }) }));
  assert.deepStrictEqual(live.notes, ["The run in progress finishes; nothing starts after it."]);
});

test("B-m3: a card with the apps store read-only has no run button, no time change, no Turn off or on", () => {
  for (const state of ["trial", "approved", "waiting_approval"]) {
    const m = model(card({ state, approve_run: "0123456789abcdef", needs_hash: "h" }), { readOnly: true });
    assert.deepStrictEqual([m.actions, m.time, m.power], [[], null, null], state);
  }
  assert.strictEqual(model(card({ state: "off", enabled: false }), { readOnly: true }).power, null);
  // The same cards with the store writable keep their buttons.
  assert.ok(model(card({ state: "approved", approved: true })).actions.length === 1);
  assert.ok(model(card()).time !== null);
});

test("B-m3: Delete is off while a run is running, and while the store is read-only, each with its reason", () => {
  const free = model(card({ state: "approved", approved: true }));
  assert.deepStrictEqual(free.del, { off: false, why: "" });
  const running = model(card({ state: "running", running: run({ state: "running" }) }));
  assert.deepStrictEqual(running.del, { off: true, why: "This app is running; wait for the run to end" });
  // A paused card with a run still going is running too (the engine's busy check is on the run).
  const paused = model(card({ state: "paused", running: run({ state: "running" }) }));
  assert.strictEqual(paused.del.off, true);
  const ro = model(card(), { readOnly: true });
  assert.deepStrictEqual(ro.del, { off: true, why: M.APPS_READ_ONLY_TEXT });
});

test("B-m3: the block says when apps can be looked at but not changed", () => {
  assert.strictEqual(M.appsBlockModel({ apps: [card()], read_only: true }, []).readOnly, true);
  assert.strictEqual(M.appsBlockModel({ apps: [card()], read_only: false }, []).readOnly, false);
  assert.strictEqual(M.appsBlockModel({ apps: [card()] }, []).readOnly, false);
  assert.strictEqual(M.APPS_READ_ONLY_TEXT, "A newer CuliBox made the apps store, so apps can be looked at but not changed");
});

// ---- the block, the catalog, the trial summary ---------------------------------------------------------------------------------------

test("appsBlockModel: shown with cards, with a catalog app, or when apps are unavailable; hidden otherwise", () => {
  assert.strictEqual(M.appsBlockModel(null, null).show, false, "nothing loaded yet");
  assert.strictEqual(M.appsBlockModel({ apps: [] }, []).show, false, "an empty catalog and no apps: no empty block on a project");
  const one = M.appsBlockModel({ apps: [card()] }, []);
  assert.deepStrictEqual([one.show, one.cards.length, one.notOn], [true, 1, []]);
  const cat = M.appsBlockModel({ apps: [card()] }, [{ app: "cost-watch", summary: "a" }, { app: "tag-audit", summary: "Find untagged resources" }]);
  assert.deepStrictEqual(cat.notOn, [{ app: "tag-audit", summary: "Find untagged resources" }]);
  const off = M.appsBlockModel({ error: "apps are not available: the apps store could not be opened (the CuliBox log says why)" }, null);
  assert.deepStrictEqual([off.show, off.unavailable], [true, "Apps are not available: the apps store could not be opened (the CuliBox log says why)"]);
  const vm = M.appsBlockModel({ apps: [card()], vm_off_by_hand: true, vm_off_text: "Box VM is off: scheduled runs are skipped" }, []);
  assert.deepStrictEqual([vm.vmOff, vm.vmOffText], [true, "Box VM is off: scheduled runs are skipped"]);
});

test("appsTrialLines: what the trial really did, from the run detail", () => {
  const detail = {
    run: run(),
    measured: {
      hosts_reached: { "ce.us-east-1.amazonaws.com": 3, "api.anthropic.com": 2 }, declared_hosts: [],
      paid: [], charged_usd: 0.06, agent_cost_usd: 0.42, agent_budget_usd: 1, not_narrowed: ["collect"],
      declared_actions: {}, mints: [{ connection: "prod", outcome: "ok", full_access: false, count: 2 }, { connection: "corp", outcome: "ok", full_access: true, count: 1 }], mints_truncated: false,
    },
    has_report: true,
  };
  assert.deepStrictEqual(M.appsTrialLines(detail), [
    "Outcome: finished",
    "Websites reached: api.anthropic.com (2), ce.us-east-1.amazonaws.com (3)",
    "AWS credentials minted: prod (2), corp (1, full access)",
    "Paid API: $0.06 charged",
    "Agent: $0.42 of its $1.00 budget",
    "AWS credentials not limited to the declared actions: collect",
  ]);
  const bare = M.appsTrialLines({ run: run({ class: "check_failed", state: "failed" }), measured: { hosts_reached: {}, charged_usd: 0, agent_cost_usd: 0, agent_budget_usd: 0, not_narrowed: [], mints: null } });
  assert.deepStrictEqual(bare, ["Outcome: finished, but the check of the agent's answer failed", "Websites reached: none", "AWS credentials minted: could not be read", "Paid API: $0.00 charged", "Agent: $0.00"]);
  assert.deepStrictEqual(M.appsTrialLines({ run: run(), measured: { hosts_reached: {}, mints: [], mints_truncated: true, charged_usd: 0, agent_cost_usd: 0, agent_budget_usd: 0, not_narrowed: [] } })[2], "AWS credentials minted: none");
  assert.deepStrictEqual(M.appsTrialFallback(card({ last_trial: run() })), ["Outcome: finished", "Agent: $0.42"]);
  assert.deepStrictEqual(M.appsTrialFallback(card()), []);
});

test("appsTrialLines: AWS credentials and GitHub tokens are counted apart", () => {
  const gh = (owner, count, outcome) => ({ provider: "github", connection: "", owner, repos: 3, outcome: outcome || "minted", full_access: false, count });
  const lines = (mints) => M.appsTrialLines({ run: run(), measured: { hosts_reached: {}, mints } }).filter((l) => l.includes("minted"));
  const aws = { provider: "aws", connection: "prod", outcome: "minted", full_access: false, count: 2 };
  assert.deepStrictEqual(lines([aws, gh("acme", 2), gh("acme-labs", 1), gh("acme", 3), gh("acme", 5, "revoked"), gh("acme-labs", 1, "not_installed")]),
    ["AWS credentials minted: prod (2)", "GitHub tokens minted: acme (5), acme-labs (1)"]);
  assert.deepStrictEqual(lines([gh("acme", 1)]), ["AWS credentials minted: none", "GitHub tokens minted: acme (1)"], "an owner is no AWS connection");
  assert.deepStrictEqual(lines([gh("acme", 1, "not_installed")]), ["AWS credentials minted: none", "GitHub tokens minted: none"]);
  assert.deepStrictEqual(lines([aws]), ["AWS credentials minted: prod (2)"]);
});

test("money and host time", () => {
  assert.strictEqual(M.appsMoney(0), "$0.00");
  assert.strictEqual(M.appsMoney(12.5), "$12.50");
  assert.strictEqual(M.appsMoney(0.004), "under $0.01");
  assert.strictEqual(M.appsMoney("x"), "$0.00");
  assert.strictEqual(M.appsHostTime("2026-12-21T07:00:00+07:00"), "Mon 21 Dec 07:00");
  // Host time: the clock the server wrote, not the browser's zone.
  assert.strictEqual(M.appsHostTime("2026-12-20T23:30:00-08:00"), "Sun 20 Dec 23:30");
  assert.strictEqual(M.appsHostTime(""), "");
  assert.strictEqual(M.appsHostTime("yesterday"), "");
});

// ---- the founder's exact words and the page's words ------------------------------------------------------------------------------------

test("F2: the trial confirm carries the founder's SSO line exactly, only when the card names an SSO connection", () => {
  assert.strictEqual(M.APPS_SSO_NOTE, "Unattended runs need your AWS sign-in to still be live. The default sign-in lasts 8 hours; your admin can extend it in IAM Identity Center (up to 90 days).");
  const plain = M.appsTrialAsk(card());
  assert.deepStrictEqual(plain.notes, []);
  assert.strictEqual(plain.confirmLabel, "Run trial");
  assert.ok(/cost-watch/.test(plain.title));
  const sso = M.appsTrialAsk(card({ sso_connections: ["prod"] }));
  assert.deepStrictEqual(sso.notes, [M.APPS_SSO_NOTE]);
});

test("no user text says 'profile'", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/appsmodel.js"), "utf8") + fs.readFileSync(path.join(__dirname, "../static/pfv-apps.js"), "utf8");
  const strings = src.match(/"(?:[^"\\]|\\.)*"/g) || [];
  const bad = strings.filter((s) => /profile/i.test(s) && !/^"(source_profile|\/api\/profiles)/.test(s));
  assert.deepStrictEqual(bad, []);
});

// ---- the page: no require (the vm test) --------------------------------------------------------------------------------------------------

test("appsmodel.js and pfv-apps.js define their names as page globals in a context with no require and no module", () => {
  const ctx = vm.createContext({});
  for (const f of ["appsmodel.js", "pfv-apps.js"]) new vm.Script(fs.readFileSync(path.join(__dirname, "../static", f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  for (const n of ["appsCardModel", "appsBlockModel", "appsRunWords", "appsTrialLines", "appsTrialFallback", "appsTrialAsk", "appsOffAsk", "appsMoney", "appsHostTime",
    "pfappInput", "pfappReload", "pfappDrawRead", "pfappRepaint", "pfappRegisterHook", "pfappOpenFromLibrary"]) {
    assert.strictEqual(vm.runInContext("typeof " + n, ctx), "function", n);
  }
  for (const n of ["APPS_SSO_NOTE", "APPS_VM_OFF_TEXT", "APPS_MIGRATION_NOTE"]) assert.strictEqual(vm.runInContext("typeof " + n, ctx), "string", n);
  const out = vm.runInContext(`JSON.stringify(appsCardModel(${JSON.stringify(card({ state: "approved", approved: true }))}, {}).actions.map((a) => a.id))`, ctx);
  assert.deepStrictEqual(JSON.parse(out), ["run"]);
});

// ---- F7 fix round 1: a card does not offer an action the engine will refuse or pause --------------------------------------------------
// Basis (measured in the code): a trial of a drifted instance pauses on its first step for a reconfirm (runner.go trialHash); a run whose
// need is unmet ends need_unmet at its first step (runner.go unmet); Approve of a trial under changed needs is refused (Service.approveChecks).

const DRIFT = { kind: "drifted", text: "This project changed since you confirmed the app: confirm what it asks for now", fix: "reconfirm" };
const NO_TOKEN = { kind: "account", text: "this project's account has no token for unattended runs", fix: "open_accounts" };

test("reconfirm needed: Review and confirm is the only action; Run trial is not offered", () => {
  const m = model(card({ problems: [DRIFT] }));
  assert.deepStrictEqual(acts(m), []);
  assert.deepStrictEqual(fixes(m), [["drifted", "confirm"]]);
  assert.strictEqual(m.problems[0].fix.label, "Review and confirm");
});

test("an approved card whose need is unmet offers no Run now and shows no next run", () => {
  const c = card({ state: "approved", state_text: "Approved: it runs on its schedule, and Run now works", approved: true, problems: [NO_TOKEN] });
  const m = model(c);
  assert.deepStrictEqual(acts(m), []);
  assert.ok(!m.lines.some((l) => l.kind === "next"), "no next run is promised while it cannot run");
  assert.deepStrictEqual(fixes(m), [["account", "open_accounts"]]);
  // The same card with no problem keeps both.
  const ok = model(Object.assign({}, c, { problems: [] }));
  assert.deepStrictEqual(acts(ok), [["run", "Run now (3 left today)", false]]);
  assert.ok(ok.lines.some((l) => l.kind === "next"));
});

test("waiting_approval with a problem offers no Approve", () => {
  const m = model(card({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1", problems: [DRIFT] }));
  assert.deepStrictEqual(acts(m), []);
});

test("a problem hides the run buttons whatever its kind: a lost connection, a missing host, a stored-choices fault, an app the build lacks", () => {
  for (const p of [
    { kind: "connection", text: "x", fix: "add_connection" },
    { kind: "egress", text: "x", fix: "add_host", host: "example.net" },
    { kind: "stored_choices", text: "x" },
    { kind: "app_missing", text: "x" },
    { kind: "project_unreadable", text: "x" },
  ]) {
    assert.deepStrictEqual(acts(model(card({ problems: [p] }))), [], p.kind);
    assert.deepStrictEqual(acts(model(card({ state: "approved", approved: true, problems: [p] }))), [], p.kind);
  }
});

test("the approved line (\"Run now works\") is not shown while a problem hides the run buttons; its words are not changed", () => {
  const words = "Approved: it runs on its schedule, and Run now works";
  const calm = model(card({ state: "approved", approved: true, state_text: words }));
  assert.strictEqual(calm.stateText, words);
  const p = model(card({ state: "approved", approved: true, state_text: words, problems: [{ kind: "egress", text: "x", fix: "add_host", host: "example.net" }] }));
  assert.strictEqual(p.stateText, "");
  assert.deepStrictEqual(acts(p), []);
  assert.strictEqual(p.chip, calm.chip, "the chip stays: only the line that promises a run goes");
  // A sign-in line is not a problem: the promise holds, the line stays.
  const s = model(card({ state: "approved", approved: true, state_text: words, sign_in: { text: "Sign in before Mon 07:00", fix: "sso_login", source_profile: "p", until: "2026-12-21T02:00:00+07:00" } }));
  assert.strictEqual(s.stateText, words);
  // Other states keep their line: a paused card's line is the reason itself.
  const paused = model(card({ state: "paused", state_text: "Paused: this month's paid-API limit is reached", problems: [{ kind: "budget_ceiling", text: "Paused: this month's paid-API limit is reached" }] }));
  assert.match(paused.stateText, /^Paused/);
});

test("phone: a lost connection with no other ends its sentence itself (the Add AWS access button is the desktop's); desktop words unchanged", () => {
  const server = "the AWS connection prod is no longer in this project, and it has no other";
  const p = { kind: "connection", text: server, fix: "add_connection", connection: "prod" };
  const desk = model(card({ problems: [p] })).problems[0];
  assert.strictEqual(desk.text, "The AWS connection prod is no longer in this project, and it has no other");
  assert.strictEqual(desk.fix.id, "add_connection");
  const ph = model(card({ problems: [p] }), { phone: true }).problems[0];
  assert.strictEqual(ph.text, "The AWS connection prod is no longer in this project, and it has no other connection. Add one on a computer in Settings, Projects, Access.");
  // Only that sentence: another problem's words are not touched on the phone.
  const other = model(card({ problems: [{ kind: "egress", text: "this project does not allow x.example.net", fix: "add_host", host: "x.example.net" }] }), { phone: true }).problems[0];
  assert.strictEqual(other.text, "This project does not allow x.example.net");
  // A server text that is already whole is left as it is.
  const whole = model(card({ problems: [{ kind: "connection", text: "the AWS connection prod is gone", fix: "add_connection", connection: "prod" }] }), { phone: true }).problems[0];
  assert.strictEqual(whole.text, "The AWS connection prod is gone");
});

test("Add to Websites on a project that cannot be edited: why, and Duplicate (the Access tab's config.json words, the editor's lock words)", () => {
  assert.strictEqual(M.appsAddHostLocked({ name: "infra-prod", editable: false, source: "config" }, "api.example.net"),
    "infra-prod is set in config.json: add api.example.net to its egress_allow there, or Duplicate it to change it.");
  assert.strictEqual(M.appsAddHostLocked({ name: "claude", editable: false, source: "builtin" }, "api.example.net"),
    "Built-in template — read only. Duplicate it to make one you own.");
  assert.strictEqual(M.appsAddHostLocked({ name: "infra-prod", editable: true, source: "runtime" }, "api.example.net"), "");
  assert.strictEqual(M.appsAddHostLocked(null, "api.example.net"), "");
  assert.strictEqual(M.appsAddHostLocked(undefined, ""), "");
});

test("a sign-in line is not a problem: Run now stays", () => {
  const m = model(card({ state: "approved", approved: true, sign_in: { text: "Sign in before Mon 07:00", fix: "sso_login", source_profile: "p", until: "2026-12-21T02:00:00+07:00" } }));
  assert.deepStrictEqual(acts(m), [["run", "Run now (3 left today)", false]]);
});

test("choose another connection: the problem's words do not say 'choose another' beside the Choose a connection button", () => {
  const p = { kind: "connection", text: "the AWS connection ro-main is no longer in this project: choose another", fix: "choose_connection", connection: "ro-main" };
  const m = model(card({ problems: [p] }));
  assert.strictEqual(m.problems[0].text, "The AWS connection ro-main is no longer in this project");
  assert.strictEqual(m.problems[0].fix.label, "Choose a connection");
  // Only that fix: another problem that happens to end the same way keeps the server's words.
  const o = model(card({ problems: [{ kind: "x", text: "something: choose another", fix: "open_accounts" }] }));
  assert.strictEqual(o.problems[0].text, "Something: choose another");
});

test("the latest report: the model names the run when the server does, and not otherwise", () => {
  assert.strictEqual(model(card({ report_run: "0123456789abcdef" })).reportRun, "0123456789abcdef");
  assert.strictEqual(model(card()).reportRun, "");
  assert.strictEqual(model(card({ report_run: 7 })).reportRun, "");
});

test("final re-review N3: a read-only approved card promises no schedule, no next run and no Run now", () => {
  const ap = card({ state: "approved", approved: true, state_text: "Approved: it runs on its schedule, and Run now works" });
  const open = model(ap);
  assert.ok(open.lines.some((l) => l.kind === "next"), "a writable card keeps its next run");
  assert.strictEqual(open.stateText, "Approved: it runs on its schedule, and Run now works");
  const ro = model(ap, { readOnly: true, vmOff: true });
  assert.ok(!ro.lines.some((l) => l.kind === "next" || l.kind === "vm"), "no next run and no skipped-schedule line while nothing can run");
  assert.strictEqual(ro.stateText, "", "the sentence about the schedule and Run now is not shown");
  assert.strictEqual(ro.chip, "Approved");
  assert.deepStrictEqual(ro.actions, []);
  // A state whose server words promise nothing about running keeps them.
  assert.strictEqual(model(card({ state: "off", enabled: false, state_text: "Off: nothing runs" }), { readOnly: true }).stateText, "Off: nothing runs");
});
