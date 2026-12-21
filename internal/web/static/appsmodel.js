"use strict";

// The project page's Apps block as data (apps phase 1, task F2): one card per app instance of the project, from the card JSON of
// GET /api/projects/{p}/apps (internal/web/apps_api.go appCard). The state, its words, the approval and the problems are the server's:
// nothing here re-derives them. This file maps them to the lines a card shows and the one button each state or problem gets:
//   trial            -> Run trial (runs left today)
//   waiting_approval -> Approve (posts exactly approve_run + needs_hash from the server)
//   approved         -> Run now (runs left today)
//   anything else    -> no run button
// A problem's fix: add_host, open_accounts, add_connection, check_aws_config, choose_connection and reconfirm (both open F3's confirm),
// raise_ceiling (to the server's raise_to_usd). migration_failed has words and no button; every other kind is words only.
// pfv-apps.js draws the model. Classic script: no require in the page; the names below are page globals (apps-model.test.js, vm test).

// The founder's line for an instance that uses an AWS connection signing in through IAM Identity Center (plan §8, F2, exact text).
const APPS_SSO_NOTE = "Unattended runs need your AWS sign-in to still be live. The default sign-in lasts 8 hours; your admin can extend it in IAM Identity Center (up to 90 days).";
// The founder's line for a box VM stopped by hand (plan §8, F5, exact text). The server sends it as vm_off_text; this is the same words.
const APPS_VM_OFF_TEXT = "Box VM is off: scheduled runs are skipped";
// A migration that failed is fixed by the next release (controller resolution 2).
const APPS_MIGRATION_NOTE = "Fixed in the next CuliBox release";
const APPS_NEXT_RELEASE_RE = /\bnext (?:CuliBox )?(?:release|version)\b/i;
// The store a newer CuliBox made: the server's own words (apps_api.go, code read_only), said once on the block; every power button waits.
const APPS_READ_ONLY_TEXT = "A newer CuliBox made the apps store, so apps can be looked at but not changed";
// Delete while a run is going: the server's refusal (code busy), said before the click.
const APPS_RUNNING_WHY = "This app is running; wait for the run to end";
const APPS_NONE_LEFT_WHY = "No runs left today: the limit counts Run now and Run trial together";

const APPS_CHIP = {
  trial: "Trial", waiting_approval: "Waiting for approval", approved: "Approved", running: "Running", paused: "Paused", held: "Held", off: "Off",
  project_missing: "Project deleted",
};
// The chip's colour: the kit's chip-ok, chip-needs (the person has something to do), or the plain chip.
const APPS_TONE = { approved: "ok", waiting_approval: "needs", paused: "needs", held: "needs", project_missing: "needs" };

// A problem's fix as the button that does it. confirm is F3's dialog (reconfirm, or choose another connection).
const APPS_FIX = {
  add_host: { id: "add_host", label: "Add to Websites" },
  open_accounts: { id: "open_accounts", label: "Open Accounts" },
  add_connection: { id: "add_connection", label: "Add AWS access" },
  check_aws_config: { id: "check_aws_config", label: "Open Credentials" },
  choose_connection: { id: "confirm", label: "Choose a connection" },
  reconfirm: { id: "confirm", label: "Review and confirm" },
};

// How a run ended, in plain words, by class (the runner's classes.go and the scheduler's skipped rows). A class not listed: the state's word.
const APPS_CLASS_WORDS = {
  ok: "finished",
  auth: "stopped, the AWS sign-in had ended",
  denied_tool: "stopped, the agent asked for a tool it may not use",
  budget_hit: "stopped, a spending cap was reached",
  quota: "stopped, the agent account's usage limit is used up",
  schema_invalid: "failed, the agent's answer had the wrong shape",
  missing_file: "failed, a step did not write a file it promised",
  crash: "failed, a step stopped with an error",
  timeout: "failed, a step ran past its time limit",
  need_unmet: "did not run, something it needs is missing",
  check_failed: "finished, but the check of the agent's answer failed",
  skipped_missed: "skipped, CuliBox was off or the computer was asleep",
  skipped_overlap: "skipped, the run before it was still going",
  skipped_reconfirm: "skipped, waiting for you to confirm",
  skipped_paused: "skipped, the app was paused",
  skipped_vm_off: "skipped, the box VM was off",
};
const APPS_STATE_WORDS = { running: "running", succeeded: "finished", failed: "failed", skipped: "skipped", not_run: "did not run" };
const APPS_TRIGGER_WORDS = { trial: "trial", now: "Run now", catch_up: "catch-up" };
const APPS_DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const APPS_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const appsStr = (v) => (typeof v === "string" ? v : "");
const appsNum = (v) => (typeof v === "number" && isFinite(v) ? v : 0);
const appsUp = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : "");

