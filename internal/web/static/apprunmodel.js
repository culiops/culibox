"use strict";

// An app's runs as data (apps phase 1, task F4): the run history (GET …/runs, a page at a time through the API's limit and its before
// cursor) and one run (GET …/runs/{run}): its head, the step map, what the run really did next to what the app declares, and whether
// the run page may offer Approve. The JSON is the server's (internal/web/apps_api.go); the words for how a run or a step ended are
// appsmodel.js's (appsRunWords), read bare, as are appsMoney and appsHostTime. apprun.js draws this. Every value here is a string or a
// number that apprun.js puts on the page as text: nothing here is markup.
//
// The credential rows the API counts are the broker's mint records of the run's step principals: one per credential issued (or
// refused), for a connection and a role. They are not AWS calls, so they are said as "credentials issued", never "actions used".
//
// Classic script: every top-level name starts with appRun/APP_RUN_ (apprun.js's are apprun/APPRUN_). No require in the page.

// One page of the history: the API's own default (apps_api.go appsRunsDefault).
const APP_RUN_PAGE = 50;
// The most of report.md the run page draws (bytes); a longer one gets a download link instead. Markdown of this size renders in about a
// second (the Files dock measured about 8 s a MiB with highlighting); the server's own cap (32 MiB) is for the download.
const APP_RUN_REPORT_MAX = 256 * 1024;
// A step's output.json, at most what the runner keeps (runner.MaxOutputJSON, the API's appsOutputMax).
const APP_RUN_OUTPUT_MAX = 1 << 20;
const APP_RUN_SKIPPED_TEXT = "did not run: its condition was false";
const APP_RUN_DECLARED_TODAY = "Declared values are for today's settings";
const APP_RUN_MINTS_NOTE = "Each is one credential issued to a step of this run, for a connection and role. It does not count the AWS calls made with it.";
const APP_RUN_MINTS_CUT = "The list is cut: only the first credential records of this run were counted.";
const APP_RUN_TRIGGERS = { schedule: "Scheduled", now: "Run now", trial: "Trial", catch_up: "Catch-up" };
const APP_RUN_KINDS = { code: "Code", agent: "Agent" };
const APP_RUN_CHECK = { pass: "passed", fail: "failed", retry: "asked again" };
// A credential the broker did not issue, by its outcome (internal/broker/audit.go); any other outcome is said by its own name.
const APP_RUN_REFUSED = { sso_expired: "the AWS sign-in had ended", sts_error: "AWS refused it", rate_limited: "too many asked at once" };
// The same for a token on GitHub. Its app or its step may have lost the right to ask; the rest is GitHub's answer, or the host's.
const APP_RUN_GH_REFUSED = {
  denied_token: "the step was not known to CuliBox any more", denied_session: "the step was over", denied_box: "it was not asked from the step's own box",
  denied_scope: "it asked for more than this project has", denied_approval: "the app is not approved for it",
  not_installed: "the GitHub App is not installed there", scope_error: "the GitHub App does not have what was asked", github_error: "GitHub did not give one",
  rate_limited: "too many asked at once", store_locked: "the encrypted store was locked", store_unavailable: "the encrypted store could not be opened",
  unresolved: "who the app signs in as could not be read",
};

const appRunStr = (v) => (typeof v === "string" ? v : "");
const appRunNum = (v) => (typeof v === "number" && isFinite(v) ? v : 0);
const appRunObj = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : {});
const appRunUp = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : "");

function appRunPath(project, app, rest) {
  return "/api/projects/" + encodeURIComponent(appRunStr(project)) + "/apps/" + encodeURIComponent(appRunStr(app)) + rest;
}
function appRunListPath(project, app, before) {
  return appRunPath(project, app, "/runs?limit=" + APP_RUN_PAGE + (appRunStr(before) ? "&before=" + encodeURIComponent(before) : ""));
}
function appRunDetailPath(project, app, run) {
  return appRunPath(project, app, "/runs/" + encodeURIComponent(appRunStr(run)));
}
function appRunReportPath(project, app, run) {
  return appRunDetailPath(project, app, run) + "/report.md";
}
function appRunOutputPath(project, app, run, step) {
  return appRunDetailPath(project, app, run) + "/output/" + encodeURIComponent(appRunStr(step));
}

