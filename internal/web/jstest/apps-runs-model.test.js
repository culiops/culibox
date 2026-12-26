"use strict";
// apprunmodel.js (apps phase 1, task F4): the run history and the run detail as data. The scripts run in a vm context with NO require
// (as the browser runs them): appsmodel.js (the run words, money and host times it reads bare) and apprunmodel.js. The JSON is the
// server's (internal/web/apps_api.go: GET …/runs and GET …/runs/{run}).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function load() {
  const box = { Date, Math, JSON, Map, Set, Array, Object, String, Number, isFinite, isNaN, encodeURIComponent };
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "apprunmodel.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return (code) => new vm.Script(code).runInContext(ctx);
}
const run = load();
const m = (fn, ...args) => {
  run("globalThis.__args = " + JSON.stringify(args));
  return JSON.parse(JSON.stringify(run(fn + "(...globalThis.__args)")));
};

const RUN = (over) => Object.assign({ id: "fedcba9876543210", trigger: "trial", state: "succeeded", class: "ok",
  created: "2026-12-18T14:00:00+07:00", started: "2026-12-18T14:00:05+07:00", ended: "2026-12-18T14:09:35+07:00", cost_usd: 0.42 }, over);

const DETAIL = (over) => Object.assign({
  run: RUN(), agent_retries: 0, check_result: "pass", model: "claude-haiku", has_report: true, declared_is_current: true,
  steps: [
    { step: "collect", attempt: 1, kind: "code", state: "succeeded", class: "ok", cost_usd: 0, paid_requests: 6, narrowed: true,
      started: "2026-12-18T14:00:05+07:00", ended: "2026-12-18T14:01:05+07:00" },
    { step: "think", attempt: 1, kind: "agent", state: "failed", class: "schema_invalid", reason: "the answer did not match its schema", cost_usd: 0.2, paid_requests: 0, narrowed: true,
      started: "2026-12-18T14:01:05+07:00", ended: "2026-12-18T14:04:05+07:00" },
    { step: "think", attempt: 2, kind: "agent", state: "succeeded", class: "ok", cost_usd: 0.22, paid_requests: 0, narrowed: true,
      started: "2026-12-18T14:04:05+07:00", ended: "2026-12-18T14:08:05+07:00" },
    { step: "check", attempt: 1, kind: "code", state: "skipped", text: "did not run: its condition was false", cost_usd: 0, paid_requests: 0, narrowed: true },
  ],
  map: [
    { id: "collect", kind: "code", inputs: [], files: [], sources: "demo", state: "succeeded", class: "ok" },
    { id: "think", kind: "agent", inputs: ["collect"], files: [], state: "succeeded", class: "ok" },
    { id: "check", kind: "code", inputs: ["think"], when: "think.count > 0", files: [], state: "skipped", text: "did not run: its condition was false" },
    { id: "report", kind: "code", inputs: ["think"], files: ["report.md"], state: "" },
  ],
  measured: {
    hosts_reached: { "api.anthropic.com": 2, "ce.us-east-1.amazonaws.com": 3 },
    declared_hosts: ["api.anthropic.com", "ce.us-east-1.amazonaws.com", "pricing.us-east-1.amazonaws.com"],
    paid: [{ source: "demo", name: "Cost Explorer", requests: 6, charged_usd: 0.06, usd_per_request: 0.01, per_run_requests: 10, per_month_usd: 5 }],
    charged_usd: 0.06, ledger: { month: "2026-12", spent_usd: 0.48, ceiling_usd: 5, base_usd: 5, raise_to_usd: 10, raised: false, can_raise: false },
    agent_cost_usd: 0.42, agent_budget_usd: 1, not_narrowed: [],
    declared_actions: { demo: ["ce:GetCostAndUsage", "ce:GetDimensionValues"] },
    mints: [
      { connection: "prod", outcome: "minted", account_id: "123456789012", role_arn: "arn:aws:iam::123456789012:role/reader", full_access: false, count: 2 },
      { connection: "prod", outcome: "sso_expired", full_access: false, count: 1 },
    ],
    mints_truncated: false,
  },
}, over);

