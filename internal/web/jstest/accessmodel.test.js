"use strict";
// accessmodel.js: the Access view's pure model (spec 5.7) and the grant form's gate.
const test = require("node:test");
const assert = require("node:assert");
const { accessModel, grantFormState, accTone, accEventTime, elevBanner, ACCESS_EVENTS, accAllowText, accSharedHost, accQualifies, accHoldsCredentials, accListed, mcpLeftOutLines, mcpLeftOutWord, mcpLineText, ACC_PIPE_CAP, ACC_PIPE_CAP_LINE } = require("../static/accessmodel.js");
const { hhmm } = require("../static/sessionrow.js");

const NOW = Date.parse("2026-10-27T15:19:00Z");
const iso = (minFromNow) => new Date(NOW + minFromNow * 60000).toISOString();
const WRITE = "arn:aws:iam::111122223333:role/agent-write";
const BASE = "arn:aws:iam::111122223333:role/agent-investigate";

const conn = (over) => Object.assign({
  name: "culipulse-prod", label: "culipulse-prod", account_id: "111122223333", role_arn: BASE, region: "ap-southeast-1",
  prod: true, write_capable: true, elevate: { role_arn: WRITE, max_minutes: 60, allow_iam: false },
}, over);
const sess = (over) => Object.assign({
  id: "s1", agent: "claude", cwd: "/home/u/culipulse", created: iso(-80), runtime: "box", account: "",
  aws_connections: [conn()],
}, over);
const status = (over) => Object.assign({
  stats: { mints: 12, last_mint: iso(-48) },
  connections: [{ name: "culipulse-prod", stats: { mints: 12, last_mint: iso(-48) } }],
  recent: [], elevate: { host_sessions: [] },
}, over);
const model = (o) => accessModel(Object.assign({ nowMs: NOW, meta: { box_runtime: "sysbox-runc" } }, o));

test("a session with no AWS binding (204): containment only, no rows, no throw", () => {
  const m = model({ session: sess({ aws_connections: undefined }), aws: null });
  assert.deepStrictEqual(m.creds.rows, []);
  assert.deepStrictEqual(m.events, []);
  assert.strictEqual(m.containment.tier, "box");
  assert.strictEqual(m.containment.workspace, "/home/u/culipulse");
  assert.strictEqual(m.creds.head, "");
});

test("nothing at all loaded: still a model, never a throw", () => {
  const m = accessModel({});
  assert.strictEqual(m.containment.tier, "host");
  assert.deepStrictEqual(m.creds.rows, []);
  assert.deepStrictEqual(m.events, []);
});

test("a + Shell session: tier and workspace, a host tier reads as host", () => {
  const m = model({ session: { id: "sh", agent: "bash", cwd: "/w", runtime: "host", parent_id: "s1" }, aws: null });
  assert.strictEqual(m.containment.tier, "host");
  assert.strictEqual(m.containment.workspace, "/w");
  assert.strictEqual(m.containment.runtime, "");
  assert.deepStrictEqual(m.creds.rows, []);
});

test("an unknown runtime is host, never box (fail loud)", () => {
  assert.strictEqual(model({ session: sess({ runtime: "" }) }).containment.tier, "host");
  assert.strictEqual(model({ session: sess({ runtime: "weird" }) }).containment.tier, "host");
});

test("accessModel (U5): a clone session's not-home line rides on the containment card", () => {
  const m = model({ session: sess({ clone_of: "/r", runtime: "box", clone: {} }), aws: null, notHome: "1 branch not home" });
  assert.strictEqual(m.containment.clone.notHome, "1 branch not home");
  assert.strictEqual(m.containment.clone.bringHome, true);
  // no input: an empty line; a host session with a clone_of has no menu item, so no button
  const none = model({ session: sess({ clone_of: "/r", runtime: "box" }), aws: null }).containment.clone;
  assert.strictEqual(none.notHome, "");
  assert.strictEqual(model({ session: sess({ clone_of: "/r", runtime: "host" }), aws: null, notHome: "x" }).containment.clone.bringHome, false);
  const sent = (clone) => model({ session: sess({ clone_of: "/r", runtime: "box", clone }), aws: null }).containment.clone.notSent;
  assert.strictEqual(sent({ head_in_host: false, rewritten: true }), true, "from the flag, whatever the info lines say");
  assert.strictEqual(sent({ head_in_host: true }), false);
  assert.strictEqual(sent({}), false);
  assert.strictEqual(model({ session: sess({ clone: {}, runtime: "box" }), aws: null }).containment.clone.bringHome, false, "no clone_of: no button");
});

test("containment: network, account, runtime, started, model, effort, readable paths, clone, drops", () => {
  const egress = { egress: { mode: "allowlist", allowed: 41, denied: 2 } };
  const m = model({
    session: sess({
      account: "work", context_paths: ["/home/u/notes", "/home/u/ref"], clone_of: "/home/u/culipulse-src",
      bundle_drops: [{ kind: "settings", name: "*", reason: "not copied" }],
    }),
    aws: null, egress, usage: { model: "opus-5.5", effort: "high" },
  });
  const c = m.containment;
  assert.deepStrictEqual(c.network, { mode: "allowlist", allowed: 41, denied: 2 });
  assert.strictEqual(c.account, "work");
  assert.strictEqual(c.runtime, "sysbox");
  assert.match(c.started, /1h 20m ago$/);
  assert.strictEqual(c.model, "opus-5.5");
  assert.strictEqual(c.effort, "high");
  assert.deepStrictEqual(c.readable, ["/home/u/notes", "/home/u/ref"]);
  assert.strictEqual(c.clone.of, "/home/u/culipulse-src");
  assert.match(c.dropped.v, /settings/);
});

test("containment: a dropped guard (#400) comes from the same row the steer rail builds", () => {
  const c = model({ session: sess({ guard_dropped: ["CLAUDE.md"] }), aws: null }).containment;
  assert.match(c.guard.v, /^Replaced on the host while this box runs, so no longer read-only in it: CLAUDE\.md\. An agent here can change it\./);
  assert.strictEqual(model({ session: sess({}), aws: null }).containment.guard, null);
});

test("containment: locked files (macOS #96) come from the same row the steer rail builds", () => {
  const c = model({ session: sess({ locked_files: ["CLAUDE.md", ".mcp.json"] }), aws: null }).containment;
  assert.match(c.locked.v, /^Locked on your Mac while this session runs: CLAUDE\.md, \.mcp\.json \(macOS cannot otherwise stop the box changing them through another letter case\)$/);
  assert.strictEqual(model({ session: sess({ locked_files: [] }), aws: null }).containment.locked, null);
});

test("containment: a host session that dropped bindings says so in one row (#359)", () => {
  const row = (s) => model({ session: s, aws: null }).containment.hostDropped;
  const c = row(sess({ runtime: "host", host_dropped: ["AWS binding", "GitHub binding"] }));
  assert.strictEqual(c.k + ": " + c.v, "Dropped on Host: AWS binding and GitHub binding");
  const one = row(sess({ runtime: "host", host_dropped: ["AWS binding"] }));
  assert.strictEqual(one.k + ": " + one.v, "Dropped on Host: AWS binding");
  const three = row(sess({ runtime: "host", host_dropped: ["a", "b", "c"] }));
  assert.strictEqual(three.v, "a, b and c");
  assert.strictEqual(row(sess({ runtime: "host" })), null);
  assert.strictEqual(row(sess({ runtime: "host", host_dropped: [] })), null);
});

test("containment: egress comes from the /aws reply when /egress was not asked, an empty account reads default", () => {
  const m = model({ session: sess(), aws: status({ egress: { mode: "open", allowed: 0, denied: 3 } }) });
  assert.deepStrictEqual(m.containment.network, { mode: "open", allowed: 0, denied: 3 });
  assert.strictEqual(m.containment.account, "default");
  assert.deepStrictEqual(model({ session: sess(), aws: null }).containment.network, { mode: "", allowed: 0, denied: 0 });
});

test("containment: a live egress change (#95) comes from the rail's row, and the mode follows the polled session", () => {
  const egress = { egress: { mode: "allowlist", allowed: 4, denied: 1 } };
  const m = model({ session: sess({ egress: "open", egress_change: { at: iso(-3), open: true, open_changed: true } }), aws: null, egress });
  assert.deepStrictEqual(m.containment.network, { mode: "open", allowed: 4, denied: 1 });
  assert.strictEqual(m.containment.policy.k, "policy");
  assert.match(m.containment.policy.v, /now open to any public host on 443 · applies now$/);
  assert.strictEqual(m.containment.policy.chip, "v warn");
  const n = model({ session: sess({ egress: "allowlist" }), aws: null, egress: { egress: { mode: "open", allowed: 0, denied: 0 } } });
  assert.strictEqual(n.containment.network.mode, "allowlist");
});

test("containment: optional rows are absent, not empty strings, when the session has none", () => {
  const c = model({ session: sess(), aws: null }).containment;
  assert.deepStrictEqual(c.readable, []);
  assert.strictEqual(c.clone, null);
  assert.strictEqual(c.dropped, null);
  assert.strictEqual(c.locked, null);
  assert.strictEqual(c.policy, null);
  assert.strictEqual(c.hostDropped, null);
  assert.strictEqual(c.model, "");
});

test("read connection: one row, Elevate offered, SSO unknown, last credential time, PROD flag", () => {
  const m = model({ session: sess(), aws: status() });
  assert.strictEqual(m.creds.rows.length, 1);
  const r = m.creds.rows[0];
  assert.strictEqual(r.name, "culipulse-prod");
  assert.strictEqual(r.prod, true);
  assert.strictEqual(r.scope, "read");
  assert.strictEqual(r.sso, "", "nothing says this connection uses SSO, so the row claims nothing");
  assert.deepStrictEqual(r.actions, ["elevate"]);
  assert.match(r.sub, /111122223333/);
  assert.match(r.sub, /agent-investigate/);
  assert.match(r.last, /^\d\d:\d\d$/);
  assert.match(m.creds.head, /^12 mints · last \d\d:\d\d$/);
});

test("a connection without a write role offers no action and no grant panel", () => {
  const r = model({ session: sess({ aws_connections: [conn({ write_capable: false, elevate: undefined })] }), aws: status() }).creds.rows[0];
  assert.deepStrictEqual(r.actions, []);
  assert.strictEqual(r.grant, null);
});

test("elevated session: red banner with minutes left, Extend (and no row Drop) near the end of the window", () => {
  const s = sess({ aws_connections: [conn({ elevated_until: iso(12) })] });
  const ap = [{ ts: NOW - 60000, action: "granted", minutes: 30, until: NOW + 12 * 60000, reason: "restart stuck worker", name: "culipulse-prod" }];
  const aws = status({ approvals: ap });
  const m = model({ session: s, aws });
  const banner = elevBanner(s, aws, NOW);
  assert.strictEqual(banner.conn, "culipulse-prod");
  assert.strictEqual(banner.minsLeft, 12);
  assert.match(banner.untilText, /^\d\d:\d\d$/);
  assert.strictEqual(banner.reason, "restart stuck worker");
  assert.strictEqual(banner.newCreds, true, "under 16 min the broker mints no more write credentials");
  const r = m.creds.rows[0];
  assert.strictEqual(r.scope, "write (elevated)");
  assert.deepStrictEqual(r.actions, ["extend"], "the pane's banner carries the one Drop");
});