// The findings of a run (the report.json findings contract v1, internal/web/apps_findings.go): GET …/runs/{run}/findings, and POST …/feedback
// with {finding_id, answer}.
function appRunFindingsPath(project, app, run) {
  return appRunDetailPath(project, app, run) + "/findings";
}
function appRunFeedbackPath(project, app, run) {
  return appRunDetailPath(project, app, run) + "/feedback";
}

// appRunOpenPath: POST here opens a step's conversation as a session (task F6).
function appRunOpenPath(project, app, run, step) {
  return appRunDetailPath(project, app, run) + "/steps/" + encodeURIComponent(appRunStr(step)) + "/open";
}

// appRunHistory: the rows read so far with one more page appended ({runs, next?}); a run already listed is kept once. next is the
// cursor of the page after, "" when the reply names none (the last page).
function appRunHistory(prev, reply) {
  const rows = prev && Array.isArray(prev.rows) ? prev.rows.slice() : [];
  if (!reply || typeof reply !== "object" || !Array.isArray(reply.runs)) return { rows, next: prev ? appRunStr(prev.next) : "" };
  const seen = new Set(rows.map((r) => r.id));
  for (const r of reply.runs) {
    if (!r || typeof r !== "object" || typeof r.id !== "string" || seen.has(r.id)) continue;
    seen.add(r.id);
    rows.push(r);
  }
  return { rows, next: appRunStr(reply.next) };
}

// appRunDuration: "45 s", "3 min 5 s", "1 h 2 min" between two RFC 3339 times; "" when either is missing or the end is before the start.
function appRunDuration(from, to) {
  const a = Date.parse(appRunStr(from));
  const b = Date.parse(appRunStr(to));
  if (isNaN(a) || isNaN(b) || b < a) return "";
  const s = Math.round((b - a) / 1000);
  if (s < 1) return "under 1 s";
  if (s < 60) return s + " s";
  const min = Math.floor(s / 60);
  if (min < 60) return min + " min" + (s % 60 ? " " + (s % 60) + " s" : "");
  return Math.floor(min / 60) + " h" + (min % 60 ? " " + (min % 60) + " min" : "");
}

// appRunTone: how a run or a step is marked: ok, warn (finished but its check failed), bad, skip, run.
function appRunTone(x) {
  const st = appRunStr(x.state);
  if (st === "running") return "run";
  if (st === "skipped" || st === "not_run" || st === "") return "skip";
  if (st === "failed") return "bad";
  return appRunStr(x.class) === "check_failed" ? "warn" : "ok";
}

// appRunRow: one run of the history. A skipped slot has no steps, so it has no detail to open, and no cost or duration.
function appRunRow(run) {
  const r = appRunObj(run);
  const st = appRunStr(r.state);
  const skipped = st === "skipped";
  const outcome = appRunUp(appsRunWords(r));
  const reason = appRunStr(r.reason).trim();
  return {
    id: appRunStr(r.id),
    open: !skipped && appRunStr(r.id) !== "",
    when: (skipped ? appsHostTime(r.slot) : appsHostTime(r.started)) || appsHostTime(r.created),
    trigger: APP_RUN_TRIGGERS[appRunStr(r.trigger)] || appRunUp(appRunStr(r.trigger)),
    outcome,
    // The runner's own words, unless the outcome already says them (an agent-account sign-in: "stopped, <reason>").
    reason: (st === "failed" || skipped) && reason !== "" && !outcome.includes(reason) ? reason : "",
    duration: st === "running" || skipped ? "" : appRunDuration(r.started, r.ended),
    cost: skipped ? "" : "Agent cost " + appsMoney(r.cost_usd),
    tone: appRunTone(r),
  };
}

// appRunStepWords: how one attempt of a step ended. A step whose `when` was false says the server's words (slice E m1), or these.
function appRunStepWords(s) {
  const st = appRunStr(s.state);
  if (st === "skipped") return appRunStr(s.text) || APP_RUN_SKIPPED_TEXT;
  if (st === "" || st === "not_run") return "Did not start";
  return appRunUp(appsRunWords(s));
}

