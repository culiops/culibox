"use strict";
// profileview.js: the project page's read view as data (#414 spec §8: Folder, Access, Claude login, More settings), made from
// the sections today's editors draw (pfvDetailView: workspace, agent, cloud, reachable, network, advanced). Pure: every wording
// of Cloud, Also reachable and Network comes from reachModel, and the rest is the approved mockup's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { pfvReadView, pfvDetailView, pfvStaysHost, pfvWebsitesLine, pfvLoginLine, pfvMoreSummary, pfvAdvancedCount, pfvAdvancedItems, pfvUnavailable } = require("../static/profileview.js");
const { reachModel } = require("../static/spawnpreview.js");
const { notHomeLabel, notHomeTitle } = require("../static/workhome.js");

// The BRIEF's aws-ops profile, as the list view (ProfileView) and the stored profile carry it.
const awsOpsView = {
  name: "aws-ops", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true,
  default_cwd: "/home/you/work/payments-api",
  aws_connections: ["prod-read", "staging-read"],
  github_owners: ["culiops"],
  github_repos: [{ owner: "culiops", repos: ["payments-api"] }],
  github_permissions: { contents: "read", pull_requests: "read", issues: "read", metadata: "read" },
  tokens: ["grafana-prod", "sentry-staging"],
  context_paths: ["/home/you/other-repo/docs"],
  egress_allow: ["api.example.com", "*.example.org"],
  network: "allowlist",
};
const awsOpsDoc = {
  name: "aws-ops", bin: "claude", runtime: "box", default_cwd: "/home/you/work/payments-api",
  options: { model: "claude-opus-5-5", effort: "high" },
  aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod", "sentry-staging"],
  context_paths: ["/home/you/other-repo/docs"], egress_allow: ["api.example.com", "*.example.org"], rev: "r1",
};
const meta = {
  aws_connections: [
    { name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" },
    { name: "staging-read", prod: false, write_capable: false, account_id: "111111111111", region: "eu-west-1" },
  ],
  static_tokens: [
    { name: "grafana-prod", prod: true, description: "Grafana service account", env: ["GRAFANA_SERVICE_ACCOUNT_TOKEN"], hosts: [{ host: "grafana.acme.example.com", port: 443 }] },
    { name: "sentry-staging", description: "", env: ["SENTRY_ACCESS_TOKEN"], hosts: [{ host: "sentry.io", port: 443 }] },
  ],
};
const creds = { store: { initialized: true, locked: false, platform: "linux" }, aws: [{ name: "prod-read", prod: true, elevate: { max_minutes: 30 } }, { name: "staging-read" }] };
const defs = [
  { key: "model", label: "Model", type: "enum", choices: ["claude-opus-5-5"] },
  { key: "effort", label: "Effort", type: "enum", choices: ["low", "high"] },
  { key: "dangerously", label: "Skip permission checks", type: "bool" },
];
const awsIn = (over) => Object.assign({ view: awsOpsView, doc: awsOpsDoc, meta, creds, boxRuntime: "runc", boxUnavailableReason: "", bundleImports: true, defs }, over);
const byId = (v, id) => v.blocks.find((b) => b.id === id);
const ids = (v) => v.blocks.map((b) => b.id);
const pickRow = (r) => ({ kind: r.kind, name: r.name, sub: r.sub, scope: r.scope });

const hostView = { name: "runbook-host", editable: true, source: "runtime", runtime: "host", bin: "claude", claude: true, default_cwd: "/home/you/runbooks" };
const hostDoc = { name: "runbook-host", bin: "claude", runtime: "host", default_cwd: "/home/you/runbooks", rev: "r2" };
const hostIn = (over) => Object.assign({ view: hostView, doc: hostDoc, meta, creds, boxRuntime: "runc", bundleImports: true, defs }, over);

// The spec's fixtures (#414 spec §8, mock-D4): `work`, a private copy holding credentials and websites; a plain project.
const WORK_INPUTS = {
  view: {
    name: "work", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, account: "claude-box",
    default_cwd: "/home/you/box-clones/work", clone_of: "/home/you/code/work", auto_return: true, network: "allowlist",
    aws_connections: ["staging-read"], tokens: ["grafana-prod"], egress_allow: ["storage.googleapis.com", "registry.example-corp.io"],
    context_paths: ["/home/you/code/shared-docs"], host_guardrail: ["AWS connection staging-read", "token grafana-prod"],
  },
  doc: {
    name: "work", bin: "claude", runtime: "box", account: "claude-box", default_cwd: "/home/you/box-clones/work", clone_of: "/home/you/code/work",
    aws_connections: ["staging-read"], tokens: ["grafana-prod"], egress_allow: ["storage.googleapis.com", "registry.example-corp.io"],
    context_paths: ["/home/you/code/shared-docs"],
  },
  meta, creds, boxRuntime: "runc", bundleImports: true, defs, replies: true,
  accounts: [{ name: "claude-box", login_state: "token", inherit_personal: true }],
  git: { repo: "/home/you/code/work", worktree: false, inside: false },
};

// shortPath reads the page's window.HOME_DIR: the tests that read a folder as the page shows it set it, and put it back.
function withHome(fn) {
  const had = Object.prototype.hasOwnProperty.call(globalThis, "window");
  const was = globalThis.window;
  globalThis.window = { HOME_DIR: "/home/you" };
  try { return fn(); } finally { if (had) globalThis.window = was; else delete globalThis.window; }
}

test("four blocks and a private copy's Came home row, no Applies tags, no Can reach, no Host-instead disclosure", () => withHome(() => {
  const rv = pfvReadView(WORK_INPUTS);
  assert.deepStrictEqual(rv.blocks.map((b) => b.id), ["folder", "came", "access", "login", "more"]);
  assert.deepStrictEqual(rv.blocks.map((b) => b.label), ["Folder", "Came home", "Access", "Claude login", "More settings"]);
  assert.ok(!JSON.stringify(rv).match(/Applies to|Can reach|If you start it on Host instead|This agent will be able to/));
  assert.ok(rv.blocks.every((b) => !("applies" in b) && !b.hostAlt && !b.switchToBox));
  assert.deepStrictEqual(rv.header, { name: "work", folder: "~/code/work", tier: "box", readOnly: false, source: "runtime" });
  assert.strictEqual(rv.came, true, "a private copy: the page has a Came home row");
  assert.strictEqual(pfvReadView(awsIn()).came, false);
  assert.ok(!byId(pfvReadView(awsIn()), "came"));
  assert.deepStrictEqual(rv.blocks.filter((b) => b.edit !== true).map((b) => b.id), ["came"], "it has nothing to edit");
  assert.strictEqual(rv.note, "");
}));

test("Folder block: '<folder> · git repo' and 'New session opens on: Box · clone (automatic)'", () => withHome(() => {
  const folder = byId(pfvReadView(WORK_INPUTS), "folder");
  assert.deepStrictEqual(folder.lines, ["~/code/work · git repo", "New session opens on: Box · clone (automatic)"]);
  assert.ok(!folder.tone);
  // The folder check has not answered (or the folder is not git): no "git repo"; a private copy still opens on its copy.
  assert.deepStrictEqual(byId(pfvReadView({ ...WORK_INPUTS, git: null }), "folder").lines, ["~/code/work", "New session opens on: Box · clone (automatic)"]);
  // A plain project: its folder, in place, or the copy once the check says it is a git repo; Host for a Host project.
  assert.deepStrictEqual(byId(pfvReadView(awsIn()), "folder").lines, ["~/work/payments-api", "New session opens on: Box · in place (automatic)"]);
  assert.deepStrictEqual(byId(pfvReadView(awsIn({ git: { repo: "/home/you/work/payments-api" } })), "folder").lines, ["~/work/payments-api · git repo", "New session opens on: Box · clone (automatic)"]);
  assert.deepStrictEqual(byId(pfvReadView(hostIn()), "folder").lines, ["~/runbooks", "New session opens on: Host"]);
  // Private copies off on this instance: a git folder has no card (tierModel's rule); no git is in place.
  assert.strictEqual(byId(pfvReadView(awsIn({ git: { repo: "/home/you/work/payments-api" }, cloneUnavailable: "clone mode is off" })), "folder").lines[1],
    "New session opens on: no card (a git repo boxes as a private copy, which is not available here)");
  assert.strictEqual(byId(pfvReadView(awsIn({ cloneUnavailable: "clone mode is off" })), "folder").lines[1], "New session opens on: Box · in place (automatic)");
  // A template has no folder of its own.
  assert.strictEqual(byId(pfvReadView(hostIn({ view: { ...hostView, default_cwd: undefined }, doc: { name: "runbook-host" } })), "folder").lines[0], "No folder: picked in New session");
  assert.strictEqual(pfvReadView(hostIn({ view: { ...hostView, default_cwd: undefined }, doc: { name: "runbook-host" } })).header.folder, "");
}));

test("Access rows and Websites wording", () => withHome(() => {
  assert.strictEqual(pfvWebsitesLine({}), "Any public website (a list starts once it holds credentials)");
  assert.strictEqual(pfvWebsitesLine({ aws_connections: ["s"], egress_allow: ["a.io", "b.io"] }), "the built-in list + 2 more: a.io, b.io");
  assert.strictEqual(pfvWebsitesLine({ aws_connections: ["s"] }), "the built-in list");
  assert.strictEqual(pfvWebsitesLine({ aws_connections: ["s"], egress_open: true }), "any public website");
  // Every kind of credential counts, as the server's rule; websites alone are no credential.
  for (const c of [{ tokens: ["t"] }, { github_owners: ["o"] }, { aws_inline: { name: "x" } }, { aws: { region: "r" } }, { github: { owners: [] } }]) {
    assert.strictEqual(pfvWebsitesLine(Object.assign({ egress_allow: ["a.io"] }, c)), "the built-in list + 1 more: a.io", JSON.stringify(c));
  }
  assert.strictEqual(pfvWebsitesLine({ egress_allow: ["a.io"] }), "Any public website (a list starts once it holds credentials)");
  assert.strictEqual(pfvWebsitesLine({ tokens: ["t"], network: "open" }), "any public website", "the list row's posture says the same");
  // On Host no list limits anything, so none is named, with credentials or without.
  for (const v of [{}, { tokens: ["t"] }, { tokens: ["t"], egress_allow: ["a.io"] }]) assert.strictEqual(pfvWebsitesLine(v, true), "Any public website", JSON.stringify(v));
  // Only a project saved as Host that New session opens there: not one that names no tier, not one a box-only item keeps on Box.
  assert.strictEqual(pfvStaysHost({ runtime: "host" }, { runtime: "host" }), true);
  assert.strictEqual(pfvStaysHost({ runtime: "host" }, { runtime: "host", tokens: ["t"] }), true);
  for (const [v, d] of [[{ runtime: "host" }, {}], [{ runtime: "host" }, { runtime: "" }], [{ runtime: "box" }, { runtime: "box" }], [{ runtime: "host", host_drops: ["X (box only)"] }, { runtime: "host" }], [null, null]]) {
    assert.strictEqual(pfvStaysHost(v, d), false, JSON.stringify([v, d]));
  }
  // Nor one whose saved tier is not known (profiles.json cannot be read): New session opens it on Box.
  assert.strictEqual(pfvStaysHost({ runtime: "host", saved_tier_unknown: true }, { runtime: "host", tokens: ["t"] }), false);
  // There a token's hosts are what it is for: nothing on Host holds it to them. Kept on Box by something else, they limit it again.
  const tokenScope = (over) => byId(pfvReadView(hostIn({ view: { ...hostView, tokens: ["sentry-staging"], ...over }, doc: { ...hostDoc, tokens: ["sentry-staging"] } })), "access")
    .rows.find((r) => r.kind === "Tokens").items[0].scope;
  assert.strictEqual(tokenScope(), "for sentry.io");
  assert.strictEqual(tokenScope({ host_drops: ["DOCKER_HOST (box only)"] }), "reaches sentry.io");
  const access = byId(pfvReadView(WORK_INPUTS), "access");
  assert.deepStrictEqual(access.rows.map((r) => r.kind), ["Cloud", "Tokens", "Websites", "Folders it can read"]);
  assert.deepStrictEqual(access.rows.map((r) => (r.line !== undefined ? [r.line] : r.items.map((it) => [it.text, it.tag, it.scope].filter(Boolean).join(" | ")))), [
    ["AWS staging-read | read only"], ["grafana-prod | production | reaches grafana.acme.example.com"],
    ["the built-in list + 2 more: storage.googleapis.com, registry.example-corp.io"], ["~/code/shared-docs | read only"],
  ]);
  assert.strictEqual(access.add, "+ Add access");
  // With every kind: GitHub sits between Cloud and Tokens; a kind with nothing is left out; Websites is always there.
  assert.deepStrictEqual(byId(pfvReadView(awsIn()), "access").rows.map((r) => r.kind), ["Cloud", "GitHub", "Tokens", "Websites", "Folders it can read"]);
  assert.deepStrictEqual(byId(pfvReadView(hostIn()), "access").rows.map((r) => r.kind), ["Websites"]);
  // The editor's rows ride along: today's Cloud and tokens and Also reachable rows.
  assert.deepStrictEqual(access.cloud.map((r) => [r.kind, r.name]), [["AWS", "staging-read"], ["Token", "grafana-prod"]]);
  assert.ok(access.reach.some((r) => r.kind === "Folder" && r.name === "/home/you/code/shared-docs"));
  // A missing grant says so in place of its scope, and keeps the row it would be removed with.
  const thin = byId(pfvReadView(awsIn({ meta: { ...meta, aws_connections: [meta.aws_connections[0]] } })), "access");
  const staging = thin.rows[0].items.find((it) => it.text === "AWS staging-read");
  assert.deepStrictEqual([staging.missing, staging.scope, staging.src.kind, staging.src.name], [true, "", "AWS", "staging-read"]);
  // Read-only: no add.
  assert.strictEqual(byId(pfvReadView(awsIn({ view: { ...awsOpsView, editable: false, source: "config" } })), "access").add, "");
}));

test("Claude login is one line for both tiers", () => {
  const TOKEN_VIEW = { name: "work", claude: true, account: "claude-box", box_claude_credential: "no" };
  const TOKEN_ACCT = { name: "claude-box", login_state: "token" };
  const DEFAULT_VIEW = { name: "scratch", claude: true, box_claude_credential: "no" };
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, TOKEN_ACCT), "claude-box (token) · works on Host and in a box");
  assert.strictEqual(pfvLoginLine(DEFAULT_VIEW, null), "default · your login on Host; a box has no login · Paste a token");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes", secrets: ["CLAUDE_CODE_OAUTH_TOKEN"] }, null), "default · your login on Host; a box uses the token from this project's secrets");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes" }, null), "default · your login on Host", "the account is not read yet: no source claimed");
  const withToken = { name: "default", default: true, login_state: "token" };
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes" }, withToken), "default · your login on Host; a box uses the default account's setup-token");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes", secrets: ["ANTHROPIC_API_KEY"] }, withToken), "default · your login on Host; a box uses the token from this project's secrets");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "locked" }, null), "default · your login on Host; a box uses its token once the store is unlocked");
  // This machine's login has ended: Host runs on the box token.
  const ended = { ...withToken, host_login: "ended" };
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes" }, ended), "default · Host uses the box token; a box uses the default account's setup-token");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "locked" }, { ...ended, login_state: "token_locked" }),
    "default · Host uses the box token once the store is unlocked; a box uses its token once the store is unlocked");
  for (const host_login of ["usable", "unknown"]) {
    assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes" }, { ...withToken, host_login }), "default · your login on Host; a box uses the default account's setup-token", host_login);
  }
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "yes", secrets: ["ANTHROPIC_API_KEY"] }, ended),
    "default · your login on Host; a box uses the token from this project's secrets", "the box token is not what this project's Host session gets");
  assert.strictEqual(pfvLoginLine({ ...DEFAULT_VIEW, box_claude_credential: "" }, null), "default · your login on Host", "nothing known about the box: nothing claimed");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box", login_state: "token_unavailable" }), "claude-box (token) · works on Host and in a box");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box", login_state: "token_locked" }), "claude-box (token, store locked) · works on Host and in a box once the store is unlocked");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box", login_state: "logged_in" }), "claude-box · its login on Host; a box has no login");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box", login_state: "token_missing" }), "claude-box (token not found) · a box has no login");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box", login_state: "none" }), "claude-box (no login yet)");
  assert.strictEqual(pfvLoginLine(TOKEN_VIEW, { name: "claude-box" }), "claude-box", "the account list has not answered: the bare name");
  // In the read view: the pin, else the account New session would carry (boxLogin); the paste only where nothing signs a box in.
  const login = (o) => byId(pfvReadView(o), "login");
  assert.deepStrictEqual(login(WORK_INPUTS).lines, ["claude-box (token) · works on Host and in a box"]);
  const plain = { view: { ...awsOpsView, box_claude_credential: "no" }, doc: awsOpsDoc };
  assert.deepStrictEqual([login(plain).lines, login(plain).tokenAction], [["default · your login on Host; a box has no login"], true]);
  const carried = { ...plain, boxLogin: { account: "claude-box", state: "token" }, accounts: [TOKEN_ACCT] };
  assert.deepStrictEqual([login(carried).lines, login(carried).tokenAction], [["claude-box (token) · works on Host and in a box"], false]);
  assert.strictEqual(login({ ...plain, view: { ...plain.view, runtime: "host" } }).tokenAction, true, "the same line, and the paste, on a Host project");
  assert.strictEqual(login({ ...plain, view: { ...plain.view, editable: false, source: "config" } }).tokenAction, false, "nothing to paste into on a read-only project");
  // A command that is not Claude Code has no Claude login.
  const sh = login({ view: { ...hostView, bin: "/bin/bash", claude: false }, doc: { bin: "/bin/bash" } });
  assert.deepStrictEqual([sh.lines, sh.edit], [["Not used: bash does not sign in to Claude"], false]);
});