test("elevated with plenty of time left: no row action (the rail's own Extend rule; Drop lives on the banner)", () => {
  const s = sess({ aws_connections: [conn({ elevated_until: iso(23) })] });
  const m = model({ session: s, aws: status() });
  const banner = elevBanner(s, status(), NOW);
  assert.strictEqual(banner.minsLeft, 23);
  assert.strictEqual(banner.newCreds, false);
  assert.strictEqual(banner.reason, "");
  assert.deepStrictEqual(m.creds.rows[0].actions, []);
});

test("a lapsed window is not a banner", () => {
  const s = sess({ aws_connections: [conn({ elevated_until: iso(-1) })] });
  const m = model({ session: s, aws: status() });
  assert.strictEqual(elevBanner(s, status(), NOW), null);
  assert.strictEqual(m.creds.rows[0].scope, "read");
});

test("the window held by another connection closes Elevate here and says why", () => {
  const a = conn({ name: "a", prod: false, elevated_until: iso(25) });
  const b = conn({ name: "b", prod: false });
  const m = model({ session: sess({ aws_connections: [a, b] }), aws: status({ connections: [] }) });
  const rb = m.creds.rows.find((r) => r.name === "b");
  assert.deepStrictEqual(rb.actions, ["elevate"]);
  assert.strictEqual(rb.grant.blockedText, "Drop a first");
});

test("the legacy inline binding is one row; its grant carries no connection name", () => {
  const s = { id: "s2", runtime: "box", aws: { label: "sandbox", account_id: "210987654321", role_arn: BASE, prod: false,
    elevate: { role_arn: WRITE, max_minutes: 30 } } };
  const r = model({ session: s, aws: { stats: { mints: 1, last_mint: iso(-5) }, recent: [] } }).creds.rows[0];
  assert.strictEqual(r.name, "sandbox");
  assert.strictEqual(r.conn, "");
  assert.deepStrictEqual(r.actions, ["elevate"]);
  assert.deepStrictEqual(r.grant.windows, [30]);
  assert.strictEqual(r.grant.guardrailMissing, false);
  assert.strictEqual(r.grant.guardrailAttached, false);
  assert.strictEqual(r.grant.guardrailOutdated, false);
  assert.strictEqual(r.grant.guardrailDeletesAllowed, false);
  const miss = model({ session: s, aws: { stats: { mints: 1, last_mint: iso(-5) }, recent: [], elevate: { host_sessions: [], guardrail: { "": "missing" } } } }).creds.rows[0];
  assert.strictEqual(miss.grant.guardrailMissing, true, "the legacy binding reads key \"\"");
});

test("a connection's grant carries guardrailMissing for that connection only", () => {
  const cs = [conn({ name: "a" }), conn({ name: "b", prod: false })];
  const st = status({ elevate: { host_sessions: [], guardrail: { a: "missing", b: "attached" } } });
  const rows = model({ session: sess({ aws_connections: cs }), aws: st }).creds.rows;
  const by = (n) => rows.find((r) => r.name === n);
  assert.strictEqual(by("a").grant.guardrailMissing, true);
  assert.strictEqual(by("b").grant.guardrailMissing, false);
  assert.strictEqual(by("a").grant.guardrailAttached, false);
  assert.strictEqual(by("b").grant.guardrailAttached, true);
  assert.strictEqual(by("a").grant.guardrailUnverified, false);
  assert.strictEqual(by("a").grant.guardrailReason, "");
  assert.strictEqual(by("a").grant.guardrailOutdated, false);
  assert.strictEqual(by("a").grant.guardrailDeletesAllowed, false);
  // #392: outdated and deletes_allowed pass through for their connection only, as exact booleans.
  const st2 = status({ elevate: { host_sessions: [], guardrail: { a: "outdated", b: "deletes_allowed" } } });
  const rows2 = model({ session: sess({ aws_connections: cs }), aws: st2 }).creds.rows;
  const by2 = (n) => rows2.find((r) => r.name === n);
  assert.strictEqual(by2("a").grant.guardrailOutdated, true);
  assert.strictEqual(by2("a").grant.guardrailDeletesAllowed, false);
  assert.strictEqual(by2("b").grant.guardrailOutdated, false);
  assert.strictEqual(by2("b").grant.guardrailDeletesAllowed, true);
  assert.strictEqual(by2("b").grant.guardrailMissing, false);
});

// #331 host review: "unverified" reaches the grant with its reason, for that connection only.
test("a connection's grant carries guardrailUnverified and its reason", () => {
  const cs = [conn({ name: "a" }), conn({ name: "b", prod: false })];
  const st = status({ elevate: { host_sessions: [], guardrail: { a: "unverified", b: "attached" }, guardrail_reason: { a: "missing_permissions", b: "timeout" } } });
  const rows = model({ session: sess({ aws_connections: cs }), aws: st }).creds.rows;
  const by = (n) => rows.find((r) => r.name === n);
  assert.strictEqual(by("a").grant.guardrailUnverified, true);
  assert.strictEqual(by("a").grant.guardrailReason, "missing_permissions");
  assert.strictEqual(by("a").grant.guardrailMissing, false);
  assert.strictEqual(by("b").grant.guardrailUnverified, false);
  assert.strictEqual(by("b").grant.guardrailReason, "", "a reason without an unverified state is dropped");
  assert.strictEqual(by("a").grant.guardrailOutdated, false);
  assert.strictEqual(by("a").grant.guardrailDeletesAllowed, false);
});

test("rows: prod first, then by name", () => {
  const cs = [conn({ name: "z-dev", prod: false }), conn({ name: "a-dev", prod: false }), conn({ name: "m-prod" })];
  assert.deepStrictEqual(model({ session: sess({ aws_connections: cs }), aws: status() }).creds.rows.map((r) => r.name), ["m-prod", "a-dev", "z-dev"]);
});

test("expired SSO: the row says so and the card hangs under the connection a Sign in press targets", () => {
  const cs = [conn({ name: "a", prod: false }), conn({ name: "b", prod: false, sso_expired: "src" })];
  const m = model({ session: sess({ aws_connections: cs }), aws: status({ connections: [] }) });
  assert.strictEqual(m.creds.rows.find((r) => r.name === "b").sso, "expired");
  assert.strictEqual(m.creds.rows.find((r) => r.name === "a").sso, "", "a connection nothing names is not called valid");
  assert.strictEqual(m.creds.ssoFor, "b");
  assert.strictEqual(model({ session: sess(), aws: status() }).creds.ssoFor, "");
});

test("SSO state is never a guess: valid only when a non-expired source names the connection", () => {
  const cs = [conn({ name: "a", prod: false }), conn({ name: "b", prod: false }), conn({ name: "c", prod: false, sso_expired: "src" })];
  const sso = { sources: [
    { names: ["a"], expired: false, login: { state: "waiting", code: "ABCD" } },
    { names: ["c"], expired: true },
  ] };
  const rows = model({ session: sess({ aws_connections: cs }), aws: status({ connections: [], sso }) }).creds.rows;
  const by = (n) => rows.find((r) => r.name === n).sso;
  assert.strictEqual(by("a"), "valid");
  assert.strictEqual(by("b"), "", "static keys / unlisted: unknown");
  assert.strictEqual(by("c"), "expired", "the expired flag wins over any source naming it");
  const none = model({ session: sess({ aws_connections: cs }), aws: null }).creds.rows;
  assert.deepStrictEqual(none.map((r) => [r.name, r.sso]), [["a", ""], ["b", ""], ["c", "expired"]], "before /aws loads nothing is claimed");
  const odd = model({ session: sess({ aws_connections: cs }), aws: status({ sso: { sources: [null, { names: "a" }, { expired: false }] } }) }).creds.rows;
  assert.ok(odd.every((r) => r.sso !== "valid"), "malformed sources claim nothing");
});

test("accessModel (U3): a connection's recorded sign-in shows minutes left; the broker's expired flag still wins", () => {
  const until = new Date(NOW + 12 * 60000).toISOString();
  const m = model({ session: sess({ aws_connections: [{ name: "a", account_id: "1" }] }), aws: status({ connections: [{ name: "a", signin: { state: "signed_in", until } }] }), nowMs: NOW });
  assert.deepStrictEqual(m.creds.rows[0].ssoWhen, { text: "expires in 12 min", tone: "warn", needsSignIn: true });
  const x = model({ session: sess({ aws_connections: [{ name: "a", account_id: "1", sso_expired: "corp" }] }), aws: status({ connections: [{ name: "a", signin: { state: "signed_in", until } }] }), nowMs: NOW });
  assert.strictEqual(x.creds.rows[0].sso, "expired");
  assert.strictEqual(x.creds.rows[0].ssoWhen.text, "expires in 12 min", "the model still carries the recorded line; the cell shows the flag first");
});

test("accessModel (U3): each connection reads its own signin; no signin, a legacy binding or an unknown state says nothing", () => {
  const e = require("../static/elevation.js");
  const until = new Date(NOW + 90 * 60000).toISOString();
  const cs = [conn({ name: "a", prod: false }), conn({ name: "b", prod: false }), conn({ name: "c", prod: false }), conn({ name: "d", prod: false })];
  const aws = status({ connections: [
    { name: "a", signin: { state: "signed_in", until } },
    { name: "b", signin: { state: "expired" } },
    { name: "c", signin: { state: "not_a_state_this_page_knows" } },
  ] });
  const rows = model({ session: sess({ aws_connections: cs }), aws }).creds.rows;
  const w = (n) => rows.find((r) => r.name === n).ssoWhen;
  assert.deepStrictEqual(w("a"), e.ssoSignInWhen({ state: "signed_in", until }, NOW));
  assert.strictEqual(w("a").needsSignIn, false);
  assert.deepStrictEqual(w("b"), { text: "expired", tone: "warn", needsSignIn: true });
  assert.strictEqual(w("c"), null, "a state this page does not know says nothing");
  assert.strictEqual(w("d"), null, "a connection the reply has no signin for says nothing");
  const before = model({ session: sess({ aws_connections: cs }), aws: null }).creds.rows;
  assert.ok(before.every((r) => r.ssoWhen === null), "before /aws loads nothing is claimed");
  const legacy = model({ session: sess({ aws_connections: undefined, aws: { account_id: "1", role_arn: BASE, label: "x" } }), aws: status({ signin: { state: "expired" } }) }).creds.rows;
  assert.ok(legacy.every((r) => r.ssoWhen === null), "a legacy binding has no signin");
  const past = model({ session: sess({ aws_connections: [conn({ name: "a" })] }), aws: status({ connections: [{ name: "a", signin: { state: "signed_in", until: new Date(NOW - 5 * 60000).toISOString() } }] }) }).creds.rows[0].ssoWhen;
  assert.strictEqual(past.text, "may have expired", "a past expiry never reads as a negative count");
});

test("a running sign-in flow keeps the card even before the flag flips", () => {
  const sso = { sources: [{ names: ["culipulse-prod"], expired: false, login: { state: "waiting", code: "ABCD" } }] };
  assert.strictEqual(model({ session: sess(), aws: status({ sso }) }).creds.ssoFor, "culipulse-prod");
});