// appRunNodes: the step map, one node per step of the manifest the run ran, in its order (the API's map); with no map (that version's
// manifest is gone) one per step row, in the order they ran. A node: its state words, class words, cost and duration over its
// attempts, the attempts with their reasons, and what the manifest says of it (inputs, condition, files, sources).
function appRunNodes(detail) {
  const d = appRunObj(detail);
  const rows = (Array.isArray(d.steps) ? d.steps : []).filter((s) => s && typeof s === "object" && typeof s.step === "string");
  const by = new Map();
  for (const s of rows) {
    if (!by.has(s.step)) by.set(s.step, []);
    by.get(s.step).push(s);
  }
  const map = (Array.isArray(d.map) ? d.map : []).filter((x) => x && typeof x === "object" && typeof x.id === "string");
  const order = map.length ? map : Array.from(by.keys()).map((id) => ({ id, kind: appRunStr(by.get(id)[0].kind) }));
  return order.map((x) => {
    const tries = (by.get(x.id) || []).slice().sort((a, b) => appRunNum(a.attempt) - appRunNum(b.attempt));
    const last = tries.length ? tries[tries.length - 1] : null;
    // The map's state is the step's last attempt in this run ("" with no row); without a map, the last row's.
    const now = map.length ? { state: appRunStr(x.state), class: appRunStr(x.class), text: appRunStr(x.text), reason: last ? appRunStr(last.reason) : "" } : last;
    const ran = tries.some((s) => s.state !== "skipped" && s.state !== "not_run");
    const cost = tries.reduce((n, s) => n + appRunNum(s.cost_usd), 0);
    const kind = appRunStr(x.kind) || (last ? appRunStr(last.kind) : "");
    return {
      // Open session: the server says, for the step's last attempt, whether it can be opened (a finished agent step with a
      // conversation, the session layer there to open it). An earlier attempt's own flag is never read.
      canOpen: !!last && last.can_open === true,
      id: x.id, kind, kindWord: APP_RUN_KINDS[kind] || appRunUp(kind),
      words: appRunStepWords(now), tone: appRunTone(now), ran,
      cost: ran ? appsMoney(cost) : "",
      duration: ran ? appRunDuration(tries[0].started, last.ended) : "",
      paid: tries.reduce((n, s) => n + appRunNum(s.paid_requests), 0),
      notNarrowed: tries.some((s) => s.narrowed === false),
      attempts: tries.filter((s) => s.state !== "skipped").map((s) => ({ n: appRunNum(s.attempt), words: appRunStepWords(s), reason: appRunStr(s.reason), cost: appsMoney(s.cost_usd) })),
      when: appRunStr(x.when), inputs: Array.isArray(x.inputs) ? x.inputs.filter((v) => typeof v === "string") : [],
      files: Array.isArray(x.files) ? x.files.filter((v) => typeof v === "string") : [], sources: appRunStr(x.sources),
    };
  });
}

// appRunMintRow: one credential row group: "prod: 2 issued (role …, account …, full access)" or "prod: 1 not issued, <why>".
function appRunMintRow(x) {
  const n = appRunNum(x.count);
  const conn = appRunStr(x.connection) || "a connection";
  const outcome = appRunStr(x.outcome);
  if (outcome !== "minted") {
    const why = APP_RUN_REFUSED[outcome] || ("refused (" + outcome.replace(/_/g, " ") + ")");
    return conn + ": " + n + " not issued, " + why;
  }
  const parts = [];
  if (appRunStr(x.role_arn)) parts.push("role " + x.role_arn);
  if (appRunStr(x.account_id)) parts.push("account " + x.account_id);
  if (x.full_access === true) parts.push("full access");
  return conn + ": " + n + " issued" + (parts.length ? " (" + parts.join(", ") + ")" : "");
}

// appRunGitHub: the GitHub tokens of the run, for each owner: {title, line, rows}, null when it asked for none. Only a minted one is counted; one that
// was ended after its step was minted before, so it is no row of its own.
function appRunGitHub(mints) {
  const rows = [];
  let minted = 0;
  let refused = 0;
  for (const x of Array.isArray(mints) ? mints : []) {
    if (!x || typeof x !== "object" || x.provider !== "github" || x.outcome === "revoked") continue;
    const n = appRunNum(x.count);
    const repos = appRunNum(x.repos);
    const outcome = appRunStr(x.outcome);
    const who = appRunStr(x.owner) || "an owner";
    if (outcome === "minted") {
      minted += n;
      rows.push(who + ": " + n + " minted, for " + repos + (repos === 1 ? " repository" : " repositories"));
    } else if (outcome === "revoke_failed") rows.push(who + ": " + n + " could not be ended after its step, and ends by itself within an hour");
    else {
      refused += n;
      const why = Object.prototype.hasOwnProperty.call(APP_RUN_GH_REFUSED, outcome) ? ", " + APP_RUN_GH_REFUSED[outcome] : " (" + outcome.replace(/_/g, " ") + ")";
      rows.push(who + ": " + n + " refused" + why);
    }
  }
  return rows.length ? { title: "GitHub tokens minted", line: minted + " minted" + (refused ? ", " + refused + " refused" : ""), rows } : null;
}

