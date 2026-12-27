"use strict";
// N1: the profile editor's GitHub section and the steer rail's token rows. Both
// halves are pure functions so the rules can be read and tested without a DOM.
const test = require("node:test");
const assert = require("node:assert");
const { ghRepoChoices, ghReposToggle, ghReposShown, ghInstallURLOK, ghBindingFromForm, ghFormError, ghPermLevels, ghWriteWarning, ghRouteOf, ghUsableTokens, GH_PERMS, GH_DEFAULT_PERMS, GH_WRITABLE } = require("../static/profileform.js");
const { ghRowText, ghRailRows } = require("../static/steerrail.js");

const allDefaults = () => Object.fromEntries(GH_PERMS.map((k) => [k, GH_DEFAULT_PERMS.includes(k) ? "read" : "off"]));

test("the GitHub permission list and its defaults are the server's", () => {
  assert.deepStrictEqual(GH_PERMS, ["actions", "checks", "contents", "pull_requests", "issues", "metadata", "statuses"]);
  assert.deepStrictEqual(GH_DEFAULT_PERMS, ["actions", "checks", "contents", "pull_requests", "issues", "metadata"]);
});

test("ghBindingFromForm omits permissions when they are the defaults", () => {
  const got = ghBindingFromForm({
    owners: [{ owner: "acme", app: "main", repos: "api" }],
    permissions: allDefaults(),
  });
  assert.deepStrictEqual(got, { owners: [{ owner: "acme", app: "main", repos: ["api"] }] });
  assert.ok(!("permissions" in got));
});

test("ghBindingFromForm trims, splits repos on commas or whitespace, drops empty rows", () => {
  const got = ghBindingFromForm({
    owners: [
      { owner: "  acme ", app: " main ", repos: " api, web\n  docs ,, \tinfra " },
      { owner: "", app: "main", repos: "  " },
      { owner: "  ", app: "", repos: "" },
    ],
    permissions: allDefaults(),
  });
  assert.deepStrictEqual(got, { owners: [{ owner: "acme", app: "main", repos: ["api", "web", "docs", "infra"] }] });
});

test("ghBindingFromForm keeps a half-filled row so the server can name the problem", () => {
  const got = ghBindingFromForm({ owners: [{ owner: "acme", app: "main", repos: "" }], permissions: allDefaults() });
  assert.deepStrictEqual(got.owners, [{ owner: "acme", app: "main", repos: [] }]);
});

test("ghBindingFromForm is undefined when every row is empty", () => {
  assert.strictEqual(ghBindingFromForm({ owners: [{ owner: "", app: "main", repos: "" }], permissions: allDefaults() }), undefined);
  assert.strictEqual(ghBindingFromForm({ owners: [], permissions: allDefaults() }), undefined);
  assert.strictEqual(ghBindingFromForm(undefined), undefined);
});

test("ghBindingFromForm sends a changed permission set as read", () => {
  const perms = allDefaults();
  perms.statuses = "read";
  perms.actions = "off";
  const got = ghBindingFromForm({ owners: [{ owner: "acme", app: "main", repos: "api" }], permissions: perms });
  assert.deepStrictEqual(got.permissions, {
    checks: "read", contents: "read", pull_requests: "read", issues: "read", metadata: "read", statuses: "read",
  });
});

test("ghBindingFromForm: write is sent for contents, pull_requests and issues only", () => {
  const rows = [{ owner: "acme", app: "main", repos: "api" }];
  const got = ghBindingFromForm({ owners: rows, permissions: { ...allDefaults(), contents: "write" } });
  assert.strictEqual(got.permissions.contents, "write");
  for (const k of ["actions", "checks", "pull_requests", "issues", "metadata"]) assert.strictEqual(got.permissions[k], "read");
  assert.ok(!("statuses" in got.permissions));
  // The UI never offers write on the others: a stray one goes out as read.
  const stray = ghBindingFromForm({ owners: rows, permissions: { ...allDefaults(), actions: "write", metadata: "write", statuses: "read" } });
  assert.strictEqual(stray.permissions.actions, "read");
  assert.strictEqual(stray.permissions.metadata, "read");
  // Stray writes alone leave the six reads: the default shape, no key.
  assert.ok(!("permissions" in ghBindingFromForm({ owners: rows, permissions: { ...allDefaults(), actions: "write" } })));
});