test("host sessions listed in the status become the grant panel's warning", () => {
  const st = status({ elevate: { host_sessions: [{ id: "x", name: "zsh-1" }, { id: "y" }] } });
  assert.deepStrictEqual(model({ session: sess(), aws: st }).creds.rows[0].hostWarning, ["zsh-1", "y"]);
});

test("GitHub and static-token rows follow the AWS ones", () => {
  const s = sess({ github: { owners: ["culiops"], repos: 3 }, tokens: [{ name: "sentry", prod: false }] });
  const st = status({ recent: [{ provider: "github", subject: "culiops", outcome: "minted", time: iso(-77), repos: 3 }],
    static_recent: [{ provider: "static", subject: "sentry", outcome: "fetched", time: iso(-9) }] });
  const rows = model({ session: s, aws: st }).creds.rows;
  assert.deepStrictEqual(rows.map((r) => r.name), ["culipulse-prod", "github", "sentry"]);
  const gh = rows[1];
  assert.strictEqual(gh.kind, "github");
  assert.match(gh.sub, /culiops/);
  assert.strictEqual(gh.status, "ok");
  assert.match(gh.last, /^\d\d:\d\d$/);
  assert.deepStrictEqual(gh.actions, []);
  assert.strictEqual(rows[2].kind, "token");
  assert.strictEqual(rows[2].status, "ok");
});

test("a status with no github recent row says nothing about its outcome", () => {
  const rows = model({ session: sess({ github: { owners: ["o"], repos: 1 } }), aws: status() }).creds.rows;
  assert.strictEqual(rows[1].status, "");
  assert.strictEqual(rows[1].last, "");
});

test("events: aws + github + static + approvals merge, newest first, at most 20", () => {
  const recent = [];
  for (let i = 0; i < 15; i++) recent.push({ provider: i % 2 ? "github" : "", subject: i % 2 ? "o/r" : "", entry: "culipulse-prod", outcome: "minted", time: iso(-100 + i), elevated: i === 14 });
  const static_recent = [];
  for (let i = 0; i < 6; i++) static_recent.push({ provider: "static", subject: "sentry", outcome: "fetched", time: iso(-50 + i) });
  const approvals = [];
  for (let i = 0; i < 4; i++) approvals.push({ ts: NOW - (10 - i) * 60000, action: "granted", minutes: 30, name: "culipulse-prod", reason: "r" + i });
  const m = model({ session: sess({ tokens: [{ name: "sentry" }] }), aws: status({ recent, static_recent, approvals }) });
  assert.strictEqual(m.events.length, ACCESS_EVENTS);
  assert.strictEqual(ACCESS_EVENTS, 20);
  const ts = m.events.map((e) => e.ts);
  assert.deepStrictEqual(ts, ts.slice().sort((a, b) => b - a));
  assert.strictEqual(m.events[0].provider, "approval");
  assert.ok(m.events.every((e) => typeof e.ts === "number" && e.provider && "subject" in e && "outcome" in e && "elevated" in e));
});

test("events: aws row names its connection, an inline binding names its role; elevated flag; tone", () => {
  const recent = [
    { provider: "", entry: "culipulse-prod", outcome: "minted", time: iso(-1), elevated: true },
    { provider: "aws", entry: "", role_arn: BASE, outcome: "sso_expired", time: iso(-2) },
  ];
  const ev = model({ session: sess(), aws: status({ recent }) }).events;
  assert.deepStrictEqual([ev[0].provider, ev[0].subject, ev[0].outcome, ev[0].elevated, ev[0].tone], ["aws", "culipulse-prod", "minted", true, "ok"]);
  assert.deepStrictEqual([ev[1].subject, ev[1].outcome, ev[1].tone], ["agent-investigate", "sso expired", "bad"]);
});

// A denial or a refusal is containment working: neutral text. Red is for something that broke (UI plan 6, E6).
test("accTone: containment refusals are neutral, errors stay red", () => {
  for (const o of ["denied_scope", "denied_box", "denied_token", "denied_session", "denied_not_read_only", "refused"]) {
    assert.strictEqual(accTone(o), "", o);
  }
  for (const o of ["sts_error", "scope_error", "github_error", "revoke_failed", "probe_failed", "rate_limited", "sso_expired", "store_locked", "unresolved", "not_installed"]) {
    assert.strictEqual(accTone(o), "bad", o);
  }
  for (const o of ["minted", "probe_minted", "fetched"]) assert.strictEqual(accTone(o), "ok", o);
  for (const o of ["revoked", "", undefined]) assert.strictEqual(accTone(o), "", String(o));
});

// store_unavailable: the macOS Keychain store key could not be read (broker/audit.go:57; a row outcome at broker/static.go:148
// and broker/github.go:495). Something broke, so it is red, as Activity's "failed" already draws the same event (M1).
test("accTone: store_unavailable is an error, red in the Access events table, like store_locked beside it (M1)", () => {
  assert.strictEqual(accTone("store_unavailable"), "bad");
  assert.strictEqual(accTone("store_locked"), "bad");
  assert.strictEqual(accTone("store_unavailable_x"), "", "an exact word, not a prefix");
  const aws = status({
    recent: [{ time: iso(-2), provider: "aws", entry: "culipulse-prod", outcome: "store_unavailable", elevated: false }],
    static_recent: [{ time: iso(-1), subject: "deploy-token", outcome: "store_unavailable" }],
  });
  const rows = model({ session: sess(), aws }).events.filter((e) => e.outcome === "store unavailable");
  assert.strictEqual(rows.length, 2, "an AWS row and a static-token row");
  assert.ok(rows.every((e) => e.tone === "bad"), JSON.stringify(rows.map((e) => e.tone)));
});

test("accessModel: a refused approval row has no tone", () => {
  const approvals = [
    { ts: NOW - 1000, action: "refused", name: "culipulse-prod" },
    { ts: NOW - 2000, action: "granted", minutes: 30, name: "culipulse-prod" },
  ];
  const ev = model({ session: sess(), aws: status({ approvals }) }).events;
  assert.deepStrictEqual([ev[0].subject, ev[0].tone], ["refused on culipulse-prod", ""]);
  assert.strictEqual(ev[1].tone, "", "an approval row never carries a tone of its own");
});

test("events: an approval reads as a decision by you, its reason kept as detail", () => {
  const approvals = [{ ts: NOW - 1000, action: "granted", minutes: 30, reason: "restart stuck worker deployment", name: "culipulse-prod" }];
  const e = model({ session: sess(), aws: status({ approvals }) }).events[0];
  assert.strictEqual(e.provider, "approval");
  assert.strictEqual(e.subject, "granted 30 min on culipulse-prod");
  assert.strictEqual(e.outcome, "you (browser)");
  assert.strictEqual(e.detail, "restart stuck worker deployment");
  const x = model({ session: sess(), aws: status({ approvals: [{ ts: NOW, action: "expired", name: "c" }] }) }).events[0];
  assert.strictEqual(x.outcome, "");
  assert.strictEqual(x.subject, "expired on c");
});

test("events: absent approvals are unavailable, not none; the other rows still show", () => {
  const m = model({ session: sess(), aws: status({ recent: [{ provider: "aws", entry: "c", outcome: "minted", time: iso(-1) }] }) });
  assert.strictEqual(m.approvalsKnown, false);
  assert.strictEqual(m.events.length, 1);
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: [] }) }).approvalsKnown, true);
});

test("hostile strings stay plain data: nothing is interpreted or throws", () => {
  const m = model({ session: sess({ aws_connections: [conn({ name: "<img onerror=x>", label: "<b>" })] }),
    aws: status({ recent: [{ provider: "github", subject: "<script>", outcome: "minted", time: "garbage" }], approvals: [{ ts: "x", action: "granted" }] }) });
  assert.strictEqual(m.creds.rows[0].name, "<img onerror=x>");
  assert.ok(Array.isArray(m.events));
});

// --- the write window: one banner model, the lapse and leftover lines (UI plan 6) ---

const granted = (over) => Object.assign({ ts: NOW - 60000, action: "granted", minutes: 30, name: "culipulse-prod", reason: "rotate KMS key" }, over);
const open = (min, over) => sess({ aws_connections: [conn(Object.assign({ elevated_until: iso(min) }, over))] });

test("elevBanner: an open window names the connection, the clock, minutes left and the reason", () => {
  const aws = status({ approvals: [granted()] });
  const b = elevBanner(open(23), aws, NOW);
  assert.strictEqual(b.conn, "culipulse-prod");
  assert.strictEqual(b.untilText, hhmm(iso(23)));
  assert.strictEqual(b.minsLeft, 23);
  assert.strictEqual(b.leftText, "23 min left");
  assert.strictEqual(b.reason, "rotate KMS key");
  assert.strictEqual(b.newCreds, false);
  assert.strictEqual(b.detail, "until " + hhmm(iso(23)) + " · 23 min left · “rotate KMS key”");
  assert.strictEqual(typeof b.key, "string");
  // The Access view carries no banner of its own: the pane's banner (elevbanner.js) is the only one.
  assert.strictEqual("banner" in model({ session: open(23), aws }), false);
});

test("elevBanner: the reason is this connection's own newest grant, never another connection's", () => {
  const aws = status({ approvals: [ // deliberately not newest-first
    granted({ ts: NOW - 900000, reason: "first reason" }),
    granted({ name: "other", reason: "someone else's reason" }),
    granted({ ts: NOW - 120000, action: "extended", reason: "still rotating" }),
  ] });
  assert.strictEqual(elevBanner(open(23), aws, NOW).reason, "still rotating");
  assert.strictEqual(elevBanner(open(23), status({ approvals: [granted({ name: "other" })] }), NOW).reason, "");
});

test("elevBanner: no reason before the status loads, and no empty quotes after a failed read", () => {
  const b = elevBanner(open(23), null, NOW);
  assert.ok(b.detail.endsWith("23 min left"), b.detail);
  assert.ok(!b.detail.includes("“") && !b.detail.includes("”"), b.detail);
  assert.strictEqual(b.reason, "");
  // A failed read leaves aws null or undefined; a reply without approvals, with an empty
  // reason, or with a blank one says nothing either.
  for (const aws of [undefined, {}, status(), status({ approvals: [] }),
    status({ approvals: [granted({ reason: "" })] }), status({ approvals: [granted({ reason: undefined })] }),
    status({ approvals: [granted({ reason: "   " })] })]) {
    const x = elevBanner(open(23), aws, NOW);
    assert.strictEqual(x.detail, "until " + hhmm(iso(23)) + " · 23 min left", JSON.stringify(aws));
  }
});

test("elevBanner: under a minute reads <1 min left; under 16 min adds the base-role tail", () => {
  const soon = new Date(NOW + 30000).toISOString();
  const b = elevBanner(sess({ aws_connections: [conn({ elevated_until: soon })] }), null, NOW);
  assert.strictEqual(b.minsLeft, 0);
  assert.strictEqual(b.leftText, "<1 min left");
  assert.strictEqual(b.newCreds, true);
  assert.strictEqual(b.detail, "until " + hhmm(soon) + " · <1 min left · new credentials from the base role");
  const t = (min) => elevBanner(open(min), status({ approvals: [granted()] }), NOW);
  assert.strictEqual(t(15).detail, "until " + hhmm(iso(15)) + " · 15 min left · “rotate KMS key” · new credentials from the base role");
  assert.strictEqual(t(15).newCreds, true);
  assert.strictEqual(t(16).newCreds, false, "16 min is the broker's minimum: no tail from there up");
  assert.ok(!t(16).detail.includes("base role"));
  assert.strictEqual(t(1).leftText, "1 min left");
});