// appRunMeasures: what the run really did, next to what the app declares (plan §8 A2, F4): websites declared and reached, the AWS
// credentials issued to its steps beside the AWS actions declared, the GitHub tokens (github), the money charged beside its caps, the agent's spend beside its
// declared budget, and the steps whose credentials were not limited to the declared actions. The declared side is today's
// (declared_is_current false: the notes say so).
function appRunMeasures(detail) {
  const d = appRunObj(detail);
  const ms = appRunObj(d.measured);
  const run = appRunObj(d.run);
  const reached = appRunObj(ms.hosts_reached);
  const declared = (Array.isArray(ms.declared_hosts) ? ms.declared_hosts : []).filter((h) => typeof h === "string");
  const hosts = Array.from(new Set(declared.concat(Object.keys(reached)))).sort();
  const hostRow = (h) => {
    const n = appRunNum(reached[h]);
    const got = n > 0 ? "reached " + n + (n === 1 ? " time" : " times") : "not reached";
    return h + ": " + (declared.includes(h) ? "declared, " + got : got + ", not declared");
  };
  let mintRows;
  if (!Array.isArray(ms.mints)) mintRows = ["Could not be read"];
  else {
    mintRows = ms.mints.filter((x) => x && typeof x === "object" && x.provider !== "github").map(appRunMintRow);
    if (!mintRows.length) mintRows = ["None"];
  }
  const actions = Object.keys(appRunObj(ms.declared_actions)).sort().map((src) => {
    const list = Array.isArray(ms.declared_actions[src]) ? ms.declared_actions[src].filter((a) => typeof a === "string") : [];
    return src + ": " + (list.length ? list.join(", ") : "none");
  });
  const paid = (Array.isArray(ms.paid) ? ms.paid : []).filter((x) => x && typeof x === "object");
  const money = paid.length ? paid.map((x) => {
    const n = appRunNum(x.requests);
    return (appRunStr(x.name) || "Paid API") + " (" + appRunStr(x.source) + "): " + n + (n === 1 ? " request, " : " requests, ") + appsMoney(x.charged_usd) +
      " charged; caps " + appRunNum(x.per_run_requests) + " requests a run, " + appsMoney(x.per_month_usd) + " a month";
  }) : ["No paid API"];
  money.push("Charged in this run: " + appsMoney(ms.charged_usd));
  if (ms.ledger && typeof ms.ledger === "object") money.push("This month so far: " + appsMoney(ms.ledger.spent_usd) + " of " + appsMoney(ms.ledger.ceiling_usd));
  const budget = appRunNum(ms.agent_budget_usd);
  const loose = (Array.isArray(ms.not_narrowed) ? ms.not_narrowed : []).filter((s) => typeof s === "string" && s !== "");
  return {
    title: appRunStr(run.trigger) === "trial" ? "What the trial did" : "What this run did",
    notes: d.declared_is_current === true ? [] : [APP_RUN_DECLARED_TODAY],
    hosts: { line: "Declared " + declared.length + ", reached " + Object.keys(reached).filter((h) => appRunNum(reached[h]) > 0).length, rows: hosts.map(hostRow),
      extra: hosts.some((h) => !declared.includes(h)) },
    mints: { title: "AWS credentials issued", rows: mintRows, note: APP_RUN_MINTS_NOTE, cut: ms.mints_truncated === true ? APP_RUN_MINTS_CUT : "" },
    github: appRunGitHub(ms.mints),
    actions: actions.length ? actions : ["None"],
    money,
    agent: appsMoney(ms.agent_cost_usd) + (budget > 0 ? " used of " + appsMoney(budget) + " declared" : " used; the app declares no agent step"),
    loose: loose.length ? ["AWS credentials not limited to the declared actions: " + loose.join(", ")] : [],
  };
}