test("More settings summary", () => withHome(() => {
  const CLONE_VIEW = { claude: true, clone_of: "/home/you/code/work" };
  const PLAIN_VIEW = { claude: true, default_cwd: "/home/you/code/plain" };
  // UI simplify U11: the names of what else is inside; the values in use are the line above it.
  assert.strictEqual(pfvMoreSummary(CLONE_VIEW, { replies: true }), "Also: copy location, shared files, bring work home, CLAUDE.md imports, environment and args, never run on Host, replies");
  assert.strictEqual(pfvMoreSummary(PLAIN_VIEW, { replies: false }), "Also: CLAUDE.md imports, environment and args, never run on Host");
  assert.strictEqual(pfvMoreSummary({ claude: false }, {}), "Also: CLAUDE.md imports, environment and args, never run on Host");
  assert.strictEqual(pfvMoreSummary(PLAIN_VIEW, { boxOnly: true }), "Also: CLAUDE.md imports, environment and args", "on, it is in the line above, never only a name");
  const more = byId(pfvReadView(WORK_INPUTS), "more");
  assert.deepStrictEqual(more.lines, ["model default · effort default · permissions default", pfvMoreSummary(CLONE_VIEW, { replies: true })]);
  assert.deepStrictEqual(more.rows.map((r) => [r.kind, r.name, r.scope]), [
    ["Model", "agent's default", ""], ["Effort", "agent's default", ""], ["Permissions", "default", ""],
    ["Copy location", "~/box-clones/work", "read and write"], ["Shared files", "none", ""],
    ["Bring work home", "automatically, as box/<branch> branches in your repo", ""], ["CLAUDE.md imports", "read-only copies", ""],
    ["Environment and args", "none set", ""], ["Never run on Host", "off", ""], ["Replies", "off", ""],
  ]);
  const set = byId(pfvReadView({ ...WORK_INPUTS, doc: { ...WORK_INPUTS.doc, box_only: true, replyable: true, clone_no_auto_return: true, clone_share: ["CLAUDE.md"], args: ["--x"], options: { model: "m", effort: "high" } } }), "more");
  const at = (k) => set.rows.find((r) => r.kind === k);
  assert.deepStrictEqual([at("Model").name, at("Effort").name, at("Never run on Host").name, at("Replies").name, at("Arguments").name], ["m", "high", "on", "on", "--x"]);
  assert.strictEqual(at("Bring work home").name, "when you bring it home (automatic return is off)");
  assert.deepStrictEqual([at("Shared files").name, at("Shared files").scope], ["CLAUDE.md", "read only"]);
  assert.strictEqual(at("Environment and args"), undefined, "listed by what is set instead");
}));

test("More settings closed says the model, effort and permissions in use, in New session's words", () => {
  const { permModeLabel } = require("../static/spawnform.js");
  const defs = [{ key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "auto", "bypassPermissions"], bins: ["claude"] }];
  const line = (options, x) => byId(pfvReadView({ view: { name: "w", claude: true, bin: "claude", ...(x && x.view) }, doc: { name: "w", bin: "claude", options, ...(x && x.doc) }, defs: x && x.defs ? x.defs : defs }), "more").lines[0];
  assert.strictEqual(line({ model: "claude-opus-5-6", effort: "high", permission_mode: "auto" }), "opus-5-6 · effort high · permissions " + permModeLabel("auto"));
  assert.strictEqual(line({ effortLevel: "max" }), "model default · effort max · permissions " + permModeLabel("manual"), "unset asks first where the option can say so");
  // Bypass is said wherever it comes from.
  assert.match(line({ permission_mode: "bypassPermissions" }), /permissions Bypass$/);
  assert.match(line({}, { view: { bypass_args: true } }), /permissions Bypass$/);
  assert.match(line({}, { view: { mode_args: true } }), /permissions set by its arguments$/);
  // The option list has not answered: a stored mode is said, an unset one is left out rather than guessed.
  assert.match(line({ permission_mode: "bypassPermissions" }, { defs: [] }), /permissions Bypass$/);
  assert.strictEqual(line({ model: "m" }, { defs: [] }), "m · effort default");
  assert.strictEqual(line({}, { doc: { box_only: true } }), "model default · effort default · permissions " + permModeLabel("manual") + " · Never run on Host");
  // A command with none of the three says the command.
  const sh = byId(pfvReadView({ view: { name: "s", bin: "/bin/bash", claude: false }, doc: { name: "s", bin: "/bin/bash", box_only: true }, defs }), "more").lines;
  assert.deepStrictEqual(sh, ["Command /bin/bash · Never run on Host", "Also: CLAUDE.md imports, environment and args"]);
});