test("elevBanner: key follows exactly what is drawn", () => {
  const aws = status({ approvals: [granted()] });
  const a = elevBanner(open(23), aws, NOW);
  // 23 min 30 s left: seconds inside the minute change nothing visible, the next minute does.
  const half = sess({ aws_connections: [conn({ elevated_until: new Date(NOW + 23.5 * 60000).toISOString() })] });
  assert.strictEqual(elevBanner(half, aws, NOW + 20000).key, elevBanner(half, aws, NOW).key);
  assert.notStrictEqual(elevBanner(half, aws, NOW + 40000).key, elevBanner(half, aws, NOW).key, "the next minute repaints");
  assert.notStrictEqual(elevBanner(open(23), status({ approvals: [granted({ reason: "other" })] }), NOW).key, a.key);
  assert.notStrictEqual(elevBanner(open(23), null, NOW).key, a.key, "the reason arriving repaints");
  assert.notStrictEqual(elevBanner(open(23, { name: "z", label: "z" }), aws, NOW).key, a.key);
});

test("elevBanner: null once the window lapsed, and with no binding", () => {
  assert.strictEqual(elevBanner(open(-1), null, NOW), null);
  assert.strictEqual(elevBanner(sess({ aws_connections: [conn({ elevated_until: new Date(NOW).toISOString() })] }), null, NOW), null, "until == now is over: no 0 min left");
  assert.strictEqual(elevBanner(sess(), status(), NOW), null);
  assert.strictEqual(elevBanner(sess({ aws_connections: undefined }), null, NOW), null);
  assert.strictEqual(elevBanner({}, null, NOW), null);
  assert.strictEqual(elevBanner(undefined, undefined, NOW), null);
});

// I1 (final review): whether a window is open, on which connection and until when is the session LIST's alone, the
// same predicate the header chip, row ring, rail ring and footer use. The cached /aws status can be older than the
// list (a failed read keeps it), so it never opens a banner and never keeps one up; it only supplies the reason.
test("elevBanner: the window comes from the list alone: a status that still says active opens no banner (I1)", () => {
  const el = (min) => status({ approvals: [granted()], elevation: { active: true, name: "culipulse-prod", until: iso(min), reason: "rotate KMS key" } });
  assert.strictEqual(elevBanner(sess(), el(5), NOW), null, "the list carries no window: no banner, whatever the status says");
  assert.strictEqual(elevBanner(sess(), el(-1), NOW), null);
  assert.strictEqual(elevBanner(sess({ aws_connections: [conn({ elevated_until: undefined })] }), el(23), NOW), null);
  // The window ended elsewhere: the list dropped it, the cached status (a failed read keeps it) did not.
  const was = open(23);
  assert.ok(elevBanner(was, el(23), NOW), "while the list has the window it is there");
  assert.strictEqual(elevBanner(sess({ aws_connections: was.aws_connections.map((c) => Object.assign({}, c, { elevated_until: undefined })) }), el(23), NOW), null, "and gone the moment the list drops it");
  // A list window the status disagrees with (its own `until` differs, or it names another connection) is the list's.
  const b = elevBanner(open(23), el(5), NOW);
  assert.strictEqual(b.minsLeft, 23, "the clock is the list's elevated_until, not the status's until");
  assert.strictEqual(elevBanner(open(23), status({ elevation: { active: true, name: "other", until: iso(5) } }), NOW).conn, "culipulse-prod");
});

test("elevBanner: the status still supplies the reason of the list's window", () => {
  const aws = status({ approvals: [granted({ reason: "from the status" })], elevation: { active: false, name: "culipulse-prod" } });
  const b = elevBanner(open(23), aws, NOW);
  assert.strictEqual(b.reason, "from the status");
  assert.strictEqual(b.detail, "until " + hhmm(iso(23)) + " · 23 min left · “from the status”");
  assert.strictEqual(elevBanner(open(23), null, NOW).reason, "", "no status yet: no reason, but the banner is up");
});

test("elevBanner: a legacy inline binding is named by its label", () => {
  const inline = (aws) => ({ id: "s2", runtime: "box", aws: Object.assign({ label: "sandbox", account_id: "111122223333", role_arn: BASE, prod: false,
    elevate: { role_arn: WRITE, max_minutes: 30 }, elevated_until: iso(23) }, aws) });
  const named = { ts: NOW - 60000, action: "granted", minutes: 30, reason: "load test" };
  const b = elevBanner(inline(), status({ approvals: [named] }), NOW);
  assert.strictEqual(b.conn, "sandbox");
  assert.strictEqual(b.reason, "load test", "an unnamed approval belongs to the inline binding");
  assert.strictEqual(b.detail, "until " + hhmm(iso(23)) + " · 23 min left · “load test”");
  assert.strictEqual(elevBanner(inline(), status({ approvals: [Object.assign({}, named, { name: "culipulse-prod" })] }), NOW).reason, "", "a named connection's grant is not this binding's");
  assert.strictEqual(elevBanner(inline({ label: "" }), null, NOW).conn, "aws");
  assert.strictEqual(elevBanner(inline(), null, NOW).detail, "until " + hhmm(iso(23)) + " · 23 min left");
});

// The list expresses a legacy binding's window itself (AWSInfo.elevated_until, filled by List like a connection's), and
// accConns carries it into the one entry, so the list-only rule needs no legacy fallback on the status.
test("elevBanner: a legacy inline binding's window is the list's too: dropped from the list, gone, whatever the status says (I1)", () => {
  const inline = (aws) => ({ id: "s2", runtime: "box", aws: Object.assign({ label: "sandbox", account_id: "111122223333", role_arn: BASE, prod: false,
    elevate: { role_arn: WRITE, max_minutes: 30 }, elevated_until: iso(23) }, aws) });
  const stale = status({ approvals: [{ ts: NOW - 60000, action: "granted", minutes: 30, reason: "load test" }],
    elevation: { active: true, name: "", until: iso(23) } });
  assert.strictEqual(elevBanner(inline(), stale, NOW).conn, "sandbox");
  assert.strictEqual(elevBanner(inline({ elevated_until: undefined }), stale, NOW), null);
  assert.strictEqual(elevBanner(inline({ elevated_until: iso(-1) }), stale, NOW), null);
});

test("access row: an elevated connection offers no Drop", () => {
  const acts = (s) => model({ session: s, aws: status() }).creds.rows[0].actions;
  assert.deepStrictEqual(acts(open(19)), ["extend"]);
  assert.deepStrictEqual(acts(open(23)), []);
  assert.deepStrictEqual(acts(sess()), ["elevate"]);
  for (const min of [1, 12, 19, 23, 59]) assert.ok(!acts(open(min)).includes("drop"), String(min));
});

test("access row: a lapsed window leaves \"Write access ended HH:MM\"", () => {
  const ts = NOW - 10 * 60000;
  for (const action of ["expired", "ended", "dropped"]) {
    const approvals = [{ ts, action, name: "culipulse-prod" }, granted({ ts: NOW - 40 * 60000 })];
    const w = model({ session: sess(), aws: status({ approvals }) }).creds.rows[0].window;
    assert.strictEqual(w.ended, "Write access ended " + accEventTime(ts, NOW), action);
    assert.strictEqual(w.leftover, "", action);
  }
  // Newest wins whatever the array order, and a refusal or sign-in row is not a window event.
  const mixed = [granted({ ts: NOW - 40 * 60000 }), { ts: NOW - 2 * 60000, action: "refused", name: "culipulse-prod" },
    { ts, action: "expired", name: "culipulse-prod" }, { ts: NOW - 20 * 60000, action: "sso_login_ok" }];
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: mixed }) }).creds.rows[0].window.ended, "Write access ended " + accEventTime(ts, NOW));
  // An earlier day carries its date, like the events table.
  const old = NOW - 26 * 3600000;
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: [{ ts: old, action: "expired", name: "culipulse-prod" }] }) }).creds.rows[0].window.ended,
    "Write access ended " + accEventTime(old, NOW));
  assert.match(accEventTime(old, NOW), /^\d+ [A-Z][a-z]{2} \d\d:\d\d$/);
});

test("access row: no note without a lapse, while a window is open, or before the status loads", () => {
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: [] }) }).creds.rows[0].window, null);
  assert.strictEqual(model({ session: sess(), aws: status() }).creds.rows[0].window, null, "approvals absent: unavailable, not none");
  assert.strictEqual(model({ session: sess(), aws: null }).creds.rows[0].window, null);
  const stale = status({ approvals: [{ ts: NOW - 10 * 60000, action: "expired", name: "culipulse-prod" }] });
  assert.strictEqual(model({ session: open(23), aws: stale }).creds.rows[0].window, null, "an open window is not 'ended'");
  // GitHub and token rows carry no window.
  const rows = model({ session: sess({ github: { owners: ["culiops"], repos: 1 }, tokens: [{ name: "sentry" }] }), aws: status() }).creds.rows;
  assert.deepStrictEqual(rows.slice(1).map((r) => r.window), [null, null]);
});

test("access row: a later grant hides the ended line, and another connection's end does not show here", () => {
  const regrant = [{ ts: NOW - 40 * 60000, action: "expired", name: "culipulse-prod" }, granted({ ts: NOW - 5 * 60000 })];
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: regrant }) }).creds.rows[0].window, null);
  const extended = [{ ts: NOW - 40 * 60000, action: "dropped", name: "culipulse-prod" }, granted({ ts: NOW - 5 * 60000, action: "extended" })];
  assert.strictEqual(model({ session: sess(), aws: status({ approvals: extended }) }).creds.rows[0].window, null);
  const a = conn({ name: "a", prod: false }), b = conn({ name: "b", prod: false });
  const ended = status({ connections: [], approvals: [{ ts: NOW - 10 * 60000, action: "expired", name: "a" }] });
  const rows = model({ session: sess({ aws_connections: [a, b] }), aws: ended }).creds.rows;
  assert.match(rows.find((r) => r.name === "a").window.ended, /^Write access ended /);
  assert.strictEqual(rows.find((r) => r.name === "b").window, null);
  // A nameless approval is the inline binding's; it does not end a named connection's window.
  const nameless = status({ approvals: [{ ts: NOW - 10 * 60000, action: "expired" }] });
  assert.strictEqual(model({ session: sess(), aws: nameless }).creds.rows[0].window, null);
  const inline = { id: "s2", runtime: "box", aws: { label: "sandbox", account_id: "111122223333", role_arn: BASE, elevate: { role_arn: WRITE, max_minutes: 30 } } };
  assert.match(model({ session: inline, aws: nameless }).creds.rows[0].window.ended, /^Write access ended /);
});