test("ghBindingFromForm: write back to read stores read again, and the warning goes", () => {
  const rows = [{ owner: "acme", app: "main", repos: "api" }];
  const on = { ...allDefaults(), pull_requests: "write" };
  assert.strictEqual(ghBindingFromForm({ owners: rows, permissions: on }).permissions.pull_requests, "write");
  assert.notStrictEqual(ghWriteWarning(on, false), "");
  const back = { ...on, pull_requests: "read" };
  // Six reads and statuses off is the default again: no permissions key at all.
  assert.ok(!("permissions" in ghBindingFromForm({ owners: rows, permissions: back })));
  assert.strictEqual(ghWriteWarning(back, false), "");
});

test("ghBindingFromForm: a token row sends {owner, token, repos} with no app key", () => {
  const got = ghBindingFromForm({
    owners: [
      { owner: " acme ", app: "main", token: " gh-pat-acme ", repos: "api web" },
      { owner: "org", app: "main", token: "", repos: "x" },
    ],
    permissions: allDefaults(),
  });
  assert.deepStrictEqual(got.owners[0], { owner: "acme", token: "gh-pat-acme", repos: ["api", "web"] });
  assert.ok(!("app" in got.owners[0]));
  // An App row keeps its shape and gains no token key.
  assert.deepStrictEqual(got.owners[1], { owner: "org", app: "main", repos: ["x"] });
  assert.ok(!("token" in got.owners[1]));
});

test("ghBindingFromForm carries the stored extra egress hosts the form has no field for", () => {
  const rows = [{ owner: "acme", app: "main", repos: "api" }];
  const hosts = ["ghe.example.com"];
  const got = ghBindingFromForm({ owners: rows, permissions: allDefaults(), egress_allow: hosts });
  assert.deepStrictEqual(got.egress_allow, ["ghe.example.com"]);
  assert.notStrictEqual(got.egress_allow, hosts); // a copy
  assert.ok(!("egress_allow" in ghBindingFromForm({ owners: rows, permissions: allDefaults(), egress_allow: [] })));
  assert.ok(!("egress_allow" in ghBindingFromForm({ owners: rows, permissions: allDefaults() })));
});

test("an all-off permission set is refused, not turned into the defaults", () => {
  const none = Object.fromEntries(GH_PERMS.map((k) => [k, "off"]));
  const rows = [{ owner: "acme", app: "main", repos: "api" }];
  assert.deepStrictEqual(ghBindingFromForm({ owners: rows, permissions: none }).permissions, {});
  assert.strictEqual(ghFormError({ owners: rows, permissions: none }), "GitHub: tick at least one permission, or the agent gets none.");
  // The defaults, a changed set, and no owner rows at all are all fine.
  assert.strictEqual(ghFormError({ owners: rows, permissions: allDefaults() }), "");
  assert.strictEqual(ghFormError({ owners: rows, permissions: { ...none, statuses: "read" } }), "");
  assert.strictEqual(ghFormError({ owners: [{ owner: "", app: "main", repos: "" }], permissions: none }), "");
});

test("GH_WRITABLE is the server's writable set", () => {
  assert.deepStrictEqual(GH_WRITABLE, ["contents", "pull_requests", "issues"]);
});

test("ghPermLevels: a stored set lights its keys at their level, none stored lights the six reads", () => {
  assert.deepStrictEqual(ghPermLevels(undefined), allDefaults());
  assert.deepStrictEqual(ghPermLevels({ owners: [] }), allDefaults());
  const got = ghPermLevels({ permissions: { contents: "write", statuses: "read" } });
  assert.strictEqual(got.contents, "write");
  assert.strictEqual(got.statuses, "read");
  assert.strictEqual(got.actions, "off");
  assert.deepStrictEqual(Object.keys(got), GH_PERMS);
});

test("ghWriteWarning: fixed copy for a private copy and for a folder profile, empty with no write", () => {
  assert.strictEqual(ghWriteWarning({ contents: "write" }, false),
    "Write: the agent can push and open PRs on these repositories for the session's lifetime; tokens expire in 1 hour.");
  assert.strictEqual(ghWriteWarning({ issues: "write" }, true),
    "Write: this project works in your folder, but the agent can still push branches, change files and open PRs and issues on these repositories for the session's lifetime; tokens expire in 1 hour.");
  assert.strictEqual(ghWriteWarning({ contents: "read", issues: "read" }, false), "");
  assert.strictEqual(ghWriteWarning({}, true), "");
  assert.strictEqual(ghWriteWarning(undefined, true), "");
  // Only the writable keys count.
  assert.strictEqual(ghWriteWarning({ actions: "write" }, false), "");
});