// ---- history --------------------------------------------------------------------------------------------------------------------------

test("the history path pages with the API's limit and the before cursor, encoded", () => {
  assert.strictEqual(m("appRunListPath", "infra prod", "cost-watch", ""), "/api/projects/infra%20prod/apps/cost-watch/runs?limit=50");
  assert.strictEqual(m("appRunListPath", "p", "a", "0123456789abcdef"), "/api/projects/p/apps/a/runs?limit=50&before=0123456789abcdef");
  assert.strictEqual(m("appRunDetailPath", "p", "a", "0123456789abcdef"), "/api/projects/p/apps/a/runs/0123456789abcdef");
  assert.strictEqual(m("appRunReportPath", "p", "a", "0123456789abcdef"), "/api/projects/p/apps/a/runs/0123456789abcdef/report.md");
  assert.strictEqual(m("appRunOutputPath", "p", "a", "0123456789abcdef", "think"), "/api/projects/p/apps/a/runs/0123456789abcdef/output/think");
});

test("pages are appended in order, a run seen twice is kept once, and next is the reply's (none when it names none)", () => {
  const p1 = m("appRunHistory", null, { runs: [RUN({ id: "a" }), RUN({ id: "b" })], next: "b" });
  assert.deepStrictEqual(p1.rows.map((r) => r.id), ["a", "b"]);
  assert.strictEqual(p1.next, "b");
  const p2 = m("appRunHistory", p1, { runs: [RUN({ id: "b" }), RUN({ id: "c" })] });
  assert.deepStrictEqual(p2.rows.map((r) => r.id), ["a", "b", "c"]);
  assert.strictEqual(p2.next, "");
  // A reply that is not a page leaves what was read.
  assert.deepStrictEqual(m("appRunHistory", p2, null).rows.map((r) => r.id), ["a", "b", "c"]);
});

test("a history row: when (host time), trigger, outcome, duration and the agent cost, in plain words", () => {
  const r = m("appRunRow", RUN());
  assert.deepStrictEqual(r, { id: "fedcba9876543210", open: true, when: "Fri 18 Dec 14:00", trigger: "Trial", outcome: "Finished",
    reason: "", duration: "9 min 30 s", cost: "Agent cost $0.42", tone: "ok" });
  assert.strictEqual(m("appRunRow", RUN({ trigger: "schedule" })).trigger, "Scheduled");
  assert.strictEqual(m("appRunRow", RUN({ trigger: "now" })).trigger, "Run now");
  assert.strictEqual(m("appRunRow", RUN({ trigger: "catch_up" })).trigger, "Catch-up");
  const bad = m("appRunRow", RUN({ state: "failed", class: "crash", reason: "step collect exited 2" }));
  assert.strictEqual(bad.outcome, "Failed, a step stopped with an error");
  assert.strictEqual(bad.reason, "step collect exited 2");
  assert.strictEqual(bad.tone, "bad");
  const going = m("appRunRow", RUN({ state: "running", class: "", ended: "" }));
  assert.strictEqual(going.outcome, "Running");
  assert.strictEqual(going.duration, "");
  assert.strictEqual(going.tone, "run");
  assert.strictEqual(m("appRunRow", RUN({ class: "check_failed" })).tone, "warn");
});

test("skipped slots: skipped_paused and skipped_vm_off in plain words, the slot's time, no cost or duration, and no detail to open", () => {
  for (const [cls, words] of [["skipped_paused", "Skipped, the app was paused"], ["skipped_vm_off", "Skipped, the box VM was off"],
    ["skipped_ended", "Skipped, the approval had ended"],
    ["skipped_missed", "Skipped, CuliBox was off or the computer was asleep"], ["skipped_overlap", "Skipped, the run before it was still going"]]) {
    const r = m("appRunRow", { id: "0123456789abcdef", trigger: "schedule", state: "skipped", class: cls, slot: "2026-12-21T07:00:00+07:00",
      created: "2026-12-21T07:00:02+07:00", cost_usd: 0 });
    assert.strictEqual(r.outcome, words, cls);
    assert.strictEqual(r.when, "Mon 21 Dec 07:00", cls);
    assert.strictEqual(r.cost, "", cls);
    assert.strictEqual(r.duration, "", cls);
    assert.strictEqual(r.open, false, cls);
    assert.strictEqual(r.tone, "skip", cls);
  }
});