test("access row: credentials outliving a drop are named while last_valid is in the future", () => {
  const leftover = (elevation, s) => {
    const r = model({ session: s || sess(), aws: status({ elevation }) }).creds.rows[0];
    return r.window ? r.window.leftover : "";
  };
  const el = (over) => Object.assign({ active: false, name: "culipulse-prod", last_valid: iso(8) }, over);
  assert.strictEqual(leftover(el()), "Credentials already issued stay valid until " + hhmm(iso(8)));
  assert.strictEqual(leftover(el({ last_valid: iso(-1) })), "", "past last_valid: nothing left to say");
  assert.strictEqual(leftover(el({ last_valid: new Date(NOW).toISOString() })), "");
  assert.strictEqual(leftover(el({ name: "other" })), "", "another connection's credentials");
  assert.strictEqual(leftover(el({ name: undefined })), "", "a nameless elevation is the inline binding's only");
  assert.strictEqual(leftover(el({ active: true })), "", "an open window has its own banner");
  assert.strictEqual(leftover(el({ last_valid: undefined })), "");
  assert.strictEqual(leftover(el({ last_valid: "0001-01-01T00:00:00Z" })), "", "the zero time is never");
  assert.strictEqual(leftover(undefined), "");
  const inline = { id: "s2", runtime: "box", aws: { label: "sandbox", account_id: "111122223333", role_arn: BASE, elevate: { role_arn: WRITE, max_minutes: 30 } } };
  assert.strictEqual(leftover(el({ name: undefined }), inline), "Credentials already issued stay valid until " + hhmm(iso(8)));
  assert.strictEqual(leftover(el(), inline), "", "a named elevation is not the inline binding's");
});

test("access row: a quick re-Elevate after a Drop shows the live window only, never the red leftover line beside it", () => {
  // The cached status still says the dropped window's credentials are valid (active:false, a future last_valid),
  // while the list entry already carries the new window: the row and the banner agree there is a window.
  const aws = status({ approvals: [{ ts: NOW - 3 * 60000, action: "dropped", name: "culipulse-prod" }],
    elevation: { active: false, name: "culipulse-prod", last_valid: iso(8) } });
  assert.strictEqual(model({ session: open(23), aws }).creds.rows[0].window, null);
  assert.strictEqual(model({ session: sess(), aws }).creds.rows[0].window.leftover, "Credentials already issued stay valid until " + hhmm(iso(8)),
    "the same status with the window closed still names them");
});

test("elevBanner: without a clock it reads the real one, never a silent null", () => {
  const live = sess({ aws_connections: [conn({ elevated_until: new Date(Date.now() + 23 * 60000).toISOString() })] });
  const b = elevBanner(live, null);
  assert.ok(b, "a window open now shows");
  assert.match(b.leftText, /^2[23] min left$/);
  assert.strictEqual(elevBanner(sess({ aws_connections: [conn({ elevated_until: new Date(Date.now() - 60000).toISOString() })] }), null), null);
});

test("access row: the leftover line is per connection: a window open on B does not hide A's issued credentials", () => {
  const a = conn({ name: "a", label: "a", prod: false });
  const b = conn({ name: "b", label: "b", prod: false, elevated_until: iso(23) });
  const aws = status({ connections: [], elevation: { active: false, name: "a", last_valid: iso(8) } });
  const rows = model({ session: sess({ aws_connections: [a, b] }), aws }).creds.rows;
  const ra = rows.find((r) => r.name === "a");
  const rb = rows.find((r) => r.name === "b");
  assert.strictEqual(ra.window.leftover, "Credentials already issued stay valid until " + hhmm(iso(8)), "true: they were issued on a, and a's window is over");
  assert.strictEqual(rb.window, null, "b has its own live window and says nothing");
  assert.strictEqual(rb.scope, "write (elevated)");
});

test("access row: after a Drop both lines can show, the leftover with it", () => {
  const ts = NOW - 2 * 60000;
  const aws = status({ approvals: [{ ts, action: "dropped", name: "culipulse-prod" }, granted({ ts: NOW - 20 * 60000 })],
    elevation: { active: false, name: "culipulse-prod", last_valid: iso(8) } });
  const r = model({ session: sess(), aws }).creds.rows[0];
  assert.deepStrictEqual({ ...r.window }, { ended: "Write access ended " + accEventTime(ts, NOW),
    leftover: "Credentials already issued stay valid until " + hhmm(iso(8)) });
  assert.deepStrictEqual(r.actions, ["elevate"], "a closed window offers Elevate again");
});

test("events: the elevated mint and the granted approval are tinted; Elevated reads yes/no, blank for approvals; the approval subject is \"granted 30 min on culipulse-prod\"", () => {
  const recent = [
    { provider: "", entry: "culipulse-prod", outcome: "minted", time: iso(-1), elevated: true },
    { provider: "", entry: "culipulse-prod", outcome: "minted", time: iso(-2), elevated: false },
    { provider: "github", subject: "culiops", outcome: "minted", time: iso(-3) },
    { provider: "aws", entry: "culipulse-prod", outcome: "denied_scope", time: iso(-4) },
  ];
  const static_recent = [{ provider: "static", subject: "sentry", outcome: "fetched", time: iso(-5) }];
  const approvals = [
    granted({ ts: NOW - 6 * 60000 }),
    granted({ ts: NOW - 7 * 60000, action: "extended", minutes: 15 }),
    { ts: NOW - 8 * 60000, action: "expired", name: "culipulse-prod" },
    { ts: NOW - 9 * 60000, action: "dropped", name: "culipulse-prod" },
    { ts: NOW - 10 * 60000, action: "ended", name: "culipulse-prod" },
    { ts: NOW - 11 * 60000, action: "refused", name: "culipulse-prod" },
    { ts: NOW - 12 * 60000, action: "sso_login_ok" },
  ];
  const ev = model({ session: sess({ tokens: [{ name: "sentry" }] }), aws: status({ recent, static_recent, approvals }) }).events;
  const by = (n) => ev[n];
  assert.deepStrictEqual([by(0).tint, by(0).elevatedText], [true, "yes"], "the elevated mint");
  assert.deepStrictEqual([by(1).tint, by(1).elevatedText], [false, "no"]);
  assert.deepStrictEqual([by(2).tint, by(2).elevatedText], [false, "no"], "github");
  assert.deepStrictEqual([by(3).tint, by(3).elevatedText], [false, "no"], "a refused mint");
  assert.deepStrictEqual([by(4).tint, by(4).elevatedText], [false, "no"], "a static token");
  const ap = ev.filter((e) => e.provider === "approval");
  assert.deepStrictEqual(ap.map((e) => e.tint), [true, true, false, false, false, false, false], "granted and extended only");
  assert.ok(ap.every((e) => e.elevatedText === ""), "approval rows leave Elevated blank");
  assert.strictEqual(ap[0].subject, "granted 30 min on culipulse-prod");
  assert.strictEqual(ap[0].detail, "rotate KMS key", "the reason stays a separate part");
  assert.strictEqual(ap[1].subject, "extended 15 min on culipulse-prod");
  assert.strictEqual(ap[2].subject, "expired on culipulse-prod");
  assert.strictEqual(ap[5].subject, "refused on culipulse-prod");
  assert.strictEqual(ap[6].subject, "sign-in ok", "no connection, no ' on '");
  assert.ok(ev.every((e) => typeof e.tint === "boolean"));
});

// --- grantFormState -----------------------------------------------------------

const form = (over) => Object.assign({ minutes: 30, reason: "restart worker", typed: "", prod: false, label: "", busy: false }, over);

test("grantFormState: a valid non-prod form needs no label", () => {
  assert.deepStrictEqual(grantFormState(form()), { valid: true, why: "" });
  assert.strictEqual(grantFormState(form({ typed: "whatever" })).valid, true);
});

test("grantFormState: PROD needs the label typed exactly, case-sensitive, untrimmed", () => {
  const p = (typed) => grantFormState(form({ prod: true, label: "culipulse-prod", typed }));
  assert.strictEqual(p("culipulse-prod").valid, true);
  assert.strictEqual(p("culipulse-pr").valid, false);
  assert.strictEqual(p("Culipulse-prod").valid, false);
  assert.strictEqual(p(" culipulse-prod").valid, false);
  assert.strictEqual(p("culipulse-prod ").valid, false);
  assert.strictEqual(p("").valid, false);
  assert.strictEqual(p("culipulse-pr").why, "label");
});

test("grantFormState: a reason is required and at most 200 characters", () => {
  assert.deepStrictEqual(grantFormState(form({ reason: "" })), { valid: false, why: "reason" });
  assert.strictEqual(grantFormState(form({ reason: "   " })).valid, false);
  assert.strictEqual(grantFormState(form({ reason: "x".repeat(200) })).valid, true);
  assert.deepStrictEqual(grantFormState(form({ reason: "x".repeat(201) })), { valid: false, why: "reason-long" });
  assert.strictEqual(grantFormState(form({ reason: undefined })).valid, false);
});

test("grantFormState: a request in flight blocks, and so does no window", () => {
  assert.deepStrictEqual(grantFormState(form({ busy: true })), { valid: false, why: "busy" });
  assert.strictEqual(grantFormState(form({ minutes: 0 })).valid, false);
  assert.strictEqual(grantFormState(form({ minutes: NaN })).valid, false);
  assert.strictEqual(grantFormState(undefined).valid, false);
});

test("accEventTime: the clock for today, the date and clock for an earlier day", () => {
  const { accEventTime } = require("../static/accessmodel.js");
  const now = new Date(2026, 9, 27, 15, 19).getTime();
  assert.strictEqual(accEventTime(new Date(2026, 9, 27, 14, 31).getTime(), now), "14:31");
  assert.strictEqual(accEventTime(new Date(2026, 9, 26, 9, 5).getTime(), now), "26 Oct 09:05");
  assert.strictEqual(accEventTime(NaN, now), "");
});

test("accesstab.js writes operator and server text with textContent only", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/accesstab.js"), "utf8");
  assert.doesNotMatch(src.replace(/\/\/.*$/gm, ""), /innerHTML|outerHTML|insertAdjacentHTML|document\.write/);
});

// --- the load path is total ---------------------------------------------------

test("accReadReply: 200 is the JSON, 204 is null, anything else or a bad body is undefined, never a throw", async () => {
  const { accReadReply } = require("../static/accessmodel.js");
  const res = (status, json) => ({ status, json: json || (async () => { throw new SyntaxError("Unexpected token"); }) });
  assert.deepStrictEqual(await accReadReply(res(200, async () => ({ a: 1 }))), { a: 1 });
  assert.strictEqual(await accReadReply(res(204)), null);
  assert.strictEqual(await accReadReply(res(500)), undefined);
  assert.strictEqual(await accReadReply(res(200)), undefined, "a 200 whose body is not JSON");
  assert.strictEqual(await accReadReply({ status: 200, json() { throw new Error("sync"); } }), undefined);
});