test("ghRouteOf mirrors Go PushRoute/HasPAT: a PAT owner or contents write is the write route", () => {
  const app = { owners: [{ owner: "acme", app: "main", repos: ["api"] }] };
  assert.deepStrictEqual(ghRouteOf(undefined), { write: false, pat: false });
  assert.deepStrictEqual(ghRouteOf(app), { write: false, pat: false });
  assert.deepStrictEqual(ghRouteOf({ ...app, permissions: { contents: "write" } }), { write: true, pat: false });
  // Write on the other keys does not open the push route.
  assert.deepStrictEqual(ghRouteOf({ ...app, permissions: { contents: "read", issues: "write" } }), { write: false, pat: false });
  const pat = { owners: [{ owner: "acme", app: "main", repos: [] }, { owner: "org", token: "gh-pat", repos: ["x"] }] };
  assert.deepStrictEqual(ghRouteOf(pat), { write: true, pat: true });
  assert.deepStrictEqual(ghRouteOf({ owners: [{ owner: "o", token: "", repos: [] }] }), { write: false, pat: false });
});

function localHHMM(iso) {
  const d = new Date(Date.parse(iso));
  return String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
}

test("ghRowText: a minted row names the owner, repo count, outcome and expiry", () => {
  const row = { provider: "github", subject: "acme", repos: 3, outcome: "minted", expires: "2026-10-19T14:05:00Z" };
  assert.strictEqual(ghRowText(row), "GitHub · acme · 3 repos · minted · until " + localHHMM(row.expires));
});

test("ghRowText: one repo reads singular", () => {
  const row = { provider: "github", subject: "acme", repos: 1, outcome: "minted", expires: "2026-10-19T14:05:00Z" };
  assert.match(ghRowText(row), /^GitHub · acme · 1 repo · minted/);
});

test("ghRowText: a revoked row is short", () => {
  assert.strictEqual(
    ghRowText({ provider: "github", subject: "acme", repos: 3, outcome: "revoked", expires: "2026-10-19T14:05:00Z" }),
    "GitHub · acme · revoked");
});

test("ghRowText: a refusal has its outcome and no expiry", () => {
  const t = ghRowText({ provider: "github", subject: "acme", repos: 0, outcome: "denied_scope", expires: "0001-01-01T00:00:00Z" });
  assert.strictEqual(t, "GitHub · acme · 0 repos · denied scope");
  assert.doesNotMatch(t, /until/);
});

test("ghRowText prints only the fields it names", () => {
  const t = ghRowText({ provider: "github", subject: "acme", repos: 2, outcome: "minted", expires: "2026-10-19T14:05:00Z", error: "ghs_SECRET" });
  assert.doesNotMatch(t, /ghs_/);
});

test("ghRowText: a fetched PAT row names the entry and never a value", () => {
  const row = { provider: "github", subject: "acme", entry: "gh-pat-acme", repos: 2, outcome: "fetched", error: "ghp_SECRET" };
  assert.strictEqual(ghRowText(row), "GitHub \u00b7 acme \u00b7 2 repos \u00b7 fetched \u00b7 PAT gh-pat-acme");
});

test("ghRailRows: only github rows, in the order given, capped at five", () => {
  const recent = [
    { provider: "", outcome: "minted" },
    { provider: "aws", outcome: "minted" },
    ...Array.from({ length: 8 }, (_, i) => ({ provider: "github", subject: "o" + i, repos: 1, outcome: "revoked" })),
  ];
  const rows = ghRailRows({ recent });
  assert.strictEqual(rows.length, 5);
  assert.deepStrictEqual(rows[0], { k: "github", v: "GitHub · o0 · revoked", wrap: true });
  assert.deepStrictEqual(ghRailRows(null), []);
  assert.deepStrictEqual(ghRailRows({}), []);
});

test("ghRowText: PAT <entry> only for a github row; an aws row names its connection plainly", () => {
  assert.match(ghRowText({ provider: "github", subject: "acme", repos: 1, outcome: "minted", entry: "ci", expires: "0001-01-01T00:00:00Z" }), / · PAT ci/);
  const aws = ghRowText({ provider: "aws", subject: "acme", repos: 1, outcome: "minted", entry: "sbx-a", expires: "0001-01-01T00:00:00Z" });
  assert.match(aws, / · sbx-a/);
  assert.doesNotMatch(aws, /PAT/);
  assert.doesNotMatch(ghRowText({ provider: "aws", outcome: "minted", entry: "sbx-a" }), /PAT/);
});