// appRunHead: the run page's title and the run's own lines.
function appRunHead(detail, app) {
  const d = appRunObj(detail);
  const r = appRunObj(d.run);
  const when = appsHostTime(r.started) || appsHostTime(r.created);
  const trig = APP_RUN_TRIGGERS[appRunStr(r.trigger)] || "Run";
  const lines = ["Outcome: " + appsRunWords(r)];
  const reason = appRunStr(r.reason).trim();
  if (reason && !lines[0].includes(reason)) lines.push("Reason: " + reason);
  const took = appRunStr(r.state) === "running" ? "" : appRunDuration(r.started, r.ended);
  if (took) lines.push("Took " + took);
  lines.push("Agent cost: " + appsMoney(r.cost_usd));
  if (appRunNum(d.agent_retries) > 0) lines.push("Agent answers asked again: " + d.agent_retries);
  if (APP_RUN_CHECK[appRunStr(d.check_result)]) lines.push("Check of the agent's answer: " + APP_RUN_CHECK[d.check_result]);
  if (appRunStr(d.model)) lines.push("Model: " + d.model);
  if (appRunStr(r.app_version)) lines.push("App version " + r.app_version);
  return { title: trig + " of " + appRunStr(app) + (when ? ", " + when : ""), lines };
}

// appRunWantsFindings: an ended run may have findings to read (a running run is still being written, a skipped one never ran).
function appRunWantsFindings(detail) {
  const st = appRunStr(appRunObj(appRunObj(detail).run).state);
  return st !== "" && st !== "running" && st !== "skipped";
}

// appRunFindingsRows: the findings reply as rows for the page, split by "collapsed" into the open ones and the set-aside ones, each in the
// reply's order. A row is {id, group, title, options: [{id, label}], answer: null | {id, label, at}, needs, edit?, use?}: the answer's label is
// its option's label (its id when the option is not in the list); needs: it waits for the person, who has not answered yet. An entry that
// is not an object with an id is left out. error is the server's one line when it could not read the list ("" when it could). Every value
// is a string the page sets as text; edit is the server's checked object (apprunedit.js draws it), use what CuliBox says can be done with it
// (apprunuse.js reads it); a finding with none has no such key.
function appRunFindingsRows(resp) {
  const r = appRunObj(resp);
  const out = { open: [], setAside: [], error: appRunStr(r.error) };
  for (const f of Array.isArray(r.findings) ? r.findings : []) {
    const o = appRunObj(f);
    if (appRunStr(o.id) === "") continue;
    const options = (Array.isArray(o.options) ? o.options : []).map(appRunObj).filter((x) => appRunStr(x.id) !== "")
      .map((x) => ({ id: x.id, label: appRunStr(x.label) || x.id }));
    const a = appRunObj(o.answer);
    const row = { id: o.id, group: appRunStr(o.group), title: appRunStr(o.title), options, answer: null, needs: false };
    if (o.edit) row.edit = o.edit;
    if (o.use) row.use = o.use;
    if (appRunStr(a.answer) !== "") {
      const opt = options.find((x) => x.id === a.answer);
      row.answer = { id: a.answer, label: opt ? opt.label : a.answer, at: appRunStr(a.at) };
    } else row.needs = o.needs_you === true;
    (o.collapsed === true ? out.setAside : out.open).push(row);
  }
  return out;
}

// appRunCanApprove: the run page offers Approve only for the trial the card is waiting on, with the hash the server gave the card.
function appRunCanApprove(card, runId) {
  const c = appRunObj(card);
  return c.state === "waiting_approval" && appRunStr(c.approve_run) !== "" && c.approve_run === runId && appRunStr(c.needs_hash) !== "";
}

// appRunOutputText: a step's output.json as the page shows it: indented when it is JSON, else as it came.
function appRunOutputText(text) {
  const s = appRunStr(text);
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch (_) {
    return s;
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    appRunListPath, appRunFindingsPath, appRunFeedbackPath, appRunWantsFindings, appRunFindingsRows, appRunOpenPath, appRunDetailPath, appRunReportPath, appRunOutputPath, appRunHistory, appRunRow, appRunDuration, appRunNodes,
    appRunMeasures, appRunHead, appRunCanApprove, appRunOutputText, APP_RUN_PAGE, APP_RUN_REPORT_MAX, APP_RUN_OUTPUT_MAX,
  };
}