test("accLoadDone: a failed read ends the read, keeps the old data and marks the load failed", () => {
  const { accLoadDone } = require("../static/accessmodel.js");
  const prev = { aws: { stats: 1 }, egress: null, at: 1, inflight: true, loaded: true, failed: false };
  const bad = accLoadDone(prev, { ok: false }, 99);
  assert.deepStrictEqual(bad, { aws: { stats: 1 }, egress: null, at: 99, inflight: false, loaded: true, failed: true });
  const good = accLoadDone(bad, { ok: true, aws: null, egress: { egress: {} } }, 100);
  assert.deepStrictEqual([good.aws, good.inflight, good.loaded, good.failed], [null, false, true, false]);
  const first = accLoadDone({ inflight: true }, { ok: false }, 5);
  assert.deepStrictEqual([first.aws, first.inflight, first.loaded, first.failed], [null, false, false, true]);
});

// mountAccess is DOM-bound (no pure seam), so this pins the shape of its
// re-target branch: focus in the old session's grant panel is dropped and the
// whole view repaints for the new session, rather than waiting on typing().
test("accesstab.js: re-targeting to another session blurs the grant panel and force-repaints", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/accesstab.js"), "utf8");
  const i = src.indexOf("if (next && next !== sid) {");
  assert.ok(i > 0, "update() has a re-target branch");
  const branch = src.slice(i, src.indexOf("accPrune();", i));
  assert.match(branch, /\.blur\(\)/, "focus leaves the old grant panel");
  assert.match(branch, /paint\(true\)/, "the whole view repaints, past typing()");
  assert.match(branch, /return;/, "the soft paint(false) does not follow");
});

test("accessModel: an sso_direct row shows the mode in its base line, not the AssumeRole wording", () => {
  const conn = { name: "sbx", label: "sbx", account_id: "123456789012", role_arn: "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/AWSReservedSSO_RO_abc", mode: "sso_direct", hours: 4, base_access: "none_found" };
  const m = model({ session: sess({ aws_connections: [conn] }) });
  const row = m.creds.rows[0];
  assert.ok(row.base.endsWith("· SSO role directly"), row.base);
  assert.strictEqual(row.baseWarn, false);
  assert.doesNotMatch(JSON.stringify(row), /no broad writes found/);
});

test("accessModel: an sso_direct row without a role name shows the mode label, not an empty role", () => {
  const conn = { name: "sbx", label: "sbx", account_id: "123456789012", role_arn: "", mode: "sso_direct", region: "eu-west-1", hours: 4 };
  const row = model({ session: sess({ aws_connections: [conn] }) }).creds.rows[0];
  assert.strictEqual(row.sub, "account 123456789012 · SSO role directly · eu-west-1");
  assert.doesNotMatch(row.sub, /role\s+·/);
});

// D8 (#360): a bound Host session served by the broker gets the same Write access
// offer as a box; a Host session without bindings has no row to offer it on.
test("a broker-served Host session offers Elevate and the grant panel like a box", () => {
  const boxRow = model({ session: sess(), aws: status() }).creds.rows[0];
  const m = model({ session: sess({ runtime: "host", host_broker: true }), aws: status() });
  assert.strictEqual(m.containment.tier, "host");
  const r = m.creds.rows[0];
  assert.deepStrictEqual(r.actions, ["elevate"]);
  assert.ok(r.grant, "the grant panel is there");
  assert.deepStrictEqual(r.grant, boxRow.grant);
  const plain = model({ session: sess({ runtime: "host", aws_connections: undefined }), aws: null });
  assert.deepStrictEqual(plain.creds.rows, []);
});

// --- full access (#374) ---

const { AWS_FULL_ACCESS_TEXT } = require("../static/sessionrow.js");
const SSO_CONN = { name: "sbx", label: "sbx", account_id: "123456789012", role_arn: "", mode: "sso_direct", hours: 4, base_access: "writes" };

test("accessModel: a full-access connection has scope \"full access\" and a base line ending with the label", () => {
  const row = model({ session: sess({ aws_connections: [{ ...SSO_CONN, full_access: true }] }) }).creds.rows[0];
  assert.strictEqual(row.scope, "full access");
  assert.ok(row.base.endsWith(AWS_FULL_ACCESS_TEXT), row.base);
  assert.strictEqual(row.baseWarn, false, "no base-role-can-write warning beside the label");
  assert.doesNotMatch(row.base, /read-only gate passed|role can write/);
});

test("accessModel: sso_direct without full_access stays \"read\"", () => {
  const row = model({ session: sess({ aws_connections: [{ ...SSO_CONN, base_access: "none_found" }] }) }).creds.rows[0];
  assert.strictEqual(row.scope, "read");
  assert.doesNotMatch(row.base, /Full access/);
});

test("accessModel: a mint row with a full_access verdict carries it; others carry none", () => {
  const v = "not read-only: s3:Put*: not a read verb";
  const m = model({ session: sess(), aws: status({ recent: [
    { time: iso(-1), provider: "aws", entry: "sbx", outcome: "minted", full_access: v },
    { time: iso(-2), provider: "aws", entry: "sbx", outcome: "minted" }] }) });
  assert.deepStrictEqual(m.events.map((e) => e.fullAccess), [v, ""]);
});

test("containment.hostOwnLogin: the row for a Host session on this machine's login, null without a choice (#375)", () => {
  const row = (s) => model({ session: s, aws: null }).containment.hostOwnLogin;
  const c = row(sess({ runtime: "host", host_own_login: ["github", "aws"] }));
  assert.strictEqual(c.k + ": " + c.v, "Uses this machine's login: GitHub, AWS");
  assert.strictEqual(row(sess({ runtime: "host" })), null);
  assert.strictEqual(row(sess({ runtime: "box", host_own_login: ["github"] })), null);
});

// --- #388: the recently refused hosts under the Network cell ---------------------------------------------------------

const refusedOf = (denied_hosts, over) => model(Object.assign({
  session: sess({ agent: "aws-ops", egress: "allowlist" }),
  aws: status({ egress: { mode: "allowlist", allowed: 4, denied: 9, denied_hosts } }),
  meta: { box_runtime: "sysbox-runc", profile: { name: "aws-ops", editable: true, runtime: "box", aws_connections: ["prod-read"] } },
}, over)).containment.refused;
const dh = (host, count, allowable) => ({ host, count, last: 1700000000, allowable });

test("refused hosts: none on the wire, none in the model; the network object itself is unchanged", () => {
  assert.strictEqual(refusedOf(undefined), null);
  assert.strictEqual(refusedOf([]), null);
  assert.strictEqual(refusedOf("example.org"), null, "an odd shape is no list");
  const m = model({ session: sess({ egress: "allowlist" }), aws: status({ egress: { mode: "allowlist", allowed: 1, denied: 2, denied_hosts: [dh("a.example.org", 2, true)] } }) });
  assert.deepStrictEqual(m.containment.network, { mode: "allowlist", allowed: 1, denied: 2 });
});

test("refused hosts: at most five, in the order sent, host text and count; Allow only for an allowable host of a box profile with a binding", () => {
  const r = refusedOf([dh("a.example.org", 2, true), dh("93.184.216.34", 1, false), dh("c.example.org", 1, true), dh("d.example.org", 1, true),
    dh("e.example.org", 1, true), dh("f.example.org", 1, true)]);
  assert.deepStrictEqual(r.items.map((i) => [i.host, i.count, i.allow]), [
    ["a.example.org", 2, true], ["93.184.216.34", 1, false], ["c.example.org", 1, true], ["d.example.org", 1, true], ["e.example.org", 1, true],
  ]);
  assert.strictEqual(r.profile, "aws-ops");
  assert.strictEqual(r.canAllow, true);
  assert.strictEqual(r.noAllowNote, "");
});

test("refused hosts: the profile's tier and binding decide Allow; without one the hosts show and one muted line says why", () => {
  const NOTE = "Allowing a website needs a project with credentials.";
  const hosts = [dh("a.example.org", 1, true)];
  for (const profile of [
    null, undefined,
    { name: "aws-ops", runtime: "host", aws_connections: ["prod-read"] },
    { name: "aws-ops", runtime: "box" },
    { name: "aws-ops", runtime: "box", aws_connections: [] , tokens: [] },
  ]) {
    const r = refusedOf(hosts, { meta: { profile } });
    assert.strictEqual(r.canAllow, false, JSON.stringify(profile));
    assert.deepStrictEqual(r.items.map((i) => [i.host, i.allow]), [["a.example.org", false]]);
    assert.strictEqual(r.noAllowNote, NOTE);
  }
  for (const profile of [
    { name: "aws-ops", runtime: "box", tokens: ["t"] },
    { name: "aws-ops", runtime: "box", github_owners: ["culiops"] },
    { name: "aws-ops", aws_inline: { label: "x" } },
    { name: "aws-ops", runtime: "box", editable: true, aws_connections: ["c"] },
  ]) assert.strictEqual(refusedOf(hosts, { meta: { profile } }).canAllow, true, JSON.stringify(profile));
  // No allowable host: nothing to allow, so no line either.
  assert.strictEqual(refusedOf([dh("93.184.216.34", 1, false)], { meta: { profile: null } }).noAllowNote, "");
});

test("refused hosts: shared file hosts are marked; the others are not", () => {
  const r = refusedOf([dh("acct.blob.core.windows.net", 1, true), dh("storage.googleapis.com", 1, true), dh("b.storage.googleapis.com", 1, true),
    dh("api.example.org", 1, true), dh("blob.core.windows.net", 1, true)]);
  assert.deepStrictEqual(r.items.map((i) => i.shared), [true, true, true, false, false]);
  assert.strictEqual(accSharedHost("a.b.blob.core.windows.net"), true);
  assert.strictEqual(accSharedHost("storage.googleapis.com"), true);
  assert.strictEqual(accSharedHost("blob.core.windows.net"), false, "*. needs a label in front");
  assert.strictEqual(accSharedHost("evilstorage.googleapis.com"), false);
  assert.strictEqual(accSharedHost("STORAGE.googleapis.com"), false, "the proxy sends lower case");
});

test("refused hosts: the confirm sentence is exact, the shared-host line only for a shared file host", () => {
  assert.deepStrictEqual(accAllowText("example.org", "aws-ops"), {
    question: "Allow example.org for every session of aws-ops? From its next connection the agent can send and receive anything there. CuliBox does not see what it sends.",
    shared: "",
    open: "Open aws-ops with example.org filled in",
    back: "", // a left-out MCP server adds its own sentence (#409)
  });
  assert.strictEqual(accAllowText("storage.googleapis.com", "p").shared, "This host stores files for anyone: allowing it lets the agent upload data there.");
});

test("refused hosts: hostile text stays text, and a session with no egress reply has none", () => {
  const r = refusedOf([dh("<img src=x onerror=alert(1)>", 1, false), { host: 7 }, null, { host: "", count: 1 }]);
  assert.deepStrictEqual(r.items.map((i) => i.host), ["<img src=x onerror=alert(1)>"]);
  assert.strictEqual(model({ session: sess(), aws: null }).containment.refused, null);
});