test("ghUsableTokens keeps GitHub tokens by provider or by host, in input order", () => {
  const got = ghUsableTokens([
    { name: "sentry", provider: "sentry", hosts: [{ host: "sentry.io" }] },
    { name: "gh-pat", provider: "github", hosts: [] },
    { name: "legacy", hosts: [{ host: "api.github.com" }] },
  ]);
  assert.deepStrictEqual(got.map((e) => e.name), ["gh-pat", "legacy"]);
  assert.deepStrictEqual(ghUsableTokens(undefined), []);
});

test("ghRepoChoices ticks the typed names the App lists and keeps the rest as extra", () => {
  assert.deepStrictEqual(ghRepoChoices("API, docs\nold", ["api", "web"]), { rows: [{ name: "api", on: true }, { name: "web", on: false }], extra: ["docs", "old"] });
  assert.deepStrictEqual(ghRepoChoices("", ["a"]), { rows: [{ name: "a", on: false }], extra: [] });
});

test("ghReposToggle adds once, removes case-insensitively and keeps the typed order", () => {
  assert.strictEqual(ghReposToggle("api, docs", "web", true), "api, docs, web");
  assert.strictEqual(ghReposToggle("API, docs", "api", false), "docs");
  assert.strictEqual(ghReposToggle("api", "api", true), "api");
  assert.strictEqual(ghReposToggle("api\nweb docs", "web", false), "api, docs");
  assert.strictEqual(ghReposToggle("", "web", true), "web");
});

test("ghReposShown filters case-insensitively and caps the list, saying how many matched", () => {
  const names = Array.from({ length: 60 }, (_, i) => "Repo-" + i);
  const all = ghReposShown(names, "", 50);
  assert.strictEqual(all.list.length, 50);
  assert.strictEqual(all.matched, 60);
  assert.deepStrictEqual(all.list.slice(0, 2), ["Repo-0", "Repo-1"]);
  const seven = ghReposShown(names, "7", 50);
  assert.deepStrictEqual(seven.list, ["Repo-7", "Repo-17", "Repo-27", "Repo-37", "Repo-47", "Repo-57"]);
  assert.strictEqual(seven.matched, 6);
  assert.strictEqual(ghReposShown(names, "REPO-5", 50).matched, 11);
  assert.deepStrictEqual(ghReposShown(names, "zzz", 50), { list: [], matched: 0 });
});

test("ghInstallURLOK accepts only the App install page's shape", () => {
  assert.strictEqual(ghInstallURLOK("https://github.com/apps/cb-dev/installations/new"), true);
  for (const bad of [
    "http://github.com/apps/x/installations/new", "https://github.com.evil/apps/x/installations/new", "https://github.com/apps/X/installations/new",
    "https://github.com/apps/x/installations/new?x=1", "https://github.com/apps/x/installations/new#a", "javascript:alert(1)", "https://github.com/apps/-x/installations/new",
    "https://github.com/apps/" + "a".repeat(101) + "/installations/new", "", undefined, null, 5,
  ]) assert.strictEqual(ghInstallURLOK(bad), false, String(bad));
  assert.strictEqual(ghInstallURLOK("https://github.com/apps/" + "a".repeat(100) + "/installations/new"), true);
  assert.strictEqual(ghInstallURLOK("https://github.com/apps/x/installations/new\n"), false);
});

// ---- what apps of the project may also read (app_permissions) --------------------------------------------------------------------------

const { pfvMergeBlock } = require("../static/profileedit.js");
const { editorPage } = require("./phoneeditor.js");
const ALERTS = { vulnerability_alerts: "read" };
const APP_ROWS = [{ owner: "acme", app: "main", repos: "api" }];

test("ghBindingFromForm carries app_permissions, a copy, and only with an owner; an empty set is left out", () => {
  const got = ghBindingFromForm({ owners: APP_ROWS, permissions: allDefaults(), app_permissions: ALERTS });
  assert.deepStrictEqual(got, { owners: [{ owner: "acme", app: "main", repos: ["api"] }], app_permissions: { vulnerability_alerts: "read" } });
  assert.notStrictEqual(got.app_permissions, ALERTS);
  assert.ok(!("app_permissions" in ghBindingFromForm({ owners: APP_ROWS, permissions: allDefaults(), app_permissions: {} })), "the server refuses an empty set");
  assert.ok(!("app_permissions" in ghBindingFromForm({ owners: APP_ROWS, permissions: allDefaults() })));
  assert.strictEqual(ghBindingFromForm({ owners: [], permissions: allDefaults(), app_permissions: ALERTS }), undefined, "no owner, no binding");
});