// What a start runs decides (spawnform.js effectiveBypass), not what the option list lets the page look up; closed and shown say the same.
test("More settings says Bypass whenever the project runs in it, closed and shown", () => {
  const { CRIT_RM_COPY } = require("../static/spawnform.js");
  const mode = (choices) => ({ key: "permission_mode", label: "Permission mode", type: "enum", choices, bins: ["claude"] });
  const older = { key: "yolo", label: "Skip checks", type: "bool", flag: "--dangerously-skip-permissions", bins: ["claude"] };
  const both = (view, options, defs) => {
    const more = byId(pfvReadView({ view: { name: "w", claude: true, bin: "claude", ...view }, doc: { name: "w", bin: "claude", options }, defs }), "more");
    const r = more.rows.find((x) => x.kind === "Permissions");
    return [more.lines[0].split(" · permissions ")[1], r.name, r.sub];
  };
  const full = [mode(["manual", "auto", "bypassPermissions"]), older];
  const marked = { options: [{ key: "yolo", type: "bool", value: true, bypass: true, label: "Skip checks" }] };
  // 1. The arguments turn it on under a stored mode.
  const args = both({ bypass_args: true, mode_args: true }, { permission_mode: "auto" }, full);
  assert.deepStrictEqual(args.slice(0, 2), ["Bypass", "Bypass"]);
  assert.ok(args[2].endsWith(CRIT_RM_COPY.args), args[2]);
  // 2. The older option, with /api/options failed or not in yet.
  for (const defs of [[], undefined]) {
    const un = both({ ...marked, legacy_bypass_key: "yolo" }, { yolo: true }, defs);
    assert.deepStrictEqual(un.slice(0, 2), ["Bypass", "Bypass"]);
    assert.ok(un[2].endsWith(CRIT_RM_COPY.legacy("Skip checks")), un[2]);
  }
  // 3. The older option, with no permission_mode definition.
  assert.deepStrictEqual(both(marked, { yolo: true }, [older]).slice(0, 2), ["Bypass", "Bypass"]);
  // A set mode supersedes the older option, as on the server.
  assert.deepStrictEqual(both({ ...marked, legacy_bypass_key: "yolo" }, { yolo: true, permission_mode: "auto" }, full).slice(0, 2), ["Auto", "Auto"]);
});

test("More settings before the option list has answered: what the arguments and a stored mode say, else not a guess", () => {
  const both = (view, options) => {
    const more = byId(pfvReadView({ view: { name: "w", claude: true, bin: "claude", ...view }, doc: { name: "w", bin: "claude", options }, defs: [] }), "more");
    return [more.lines[0].split(" · ").slice(2).join(" · "), more.rows.find((x) => x.kind === "Permissions").name];
  };
  assert.deepStrictEqual(both({ mode_args: true }, {}), ["permissions set by its arguments", "set by its arguments"]);
  assert.deepStrictEqual(both({ bypass_args: true }, {}), ["permissions Bypass", "Bypass"]);
  assert.deepStrictEqual(both({}, { permission_mode: "auto" }), ["permissions Auto", "Auto"]);
  assert.deepStrictEqual(both({}, {}), ["", "not read yet"]);
});

test("the CLAUDE.md imports row is drawn only for an account that brings personal config", () => withHome(() => {
  const rowOf = (inputs) => byId(pfvReadView(inputs), "more").rows.filter((r) => r.kind === "CLAUDE.md imports").map((r) => r.name);
  const withAccounts = (accounts, doc) => ({ ...WORK_INPUTS, accounts, doc: { ...WORK_INPUTS.doc, ...(doc || {}) } });
  const ticked = [{ name: "claude-box", login_state: "token", inherit_personal: true }];
  const unticked = [{ name: "claude-box", login_state: "token" }];
  assert.deepStrictEqual(rowOf(withAccounts(ticked)), ["read-only copies"]);
  assert.deepStrictEqual(rowOf(withAccounts(ticked, { imports_off: true })), ["not given to the box"]);
  assert.deepStrictEqual(rowOf(withAccounts(unticked)), [], "an account that does not bring personal config: no imports row");
  assert.deepStrictEqual(rowOf(withAccounts(unticked, { imports_off: true })), [], "and no row for the switch either");
  assert.deepStrictEqual(rowOf(withAccounts([])), ["read-only copies"], "a list that does not carry the account: the row stays, as importsAccountInherits assumes");
  // The default account follows its own tick.
  const dflt = { ...WORK_INPUTS.view, account: "" };
  assert.deepStrictEqual(rowOf({ ...WORK_INPUTS, view: dflt, doc: { ...WORK_INPUTS.doc, account: "" }, accounts: [{ name: "default", inherit_personal: true }] }), ["read-only copies"]);
  assert.deepStrictEqual(rowOf({ ...WORK_INPUTS, view: dflt, doc: { ...WORK_INPUTS.doc, account: "" }, accounts: [{ name: "default" }] }), []);
}));

test("the Cloud, Also reachable and Network values are reachModel's, unchanged", () => {
  const v = pfvDetailView(awsIn());
  const m = reachModel({ profile: awsOpsView, tier: "box", cwd: awsOpsView.default_cwd, meta, creds, bundleImports: true });
  const strip = (it) => ({ kind: it.kind, name: it.name, sub: it.sub, scope: it.scope, tag: it.tag, missing: it.missing, kindId: it.kindId });
  assert.deepStrictEqual(byId(v, "cloud").rows, m.cloud.map(strip));
  assert.deepStrictEqual(byId(v, "reachable").rows, m.reachable.map(strip));
  assert.deepStrictEqual(byId(v, "network").lines, [m.network.line, m.network.sub]);
  assert.strictEqual(byId(v, "cloud").note, "Long-lived; the agent can read it while it runs");
  assert.strictEqual(byId(v, "cloud").add, "+ Add access");
  assert.strictEqual(byId(v, "reachable").add, "+ Add folder or website");
  assert.deepStrictEqual(byId(v, "cloud").rows.map((r) => [r.kind, r.name, r.tag]), [
    ["AWS", "prod-read", "PROD"], ["AWS", "staging-read", ""], ["GitHub", "culiops", ""], ["Token", "grafana-prod", "production"], ["Token", "sentry-staging", ""],
  ]);
  assert.strictEqual(byId(v, "cloud").count, 5);
  assert.strictEqual(byId(v, "reachable").count, 4);
  assert.ok(!/"facts"/.test(JSON.stringify(v)), "reachModel's internal facts do not leave the read model");
  // The block headings in the spec §6 words (F12): "Websites" replaces Also reachable / Network.
  assert.deepStrictEqual([byId(v, "reachable").label, byId(v, "network").label], ["Folders and websites", "Websites"]);
});

test("a profile with nothing bound still lists Cloud and Also reachable, empty, with their add action", () => {
  const view = { name: "payments-readonly", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/you/work/payments-api", network: "open" };
  const v = pfvDetailView({ view, doc: { name: "payments-readonly", bin: "claude", default_cwd: view.default_cwd }, meta, creds, boxRuntime: "runc", bundleImports: true, defs });
  assert.deepStrictEqual(ids(v), ["workspace", "agent", "cloud", "reachable", "network", "advanced"]);
  assert.deepStrictEqual(byId(v, "cloud").rows, []);
  assert.strictEqual(byId(v, "cloud").add, "+ Add access");
  assert.deepStrictEqual(byId(v, "cloud").lines, ["Nothing yet", "It cannot use AWS, GitHub or any token."], "the value, then the helper (frame M2.1): two lines");
  assert.strictEqual(byId(v, "cloud").note, "");
  // Nothing bound: the words b-created-1440.png shows, not the allowlist sentence.
  assert.deepStrictEqual(byId(v, "network").lines, [
    "Any public website over HTTPS, through CuliBox's proxy",
    "A list of websites starts once it holds cloud access or a token. Private, tailnet and host addresses stay blocked.",
  ]);
  assert.deepStrictEqual(byId(v, "reachable").rows.map((r) => r.name), ["CLAUDE.md imports"]);
  assert.strictEqual(byId(v, "reachable").add, "+ Add folder or website");
  assert.deepStrictEqual(byId(v, "agent").lines, ["Claude Code with its default model", "Signs in on Host with your Claude login (~/.claude)."]);
  // Even with bundling off there is nothing to list, and the block still says so and offers the add.
  const bare = pfvDetailView({ view, doc: {}, meta, creds, boxRuntime: "runc", bundleImports: false });
  assert.deepStrictEqual(byId(bare, "reachable").rows, []);
  assert.strictEqual(byId(bare, "reachable").add, "+ Add folder or website");
  assert.deepStrictEqual(byId(bare, "reachable").lines, ["Nothing yet", "It cannot read other folders or reach other websites."], "the value, then the helper");
});

test("runbook-host: the same four blocks; New session opens on Host; its sections are today's", () => {
  const v = pfvReadView(hostIn());
  assert.deepStrictEqual(ids(v), ["folder", "access", "login", "more"]);
  assert.strictEqual(v.header.tier, "host");
  assert.deepStrictEqual(byId(v, "folder").lines, ["/home/you/runbooks", "New session opens on: Host"]);
  assert.ok(!byId(v, "folder").tone);
  const d = pfvDetailView(hostIn());
  assert.deepStrictEqual(ids(d), ["workspace", "agent", "cloud", "reachable", "network", "advanced"]);
  assert.deepStrictEqual(byId(d, "workspace").rows.map((r) => [r.kind, r.name, r.sub, r.scope]), [
    ["Folder", "/home/you/runbooks", "Sessions start here", "Read and write, like anything else you own"],
  ]);
  assert.deepStrictEqual(byId(d, "agent").lines, ["Claude Code with its default model", "Signs in with the default Claude login (~/.claude)"]);
  assert.match(byId(d, "advanced").lines[0], /^Starting environment, arguments, environment variables, sidebar replies and CLAUDE\.md imports\./);
  assert.ok(byId(d, "advanced").lines[0].endsWith("All at their defaults."));
});

test("a host profile with no folder says so; a shell shows its binary, not a model", () => {
  const v = pfvDetailView(hostIn({ view: { name: "claude", editable: false, source: "config", runtime: "host", bin: "claude", claude: true }, doc: { name: "claude", bin: "claude", options: { effort: "high" } } }));
  assert.deepStrictEqual(byId(v, "workspace").rows.map((r) => [r.name, r.sub, r.scope]), [["No default folder", "Picked in New session", "Read and write, like anything else you own"]]);
  assert.deepStrictEqual(byId(v, "agent").lines, ["Claude Code with its default model, high effort", "Signs in with the default Claude login (~/.claude)"]);
  const sh = hostIn({ view: { name: "scratch-bash", editable: true, source: "runtime", runtime: "host", bin: "/bin/bash", claude: false }, doc: { name: "scratch-bash", bin: "/bin/bash" } });
  assert.deepStrictEqual(byId(pfvDetailView(sh), "agent").lines, ["bash"]);
  const more = byId(pfvReadView(sh), "more");
  assert.deepStrictEqual(more.rows.slice(0, 1).map((r) => [r.kind, r.name]), [["Command", "/bin/bash"]], "no model or effort it does not have");
  assert.strictEqual(more.lines[0], "Command /bin/bash", "the value in use (UI simplify U11), not only its name");
});

test("config.json profile is read-only with the note and no edit", () => {
  const view = { ...hostView, name: "claude", editable: false, source: "config", default_cwd: undefined };
  const v = pfvReadView(hostIn({ view, doc: { name: "claude", bin: "claude", options: { effort: "high" } } }));
  assert.strictEqual(v.note, "Defined in config.json. Duplicate it to change it.");
  assert.strictEqual(v.header.readOnly, true);
  assert.strictEqual(v.header.source, "config");
  assert.ok(v.blocks.every((b) => b.edit === false), "no Edit anywhere");
  assert.ok(v.blocks.every((b) => !b.add && !b.tokenAction), "no add action and no token paste either");
  // A box profile defined in config.json has no add actions either.
  const box = pfvReadView(awsIn({ view: { ...awsOpsView, editable: false, source: "config" } }));
  assert.ok(box.blocks.every((b) => b.edit === false && !b.add));
  assert.strictEqual(byId(pfvDetailView(awsIn({ view: { ...awsOpsView, editable: false, source: "config" } })), "cloud").rows.length, 5, "the rows are still listed");
  assert.deepStrictEqual(byId(box, "access").rows.map((r) => r.kind), ["Cloud", "GitHub", "Tokens", "Websites", "Folders it can read"]);
  // The seed that exists only in code gets the same line (the lock bar no longer says "Built-in").
  const seed = pfvReadView(hostIn({ view: { ...hostView, editable: false, source: "builtin" } }));
  assert.strictEqual(seed.note, "Defined in config.json. Duplicate it to change it.");
  assert.ok(seed.blocks.every((b) => b.edit === false));
});

test("boxes unavailable on a box profile is an error line with the reason, under where New session opens", () => {
  const v = pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" }));
  const folder = byId(v, "folder");
  assert.deepStrictEqual(folder.lines, [
    "/home/you/work/payments-api",
    "New session opens on: Box · in place (automatic)",
    "Boxes are unavailable on this machine: Docker is not installed.",
    "Sessions of this project can't start until Docker is installed.",
  ]);
  assert.strictEqual(folder.tone, "error");
  assert.strictEqual(folder.toneAt, 2, "only the sentence that names the problem is red");
  assert.strictEqual(v.header.tier, "box", "the profile still says box; it is what will refuse to start");
  assert.deepStrictEqual(ids(v), ["folder", "access", "login", "more"]);
  // On a box with no layer the list view reports no network posture: the section still reads from the builder.
  const noLayer = pfvDetailView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", view: { ...awsOpsView, network: "" } }));
  assert.deepStrictEqual(byId(noLayer, "network").lines, byId(pfvDetailView(awsIn()), "network").lines);
  const colima = byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "colima is not installed" })), "folder");
  assert.strictEqual(colima.lines[2], "Boxes are unavailable on this machine: colima is not installed.");
  assert.strictEqual(colima.lines[3], "Sessions of this project can't start until colima is installed.");
  const doctor = byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "run `culibox doctor` for details" })), "folder");
  assert.strictEqual(doctor.lines[2], "Boxes are unavailable on this machine: run `culibox doctor` for details.");
  assert.strictEqual(doctor.lines[3], "Sessions of this project can't start until boxes are available.");
  assert.strictEqual(doctor.tone, "error");
  // An older server sends no reason: the sentence still stands, without a clause after it.
  const none = byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "" })), "folder");
  assert.strictEqual(none.lines[2], "Boxes are unavailable on this machine.");
});