// appsMoney: "$1.23"; a cost above zero that rounds to nothing is "under $0.01".
function appsMoney(usd) {
  const n = appsNum(usd);
  if (n > 0 && n < 0.005) return "under $0.01";
  return "$" + n.toFixed(2);
}

// appsHostTime: "Mon 21 Dec 07:00" from an RFC 3339 time the server wrote in the host's zone. The clock is read off the string, never
// moved to the browser's zone: the schedule runs on host time (plan D7), so every time on the card is host time. "" for anything else.
function appsHostTime(rfc) {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(appsStr(rfc));
  if (!m) return "";
  const day = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])));
  if (isNaN(day.getTime())) return "";
  return APPS_DAYS[day.getUTCDay()] + " " + Number(m[3]) + " " + APPS_MONTHS[Number(m[2]) - 1] + " " + m[4] + ":" + m[5];
}

// appsRunWords: how a run ended ("finished", "skipped, the box VM was off"), "" for no run.
function appsRunWords(run) {
  if (!run || typeof run !== "object") return "";
  const st = appsStr(run.state);
  if (st === "running") return APPS_STATE_WORDS.running;
  // An auth stop is not always the AWS sign-in: the runner also writes "the agent account is not signed in" (runner/success.go). The
  // run's own reason says which; the AWS words stay for an AWS reason (runner/broker.go) or none.
  const reason = appsStr(run.reason).trim();
  if (appsStr(run.class) === "auth" && reason !== "" && !/\bAWS\b/.test(reason)) return "stopped, " + reason;
  return APPS_CLASS_WORDS[appsStr(run.class)] || APPS_STATE_WORDS[st] || st;
}

// appsRunLine: "Last run (trial), Fri 18 Dec 14:09: finished".
function appsRunLine(run) {
  const trig = APPS_TRIGGER_WORDS[appsStr(run.trigger)];
  const when = appsHostTime(run.ended) || appsHostTime(run.created);
  return "Last run" + (trig ? " (" + trig + ")" : "") + (when ? ", " + when : "") + ": " + appsRunWords(run);
}

// appsLeftLabel: a run button's words with the runs left today; null (the scheduler is not there) shows no count.
function appsLeftLabel(label, left) {
  if (typeof left !== "number") return label;
  return label + " (" + (left > 0 ? left + " left today" : "none left today") + ")";
}

function appsRunAction(id, label, left) {
  const none = typeof left === "number" && left <= 0;
  return { id, label: appsLeftLabel(label, left), left: typeof left === "number" ? left : null, off: none, why: none ? APPS_NONE_LEFT_WHY : "" };
}

// appsActions: the one run button of the state (the server's state, never the approved flag on its own).
function appsActions(c) {
  switch (c.state) {
    case "trial":
      return [appsRunAction("trial", "Run trial", c.run_now_left)];
    case "approved":
      return [appsRunAction("run", "Run now", c.run_now_left)];
    case "waiting_approval":
      // Approve posts the run and the hash the server showed; without both there is nothing to approve.
      if (appsStr(c.approve_run) === "" || appsStr(c.needs_hash) === "") return [];
      return [{ id: "approve", label: "Approve", left: null, off: false, why: "", run: c.approve_run, hash: c.needs_hash }];
  }
  return [];
}

// appsPower: the card's Turn off / Turn on (POST …/disable, or F3's Turn on dialog). An instance that is off is turned on again from its
// card (its data kept: it was never taken out of the list); one whose project is gone has neither (nothing could run, the card's way out is
// Delete). A problem does not hide it: turning an app off is also the way out of one the person does not want to fix.
function appsPower(c) {
  if (c.state === "off") return { id: "on", label: "Turn on" };
  if (c.state === "project_missing" || c.enabled === false) return null;
  return { id: "off", label: "Turn off" };
}

// appsRunning: a run is going now (the engine's busy check is on the run, whatever the card's state says first).
function appsRunning(c) {
  return c.state === "running" || !!(c.running && typeof c.running === "object" && c.running.state === "running");
}