test("durations: seconds, minutes and hours; nothing for a missing or backwards pair", () => {
  const d = (a, b) => m("appRunDuration", a, b);
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", "2026-12-18T14:00:00.400+07:00"), "under 1 s");
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", "2026-12-18T14:00:45+07:00"), "45 s");
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", "2026-12-18T14:03:00+07:00"), "3 min");
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", "2026-12-18T15:02:10+07:00"), "1 h 2 min");
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", ""), "");
  assert.strictEqual(d("2026-12-18T14:00:00+07:00", "2026-12-18T13:00:00+07:00"), "");
  assert.strictEqual(d("x", "y"), "");
});

// ---- the map --------------------------------------------------------------------------------------------------------------------------

test("the map: one node per manifest step, in order, with state, class, cost and duration over its attempts", () => {
  const nodes = m("appRunNodes", DETAIL());
  assert.deepStrictEqual(nodes.map((n) => n.id), ["collect", "think", "check", "report"]);
  const [collect, think, check, report] = nodes;
  assert.strictEqual(collect.kindWord, "Code");
  assert.strictEqual(collect.words, "Finished");
  assert.strictEqual(collect.cost, "$0.00");
  assert.strictEqual(collect.duration, "1 min");
  assert.strictEqual(collect.paid, 6);
  assert.strictEqual(collect.ran, true);
  assert.strictEqual(think.kindWord, "Agent");
  assert.strictEqual(think.cost, "$0.42", "both attempts' cost");
  assert.strictEqual(think.duration, "7 min", "first start to last end");
  assert.deepStrictEqual(think.attempts.map((a) => [a.n, a.words, a.reason]), [
    [1, "Failed, the agent's answer had the wrong shape", "the answer did not match its schema"], [2, "Finished", ""]]);
  assert.strictEqual(think.tone, "ok");
  // A step whose condition was false says so, in the server's words.
  assert.strictEqual(check.words, "did not run: its condition was false");
  assert.strictEqual(check.tone, "skip");
  assert.strictEqual(check.ran, false);
  assert.strictEqual(check.when, "think.count > 0");
  // A step with no row did not start.
  assert.strictEqual(report.words, "Did not start");
  assert.strictEqual(report.ran, false);
  assert.strictEqual(report.cost, "");
  assert.deepStrictEqual(report.files, ["report.md"]);
});

test("a skipped step says its words even when the server left text out; a step not limited to its declared AWS actions is marked", () => {
  const d = DETAIL();
  d.map[2].text = "";
  d.steps[3].text = "";
  d.steps[0].narrowed = false;
  const nodes = m("appRunNodes", d);
  assert.strictEqual(nodes[2].words, "did not run: its condition was false");
  assert.strictEqual(nodes[0].notNarrowed, true);
  assert.strictEqual(nodes[1].notNarrowed, false);
});

test("with no map (the manifest of that version is gone) the nodes come from the step rows, in the order they ran", () => {
  const nodes = m("appRunNodes", DETAIL({ map: [] }));
  assert.deepStrictEqual(nodes.map((n) => [n.id, n.words]), [["collect", "Finished"], ["think", "Finished"], ["check", "did not run: its condition was false"]]);
  assert.deepStrictEqual(m("appRunNodes", {}), []);
});

// ---- the measurements --------------------------------------------------------------------------------------------------------------