// A profile that stores no tier only RESOLVES to box. With no box layer a session that names no tier runs on this machine, uncontained
// (internal/session runtimeFor), so "can't start" would be false for it; the page says what really happens.
test("boxes unavailable on a profile that names no tier says its sessions start on this machine", () => {
  // The stored profile names no tier; the list row's runtime is the one it resolves to (box). It holds no readable folder and no
  // private copy: a session that asks for no tier and needs neither runs on this machine (the next test is the ones that are refused).
  const unnamedDoc = { ...awsOpsDoc };
  delete unnamedDoc.runtime;
  delete unnamedDoc.context_paths;
  const unnamedView = { ...awsOpsView };
  delete unnamedView.context_paths;
  const noTier = (reason) => byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: reason, view: unnamedView, doc: unnamedDoc })), "folder");
  const docker = noTier("Docker is not installed");
  assert.deepStrictEqual(docker.lines, [
    "/home/you/work/payments-api",
    "New session opens on: Box · in place (automatic)",
    "Boxes are unavailable on this machine: Docker is not installed.",
    "Until it is, sessions start on this machine, uncontained.",
  ]);
  assert.strictEqual(docker.tone, "error");
  assert.strictEqual(docker.toneAt, 2, "the red line is still the one that names the problem");
  assert.strictEqual(noTier("colima is not installed").lines[3], "Until it is, sessions start on this machine, uncontained.");
  assert.strictEqual(noTier("run `culibox doctor` for details").lines[3], "Until boxes are available, sessions start on this machine, uncontained.");
  assert.strictEqual(noTier("").lines[3], "Until boxes are available, sessions start on this machine, uncontained.");
  // The instance's own default_runtime: box is a tier a session of this profile asks for, and with no box layer that is refused.
  const asked = (runtimeAsked, reason) => byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: reason, view: { ...unnamedView, runtime_asked: runtimeAsked }, doc: unnamedDoc })), "folder").lines[3];
  assert.strictEqual(asked("box", "Docker is not installed"), "Sessions of this project can't start until Docker is installed.");
  assert.strictEqual(asked("box", "colima is not installed"), "Sessions of this project can't start until colima is installed.");
  assert.strictEqual(asked("box", "run `culibox doctor` for details"), "Sessions of this project can't start until boxes are available.");
  assert.strictEqual(asked("", "Docker is not installed"), "Until it is, sessions start on this machine, uncontained.", "nothing asked: an older server, or no default_runtime");
  assert.strictEqual(asked(undefined, "Docker is not installed"), "Until it is, sessions start on this machine, uncontained.");
  // The stored profile comes first: a stored host or box tier is not the default's to change.
  const hostDoc = { ...unnamedDoc, runtime: "host" };
  const storedHost = byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", view: { ...awsOpsView, runtime: "host", runtime_asked: "host" }, doc: hostDoc })), "folder");
  assert.strictEqual(storedHost.lines.length, 3, "a host profile gets no box consequence at all: its folder, where New session opens, and the reason");
  assert.strictEqual(byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", view: { ...awsOpsView, runtime_asked: "" } })), "folder").lines[3], "Sessions of this project can't start until Docker is installed.", "a stored box is named whatever the row says");
  // A stored box tier is a named one: today's sentence stays.
  assert.strictEqual(byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" })), "folder").lines[3], "Sessions of this project can't start until Docker is installed.");
});

// A readable folder and a private copy only work in a box: a session that asks for no tier is refused for either when there is no
// box layer (internal/session: readable folders on the host, a clone on the host), though the server can store such a profile with no
// tier (the default resolves to box). So "sessions start on this machine" would be false for it, and the line says can't start.
test("boxes unavailable on a profile that names no tier but holds a readable folder or a private copy: its sessions are refused", () => {
  const bare = { ...awsOpsDoc };
  delete bare.runtime;
  delete bare.context_paths;
  const bareView = { ...awsOpsView };
  delete bareView.context_paths;
  const line = (view, doc, reason) => byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: reason || "Docker is not installed", view, doc })), "folder").lines[3];
  const CANT = "Sessions of this project can't start until Docker is installed.";
  const SPAWNS = "Until it is, sessions start on this machine, uncontained.";
  const folders = ["/home/you/other-repo/docs"];
  const repo = "/home/you/work/k8s-gitops";
  assert.strictEqual(line(bareView, bare), SPAWNS, "nothing that needs a box: unchanged");
  // A readable folder, from the list row or from the stored profile alone.
  assert.strictEqual(line({ ...bareView, context_paths: folders }, bare), CANT);
  assert.strictEqual(line(bareView, { ...bare, context_paths: folders }), CANT);
  assert.strictEqual(line({ ...bareView, context_paths: [] }, { ...bare, context_paths: [] }), SPAWNS, "an empty list holds nothing");
  // A private copy, the same two ways.
  assert.strictEqual(line({ ...bareView, clone_of: repo }, bare), CANT);
  assert.strictEqual(line(bareView, { ...bare, clone_of: repo }), CANT);
  assert.strictEqual(line({ ...bareView, clone_of: "  " }, { ...bare, clone_of: "" }), SPAWNS, "a blank copy source is no copy");
  // The reason's wording still shapes the sentence.
  assert.strictEqual(line({ ...bareView, context_paths: folders }, bare, "colima is not installed"), "Sessions of this project can't start until colima is installed.");
  assert.strictEqual(line({ ...bareView, clone_of: repo }, bare, "run `culibox doctor` for details"), "Sessions of this project can't start until boxes are available.");
  // A profile that stores host is not a box profile at all: it gets no consequence line.
  assert.strictEqual(byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", view: { ...bareView, runtime: "host" }, doc: { ...bare, runtime: "host" } })), "folder").lines.length, 3, "its folder, where New session opens, and the reason: no consequence");
});