test("refused hosts: a profile from config.json that does qualify is not told it lacks a binding; it is told where to add the host", () => {
  const hosts = [dh("a.example.org", 1, true)];
  const r = refusedOf(hosts, { meta: { profile: { name: "aws-ops", editable: false, source: "config", runtime: "box", tokens: ["t"] } } });
  assert.strictEqual(r.canAllow, false);
  assert.deepStrictEqual(r.items.map((i) => i.allow), [false]);
  assert.strictEqual(r.noAllowNote, "aws-ops is set in config.json: add the host to its egress_allow there.");
  // One that does not qualify keeps the general line, whoever defines it.
  const bare = refusedOf(hosts, { meta: { profile: { name: "aws-ops", editable: false, runtime: "box" } } });
  assert.strictEqual(bare.noAllowNote, "Allowing a website needs a project with credentials.");
  // The Desk built-in is editable: it gets Allow like any other.
  assert.strictEqual(refusedOf(hosts, { meta: { profile: { name: "aws-ops", editable: true, source: "builtin", runtime: "box", tokens: ["t"] } } }).canAllow, true);
});

test("refused hosts: a host the profile's egress_allow already covers is marked listed and gets no Allow", () => {
  const prof = { name: "aws-ops", editable: true, runtime: "box", tokens: ["t"], egress_allow: ["a.example.org", "*.cdn.example.net"] };
  const r = refusedOf([dh("a.example.org", 1, true), dh("img.cdn.example.net", 1, true), dh("x.y.cdn.example.net", 1, true), dh("cdn.example.net", 1, true), dh("b.example.org", 1, true)],
    { meta: { profile: prof } });
  assert.deepStrictEqual(r.items.map((i) => [i.host, i.listed, i.allow]), [
    ["a.example.org", true, false], ["img.cdn.example.net", true, false], ["x.y.cdn.example.net", true, false], ["cdn.example.net", false, true], ["b.example.org", false, true],
  ]);
  assert.strictEqual(r.noAllowNote, "");
  // Listed hosts do not earn the "needs a binding" line either.
  const none = refusedOf([dh("a.example.org", 1, true)], { meta: { profile: { name: "p", runtime: "host", egress_allow: ["a.example.org"] } } });
  assert.strictEqual(none.noAllowNote, "");
});

// ---- #409: the remote MCP servers a box left out ------------------------------------------------------------------

const MCP_ITEMS = () => [
  { name: "kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
  { name: "pl", host: "mcp.plain.example.org", port: 80, code: "http" },
  { name: "pt", host: "h.example.com", port: 8443, code: "port" },
  { name: "ip", host: "10.0.0.5", port: 443, code: "local" },
  { name: "bu", code: "bad_url" },
];
const MCP_PROJECT = (over) => Object.assign({ name: "work", aws_connections: ["staging-read"], editable: true, egress_allow: [] }, over);

test("mcpLeftOutLines: one line per code, words verbatim", () => {
  const m = mcpLeftOutLines(MCP_ITEMS(), MCP_PROJECT(), "work");
  assert.deepStrictEqual(m.lines.map((l) => l.text), [
    "kb \u2014 mcp.example-kb.com is not allowed",
    "pl \u2014 uses http; a box connects over https only",
    "pt \u2014 h.example.com uses port 8443; a box connects on port 443 only",
    "ip \u2014 10.0.0.5 is a local or IP address; a box cannot reach it",
    "bu \u2014 its url is not valid",
  ]);
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [true, false, false, false, false]);
  assert.deepStrictEqual(m.lines.map((l) => l.code), ["not_allowed", "http", "port", "local", "bad_url"]);
  assert.strictEqual(m.lines[0].host, "mcp.example-kb.com");
  assert.strictEqual(m.lines[0].name, "kb");
  assert.strictEqual(m.lines[0].shared, false);
  assert.strictEqual(m.note, "");
});

test("mcpLeftOutLines: a running session's plugin server drop is named <plugin>/<server>, as New session names it (M4); Allow stays", () => {
  const items = [
    { kind: "mcp", name: "plugin_acme_feed", entry: "acme", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
    { kind: "mcp", name: "plugin_acme_local", entry: "acme", code: "image" },
    { kind: "mcp", name: "plugin_x_y", entry: "other", host: "h.example.com", port: 80, code: "http" }, // the prefix is not this entry's: not a plugin server
    { kind: "mcp", name: "kb", entry: "kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
  ];
  const m = mcpLeftOutLines(items, MCP_PROJECT(), "work");
  assert.deepStrictEqual(m.lines.map((l) => l.text), [
    "acme/feed \u2014 mcp.example-kb.com is not allowed",
    "acme/local \u2014 not available in this box",
    "plugin_x_y \u2014 uses http; a box connects over https only",
    "kb \u2014 mcp.example-kb.com is not allowed",
  ]);
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [true, false, false, true]);
  assert.deepStrictEqual(m.lines.map((l) => l.entry), ["acme", "acme", "other", "kb"]);
  // The same text as the New session preview gives the same server (pluginLeftOutItems), once through each path.
  const { pluginLeftOutItems } = require("../static/accessmodel.js");
  const pre = mcpLeftOutLines(pluginLeftOutItems([{ kind: "mcp", plugin: true, name: "plugin_acme_feed", entry: "acme", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true }]), MCP_PROJECT(), "work");
  assert.strictEqual(pre.lines[0].text, m.lines[0].text);
});

test("accPluginServer: only the plugin's own composed name is renamed; a Library MCP drop named <entry> or <entry>-<token> never is (M4)", () => {
  const { accPluginServer } = require("../static/accessmodel.js");
  assert.strictEqual(accPluginServer({ name: "plugin_acme_feed", entry: "acme" }), "acme/feed");
  for (const d of [
    { name: "sentry", entry: "sentry" }, { name: "sentry-prod", entry: "sentry" }, { name: "plugin_acme_feed" }, { name: "plugin_acme_feed", entry: "" },
    { name: "plugin_acme_feed", entry: "other" }, { name: "plugin_acme_", entry: "acme" }, { name: "plugin_x_y", entry: "plugin" }, null, { name: 3, entry: "a" },
  ]) assert.strictEqual(accPluginServer(d), "", JSON.stringify(d));
});

test("mcpLeftOutLines: listed host reads allowed now", () => {
  const m = mcpLeftOutLines(MCP_ITEMS().slice(0, 1), MCP_PROJECT({ egress_allow: ["*.example-kb.com"] }), "work");
  assert.strictEqual(m.lines[0].text, "kb \u2014 mcp.example-kb.com is allowed now; back in the next session");
  assert.strictEqual(m.lines[0].allow, false);
  assert.strictEqual(m.lines[0].listed, true);
  assert.strictEqual(m.note, "", "a listed host needs no note");
});

test("mcpLeftOutLines: notes", () => {
  const kb = MCP_ITEMS().slice(0, 1);
  assert.strictEqual(mcpLeftOutLines(kb, MCP_PROJECT({ editable: false }), "work").note, "work is set in config.json: add the host to its egress_allow there.");
  assert.strictEqual(mcpLeftOutLines(kb, MCP_PROJECT({ editable: false }), "work").lines[0].allow, false);
  const bare = mcpLeftOutLines(kb, { name: "work", editable: true }, "work");
  assert.strictEqual(bare.note, "Allowing a website needs a project with credentials.");
  assert.strictEqual(bare.lines[0].allow, false);
  const no = mcpLeftOutLines([{ name: "kb", host: "mcp.example-kb.com", code: "not_allowed", allowable: false }], MCP_PROJECT(), "work");
  assert.strictEqual(no.lines[0].allow, false);
  assert.strictEqual(no.note, "", "not allowable: no button and no note");
  assert.strictEqual(mcpLeftOutLines(MCP_ITEMS().slice(1), { name: "work" }, "work").note, "", "an unfixable reason needs no note");
});

test("mcpLeftOutLines: a session whose project is gone (no list entry) gets its lines with no note and no Allow (#409)", () => {
  for (const gone of [null, undefined]) {
    const m = mcpLeftOutLines(MCP_ITEMS(), gone, "work");
    assert.ok(m && m.lines.length === MCP_ITEMS().length, "the lines still say what was left out");
    assert.strictEqual(m.note, "", "not \"needs a project with credentials\": there is no project to fix");
    assert.ok(m.lines.every((l) => l.allow === false), "no Allow: there is no project to open");
    assert.strictEqual(m.lines[0].text, "kb \u2014 mcp.example-kb.com is not allowed");
  }
});

test("mcpLeftOutLines: a shared file host is marked, other drops are ignored, hostile text stays text", () => {
  const shared = mcpLeftOutLines([{ name: "s", host: "acct.blob.core.windows.net", code: "not_allowed", allowable: true }], MCP_PROJECT(), "work");
  assert.strictEqual(shared.lines[0].shared, true);
  assert.strictEqual(mcpLeftOutLines([{ kind: "mcp", name: "x", reason: "command does not exist inside the box image" }, { kind: "settings", name: "y", reason: "r", code: "x" }], MCP_PROJECT(), "work"), null);
  assert.strictEqual(mcpLeftOutLines(undefined, MCP_PROJECT(), "work"), null);
  assert.strictEqual(mcpLeftOutLines([], MCP_PROJECT(), "work"), null);
  const mixed = mcpLeftOutLines([{ kind: "mcp", name: "kb", host: "mcp.example-kb.com", code: "not_allowed", allowable: true, reason: "r" }, { kind: "mcp", name: "z", reason: "stdio" }], MCP_PROJECT(), "work");
  assert.deepStrictEqual(mixed.lines.map((l) => l.name), ["kb"], "a drop row with a code counts; one without stays the old text's");
});

test("mcpLeftOutWord and the confirm's own sentence", () => {
  assert.strictEqual(mcpLeftOutWord(1), "1 MCP server left out");
  assert.strictEqual(mcpLeftOutWord(3), "3 MCP servers left out");
  assert.strictEqual(accAllowText("mcp.example-kb.com", "work", "kb").back, "kb comes back in the next session.");
  assert.strictEqual(accAllowText("mcp.example-kb.com", "work").back, "");
  assert.strictEqual(accAllowText("mcp.example-kb.com", "work", "kb").question, accAllowText("mcp.example-kb.com", "work").question);
  assert.strictEqual(typeof accQualifies, "function");
  assert.strictEqual(typeof accListed, "function");
});

test("accessModel: a box session's coded MCP drops are lines and the old text keeps the rest; a host session has none", () => {
  const drops = [{ kind: "mcp", name: "kb", reason: "x", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
    { kind: "mcp", name: "local-stdio", reason: "command does not exist inside the box image" }];
  const m = accessModel({ session: sess({ agent: "work", bundle_drops: drops }), meta: { profile: MCP_PROJECT() }, nowMs: NOW });
  assert.strictEqual(m.containment.mcp.lines.length, 1);
  assert.strictEqual(m.containment.mcp.lines[0].allow, true);
  assert.strictEqual(m.containment.dropped.v, "local-stdio \u2014 command does not exist inside the box image", "the coded row is not in the old text");
  const only = accessModel({ session: sess({ agent: "work", bundle_drops: drops.slice(0, 1) }), meta: { profile: MCP_PROJECT() }, nowMs: NOW });
  assert.strictEqual(only.containment.dropped, null);
  const host = accessModel({ session: sess({ agent: "work", runtime: "host", bundle_drops: drops }), meta: { profile: MCP_PROJECT() }, nowMs: NOW });
  assert.strictEqual(host.containment.mcp, null);
});

test("mcpLeftOutLines (#409): a project saved as Host that holds a credential gets Allow, no note; config.json and no-credential notes stay", () => {
  const kb = MCP_ITEMS().slice(0, 1);
  const hostSaved = MCP_PROJECT({ runtime: "host" });
  const m = mcpLeftOutLines(kb, hostSaved, "work");
  assert.strictEqual(m.lines[0].allow, true);
  assert.strictEqual(m.note, "");
  assert.strictEqual(accQualifies(hostSaved), false, "accQualifies (#388) is unchanged: it still refuses a Host project");
  assert.strictEqual(accHoldsCredentials(hostSaved), true);
  for (const own of [{ aws_inline: { label: "x" } }, { github_owners: ["o"] }, { tokens: ["t"] }]) {
    assert.strictEqual(accHoldsCredentials({ name: "w", ...own }), true);
  }
  assert.strictEqual(accHoldsCredentials({ name: "w", aws_connections: [] }), false);
  assert.strictEqual(accHoldsCredentials(null), false);
  assert.strictEqual(mcpLeftOutLines(kb, { ...hostSaved, editable: false }, "work").note, "work is set in config.json: add the host to its egress_allow there.");
  assert.strictEqual(mcpLeftOutLines(kb, { name: "work", runtime: "host" }, "work").note, "Allowing a website needs a project with credentials.");
});

test("mcpLeftOutLines (#409): a code this page does not know reads not available in this box, never the bad url sentence", () => {
  const m = mcpLeftOutLines([{ name: "x", host: "h.example.com", code: "newer_code" }, { name: "bu", code: "bad_url" }], MCP_PROJECT(), "work");
  assert.strictEqual(m.lines[0].text, "x \u2014 not available in this box");
  assert.strictEqual(m.lines[0].allow, false);
  assert.strictEqual(m.lines[1].text, "bu \u2014 its url is not valid");
});

test("accQualifies is accHoldsCredentials plus its runtime test: the credential field list lives once (#388, #409)", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/accessmodel.js"), "utf8");
  const body = src.slice(src.indexOf("function accQualifies("), src.indexOf("\n}\n", src.indexOf("function accQualifies(")));
  assert.match(body, /accHoldsCredentials\(p\)/, "accQualifies asks accHoldsCredentials");
  assert.doesNotMatch(body, /aws_connections|github_owners|tokens|aws_inline/, "and does not list the fields again");
  const cases = [null, undefined, "x", {}, { runtime: "host", tokens: ["t"] }, { runtime: "box", tokens: ["t"] }, { tokens: [] },
    { aws_connections: ["a"] }, { aws_inline: true }, { github_owners: ["o"] }, { runtime: "host" }, { runtime: "box", aws_connections: [] }];
  for (const p of cases) {
    const want = !!p && typeof p === "object" && p.runtime !== "host" && accHoldsCredentials(p);
    assert.strictEqual(accQualifies(p), want, JSON.stringify(p));
  }
});

test("mcpLeftOutLines (#448): a token_stale left-out names the server and has Choose tokens", () => {
  const m = mcpLeftOutLines([
    { kind: "mcp", name: "sentry-staging", entry: "sentry", code: "token_stale", provider: "Sentry" },
    { kind: "mcp", name: "kb-bearer", entry: "kb-bearer", code: "token_stale", host: "mcp.kb.example.com" },
  ], MCP_PROJECT(), "work");
  assert.deepStrictEqual(m.lines.map((l) => l.text), [
    "sentry-staging — a chosen token is no longer in this project",
    "kb-bearer — a chosen token is no longer in this project",
  ]);
  assert.deepStrictEqual(m.lines.map((l) => l.chooseTokens), ["Choose tokens", "Choose tokens"], "the action is Choose tokens");
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [false, false], "never an Allow for a token");
  assert.deepStrictEqual(m.lines.map((l) => l.entry), ["sentry", "kb-bearer"]);
  // A stale token and a choice to make have the action; nothing else here does.
  const others = mcpLeftOutLines([{ name: "a", code: "token_choice", provider: "Sentry" }, { name: "b", code: "image" }, { name: "c", code: "credential" }], MCP_PROJECT(), "work");
  assert.deepStrictEqual(others.lines.map((l) => l.chooseTokens), ["Choose tokens", "", ""]);
});