// appsOffAsk: the Turn off confirm (askConfirm's options). Turning off stops future runs only: a run in progress is left to finish.
function appsOffAsk(card) {
  const c = card && typeof card === "object" ? card : {};
  return {
    title: "Turn off " + appsStr(c.app) + "?",
    body: "It stops running on its schedule, and Run now stops working. Its data, runs and settings stay. Turning it on again asks you to confirm what it needs, and it continues where it stopped.",
    notes: appsRunning(c) ? ["The run in progress finishes; nothing starts after it."] : [],
    confirmLabel: "Turn off",
  };
}

// appsProblem: one problem as {kind, text, fix, note}. text is "" when it would repeat the state line (a paused or held card's words).
function appsProblem(p, c, phone) {
  const kind = appsStr(p.kind);
  const fix = appsStr(p.fix);
  // The server's words for a lost connection end "...: choose another"; the card's button says "Choose a connection" right after them, so the
  // card leaves those two words off (the enable dialog's lead keeps the server's line whole).
  let text = appsStr(p.text);
  if (fix === "choose_connection") text = text.replace(/:\s*choose another\s*$/i, "");
  // The server's words for a connection with no other end "...and it has no other": the desktop's "Add AWS access" button finishes the
  // sentence. The phone has no such button, so its line ends itself and says where to add one (as the Library's phone lines do).
  if (fix === "add_connection" && phone === true) text = text.replace(/,?\s*and it has no other\s*$/i, ", and it has no other connection. Add one on a computer in Settings, Projects, Access.");
  text = appsUp(text);
  const out = { kind, text: text === appsUp(appsStr(c.state_text)) ? "" : text, fix: null, note: "" };
  if (fix === "raise_ceiling") {
    const b = c.budget && typeof c.budget === "object" ? c.budget : null;
    // The amount is the server's (Budget.RaiseToUSD); with none to read there is no button rather than a guess.
    if (b && appsNum(b.raise_to_usd) > 0) out.fix = { id: "raise", label: "Raise this month's limit to " + appsMoney(b.raise_to_usd), usd: b.raise_to_usd, month: appsStr(b.month) };
  } else if (APPS_FIX[fix]) {
    out.fix = Object.assign({}, APPS_FIX[fix]);
    if (fix === "add_host") out.fix.host = appsStr(p.host);
    if (p.connection) out.fix.connection = appsStr(p.connection);
  }
  // A failed migration has no fix but the next release. Its line is said once: the server's words when they already say the next
  // version does it (the fallback pause words), else the plan's note under the cause the server names.
  if (kind === "migration_failed") {
    out.fix = null;
    out.note = APPS_NEXT_RELEASE_RE.test(text) || APPS_NEXT_RELEASE_RE.test(appsStr(c.state_text)) ? "" : APPS_MIGRATION_NOTE;
  }
  return out;
}