// With no box layer the list view reports no network posture for a boxed profile; the
// read view still shows the posture it will have once boxes exist (pfvPosture).
test("no box layer: the network block reads the posture the profile will have", () => {
  const noLayer = (over, doc) => byId(pfvDetailView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", view: { ...awsOpsView, network: "", ...over }, doc: { ...awsOpsDoc, ...doc } })), "network").lines;
  const unbound = { aws_connections: undefined, github_owners: undefined, github_repos: undefined, github_permissions: undefined, tokens: undefined };
  // Nothing bound: any public website over HTTPS (the b-created words), not an allowlist.
  assert.deepStrictEqual(noLayer(unbound), [
    "Any public website over HTTPS, through CuliBox's proxy",
    "A list of websites starts once it holds cloud access or a token. Private, tailnet and host addresses stay blocked.",
  ]);
  // Bound with egress_open: all internet hosts, plainly.
  assert.deepStrictEqual(noLayer({}, { egress_open: true }), ["Internet only through CuliBox's proxy, HTTPS to hostnames", "Any public website (Allow any public website is on)."]);
  // Bound: the allowlist sentence (each of AWS, GitHub, a token, the old-style AWS setting binds).
  for (const only of [{ aws_connections: ["prod-read"] }, { github_owners: ["culiops"] }, { tokens: ["sentry-staging"] }, { aws_inline: { name: "legacy" } }]) {
    const lines = noLayer({ ...unbound, ...only });
    assert.strictEqual(lines[0], "Internet only through CuliBox's proxy, HTTPS to hostnames");
    assert.match(lines[1], /^Because this project holds cloud access and tokens/, JSON.stringify(only));
  }
  // A host profile's Network section reads as a box would, layer or not.
  assert.strictEqual(byId(pfvDetailView(hostIn({ boxRuntime: "" })), "network").lines[0], "Any public website over HTTPS, through CuliBox's proxy");
});

test("boxes available (or not yet known) is not an unavailable state", () => {
  for (const boxRuntime of ["runc", "sysbox-runc", undefined, null]) {
    const folder = byId(pfvReadView(awsIn({ boxRuntime })), "folder");
    assert.strictEqual(folder.lines.length, 2, String(boxRuntime));
    assert.ok(!folder.tone);
  }
});

test("boxes unavailable on a host profile is not an error", () => {
  const v = pfvReadView(hostIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" }));
  const folder = byId(v, "folder");
  assert.deepStrictEqual(folder.lines, ["/home/you/runbooks", "New session opens on: Host", "Boxes are unavailable on this machine: Docker is not installed."]);
  assert.ok(!folder.tone && folder.toneAt === undefined, "muted, never red");
});

// #154: the box layer exists (box_runtime is set) but its docker daemon is stopped or not permitted
// (/api/meta box_daemon_reason). The page says so on the Runs in block; it does not call the layer
// unavailable, whose defaults flip a new profile to the host tier.
test("a box layer whose daemon cannot be used says why, on a box profile and quietly on a host one", () => {
  const reason = "Docker is not running";
  const box = byId(pfvReadView(awsIn({ boxRuntime: "runc", boxDaemonReason: reason })), "folder");
  assert.deepStrictEqual(box.lines, [
    "/home/you/work/payments-api",
    "New session opens on: Box · in place (automatic)",
    "Boxes can't start right now: Docker is not running.",
    "Sessions of this project can't start until that is fixed.",
  ]);
  assert.strictEqual(box.tone, "error");
  assert.strictEqual(box.toneAt, 2);
  const host = byId(pfvReadView(hostIn({ boxRuntime: "runc", boxDaemonReason: reason })), "folder");
  assert.deepStrictEqual(host.lines, ["/home/you/runbooks", "New session opens on: Host", "Boxes can't start right now: Docker is not running."]);
  assert.ok(!host.tone, "a host profile does not need a box: muted, never red");
  // An unclassified failure is not refused at spawn (only the named ones are): the consequence is softer.
  const other = byId(pfvReadView(awsIn({ boxRuntime: "runc", boxDaemonReason: "run `culibox doctor` for details" })), "folder");
  assert.deepStrictEqual(other.lines.slice(2), ["Boxes can't start right now: run `culibox doctor` for details.", "Sessions of this project may fail to start."]);
  const denied = byId(pfvReadView(awsIn({ boxRuntime: "runc", boxDaemonReason: "no permission to use Docker" })), "folder");
  assert.strictEqual(denied.lines[3], "Sessions of this project can't start until that is fixed.");
  // The daemon answering, an older server, and no layer at all keep today's lines.
  for (const over of [{ boxDaemonReason: "" }, {}, { boxDaemonReason: undefined }]) {
    const ok = byId(pfvReadView(awsIn({ boxRuntime: "runc", ...over })), "folder");
    assert.strictEqual(ok.lines.length, 2);
    assert.ok(!ok.tone);
  }
  const noLayer = byId(pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", boxDaemonReason: reason })), "folder");
  assert.strictEqual(noLayer.lines[2], "Boxes are unavailable on this machine: Docker is not installed.", "no layer: that reason wins and the daemon one is not added");
  assert.strictEqual(noLayer.lines.length, 4);
});

test("a private copy's workspace says how much is not home; the branches are the Came home page's", () => {
  const notHome = {
    at: "2026-11-05T10:00:00Z", base: "master",
    branches: [{ branch: "fix-drift", reason: "not-ff" }, { branch: "bump-ingress-chart", reason: "checked-out", detail: "checked out at /home/you/work/k8s-gitops" }],
  };
  const view = {
    name: "gitops-clone", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true,
    default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", clone_share: ["CLAUDE.md"], auto_return: true,
    github_owners: ["culiops"], github_repos: [{ owner: "culiops", repos: ["k8s-gitops"] }], github_permissions: { contents: "read", issues: "read" },
    network: "allowlist", not_home: notHome,
  };
  const v = pfvDetailView({ view, doc: { name: "gitops-clone", bin: "claude", clone_of: view.clone_of, clone_share: ["CLAUDE.md"], default_cwd: view.default_cwd }, meta, creds, boxRuntime: "runc", bundleImports: true, defs });
  const ws = byId(v, "workspace");
  const kinds = ws.rows.map((r) => r.kind);
  assert.deepStrictEqual(kinds, ["Folder", "Copy"]);
  assert.deepStrictEqual(pickRow(ws.rows[0]), {
    kind: "Folder", name: "Private copy of /home/you/work/k8s-gitops", sub: "Its branches come home as box/<branch>, automatically", scope: "Untouched until work comes home",
  });
  assert.deepStrictEqual(pickRow(ws.rows[1]), {
    kind: "Copy", name: "/home/you/box-clones/k8s-gitops", sub: "Shares CLAUDE.md from the original, read only", scope: "Read and write",
  });
  assert.deepStrictEqual(ws.notHome, { label: notHomeLabel(notHome), title: notHomeTitle(notHome) });
  assert.strictEqual(ws.notHome.label, "2 branches not home");
  const rv = pfvReadView({ view, doc: { name: "gitops-clone", bin: "claude", clone_of: view.clone_of, clone_share: ["CLAUDE.md"], default_cwd: view.default_cwd }, meta, creds, boxRuntime: "runc", bundleImports: true, defs });
  assert.deepStrictEqual(byId(rv, "folder").rows, []);
  assert.deepStrictEqual([byId(rv, "came").name, byId(rv, "came").notHome], ["gitops-clone", ws.notHome]);
  // b-clone: kind Files, the path, "From the original, read only"; the imports row is the other Files row.
  const reach = byId(v, "reachable").rows;
  assert.deepStrictEqual(reach.filter((r) => r.original).map((r) => [r.kind, r.name, r.scope]), [["Files", "CLAUDE.md", "From the original, read only"]]);
  assert.deepStrictEqual(reach.filter((r) => r.kind === "Files" && !r.original).map((r) => r.name), ["CLAUDE.md imports"]);

  // Auto-return off says so; a copy with nothing behind says nothing about branches.
  const off = pfvDetailView({ view: { ...view, auto_return: undefined, not_home: undefined }, doc: {}, meta, creds, boxRuntime: "runc" });
  assert.ok(!byId(off, "workspace").rows[0].sub.endsWith("automatically"));
  assert.match(byId(off, "workspace").rows[0].sub, /auto-return is off/);
  assert.deepStrictEqual(byId(off, "workspace").rows.map((r) => r.kind), ["Folder", "Copy"]);
  assert.strictEqual(byId(off, "workspace").notHome, null);

  // A return that could not check the clone names no branch: the line still says so.
  const err = pfvDetailView({ view: { ...view, not_home: { at: "x", error: "could not open the clone" } }, doc: {}, meta, creds, boxRuntime: "runc" });
  assert.strictEqual(byId(err, "workspace").notHome.label, "work not checked");
});

test("a copy with no shared files says nothing about sharing", () => {
  const view = { name: "c", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/h/c", clone_of: "/h/r", auto_return: true };
  const v = pfvDetailView({ view, doc: {}, meta, creds, boxRuntime: "runc" });
  assert.strictEqual(byId(v, "workspace").rows[1].sub, "");
});

test("missing credential row carries missing:true", () => {
  const thin = { aws_connections: [meta.aws_connections[0]], static_tokens: [meta.static_tokens[0]] };
  const v = pfvDetailView(awsIn({ meta: thin }));
  const staging = byId(v, "cloud").rows.find((r) => r.name === "staging-read");
  assert.strictEqual(staging.missing, true);
  assert.strictEqual(staging.scope, "Not found in Credentials");
  assert.strictEqual(staging.sub, "");
  assert.strictEqual(staging.tag, "");
  const sentry = byId(v, "cloud").rows.find((r) => r.name === "sentry-staging");
  assert.deepStrictEqual([sentry.missing, sentry.scope], [true, "Not found in Credentials"]);
  const prod = byId(v, "cloud").rows.find((r) => r.name === "prod-read");
  assert.strictEqual(prod.missing, false);
  assert.strictEqual(prod.scope, "Read only. Write only after you grant a window, max 30 min.");
  // Meta not loaded yet: nothing is known, so nothing is called missing.
  assert.ok(byId(pfvDetailView(awsIn({ meta: null })), "cloud").rows.every((r) => r.missing === false));
});

test("the tier is the stored profile's when it names one; the list row only when it names none", () => {
  const tier = (view, doc, over) => pfvReadView(awsIn(Object.assign({ view, doc }, over))).header.tier;
  const boxDoc = { ...awsOpsDoc, runtime: "box" }, hostDoc2 = { ...awsOpsDoc, runtime: "host" };
  const noTier = { ...awsOpsDoc }; delete noTier.runtime;
  // A stale row never beats the stored tier, either way round.
  assert.strictEqual(tier({ ...awsOpsView, runtime: "host" }, boxDoc), "box");
  assert.strictEqual(tier({ ...awsOpsView, runtime: "box" }, hostDoc2), "host");
  assert.deepStrictEqual(byId(pfvReadView(awsIn({ view: { ...awsOpsView, runtime: "host" }, doc: boxDoc })), "folder").lines[1], "New session opens on: Box · in place (automatic)");
  assert.deepStrictEqual(ids(pfvReadView(awsIn({ view: { ...awsOpsView, runtime: "host" }, doc: boxDoc }))), ["folder", "access", "login", "more"]);
  // A profile that stores none takes the resolved tier.
  assert.strictEqual(tier({ ...awsOpsView, runtime: "host" }, noTier), "host");
  assert.strictEqual(tier({ ...awsOpsView, runtime: "box" }, noTier), "box");
  assert.strictEqual(tier({ ...awsOpsView, runtime: undefined }, noTier), "box", "nothing says host: box");
  // Anything but box or host stored is not a tier.
  assert.strictEqual(tier({ ...awsOpsView, runtime: "host" }, { ...awsOpsDoc, runtime: "" }), "host");
});

test("a GitHub owner whose App or token is gone from Credentials reads Not found in Credentials", () => {
  // The list view names owners and repositories only; the stored profile says which login each owner uses.
  const doc = (owners) => ({ ...awsOpsDoc, github: { owners, permissions: { contents: "read" } } });
  const appDoc = doc([{ owner: "culiops", app: "acme-bot", repos: ["payments-api"] }]);
  const withApps = (apps) => ({ ...meta, github_apps: apps });
  const gh = (o) => byId(pfvDetailView(awsIn(o)), "cloud").rows.find((r) => r.kind === "GitHub");

  const gone = gh({ doc: appDoc, meta: withApps(["acme-app"]) });
  assert.deepStrictEqual([gone.name, gone.missing, gone.scope, gone.sub, gone.tag], ["culiops", true, "Not found in Credentials", "repo payments-api", ""]);
  assert.deepStrictEqual(byId(pfvDetailView(awsIn({ doc: appDoc, meta: withApps([]) })), "cloud").rows.map((r) => r.name), ["prod-read", "staging-read", "culiops", "grafana-prod", "sentry-staging"], "the row keeps its place");
  assert.strictEqual(byId(pfvDetailView(awsIn({ doc: appDoc, meta: withApps([]) })), "cloud").count, 5);

  // Still defined: the read view says what it says today.
  const ok = gh({ doc: appDoc, meta: withApps(["acme-bot"]) });
  assert.deepStrictEqual([ok.missing, ok.scope], [false, "Read only: contents, pull requests, issues, metadata. 1-hour tokens."]);

  // A token owner is checked against static_tokens.
  const tokDoc = doc([{ owner: "culiops", token: "gh-pat", repos: ["payments-api"] }]);
  assert.strictEqual(gh({ doc: tokDoc, meta: withApps([]) }).missing, true);
  assert.strictEqual(gh({ doc: doc([{ owner: "culiops", token: "grafana-prod", repos: ["payments-api"] }]), meta: withApps([]) }).missing, false);

  // Nothing known, nothing called missing: no github_apps list in meta, meta not loaded, a read-only profile still says so.
  assert.strictEqual(gh({ doc: appDoc }).missing, false);
  assert.strictEqual(gh({ doc: appDoc, meta: null }).missing, false);
  assert.strictEqual(gh({ doc: awsOpsDoc, meta: withApps([]) }).missing, false, "a doc that names no login");
  const ro = byId(pfvDetailView(awsIn({ doc: appDoc, meta: withApps([]), view: { ...awsOpsView, editable: false, source: "config" } })), "cloud");
  assert.strictEqual(ro.rows.find((r) => r.kind === "GitHub").scope, "Not found in Credentials");
  assert.strictEqual(ro.add, "");
});

test("the old-style AWS setting offers the move to a saved connection, unless read-only", () => {
  const view = { ...awsOpsView, aws_connections: undefined, aws_inline: { name: "legacy-prod", prod: true, elevate_max_minutes: 30 } };
  const row = (o) => byId(pfvDetailView(awsIn(o)), "cloud").rows.find((r) => r.kind === "Old-style AWS");
  assert.strictEqual(row({ view }).action, "Move to a saved connection");
  assert.strictEqual(row({ view }).tag, "PROD");
  assert.ok(!row({ view: { ...view, editable: false, source: "config" } }).action, "a read-only profile cannot be converted");
});

test("More settings names the model and effort that are set, the agent's default otherwise", () => {
  const rows = (options, view) => byId(pfvReadView(awsIn({ doc: { ...awsOpsDoc, options }, view: view || awsOpsView })), "more").rows;
  const me = (options, view) => rows(options, view).filter((r) => ["Model", "Effort", "Command"].includes(r.kind)).map((r) => [r.kind, r.name]);
  assert.deepStrictEqual(me({ model: "claude-opus-5-5", effort: "high" }), [["Model", "claude-opus-5-5"], ["Effort", "high"]]);
  assert.deepStrictEqual(me({ model: "claude-opus-5-5" }), [["Model", "claude-opus-5-5"], ["Effort", "agent's default"]]);
  assert.deepStrictEqual(me({}), [["Model", "agent's default"], ["Effort", "agent's default"]]);
  assert.deepStrictEqual(me(undefined), [["Model", "agent's default"], ["Effort", "agent's default"]]);
  assert.deepStrictEqual(me({ effortLevel: "low" }), [["Model", "agent's default"], ["Effort", "low"]], "the effortLevel spelling is the same setting");
  // A non-claude binary is named by its command, with no model it does not have.
  const codex = { ...awsOpsView, bin: "/usr/local/bin/codex", claude: false };
  assert.deepStrictEqual(me({ model: "gpt-x" }, codex), [["Command", "/usr/local/bin/codex"]]);
  // The list view's options carry the value when the stored profile has none.
  const viaView = pfvReadView({ view: { ...awsOpsView, options: [{ key: "model", type: "enum", value: "claude-sonnet-5" }, { key: "effort", type: "enum", value: "" }] }, doc: {}, meta, creds, boxRuntime: "runc" });
  assert.strictEqual(byId(viaView, "more").rows[0].name, "claude-sonnet-5");
});

test("a named agent account is said; the default account reads as the default login", () => {
  const v = pfvDetailView(awsIn({ view: { ...awsOpsView, account: "work" } }));
  assert.strictEqual(byId(v, "agent").lines[1], "Signs in with the work account");
  const d = pfvDetailView(awsIn({ view: { ...awsOpsView, account: "default" } }));
  assert.strictEqual(byId(d, "agent").lines[1], "Signs in on Host with your Claude login (~/.claude).");
});

test("Agent block: never says a box uses ~/.claude", () => {
  const agent = (over, boxLogin, accounts) => byId(pfvDetailView({ view: Object.assign({ name: "claude", claude: true, runtime: "box" }, over), doc: {}, boxLogin, accounts }), "agent");
  const H = "Signs in on Host with your Claude login (~/.claude).";
  let b = agent({}, { account: "default", state: "none" });
  assert.strictEqual(b.lines[1], H + " In a box: no token yet; the box asks you to log in, and that login stays in that box.");
  assert.strictEqual(b.tokenAction, true);
  assert.strictEqual(agent({}, { account: "default", state: "token" }).lines[1], H, "the account is not read yet: no source claimed");
  assert.strictEqual(agent({ secrets: ["ANTHROPIC_API_KEY"] }, { account: "default", state: "token" }).lines[1], H + " In a box: the Claude token from this project's secrets.");
  const own = [{ name: "default", default: true, login_state: "token" }];
  assert.strictEqual(agent({}, { account: "default", state: "token" }, own).lines[1], H + " In a box: the default account's setup-token.");
  assert.strictEqual(agent({ secrets: ["CLAUDE_CODE_OAUTH_TOKEN"] }, { account: "default", state: "token" }, own).lines[1], H + " In a box: the Claude token from this project's secrets.");
  assert.strictEqual(agent({}, { account: "claude-box", state: "token" }).lines[1], H + " In a box: the claude-box account's setup-token, your last pick in New session.");
  assert.strictEqual(agent({}, { account: "default", state: "locked" }).lines[1], H + " In a box: its setup-token, once the store is unlocked.");
  assert.strictEqual(agent({}, null).lines[1], H);
  assert.strictEqual(agent({}, { account: "", state: "" }).lines[1], H);
  assert.ok(!agent({}, { account: "default", state: "token" }).tokenAction);
  assert.ok(!agent({}, null).tokenAction);
  assert.strictEqual(agent({ runtime: "host" }, null).lines[1], "Signs in with the default Claude login (~/.claude)");
  assert.ok(!agent({ runtime: "host" }, { account: "default", state: "none" }).tokenAction, "a host profile reads ~/.claude: no paste");
  const acc = (st) => [{ name: "work", login_state: st }];
  assert.strictEqual(agent({ account: "work" }, null, acc("token")).lines[1], "Signs in with the work account (setup-token)");
  assert.strictEqual(agent({ account: "work" }, null, acc("token_unavailable")).lines[1], "Signs in with the work account (setup-token)");
  assert.strictEqual(agent({ account: "work" }, null, acc("token_locked")).lines[1], "Signs in with the work account (setup-token, store locked)");
  assert.strictEqual(agent({ account: "work" }, null, acc("logged_in")).lines[1], "Signs in with the work account (Host only)");
  assert.strictEqual(agent({ account: "work" }, null, acc("token_missing")).lines[1], "Signs in with the work account (token not found)");
  assert.strictEqual(agent({ account: "work" }, null, acc("")).lines[1], "Signs in with the work account (no login yet)");
  assert.strictEqual(agent({ account: "work" }, null, acc("none")).lines[1], "Signs in with the work account (no login yet)");
  assert.strictEqual(agent({ account: "work" }, null, []).lines[1], "Signs in with the work account");
  assert.strictEqual(agent({ account: "work", runtime: "host" }, null, acc("logged_in")).lines[1], "Signs in with the work account (Host only)", "either tier");
  assert.ok(!agent({ account: "work" }, { account: "work", state: "none" }, acc("token_missing")).tokenAction, "a named account has no paste here");
});

test("Agent block: Host runs on the box token once this machine's login has ended", () => {
  const line = (over, boxLogin, acct) => byId(pfvDetailView({ view: Object.assign({ name: "claude", claude: true, runtime: "box" }, over), doc: {}, boxLogin, accounts: [Object.assign({ name: "default", default: true }, acct)] }), "agent").lines[1];
  const token = { account: "default", state: "token" };
  const ENDED = "Signs in on Host with the box token: your Claude login (~/.claude) has ended.";
  const LOCKED = "Signs in on Host with the box token once the store is unlocked: your Claude login (~/.claude) has ended.";
  const OWN = "Signs in on Host with your Claude login (~/.claude).";
  assert.strictEqual(line({}, token, { login_state: "token", host_login: "ended" }), ENDED + " In a box: the default account's setup-token.");
  assert.strictEqual(line({}, token, { login_state: "token_unavailable", host_login: "ended" }), ENDED + " In a box: the default account's setup-token.");
  assert.strictEqual(line({}, { account: "default", state: "locked" }, { login_state: "token_locked", host_login: "ended" }), LOCKED + " In a box: its setup-token, once the store is unlocked.");
  assert.strictEqual(line({}, { account: "", state: "" }, { login_state: "token", host_login: "ended" }), ENDED);
  assert.strictEqual(line({}, { account: "work", state: "token" }, { login_state: "token", host_login: "ended" }), ENDED + " In a box: the work account's setup-token, your last pick in New session.");
  assert.strictEqual(line({}, { account: "", state: "" }, { login_state: "token", host_login: "aside" }), "Signs in on Host with the box token: your Claude login (~/.claude) was refused.");
  // Not the box token: the login still works, there is no token, or the project's own secret wins.
  for (const host_login of ["usable", "unknown", undefined]) assert.ok(line({}, token, { login_state: "token", host_login }).startsWith(OWN), String(host_login));
  assert.ok(line({}, { account: "default", state: "none" }, { login_state: "none", host_login: "ended" }).startsWith(OWN));
  assert.ok(line({ secrets: ["ANTHROPIC_API_KEY"] }, token, { login_state: "token", host_login: "ended" }).startsWith(OWN));
  assert.ok(line({ host_keeps: ["CLAUDE_CONFIG_DIR env"] }, token, { login_state: "token", host_login: "ended" }).startsWith(OWN), "its own Claude folder never gets the token");
  assert.strictEqual(line({ host_keeps: ["CLAUDE_CONFIG_DIR env"] }, token, { login_state: "token", host_login: "ended" }), OWN + " In a box: the default account's setup-token.");
  // A Host project says the same of itself.
  assert.strictEqual(line({ runtime: "host" }, null, { login_state: "token", host_login: "ended" }), "Signs in with the box token: your Claude login (~/.claude) has ended.");
  assert.strictEqual(line({ runtime: "host" }, null, { login_state: "token_locked", host_login: "ended" }), "Signs in with the box token once the store is unlocked: your Claude login (~/.claude) has ended.");
  assert.strictEqual(line({ runtime: "host" }, null, { login_state: "token", host_login: "usable" }), "Signs in with the default Claude login (~/.claude)");
});

test("advanced count is 0 for replies off and imports on", () => {
  assert.strictEqual(pfvAdvancedCount({ replyable: false, imports_off: false, args: [], env: {}, secrets: [], options: {} }), 0);
  assert.strictEqual(pfvAdvancedCount({}), 0);
  assert.strictEqual(pfvAdvancedCount(null), 0);
  assert.strictEqual(pfvAdvancedCount(undefined), 0);
  // model and effort live in the Agent block, so they are not Advanced; an unset option is not set.
  assert.strictEqual(pfvAdvancedCount({ options: { model: "m", effort: "high", effortLevel: "low", dangerously: false, mode: "" } }), 0);
  // A stored base counts on any tier (the starting environment row is tagged host, not hidden); "inherit" is the default.
  assert.strictEqual(pfvAdvancedCount({ base: "clean", runtime: "box" }), 1);
  assert.strictEqual(pfvAdvancedCount({ base: "inherit", runtime: "host" }), 0);
  assert.strictEqual(pfvAdvancedCount({ runtime: "host" }), 0);
});

test("advanced count counts args and env", () => {
  assert.strictEqual(pfvAdvancedCount({ args: ["--verbose"] }), 1);
  assert.strictEqual(pfvAdvancedCount({ args: ["--verbose"], env: { A: "1", B: "2" } }), 2, "env is one setting however many variables");
  assert.strictEqual(pfvAdvancedCount({ args: ["--verbose"], env: { A: "1" }, secrets: ["S"] }), 3);
  assert.strictEqual(pfvAdvancedCount({ replyable: true }), 1);
  assert.strictEqual(pfvAdvancedCount({ imports_off: true }), 1);
  assert.strictEqual(pfvAdvancedCount({ base: "clean", runtime: "host" }), 1);
  assert.strictEqual(pfvAdvancedCount({ base: "login" }, "host"), 1, "the tier can be given when the stored runtime is blank");
  assert.strictEqual(pfvAdvancedCount({ options: { dangerously: true, mode: "plan", model: "m" } }), 2);
  assert.strictEqual(pfvAdvancedCount({ args: ["a"], env: { A: "1" }, secrets: ["S"], replyable: true, imports_off: true, base: "clean", runtime: "host", options: { x: true } }), 7);
});

test("Advanced opens by itself when something is set, and lists what is set by name", () => {
  const doc = { ...awsOpsDoc, args: ["--verbose", "--flag"], env: { LOG: "secret-looking-value", A: "1" }, secrets: ["TOKEN_X"], replyable: true, imports_off: true, options: { model: "claude-opus-5-5", effort: "high", dangerously: true } };
  const v = pfvDetailView(awsIn({ doc }));
  const adv = byId(v, "advanced");
  assert.strictEqual(adv.count, 6);
  assert.strictEqual(adv.status, "6 set");
  assert.strictEqual(adv.rows.length, 6);
  assert.ok(!adv.lines[0].includes("All at their defaults"));
  const text = JSON.stringify(adv.rows);
  assert.ok(!/secret-looking-value/.test(text), "environment variables are listed by name, never by value");
  assert.ok(text.includes("A, LOG") && text.includes("TOKEN_X") && text.includes("--verbose --flag"));
  assert.ok(text.includes("Skip permission checks"), "an option is named by its definition's label");
  // On host the starting environment counts and is listed too.
  const host = pfvDetailView(hostIn({ doc: { ...hostDoc, base: "clean" } }));
  assert.strictEqual(byId(host, "advanced").count, 1);
  assert.strictEqual(byId(host, "advanced").rows[0].kind, "Starting environment");
});

test("the model never carries a credential reference and does not change its input", () => {
  const input = awsIn({ meta: { ...meta, static_tokens: meta.static_tokens.map((t) => ({ ...t, value: "ghp_SECRETVALUE", ref: "keychain:SECRETREF" })) } });
  const before = JSON.stringify(input);
  const v = pfvReadView(input);
  assert.strictEqual(JSON.stringify(input), before, "pure: the arguments are left as they were");
  assert.ok(!/arn:|SECRETVALUE|SECRETREF/i.test(JSON.stringify(v)));
  assert.doesNotThrow(() => pfvReadView());
  assert.doesNotThrow(() => pfvReadView({}));
  assert.deepStrictEqual(pfvReadView({}).header.name, "");
});


test("the Folder block's second line is what New session opens on, whatever else it says", () => {
  const opens = (v) => byId(v, "folder").lines[1];
  assert.strictEqual(opens(pfvReadView(awsIn())), "New session opens on: Box · in place (automatic)");
  assert.strictEqual(opens(pfvReadView(awsIn({ view: { ...awsOpsView, clone_of: "/home/you/work/payments-api" } }))), "New session opens on: Box · clone (automatic)");
  assert.strictEqual(opens(pfvReadView(awsIn({ doc: { ...awsOpsDoc, clone_of: "/home/you/work/payments-api" } }))), "New session opens on: Box · clone (automatic)");
  assert.strictEqual(opens(pfvReadView(hostIn())), "New session opens on: Host");
  // Credentials do not move a Host project; a Host run that drops something does. The line says what New session does.
  assert.strictEqual(opens(pfvReadView(hostIn({ view: { ...hostView, host_guardrail: ["token t"] } }))), "New session opens on: Host");
  assert.strictEqual(opens(pfvReadView(hostIn({ view: { ...hostView, host_drops: ["context paths"] } }))), "New session opens on: Box · in place (automatic)");
  const daemon = byId(pfvReadView(awsIn({ boxDaemonReason: "Docker is not running" })), "folder");
  assert.strictEqual(daemon.tone, "error");
  assert.strictEqual(daemon.toneAt, 2);
  assert.strictEqual(daemon.lines[1], "New session opens on: Box · in place (automatic)");
});

test("a host profile's Cloud, Also reachable and Network read as a box would", () => {
  const v = pfvDetailView(hostIn());
  assert.deepStrictEqual(byId(v, "cloud").lines, ["Nothing yet", "It cannot use AWS, GitHub or any token."]);
  assert.strictEqual(byId(v, "network").lines[0], "Any public website over HTTPS, through CuliBox's proxy");
  assert.strictEqual(byId(v, "cloud").add, "+ Add access");
});


test("Advanced lists the starting environment on any tier and the imports row, with no Applies tag", () => {
  assert.deepStrictEqual(pfvAdvancedItems({ base: "clean", imports_off: true }, "box", []).map((r) => [r.kind, r.scope]), [["Starting environment", "No secrets"], ["Files", "Not given to the box"]]);
  assert.ok(pfvAdvancedItems({ base: "clean", imports_off: true }, "box", []).every((r) => !("applies" in r)));
  assert.strictEqual(byId(pfvDetailView(awsIn()), "advanced").lines[0], "Starting environment, arguments, environment variables, sidebar replies and CLAUDE.md imports. All at their defaults.");
});

// --- Permission mode and the critical-rm option in the read view (#342) ---------------------------------------------------------

const PM_READ_DEFS = defs.concat([
  { key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"], bins: ["claude"] },
  { key: "skip_critical_rm_prompt", label: "Skip the critical-rm prompt", type: "bool", tier: "box", bins: ["claude"] },
  { key: "skip_permissions_legacy", label: "Skip permissions", type: "bool", flag: "--dangerously-skip-permissions", bins: ["claude"] },
]);
const pmRead = (options, over) => pfvDetailView(awsIn(Object.assign({ defs: PM_READ_DEFS, doc: { ...awsOpsDoc, options } }, over)));

test("the read view's Agent keys are the form's: PFV_AGENT_OPTIONS and PFE_AGENT_OPTIONS list the same keys", () => {
  const list = (file, name) => {
    const m = new RegExp("const " + name + " = (\\[[^\\]]*\\]);").exec(fs.readFileSync(path.join(__dirname, "..", "static", file), "utf8"));
    assert.ok(m, name + " is declared in " + file);
    return JSON.parse(m[1]);
  };
  assert.deepStrictEqual(list("profileview.js", "PFV_AGENT_OPTIONS"), list("profileedit.js", "PFE_AGENT_OPTIONS"));
});

test("Agent read rows: Permission mode reads by its label with its line; the critical-rm option when on; neither in Advanced", () => {
  const v = pmRead({ model: "claude-opus-5-5", permission_mode: "bypassPermissions", skip_critical_rm_prompt: true });
  const agent = byId(v, "agent");
  assert.deepStrictEqual(agent.rows.map((r) => [r.kind, r.name, r.sub]), [
    ["Mode", "Bypass", "Runs every action without asking."],
    ["Option", "Skip the critical-rm prompt", ""],
  ]);
  // More settings says the same: the mode as Permissions, the option on.
  const more = byId(pfvReadView(awsIn({ defs: PM_READ_DEFS, doc: { ...awsOpsDoc, options: { permission_mode: "bypassPermissions", skip_critical_rm_prompt: true } } })), "more").rows;
  assert.deepStrictEqual(more.filter((r) => ["Permissions", "Skip the critical-rm prompt"].includes(r.kind)).map((r) => [r.kind, r.name, r.sub]), [
    ["Permissions", "Bypass", "Runs every action without asking."], ["Skip the critical-rm prompt", "on", ""],
  ]);
  assert.strictEqual(agent.count, 2);
  assert.deepStrictEqual(byId(v, "advanced").rows, []);
  assert.strictEqual(byId(v, "advanced").count, 0);
  // Off, or never set: no row, like an unset effort.
  const off = pmRead({ permission_mode: "plan", skip_critical_rm_prompt: false });
  assert.deepStrictEqual(byId(off, "agent").rows.map((r) => [r.kind, r.name]), [["Mode", "Plan"]]);
  assert.deepStrictEqual(byId(pmRead({ model: "claude-opus-5-5" }), "agent").rows, []);
  // A choice a config.json def adds shows as it is.
  const odd = pmRead({ permission_mode: "default" }, { defs: PM_READ_DEFS.map((d) => (d.key === "permission_mode" ? { ...d, choices: ["default", "plan"] } : d)) });
  assert.deepStrictEqual(byId(odd, "agent").rows.map((r) => [r.name, r.sub]), [["default", ""]]);
});

// #472: an unset mode starts in Manual where the def can pass it, so More settings says Manual with the unset line, not "default".
test("More settings: an unset Permission mode reads as Manual, and as default where the def has no manual choice", () => {
  const perm = (options, defs) => {
    const v = pfvReadView({ ...WORK_INPUTS, defs: defs || PM_READ_DEFS, doc: { ...WORK_INPUTS.doc, options } });
    const r = byId(v, "more").rows.find((x) => x.kind === "Permissions");
    return [r.name, r.sub || ""];
  };
  assert.deepStrictEqual(perm({}), ["Manual", "Not set: CuliBox starts Claude Code in Manual, which asks before edits and commands."]);
  const noManual = PM_READ_DEFS.map((d) => (d.key === "permission_mode" ? { ...d, choices: ["plan", "auto"] } : d));
  assert.deepStrictEqual(perm({}, noManual), ["default", ""]);
  assert.strictEqual(perm({ permission_mode: "plan" })[0], "Plan");
  // The profile's own args decide an unset mode: Bypass, or the mode they set, never the unset Manual.
  const permView = (view) => {
    const v = pfvReadView({ ...WORK_INPUTS, view: { ...WORK_INPUTS.view, ...view }, defs: PM_READ_DEFS, doc: { ...WORK_INPUTS.doc, options: {} } });
    const r = byId(v, "more").rows.find((x) => x.kind === "Permissions");
    return [r.name, r.sub || ""];
  };
  assert.deepStrictEqual(permView({ bypass_args: true, mode_args: true }), ["Bypass", "Runs every action without asking. This project's own arguments also turn Bypass on."]);
  assert.deepStrictEqual(permView({ mode_args: true }), ["set by its arguments", "This project's own arguments set the mode."]);
});

// The Duplicate dialog lists these rows as what the copy gets (profileedit.js pfvCopyList): they never say a milder mode than the one it runs in.
test("Agent read rows: arguments that turn Bypass on are said over a stored mode, and with no mode at all", () => {
  const rows = (options) => byId(pfvDetailView({ ...WORK_INPUTS, view: { ...WORK_INPUTS.view, bypass_args: true, mode_args: true }, defs: PM_READ_DEFS, doc: { ...WORK_INPUTS.doc, options } }), "agent").rows.map((r) => [r.kind, r.name, r.sub]);
  const says = [["Mode", "Bypass", "Runs every action without asking. This project's own arguments also turn Bypass on."]];
  assert.deepStrictEqual(rows({ permission_mode: "auto" }), says);
  assert.deepStrictEqual(rows({}), says);
});

test("Agent read rows: the older bypass bool reads as Bypass only when true, with its (older form) line, and is never an Advanced row", () => {
  const on = pmRead({ skip_permissions_legacy: true });
  assert.deepStrictEqual(byId(on, "agent").rows.map((r) => [r.kind, r.name, r.sub]), [["Mode", "Bypass", "Runs every action without asking. Set by Skip permissions (older form)"]]);
  assert.deepStrictEqual(byId(on, "advanced").rows, []);
  // permission_mode wins over the bool, and the line is not said.
  const both = pmRead({ skip_permissions_legacy: true, permission_mode: "plan" });
  assert.deepStrictEqual(byId(both, "agent").rows.map((r) => [r.name, r.sub]), [["Plan", "Reads and plans only. Changes nothing until you approve the plan."]]);
  // False is not Bypass and not a row anywhere.
  const off = pmRead({ skip_permissions_legacy: false });
  assert.deepStrictEqual(byId(off, "agent").rows, []);
  assert.deepStrictEqual(byId(off, "advanced").rows, []);
  // For a command the Permission mode def does not apply to, the older bool is an ordinary Advanced row again.
  const sh = pmRead({ skip_permissions_legacy: true }, { view: { ...awsOpsView, bin: "bash", claude: false }, doc: { ...awsOpsDoc, bin: "bash", options: { skip_permissions_legacy: true } } });
  assert.deepStrictEqual(byId(sh, "agent").rows, []);
  assert.deepStrictEqual(byId(sh, "advanced").rows.map((r) => r.name), ["On"]);
  // No Permission mode def at all (an older daemon): nothing changes, the bool stays in Advanced.
  const none = pfvDetailView(awsIn({ defs: PM_READ_DEFS.filter((d) => d.key !== "permission_mode"), doc: { ...awsOpsDoc, options: { skip_permissions_legacy: true } } }));
  assert.deepStrictEqual(byId(none, "advanced").rows.map((r) => [r.kind, r.name]), [["Skip permissions", "On"]]);
  // A Permission mode def whose choices omit Bypass cannot stand in for the bool: it stays an Advanced row, and a true one still
  // runs Bypass, so the Agent block says so (a false one says nothing).
  const noBypassDefs = PM_READ_DEFS.map((d) => (d.key === "permission_mode" ? { ...d, choices: ["manual", "plan"] } : d));
  const noBypass = pmRead({ skip_permissions_legacy: true }, { defs: noBypassDefs });
  assert.deepStrictEqual(byId(noBypass, "agent").rows.map((r) => [r.kind, r.name, r.sub]), [["Mode", "Bypass", "Runs every action without asking. Set by Skip permissions (older form)"]]);
  assert.deepStrictEqual(byId(noBypass, "advanced").rows.map((r) => [r.kind, r.name]), [["Skip permissions", "On"]]);
  assert.deepStrictEqual(byId(pmRead({ skip_permissions_legacy: false }, { defs: noBypassDefs }), "agent").rows, []);
  assert.deepStrictEqual(byId(pmRead({ skip_permissions_legacy: true, permission_mode: "plan" }, { defs: noBypassDefs }), "agent").rows.map((r) => r.name), ["Plan"], "a set mode wins");
});

test("pfvDetailView: the Merge row of a refused merge carries the target of its panel (#424)", () => {
  const mk = (merge) => {
    const view = { name: "m", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/you/box-clones/r", clone_of: "/home/you/work/r",
      auto_return: true, network: "allowlist", merge_home: true, not_home: { at: "2026-12-09T10:00:00Z", merge } };
    const doc = { name: "m", bin: "claude", clone_of: view.clone_of, default_cwd: view.default_cwd };
    return byId(pfvDetailView({ view, doc, meta, creds, boxRuntime: "runc", bundleImports: true, defs }), "workspace").rows.find((r) => r.kind === "Merge");
  };
  const m = (reason, more) => ({ at: "t", branch: "main", to: "c1", merged: false, reason, paths: ["x"], ...more });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(mk(m("flagged")).home)), { label: "Review", state: "flagged", ctx: { sel: { cloneOf: "/home/you/work/r" } } });
  for (const reason of ["guarded", "filter"]) {
    assert.deepStrictEqual(JSON.parse(JSON.stringify(mk(m(reason)).home)), { label: "Review", state: "hostrun", ctx: { profile: "m", branch: "main", of: "/home/you/work/r" } }, reason);
  }
  for (const reason of ["dirty", "diverged", "moved", "failed", "detached"]) assert.strictEqual(mk(m(reason)).home, undefined, reason);
  assert.strictEqual(mk({ at: "t", branch: "main", merged: true, commits: 1, files: 1 }).home, undefined);
  assert.strictEqual(mk(m("guarded", { branch: '<img src=x>"' })).home.ctx.branch, '<img src=x>"', "the branch is data");
});

test("pfvReadView: the Folder block carries the flagged-files link only while the profile has flagged files (#346)", () => {
  const view = { name: "p", clone_of: "/r", default_cwd: "/c", flagged: 3, editable: true };
  const ws = pfvReadView({ view, doc: {} }).blocks.find((b) => b.id === "folder");
  assert.deepStrictEqual(ws.flagged, { text: "3 files flagged for your review", sel: { cloneOf: "/r" } });
  const none = pfvReadView({ view: Object.assign({}, view, { flagged: 0 }), doc: {} }).blocks.find((b) => b.id === "folder");
  assert.strictEqual(none.flagged, null);
});

test("private copy workspace with the merge switch on: its line, then the last merge or the refusal; none when off", () => {
  const mk = (extra) => {
    const view = Object.assign({
      name: "m", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true,
      default_cwd: "/home/you/box-clones/r", clone_of: "/home/you/work/r", auto_return: true, network: "allowlist",
    }, extra);
    const doc = { name: "m", bin: "claude", clone_of: view.clone_of, default_cwd: view.default_cwd };
    return byId(pfvDetailView({ view, doc, meta, creds, boxRuntime: "runc", bundleImports: true, defs }), "workspace").rows;
  };
  assert.deepStrictEqual(mk({}).map((r) => r.kind), ["Folder", "Copy"]);
  assert.deepStrictEqual(mk({ merge_home: false }).map((r) => r.kind), ["Folder", "Copy"]);
  const on = mk({ merge_home: true });
  assert.deepStrictEqual(on.map((r) => r.kind), ["Folder", "Merge", "Copy"]);
  assert.strictEqual(on[1].name, "Merges into the checked-out branch");
  assert.strictEqual(on[1].sub, "");
  assert.strictEqual(on[1].soft, true, "the merge row's sub-line wraps between words and at separators (a long refused path)");
  assert.ok(on.filter((r) => r.kind !== "Merge").every((r) => !r.soft), "other rows keep their wrapping");
  const refused = mk({ merge_home: true, not_home: { at: "2026-11-25T10:00:00Z", merge: { at: "2026-11-25T10:00:00Z", branch: "<b>main", to: "c1", reason: "dirty" } } });
  assert.strictEqual(refused[1].sub, "box/<b>main not merged into <b>main: <b>main has uncommitted changes", "text only: the page sets textContent");
  const merged = mk({ merge_home: true, not_home: { at: "2026-11-25T10:00:00Z", merge: { at: "2026-11-25T10:00:00Z", branch: "main", merged: true, commits: 2, files: 3 } } });
  assert.match(merged[1].sub, /^merged box\/main into main at .+/);
});

test("Folder: the server's next step replaces the 'can't start until' tail, and the old tail stays without it", () => {
  const next = "Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: `culibox service restart`.";
  const runs = (o) => pfvReadView(awsIn({ boxRuntime: "", boxUnavailableReason: "Docker is not installed", ...o })).blocks[0].lines;
  assert.deepStrictEqual(runs({ boxNextStep: next }).slice(2), ["Boxes are unavailable on this machine: Docker is not installed.", next]);
  assert.strictEqual(runs({})[3], "Sessions of this project can't start until Docker is installed.");
  for (const absent of [undefined, ""]) assert.strictEqual(runs({ boxNextStep: absent })[3], runs({})[3]);
  assert.strictEqual(pfvUnavailable("Docker is not installed", false, next).consequence, "Until it is, sessions start on this machine, uncontained.", "not refused: the consequence is about where it runs, unchanged");
  // the quiet host branch never takes it
  const hostRuns = pfvReadView({ view: hostView, doc: hostDoc, meta, creds, boxRuntime: "", boxUnavailableReason: "Docker is not installed", boxNextStep: next, bundleImports: true, defs }).blocks[0].lines;
  assert.ok(!hostRuns.includes(next));
  // daemon down: a refusing daemon's third line is the next step; a non-refusing one keeps today's
  const dn = "Start the Docker service (for example `sudo systemctl start docker`).";
  const daemon = (r, n) => pfvReadView(awsIn({ boxDaemonReason: r, boxNextStep: n })).blocks[0].lines;
  assert.deepStrictEqual(daemon("Docker is not running", dn).slice(2), ["Boxes can't start right now: Docker is not running.", dn]);
  assert.strictEqual(daemon("Docker is not running", "")[3], "Sessions of this project can't start until that is fixed.");
  assert.strictEqual(daemon("run `culibox doctor` for details", dn)[3], "Sessions of this project may fail to start.");
});


// #485: on Host a project's Library skills load; the other kinds reach box sessions only. The words are typed here, not read from the code.
const RISK = "On Host nothing contains a skill: what it makes the agent run, runs as you.";
const HOST_PICKS = [{ kind: "mcp", name: "grafana", tokens: ["grafana"] }, { kind: "skill", name: "pre-flight" }, { kind: "plugin", name: "deploy-tools" },
  { kind: "folder", name: "scripts" }, { kind: "tool", name: "jq" }];
const hostLib = (over, view) => byId(pfvReadView(hostIn(Object.assign({ view: { ...hostView, ...view }, library: { entries: [], tokens: [] } }, over))), "library");

test("a Host project's Library block is the box block with an Edit, the risk line, and box sessions only beside every kind but Skills", () => withHome(() => {
  const b = hostLib({ doc: { ...hostDoc, library: HOST_PICKS } });
  assert.deepStrictEqual([b.id, b.label, b.edit, b.risk], ["library", "Library", true, RISK]);
  assert.deepStrictEqual(b.rows.map((r) => [r.kind, r.line, r.note || ""]), [
    ["MCP", "grafana: grafana", "box sessions only"],
    ["Skills", "pre-flight", ""],
    ["Plugins", "deploy-tools", "box sessions only"],
    ["Program folders", "scripts", "box sessions only"],
    ["Tools", "jq", "box sessions only"],
  ]);
  const none = hostLib();
  assert.deepStrictEqual([none.lines, none.rows, none.risk], [["Nothing turned on"], [], RISK]);
  // Without the library's inputs there is no Library block, as on a box project.
  assert.ok(!hostLib({ library: undefined }));
}));

test("on Host only a skill can need attention: nothing else is going to load", () => withHome(() => {
  const entries = [{ name: "docs-kb", kind: "mcp", source: { type: "url", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com" } }];
  const picks = [{ kind: "mcp", name: "docs-kb" }, { kind: "mcp", name: "gone-server" }, { kind: "plugin", name: "gone-plugin" }, { kind: "skill", name: "gone-skill" }];
  const b = hostLib({ doc: { ...hostDoc, library: picks }, library: { entries, tokens: [] } });
  assert.deepStrictEqual(b.rows.map((r) => [r.kind, r.attn]), [["MCP", ""], ["Skills", "1 needs attention"], ["Plugins", ""]]);
}));

test("a box project's block has no risk line and no box sessions only; Desk on Host has both", () => withHome(() => {
  const desk = { ...hostView, name: "desk", desk: true, source: "builtin", editable: true };
  assert.strictEqual(byId(pfvReadView(hostIn({ view: desk, doc: { ...hostDoc, name: "desk" }, library: { entries: [], tokens: [] } })), "library").risk, RISK);
  const box = byId(pfvReadView(awsIn({ view: awsOpsView, library: { entries: [], tokens: [] } })), "library");
  assert.deepStrictEqual([box.lines, box.edit, "risk" in box], [["Nothing turned on"], true, false]);
}));