test("the page's merge keeps app_permissions a form did not name, and drops them only when it says so", () => {
  const stored = { name: "shop", github: { owners: [{ owner: "acme", app: "main", repos: ["api"] }], app_permissions: ALERTS } };
  const owners = [{ owner: "acme", app: "main", repos: ["api", "web"] }];
  const kept = pfvMergeBlock(stored, "cloud", { github: { owners } });
  assert.deepStrictEqual(kept.github, { owners, app_permissions: ALERTS });
  assert.notStrictEqual(kept.github.app_permissions, stored.github.app_permissions);
  assert.deepStrictEqual(pfvMergeBlock(stored, "cloud", { github: { owners, app_permissions: null } }).github, { owners });
  assert.ok(!("github" in pfvMergeBlock(stored, "cloud", { github: null })));
  assert.deepStrictEqual(pfvMergeBlock(stored, "access", { cloud: { tokens: ["t"] } }).github, stored.github, "another part of the block");
});

// The phone's editor (app.js): the real form, filled and read.
const STORED = { shop: { name: "shop", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", github: { owners: [{ owner: "acme", app: "main", repos: ["api"] }], app_permissions: ALERTS } } };
const phone = (over) => {
  const p = editorPage(Object.assign({ stored: STORED, profiles: [{ name: "shop", editable: true }] }, over));
  p.open("shop");
  return p;
};
const puts = (p) => p.sent.filter(([m]) => m === "PUT").map(([, , b]) => b);

test("phone editor: a project whose apps may read alerts, saved with another field changed, keeps them", async () => {
  const p = phone();
  assert.strictEqual(p.$("pf-gh-apps").hidden, false);
  assert.strictEqual(p.$("pf-gh-apps-t").textContent, "Apps may also read: Dependabot alerts");
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  p.$("pf-context").value = "/srv/docs";
  await p.run("saveProfile()");
  assert.deepStrictEqual(puts(p)[0].context_paths, ["/srv/docs"]);
  assert.deepStrictEqual(puts(p)[0].github, STORED.shop.github);
});

test("phone editor: Remove takes them away with the next Save, Undo keeps them", async () => {
  const p = phone();
  p.run("pfGhAppsToggle()");
  assert.strictEqual(p.$("pf-gh-apps-rm").textContent, "Undo");
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
  p.run("pfGhAppsToggle()");
  assert.strictEqual(p.$("pf-gh-apps-rm").textContent, "Remove");
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  p.run("pfGhAppsToggle()");
  // Another project opened, or this one again, starts with nothing taken away.
  p.open("shop");
  assert.strictEqual(p.$("pf-gh-apps-rm").textContent, "Remove");
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  p.run("pfGhAppsToggle()");
  await p.run("saveProfile()");
  assert.deepStrictEqual(puts(p)[0].github, { owners: STORED.shop.github.owners });
});

test("phone editor: with the last owner they go too; a project without them has no such line", async () => {
  const p = phone();
  p.$("pf-gh-owners").querySelectorAll(".pf-gh-rm")[0].dispatchEvent({ type: "click" });
  assert.strictEqual(p.$("pf-gh-apps").hidden, true);
  await p.run("saveProfile()");
  assert.ok(!("github" in puts(p)[0]));
  const bare = editorPage({ stored: { shop: { name: "shop", bin: "claude", rev: "r1", github: { owners: [{ owner: "acme", app: "main", repos: ["api"] }] } } }, profiles: [{ name: "shop", editable: true }] });
  bare.open("shop");
  assert.strictEqual(bare.$("pf-gh-apps").hidden, true);
});

test("phone editor: a repository added while an app reads them: the form says the app waits, by the name of the card", async () => {
  const cards = [{ app: "watch", project: "shop", enabled: true, state: "approved", approval: { targets: [{ provider: "github", account: "acme" }] } }];
  const p = phone();
  p.box.pfappState = { name: "shop", list: { apps: cards } };
  const asked = [];
  p.box.pfappSaved = (name, was, now) => { asked.push(name); return p.run("appsGhWaits")(cards, was, now); };
  p.$("pf-gh-owners").querySelector(".pf-gh-repos").value = "api\ndocs-site";
  await p.run("saveProfile()");
  assert.deepStrictEqual(asked, ["shop"]);
  assert.strictEqual(p.$("pf-moved-note").textContent, "watch will wait for you to confirm the new repositories.");
  assert.strictEqual(p.$("pf-moved-note").hidden, false);
});