// appsCardModel: one card. o: {vmOff, vmOffText (the list's), phone (the sign-in flow is the desktop's), now (ms, for the token's end)}.
//   -> {app, project, version, summary, state, chip, tone, stateText, lines: [{kind, text}], time, signIn, problems, actions, reportRun, power, del}
// o.readOnly (the list's read_only): the apps store cannot be changed, so no run button, no time change and no Turn off/on is offered.
// A card with any problem has no run button (Run trial, Run now, Approve): every problem the server puts on a card is one that makes the
// run end need_unmet, pause for a reconfirm, or be refused, so the problem's fix is the card's one way forward. reportRun is the run the
// card's "Latest report" opens ("" when no run kept a report). The approved card's line "Approved: ... Run now works" is not shown while
// a problem hides the run buttons (its words are the server's and stay as they are; the chip still says Approved).
function appsCardModel(card, o) {
  const c = card && typeof card === "object" ? card : {};
  const x = o || {};
  const readOnly = x.readOnly === true;
  const state = appsStr(c.state);
  const lines = [];
  const sch = c.schedule && typeof c.schedule === "object" ? c.schedule : null;
  // A card with a problem cannot run: a run of it ends need_unmet, pauses for a reconfirm, or is refused (see appsActions). It promises
  // no next run either; the problem's line and its one fix are the card's way forward.
  const hasProblem = (Array.isArray(c.problems) ? c.problems : []).some((p) => p && typeof p === "object");
  // A read-only store runs nothing: no next run is promised and no VM-off line says a schedule is skipped, and the approved card's
  // "it runs on its schedule, and Run now works" is left out (the chip still says Approved; the list's note says why nothing runs).
  if (state === "approved" && !hasProblem && !readOnly && sch && appsHostTime(sch.next)) {
    lines.push({ kind: "next", text: "Next run: " + appsHostTime(sch.next) + (appsStr(sch.zone) ? " (" + sch.zone + ")" : "") });
  }
  // F5: scheduled runs are skipped while the person has the VM off; only an approved instance runs on its schedule.
  if (state === "approved" && !readOnly && x.vmOff === true) lines.push({ kind: "vm", text: appsStr(x.vmOffText) || APPS_VM_OFF_TEXT });
  if (c.last_run && typeof c.last_run === "object" && c.last_run.state !== "running") lines.push({ kind: "last", text: appsRunLine(c.last_run) });
  if (c.open_findings === null) lines.push({ kind: "findings", text: "The last report could not be read" });
  else if (typeof c.open_findings === "number" && c.open_findings > 0) lines.push({ kind: "findings", text: c.open_findings + (c.open_findings === 1 ? " open finding" : " open findings") });
  else if (c.open_findings === 0 && appsStr(c.findings_run) !== "") lines.push({ kind: "findings", text: "No open findings" });
  if (c.budget && typeof c.budget === "object") lines.push({ kind: "budget", text: "Paid API this month: " + appsMoney(c.budget.spent_usd) + " of " + appsMoney(c.budget.ceiling_usd) });

  let signIn = null;
  const si = c.sign_in && typeof c.sign_in === "object" ? c.sign_in : null;
  if (si && appsStr(si.text) !== "") {
    let until = "";
    const at = Date.parse(appsStr(si.until));
    if (appsHostTime(si.until) && !isNaN(at)) until = (typeof x.now === "number" && at <= x.now ? "Your sign-in ended " : "Your sign-in ends ") + appsHostTime(si.until);
    const profile = appsStr(si.source_profile);
    signIn = { text: si.text, until, profile, button: x.phone !== true && si.fix === "sso_login" && profile !== "" };
  }
  const problems = (Array.isArray(c.problems) ? c.problems : []).filter((p) => p && typeof p === "object").map((p) => appsProblem(p, c, x.phone));
  // R16: the run time and its one control, when the app's schedule has a single time of day (schedule.time_editable); the server moves the
  // schedule (Scheduler.Retime). Not for an instance that is off or whose project is gone.
  let time = null;
  if (!readOnly && sch && sch.time_editable === true && /^\d{2}:\d{2}$/.test(appsStr(sch.hhmm)) && state !== "off" && state !== "project_missing") {
    time = { text: "Runs at " + sch.hhmm + " host time" + (appsStr(sch.zone) ? " (" + sch.zone + ")" : ""), hhmm: sch.hhmm, editable: true };
  }
  return {
    app: appsStr(c.app), project: appsStr(c.project), version: appsStr(c.version), summary: appsStr(c.summary),
    state, chip: APPS_CHIP[state] || appsUp(state), tone: APPS_TONE[state] || "", stateText: state === "approved" && (problems.length || readOnly) ? "" : appsUp(appsStr(c.state_text)),
    lines, time, signIn, problems, actions: problems.length || readOnly ? [] : appsActions(c), reportRun: appsStr(c.report_run),
    power: readOnly ? null : appsPower(c),
    // Delete the server would refuse (a run going: busy; the store read-only) is drawn off, with the reason.
    del: readOnly ? { off: true, why: APPS_READ_ONLY_TEXT } : appsRunning(c) ? { off: true, why: APPS_RUNNING_WHY } : { off: false, why: "" },
  };
}

// appsBlockModel: the block from the list reply (or {error} when it failed) and the catalog (GET /api/apps, null until read).
//   -> {show, unavailable, cards, notOn: [{app, summary}], vmOff, vmOffText, readOnly}
// The block shows when the project has an app, the catalog has one to turn on, or apps cannot be read; with none of the three
// (an empty catalog, as in a test or a build that ships none) a project page does not grow an empty Apps block.
function appsBlockModel(list, catalog) {
  const l = list && typeof list === "object" ? list : null;
  const cards = l && Array.isArray(l.apps) ? l.apps.filter((c) => c && typeof c === "object") : [];
  const unavailable = l && appsStr(l.error) !== "" ? appsUp(l.error) : "";
  const have = new Set(cards.map((c) => c.app));
  const notOn = (Array.isArray(catalog) ? catalog : []).filter((a) => a && typeof a === "object" && appsStr(a.app) !== "" && !have.has(a.app))
    .map((a) => ({ app: a.app, summary: appsStr(a.summary) }));
  return {
    show: unavailable !== "" || cards.length > 0 || notOn.length > 0, unavailable, cards, notOn,
    vmOff: !!(l && l.vm_off_by_hand === true), vmOffText: l ? appsStr(l.vm_off_text) : "", readOnly: !!(l && l.read_only === true),
  };
}