test("the trial's measurements sit next to the declared values: websites, credentials issued, money and the agent budget", () => {
  const v = m("appRunMeasures", DETAIL());
  assert.strictEqual(v.title, "What the trial did");
  assert.deepStrictEqual(v.notes, []);
  assert.deepStrictEqual(v.hosts, {
    line: "Declared 3, reached 2",
    rows: ["api.anthropic.com: declared, reached 2 times", "ce.us-east-1.amazonaws.com: declared, reached 3 times", "pricing.us-east-1.amazonaws.com: declared, not reached"],
    extra: false,
  });
  assert.strictEqual(v.mints.title, "AWS credentials issued");
  assert.deepStrictEqual(v.mints.rows, [
    "prod: 2 issued (role arn:aws:iam::123456789012:role/reader, account 123456789012)",
    "prod: 1 not issued, the AWS sign-in had ended",
  ]);
  assert.strictEqual(v.mints.note, "Each is one credential issued to a step of this run, for a connection and role. It does not count the AWS calls made with it.");
  assert.strictEqual(v.mints.cut, "");
  assert.deepStrictEqual(v.actions, ["demo: ce:GetCostAndUsage, ce:GetDimensionValues"]);
  assert.deepStrictEqual(v.money, [
    "Cost Explorer (demo): 6 requests, $0.06 charged; caps 10 requests a run, $5.00 a month",
    "Charged in this run: $0.06",
    "This month so far: $0.48 of $5.00",
  ]);
  assert.strictEqual(v.agent, "$0.42 used of $1.00 declared");
  assert.deepStrictEqual(v.loose, []);
});

test("credentials are never called actions used: no line of the measurements says so", () => {
  const all = JSON.stringify(m("appRunMeasures", DETAIL()));
  assert.ok(!/actions? used/i.test(all), all);
  assert.ok(!/AWS actions (?:minted|called|made)/i.test(all), all);
});

test("full access, a cut list, unreadable credentials, no credentials and declared values of today are each said", () => {
  const d = DETAIL();
  d.measured.mints = [{ connection: "admin", outcome: "minted", full_access: true, count: 1 }];
  d.measured.mints_truncated = true;
  d.measured.not_narrowed = ["collect"];
  d.declared_is_current = false;
  let v = m("appRunMeasures", d);
  assert.deepStrictEqual(v.mints.rows, ["admin: 1 issued (full access)"]);
  assert.strictEqual(v.mints.cut, "The list is cut: only the first credential records of this run were counted.");
  assert.deepStrictEqual(v.loose, ["AWS credentials not limited to the declared actions: collect"]);
  assert.deepStrictEqual(v.notes, ["Declared values are for today's settings"]);
  d.measured.mints = null;
  d.measured.mints_truncated = false;
  v = m("appRunMeasures", d);
  assert.deepStrictEqual(v.mints.rows, ["Could not be read"]);
  d.measured.mints = [];
  v = m("appRunMeasures", d);
  assert.deepStrictEqual(v.mints.rows, ["None"]);
});

test("a GitHub token is no AWS credential issued", () => {
  const d = DETAIL();
  const gh = { provider: "github", connection: "", owner: "acme", repos: 3, outcome: "minted", full_access: false, count: 2 };
  d.measured.mints = [{ provider: "aws", connection: "prod", outcome: "minted", full_access: false, count: 1 }, gh];
  assert.deepStrictEqual(m("appRunMeasures", d).mints.rows, ["prod: 1 issued"]);
  d.measured.mints = [gh];
  assert.deepStrictEqual(m("appRunMeasures", d).mints.rows, ["None"]);
});

test("a run that is not a trial says what this run did; no paid API and no agent step are said too; an undeclared host is flagged", () => {
  const d = DETAIL({ run: RUN({ trigger: "schedule" }) });
  d.measured.paid = [];
  d.measured.charged_usd = 0;
  delete d.measured.ledger;
  d.measured.agent_budget_usd = 0;
  d.measured.agent_cost_usd = 0;
  d.measured.declared_actions = {};
  d.measured.hosts_reached = { "evil.example": 1 };
  d.measured.declared_hosts = [];
  const v = m("appRunMeasures", d);
  assert.strictEqual(v.title, "What this run did");
  assert.deepStrictEqual(v.money, ["No paid API", "Charged in this run: $0.00"]);
  assert.strictEqual(v.agent, "$0.00 used; the app declares no agent step");
  assert.deepStrictEqual(v.actions, ["None"]);
  assert.deepStrictEqual(v.hosts, { line: "Declared 0, reached 1", rows: ["evil.example: reached 1 time, not declared"], extra: true });
});