test("mcpLeftOutLines (#448): a token_choice left-out, stdio or remote, has Choose tokens and never an Allow", () => {
  const m = mcpLeftOutLines([
    { kind: "mcp", name: "sentry", entry: "sentry", code: "token_choice", provider: "Sentry" },
    { kind: "mcp", name: "kb-bearer", entry: "kb-bearer", code: "token_choice", host: "mcp.kb.example.com", allowable: true },
  ], MCP_PROJECT(), "work");
  assert.deepStrictEqual(m.lines.map((l) => l.chooseTokens), ["Choose tokens", "Choose tokens"]);
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [false, false]);
});

test("mcpLineText (#448): a remote server past the session's pipe cap names the cap; no Allow, no Choose tokens", () => {
  assert.strictEqual(ACC_PIPE_CAP, 16);
  assert.strictEqual(ACC_PIPE_CAP_LINE, "more than 16 remote servers in one session");
  assert.strictEqual(mcpLineText({ name: "kb3-t5", host: "", code: "pipe_cap" }, false), "kb3-t5 — more than 16 remote servers in one session");
  const m = mcpLeftOutLines([{ kind: "mcp", name: "kb3-t5", entry: "kb3", code: "pipe_cap" }], MCP_PROJECT(), "work");
  assert.deepStrictEqual([m.lines[0].text, m.lines[0].allow, m.lines[0].chooseTokens, m.lines[0].entry], ["kb3-t5 — more than 16 remote servers in one session", false, "", "kb3"]);
});

test("mcpLineText (#448): the choose line is plural, and a bearer entry's names the host when the row has it", () => {
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "token_choice", provider: "Sentry" }, false), "sentry — choose which Sentry tokens it uses");
  assert.strictEqual(mcpLineText({ name: "kb", host: "mcp.kb.example.com", code: "token_choice" }, false), "kb — choose which tokens for mcp.kb.example.com it uses");
  assert.strictEqual(mcpLineText({ name: "kb", host: "", code: "token_choice" }, false), "kb — choose which tokens it uses");
  assert.strictEqual(mcpLineText({ name: "sentry-prod", host: "", code: "name_clash" }, false), "sentry-prod — another library server has this name");
  assert.strictEqual(mcpLineText({ name: "sentry-a-very-long-token-name", host: "", code: "name_too_long" }, false), "sentry-a-very-long-token-name — name too long, rename the token");
});

test("mcpLineText / mcpLeftOutLines (#460): a token_kind left-out is worded by the entry's own reason; no Choose tokens, no Allow", () => {
  const reason = "mcp-atlassian cannot read Confluence with a scoped token; use the CLI: agentbox-env <token> -- curl …";
  assert.strictEqual(mcpLineText({ name: "atlassian", host: "", code: "token_kind", provider: "Atlassian", reason }, false), "atlassian \u2014 " + reason);
  assert.strictEqual(mcpLineText({ name: "atlassian", host: "", code: "token_kind", provider: "Atlassian" }, false), "atlassian \u2014 its token is of a kind this server cannot use", "a server that sends no reason");
  const m = mcpLeftOutLines([{ kind: "mcp", name: "atlassian", entry: "atlassian", code: "token_kind", provider: "Atlassian", reason, allowable: true }], MCP_PROJECT(), "work");
  assert.deepStrictEqual(m.lines.map((l) => l.text), ["atlassian \u2014 " + reason]);
  assert.deepStrictEqual(m.lines.map((l) => [l.chooseTokens, l.allow]), [["", false]]);
  const { dropsRow } = require("../static/steerrail.js");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "mcp", name: "atlassian", code: "token_kind", provider: "Atlassian", reason }] }).v, "atlassian \u2014 " + reason, "the session's start note");
});

// ---- #485: Library skills on Host ------------------------------------------------------------------------------------------
test("#485: the words of each code a Library entry is left out with", () => {
  const say = (code, reason) => mcpLineText({ name: "pf", code, reason });
  assert.strictEqual(say("copy_changed"), "pf \u2014 its stored copy changed. Remove it and add it again");
  assert.strictEqual(say("acts_alone", "an inline command"), "pf \u2014 it can run commands without the agent deciding to (an inline command). Start in a box to use it");
  assert.strictEqual(say("acts_alone"), "pf \u2014 it can run commands without the agent deciding to. Start in a box to use it");
  assert.strictEqual(say("needs_box"), "pf \u2014 works in box sessions only");
  assert.strictEqual(say("agent_no_skills"), "pf \u2014 this agent cannot take Library skills");
  assert.strictEqual(say("turned_off", "your settings.json"), "pf \u2014 turned off in your settings.json");
  assert.strictEqual(say("turned_off"), "pf \u2014 turned off in the agent's settings");
  assert.strictEqual(say("copy_failed"), "pf \u2014 CuliBox could not make its copy. Try again; the log has the cause");
  assert.strictEqual(say("something_new", "its own words"), "pf \u2014 its own words");
});

const HOST_DROPS = [
  { kind: "skill", name: "x", entry: "x", code: "acts_alone", reason: "allowed-tools" },
  { kind: "skill", name: "y", entry: "y", code: "needs_box" },
  { kind: "mcp", name: "grafana", entry: "grafana", code: "needs_box" },
  { kind: "tool", name: "grafana", entry: "grafana", code: "needs_box" },
];

test("#485: a Host session's Library is its call names, then what was left out; box-only names are one line, each once", () => {
  const s = sess({ agent: "work", runtime: "host", library_skills: [{ name: "pdf", call: "/lib-x:pdf" }, { name: "docx" }, null], bundle_drops: HOST_DROPS });
  const c = accessModel({ session: s, nowMs: NOW }).containment;
  assert.deepStrictEqual(c.library.skills, ["/lib-x:pdf", "docx"]);
  assert.deepStrictEqual(c.library.lines.map((l) => l.text), [
    "x \u2014 it can run commands without the agent deciding to (allowed-tools). Start in a box to use it",
    "Box sessions only: y, grafana",
  ]);
  assert.strictEqual(c.dropped, null, "a Library drop is not said a second time as the box's");
});

test("#485: a Host session's other drops keep their old row; with no Library it has none", () => {
  const other = { kind: "mcp", name: "local-stdio", reason: "command x was not found on this session's PATH" };
  const c = accessModel({ session: sess({ agent: "work", runtime: "host", bundle_drops: [other].concat(HOST_DROPS.slice(0, 1)) }), nowMs: NOW }).containment;
  assert.strictEqual(c.dropped.v, "local-stdio \u2014 command x was not found on this session's PATH");
  assert.strictEqual(c.library.lines.length, 1);
  const none = accessModel({ session: sess({ agent: "work", runtime: "host", bundle_drops: [other] }), nowMs: NOW }).containment;
  assert.strictEqual(none.library, null);
});

test("#485: a box session has no Library row of its own", () => {
  const s = sess({ agent: "work", library_skills: [{ name: "pdf", call: "/lib-x:pdf" }], bundle_drops: [{ kind: "skill", name: "pf", entry: "pf", code: "not_in_library" }] });
  const c = accessModel({ session: s, nowMs: NOW }).containment;
  assert.strictEqual(c.library, null);
  assert.strictEqual(c.dropped.v, "pf \u2014 is not in the library");
});