// appsTrialLines: what the trial run really did (GET …/runs/{run}), short: the outcome, the websites reached, the AWS credentials minted,
// the money charged, the agent's spend against its budget, and any step whose AWS access was not limited. F4's run detail has the rest.
function appsTrialLines(detail) {
  const d = detail && typeof detail === "object" ? detail : {};
  const m = d.measured && typeof d.measured === "object" ? d.measured : {};
  const out = [];
  if (d.run) out.push("Outcome: " + appsRunWords(d.run));
  const hosts = m.hosts_reached && typeof m.hosts_reached === "object" ? Object.keys(m.hosts_reached).sort() : [];
  out.push("Websites reached: " + (hosts.length ? hosts.map((h) => h + " (" + appsNum(m.hosts_reached[h]) + ")").join(", ") : "none"));
  if (!Array.isArray(m.mints)) out.push("AWS credentials minted: could not be read");
  else if (!m.mints.length) out.push("AWS credentials minted: none");
  else out.push("AWS credentials minted: " + m.mints.map((x) => appsStr(x.connection) + " (" + appsNum(x.count) + (x.full_access === true ? ", full access" : "") + ")").join(", "));
  out.push("Paid API: " + appsMoney(m.charged_usd) + " charged");
  out.push("Agent: " + appsMoney(m.agent_cost_usd) + (appsNum(m.agent_budget_usd) > 0 ? " of its " + appsMoney(m.agent_budget_usd) + " budget" : ""));
  const loose = Array.isArray(m.not_narrowed) ? m.not_narrowed.filter((s) => typeof s === "string" && s !== "") : [];
  if (loose.length) out.push("AWS credentials not limited to the declared actions: " + loose.join(", "));
  return out;
}

// appsTrialFallback: the card's own short summary of its last trial, when the run detail could not be read.
function appsTrialFallback(card) {
  const t = card && card.last_trial && typeof card.last_trial === "object" ? card.last_trial : null;
  if (!t) return [];
  return ["Outcome: " + appsRunWords(t), "Agent: " + appsMoney(t.cost_usd)];
}

// appsTrialAsk: the Run trial confirm (askConfirm's options). The founder's SSO line is a note when the card names an SSO connection.
function appsTrialAsk(card) {
  const c = card && typeof card === "object" ? card : {};
  const sso = Array.isArray(c.sso_connections) && c.sso_connections.length > 0;
  return {
    title: "Run a trial of " + appsStr(c.app) + "?",
    body: "It runs once now, with every limit in place, and counts as one of today's runs. Nothing runs on its schedule until you approve what it did.",
    notes: sso ? [APPS_SSO_NOTE] : [],
    confirmLabel: "Run trial",
  };
}

// appsAddHostLocked: the words for an "Add to Websites" the editor refused because the project cannot be edited ("" when it can, or
// when there is no record). A project from config.json: the Access tab's line for it (accessmodel.js) with the editor's way out, Duplicate
// (PFV_CONFIG_NOTE says the same on its page). Any other read-only project (a built-in template): the editor's own lock sentence
// (PF_LOCK_TEXT).
function appsAddHostLocked(profile, host) {
  if (!profile || typeof profile !== "object" || profile.editable !== false) return "";
  if (profile.source === "config") return appsStr(profile.name) + " is set in config.json: add " + appsStr(host) + " to its egress_allow there, or Duplicate it to change it.";
  return "Built-in template \u2014 read only. Duplicate it to make one you own.";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    appsAddHostLocked, appsCardModel, appsBlockModel, appsRunWords, appsTrialLines, appsTrialFallback, appsTrialAsk, appsOffAsk, appsMoney, appsHostTime,
    APPS_SSO_NOTE, APPS_VM_OFF_TEXT, APPS_MIGRATION_NOTE, APPS_READ_ONLY_TEXT,
  };
}