test("the head of a run: what it was, when, how it ended and what it cost", () => {
  const h = m("appRunHead", DETAIL(), "cost-watch");
  assert.strictEqual(h.title, "Trial of cost-watch, Fri 18 Dec 14:00");
  assert.deepStrictEqual(h.lines, ["Outcome: finished", "Took 9 min 30 s", "Agent cost: $0.42", "Check of the agent's answer: passed", "Model: claude-haiku"]);
  const h2 = m("appRunHead", DETAIL({ run: RUN({ trigger: "now", state: "failed", class: "budget_hit", reason: "the paid-API cap of this run was reached", app_version: "1.2.0" }),
    agent_retries: 1, check_result: "", model: "" }), "cost-watch");
  assert.strictEqual(h2.title, "Run now of cost-watch, Fri 18 Dec 14:00");
  assert.deepStrictEqual(h2.lines, ["Outcome: stopped, a spending cap was reached", "Reason: the paid-API cap of this run was reached", "Took 9 min 30 s",
    "Agent cost: $0.42", "Agent answers asked again: 1", "App version 1.2.0"]);
});

test("Approve on the run page only for the trial the card waits on, with the card's hash", () => {
  const card = { state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" };
  assert.strictEqual(m("appRunCanApprove", card, "fedcba9876543210"), true);
  assert.strictEqual(m("appRunCanApprove", card, "0123456789abcdef"), false);
  assert.strictEqual(m("appRunCanApprove", Object.assign({}, card, { state: "trial" }), "fedcba9876543210"), false);
  assert.strictEqual(m("appRunCanApprove", Object.assign({}, card, { needs_hash: "" }), "fedcba9876543210"), false);
  assert.strictEqual(m("appRunCanApprove", null, "fedcba9876543210"), false);
});

test("a step's output: JSON is shown indented, anything else as it came", () => {
  assert.strictEqual(m("appRunOutputText", '{"count":3,"items":["a"]}'), '{\n  "count": 3,\n  "items": [\n    "a"\n  ]\n}');
  assert.strictEqual(m("appRunOutputText", "<img src=x onerror=alert(1)>"), "<img src=x onerror=alert(1)>");
});

// ---- Open session (task F6) ----------------------------------------------------------------------------------------------------------

test("appRunOpenPath is the run's step open route, with every part escaped", () => {
  assert.strictEqual(m("appRunOpenPath", "infra-prod", "cost-watch", "fedcba9876543210", "think"),
    "/api/projects/infra-prod/apps/cost-watch/runs/fedcba9876543210/steps/think/open");
  assert.strictEqual(m("appRunOpenPath", "a/b", "c d", "fedcba9876543210", "x/y"),
    "/api/projects/a%2Fb/apps/c%20d/runs/fedcba9876543210/steps/x%2Fy/open");
});

test("a step node offers Open session only from its last attempt's can_open", () => {
  const withOpen = (flags) => {
    const d = DETAIL();
    d.steps.forEach((s) => { s.can_open = (flags[s.step + "/" + s.attempt] === true); });
    return m("appRunNodes", d);
  };
  let nodes = withOpen({ "think/2": true });
  assert.deepStrictEqual(nodes.map((n) => [n.id, n.canOpen]), [["collect", false], ["think", true], ["check", false], ["report", false]]);
  // The server says an attempt before the last one cannot be opened: the node does not offer it.
  nodes = withOpen({ "think/1": true });
  assert.strictEqual(nodes.find((n) => n.id === "think").canOpen, false);
  // A server that does not know the field (an older one) offers nothing.
  const d = DETAIL();
  d.steps.forEach((s) => { delete s.can_open; });
  assert.ok(m("appRunNodes", d).every((n) => n.canOpen === false));
  // Only the boolean true counts.
  const e = DETAIL();
  e.steps.forEach((s) => { s.can_open = s.step === "think" ? "yes" : 1; });
  assert.ok(m("appRunNodes", e).every((n) => n.canOpen === false));
});

// ---- Findings (apps phase 2, task 3) ------------------------------------------------------------------------------------------------

test("the findings and feedback paths are the run's routes, with every part escaped", () => {
  assert.strictEqual(m("appRunFindingsPath", "infra-prod", "cost-watch", "fedcba9876543210"),
    "/api/projects/infra-prod/apps/cost-watch/runs/fedcba9876543210/findings");
  assert.strictEqual(m("appRunFeedbackPath", "a/b", "c d", "fedcba9876543210"),
    "/api/projects/a%2Fb/apps/c%20d/runs/fedcba9876543210/feedback");
});

test("appRunWantsFindings: only an ended run, not a running or a skipped one", () => {
  const w = (state) => m("appRunWantsFindings", { run: { state } });
  assert.strictEqual(w("succeeded"), true);
  assert.strictEqual(w("failed"), true);
  assert.strictEqual(w("running"), false);
  assert.strictEqual(w("skipped"), false);
  assert.strictEqual(m("appRunWantsFindings", null), false);
});

test("appRunFindingsRows splits by collapsed, keeps the order and carries the answer", () => {
  const opts = [{ id: "real", label: "Real" }, { id: "planned", label: "Planned" }];
  const rows = m("appRunFindingsRows", { findings: [
    { id: "a", group: "tags", title: "A", collapsed: false, options: opts, answer: null },
    { id: "b", group: "net", title: "B", collapsed: true, options: opts, answer: { answer: "planned", at: "2026-12-21T10:00:00Z" } },
    { id: "c", group: "tags", title: "C", options: opts, answer: { answer: "real", at: "2026-12-21T11:00:00Z" } },
    { id: "d", group: "tags", title: "D", collapsed: true, options: opts, answer: { answer: "gone", at: "" } },
  ] });
  assert.deepStrictEqual(rows.open.map((r) => r.id), ["a", "c"]);
  assert.deepStrictEqual(rows.setAside.map((r) => r.id), ["b", "d"]);
  assert.strictEqual(rows.error, "");
  assert.strictEqual(rows.open[0].answer, null);
  assert.deepStrictEqual(rows.open[1].answer, { id: "real", label: "Real", at: "2026-12-21T11:00:00Z" });
  assert.deepStrictEqual(rows.setAside[0].answer, { id: "planned", label: "Planned", at: "2026-12-21T10:00:00Z" });
  assert.strictEqual(rows.setAside[1].answer.label, "gone", "an answer whose option is not listed is said by its own id");
  assert.deepStrictEqual(rows.open[0].options, opts);
  assert.strictEqual(rows.open[0].group, "tags");
});

test("appRunFindingsRows: an error line, nothing readable and malformed entries give no rows and no throw", () => {
  const e = m("appRunFindingsRows", { findings: [], error: "The findings in this report could not be read." });
  assert.deepStrictEqual([e.open, e.setAside, e.error], [[], [], "The findings in this report could not be read."]);
  for (const bad of [null, undefined, "x", 3, {}, { findings: "x" }, { findings: [null, 1, "s", [], {}, { id: 5 }] }]) {
    const r = m("appRunFindingsRows", bad);
    assert.deepStrictEqual([r.open, r.setAside], [[], []]);
  }
});

// ---- an app that reads GitHub ----------------------------------------------------------------------------------------------------------

const MINT = (over) => Object.assign({ provider: "github", connection: "", owner: "acme", repos: 3, outcome: "minted", full_access: false, count: 1 }, over);

test("GitHub tokens minted: how many, for whom and how many repositories; only a minted one is counted", () => {
  const d = DETAIL();
  d.measured.mints = [MINT({ count: 2 }), MINT({ owner: "acme-labs", repos: 1 }), MINT({ outcome: "revoked", count: 3 })];
  const g = m("appRunMeasures", d).github;
  assert.strictEqual(g.title, "GitHub tokens minted");
  assert.strictEqual(g.line, "3 minted");
  assert.deepStrictEqual(g.rows, ["acme: 2 minted, for 3 repositories", "acme-labs: 1 minted, for 1 repository"]);
  assert.deepStrictEqual(m("appRunMeasures", d).mints.rows, ["None"], "none of them is an AWS credential");
});

test("a GitHub token that was refused says so, with a reason in plain words, and is not in the count", () => {
  const d = DETAIL();
  d.measured.mints = [MINT({ outcome: "not_installed" }), MINT({ outcome: "denied_approval", count: 2 }), MINT({ outcome: "something_new" })];
  const g = m("appRunMeasures", d).github;
  assert.strictEqual(g.line, "0 minted, 4 refused");
  assert.deepStrictEqual(g.rows, [
    "acme: 1 refused, the GitHub App is not installed there", "acme: 2 refused, the app is not approved for it", "acme: 1 refused (something new)",
  ]);
  // Every outcome of the broker for GitHub has words of its own.
  const go = fs.readFileSync(path.join(__dirname, "../../broker/audit.go"), "utf8");
  for (const o of ["denied_token", "denied_session", "denied_box", "denied_scope", "denied_approval", "not_installed", "scope_error", "github_error", "rate_limited", "store_locked", "store_unavailable", "unresolved"]) {
    assert.ok(go.includes('"' + o + '"'), o);
    d.measured.mints = [MINT({ outcome: o })];
    const row = m("appRunMeasures", d).github.rows[0];
    assert.match(row, /^acme: 1 refused, /, o);
    assert.ok(!row.includes("_"), row);
  }
});

test("a token that could not be ended after its step is said, and is no refusal", () => {
  const d = DETAIL();
  d.measured.mints = [MINT({}), MINT({ outcome: "revoke_failed" })];
  const g = m("appRunMeasures", d).github;
  assert.strictEqual(g.line, "1 minted");
  assert.deepStrictEqual(g.rows, ["acme: 1 minted, for 3 repositories", "acme: 1 could not be ended after its step, and ends by itself within an hour"]);
});

test("a run that asked GitHub for nothing has no GitHub part, and neither has a run whose records are unread", () => {
  assert.strictEqual(m("appRunMeasures", DETAIL()).github, null);
  const d = DETAIL();
  d.measured.mints = null;
  assert.strictEqual(m("appRunMeasures", d).github, null);
});

test("a run that failed with no failed step says why once, in the list and on its page", () => {
  const r = RUN({ trigger: "schedule", state: "failed", class: "crash", reason: "the findings of this run cannot be read" });
  const row = m("appRunRow", r);
  assert.deepStrictEqual([row.outcome, row.reason, row.tone], ["Failed, the findings of this run cannot be read", "", "bad"]);
  const head = m("appRunHead", DETAIL({ run: r }), "watch");
  assert.ok(head.lines.includes("Outcome: failed, the findings of this run cannot be read"));
  assert.ok(!head.lines.some((l) => l.startsWith("Reason:")));
});

test("a finding that needs the person carries it, until it is answered", () => {
  const opts = [{ id: "internet", label: "On the internet" }];
  const rows = m("appRunFindingsRows", { findings: [
    { id: "a", group: "internet", title: "A", needs_you: true, options: opts, answer: null },
    { id: "b", group: "fix", title: "B", needs_you: false, options: opts, answer: null },
    { id: "c", group: "internet", title: "C", needs_you: true, options: opts, answer: { answer: "internet", at: "" } },
    { id: "d", group: "internet", title: "D", needs_you: "yes", options: opts, answer: null },
  ] });
  assert.deepStrictEqual(rows.open.map((r) => r.needs), [true, false, false, false]);
});
